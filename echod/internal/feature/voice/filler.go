package voice

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/lib/safe"
)

// The filler: an answer that is taking a while should not be waited for in silence.
// When a Muse turn has been thinking for fillerDelay and no word of the answer has
// been spoken yet, the device says one of the short answers it keeps for the purpose
// (fillerPhrases, below) — the first of them the keeping has — in Muse's own
// voice, out of the reply cache, and the answer, when it comes, follows it in the
// same stream: the two never overlap, the answer simply queues behind a second of
// filler. A keeping with none of the phrases in it fills nothing: the earcon
// (earcon.go) is all the turn gets, and no voice but Muse's is ever borrowed for it.

// fillerDelay is how long a wait runs before the filler is said. A variable, so a test
// can run the wait in milliseconds. The value is set from measured turns (2026-12-26):
// an answer's text lands at two seconds at the very earliest, three and a half at the
// median, and its voice a second or so after that, so a filler said at three seconds
// landed a breath before the answer it was filling for, and one at one second fired on
// nearly every turn, crowding even a "what time is it". At four seconds the watch's own
// condition does the real work: speaking is set the moment the answer settles, so the
// filler is said only on a turn whose answer has not even arrived by then — the slow
// four in ten — and on those the voice is still seconds away when the filler ends.
var fillerDelay = 4 * time.Second

// armFiller starts the filler watch for a Muse turn and returns its stop. The watch
// is stopped when the asking is over; speaking, which the turn sets the moment its
// answer starts to be said, stops it sooner. A backend with no keeping armed (a test's)
// watches nothing.
func (m *viaMuse) armFiller(ctx context.Context, speaking *atomic.Bool) (stop func()) {
	if m.cache == nil {
		return func() {}
	}
	delay := fillerDelay // read here, on the turn's own goroutine, not the watch's
	done := make(chan struct{})
	safe.Go("muse filler", func() {
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-done:
		case <-ctx.Done():
		case <-t.C:
			m.sayFiller(ctx, speaking)
		}
	})
	return func() { close(done) }
}

// fillerPhrases is the filler's list as it stands: the owner's own phrases from
// the settings (config's brain.muse filler_phrases, in the order they are
// wanted) when any are set, and the built-in fillerTexts (replycache.go) when
// none are. Read on every use, so an edit to the settings is the whole of
// changing the device's small talk: no restart and no rebuild, only a phrase
// recorded in Muse's voice for the keeping to say it from.
func fillerPhrases() []string {
	set := config.Get().Brain.Muse.FillerPhrases
	out := make([]string, 0, len(set))
	for _, p := range set {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return fillerTexts
	}
	return out
}

// keptFiller is the filler's sound: the first of the phrases (fillerPhrases) the
// keeping has, and the phrase it is, for the log. A keeping with none of them has
// no filler.
func (m *viaMuse) keptFiller() (string, []int16, bool) {
	for _, text := range fillerPhrases() {
		if samples, ok := m.cache.get(normalizeReplyKey(text)); ok && len(samples) > 0 {
			return text, samples, true
		}
	}
	return "", nil, false
}

// sayFiller says the kept filler into the turn's stream, unless the answer has begun,
// the turn is over, the microphones are muted or a call has the device (soundAllowed,
// earcon.go). The samples go as a reply's own do — a stream event at a time, in
// museChunk pieces — and the asking stops mid-way if the answer begins, so what is
// left of the filler never talks over it.
func (m *viaMuse) sayFiller(ctx context.Context, speaking *atomic.Bool) {
	if speaking.Load() || ctx.Err() != nil || !soundAllowed() {
		return
	}
	text, samples, ok := m.keptFiller()
	if !ok {
		return
	}
	slog.Info("muse: the answer is taking a while, so the device fills the wait", "saying", text)
	held := make([]int16, 0, museChunk)
	flush := func() {
		if len(held) == 0 {
			return
		}
		m.post(event{kind: evStreamAudio, audio: bytesOf(held)})
		held = held[:0]
	}
	for _, s := range samples {
		if speaking.Load() || ctx.Err() != nil {
			return
		}
		held = append(held, s)
		if len(held) >= museChunk {
			flush()
		}
	}
	flush()
}
