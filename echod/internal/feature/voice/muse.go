package voice

import (
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/feature/media"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/mic"

	"github.com/HuskerMinion/techo5/echod/internal/lib/muse"
	"github.com/HuskerMinion/techo5/echod/internal/lib/safe"
	"github.com/HuskerMinion/techo5/echod/internal/lib/speech"
)

// Muse answering the turn (config.BrainMuse): the utterance goes to Muse whole, as a voice note,
// and Muse transcribes and answers it. The answer is asked for in Muse's voice, and the device
// plays that sound when it can be fetched (StreamTTS under the reply's message ids): the same
// voice a call with Muse has. When the sound cannot be had, the device says the answer's words
// itself (lib/speech): in a speech endpoint's voice when there is a key for one, else in its own,
// which also steps in when the endpoint fails. The connection belongs to feature/muse; here it
// is only asked. The conversation cannot tell this backend from the others, since it reports the
// same events in the same order.

// museLink is the connection a turn asks through: feature/muse's Feature, or a test's stand-in.
type museLink interface {
	Ready() bool
	// Paired is whether the Muse app has paired the device, connected just now or not.
	Paired() bool
	Ask(ctx context.Context, wav []byte, on func(muse.ReplyEvent)) (muse.Reply, error)
	// StreamTTS fetches the sound of one of Muse's reply messages, in Muse's voice.
	StreamTTS(ctx context.Context, messageID string, onChunk func([]byte) error) error
}

// speakFunc says text in voice v, calling out with the samples at 16 kHz as they arrive.
type speakFunc func(ctx context.Context, v speech.Voice, text string, out func(samples []int16) error) error

// museChunk is the least audio handed to the conversation at a time, in 16 kHz samples: 100 ms. A
// voice arrives in reads of a few kilobytes, and the reply's queue holds chunkQueue of whatever
// it is given, so each read must not take a slot of its own.
const museChunk = mic.Rate / 10

// replyPaceLead is how far ahead of the hearing an answer's sound may be handed over: the
// handing over is paced to the playing, with this much in hand (say, in muse.go below). The
// queues between here and the speaker — the conversation's 32 events, then the stream's 64
// chunks — hold some ten seconds between them, and what they cannot hold is dropped, which
// the hearer hears as the answer breaking up; a kept answer is here whole the moment it is
// asked for, and a fetched one can outrun the playing too, so no source is trusted to pace
// itself. The lead is also what carries the playing over a stall in the handing over:
// on the Spot, drawing a reply's pictures can hold this goroutine up for some three
// seconds, and a seam the queues ran dry at is heard as a click, so the lead stands at
// four. A variable, so a test can run the pacing in milliseconds.
var replyPaceLead = 4 * time.Second

type viaMuse struct {
	link  museLink
	voice func() speech.Voice // the one the settings choose, asked for every reply
	speak speakFunc
	post  func(event)
	// cache is the keeping of answers' sounds (replycache.go), and the filler's shelf
	// (filler.go). Only the wired conversation sets it; a test's backend has none, and
	// keeps nothing.
	cache *replyCache
	utterance
}

func newViaMuse(link museLink, voice func() speech.Voice, speak speakFunc, post func(event)) *viaMuse {
	return &viaMuse{link: link, voice: voice, speak: speak, post: post}
}

func (m *viaMuse) Name() string { return "muse" }

func (m *viaMuse) Ready() bool { return config.Get().Brain.Mode == config.BrainMuse && m.link.Ready() }

// Excuse is why Muse cannot take a turn, for the device to say: a tone alone does not tell somebody
// who was heard whether to say it again, wait, or go and pair the device.
func (m *viaMuse) Excuse() string {
	if !m.link.Paired() {
		return "This device is not paired with Muse yet."
	}
	return "I can't reach Muse right now."
}

// End hands the utterance over to be answered, off the send queue as direct does: Muse takes
// seconds to answer, and the next turn's start must not wait behind it.
func (m *viaMuse) End() error {
	if ctx, pcm := m.take(); ctx != nil {
		safe.Go("muse turn", func() { m.answer(ctx, pcm) })
	}
	return nil
}

// museVoice is the voice the settings choose, read afresh for every reply so a voice chosen on the
// screen is the next answer's.
func museVoice() speech.Voice {
	s := config.Get().Brain.Muse.Speech
	return speech.Chosen(s.Voice, s.Key)
}

// speakMuse says text in voice v: through the endpoint the settings name, or in the device's own.
func speakMuse(ctx context.Context, v speech.Voice, text string, out func(samples []int16) error) error {
	s := config.Get().Brain.Muse.Speech
	return speech.Speaker{
		Cloud: speech.Client{Base: s.Base, Key: s.Key, Model: s.Model, Style: s.Style},
		Local: speech.Installed(),
	}.Speak(ctx, v, text, out)
}

// answer asks Muse and reports the way Home Assistant's pipeline events are reported.
//
// The first Settled is taken as the whole answer and spoken there and then, inside the callback,
// which holds Ask open while the voice plays: Muse going on after a pause is rare, and an answer
// that waited for it would start late every time. Whatever Muse adds after that is not said.
func (m *viaMuse) answer(ctx context.Context, pcm []byte) {
	fail := func(code string, err error) {
		if ctx.Err() == nil {
			m.post(event{kind: evError, code: code, msg: err.Error()})
		}
	}

	start := time.Now()
	// The utterance goes up whole, only levelled: endpoint.Trim's peak-relative cut throws the
	// speech away when the wake chime's echo sits in the buffer louder than the talker (it did
	// once the base's leveler began feeding the turn gained audio), leaving Muse a half-second
	// of tone to transcribe. Muse takes the whole utterance, chime and all, without trouble.
	wav := wavFile(media.Normalize(samplesOf(pcm)))
	var heardAt, repliedAt, firstAudioAt time.Duration
	var spoken bool
	var speechErr error
	// The filler watch (filler.go): speaking is set the moment the answer starts to be
	// said, which is what stands the watch down; the asking ending stands it down too.
	var speaking atomic.Bool
	stopFiller := m.armFiller(ctx, &speaking)
	reply, err := m.link.Ask(ctx, wav, func(e muse.ReplyEvent) {
		if ctx.Err() != nil {
			return
		}
		switch e := e.(type) {
		case muse.Heard:
			heardAt = time.Since(start)
			m.post(event{kind: evHeard, text: strings.TrimSpace(e.Text)})
		case muse.Settled:
			if spoken {
				return
			}
			// The answer sorted into what is said and what is only shown
			// (planAnswer, images.go). A settle with nothing to say in it —
			// pictures alone, so far — is not the answer being spoken: a later
			// settle may carry the words, and Ask returning decides the turn
			// if none ever come.
			plan := planAnswer(e.Text, e.MessageIDs, e.Messages)
			if plan.text == "" {
				return
			}
			spoken = true
			speaking.Store(true)
			repliedAt = time.Since(start)
			firstAudioAt, speechErr = m.say(ctx, plan, start)
		}
	})
	stopFiller()
	if ctx.Err() != nil {
		return
	}
	switch {
	case spoken:
		// The answer is out. Muse going on, or the connection dropping on the way out, is nothing the
		// turn still needs.
	case err != nil:
		fail("intent-failed", err)
		return
	default:
		// Ask returned without a pause it could call settled: Muse ran on to the cap, or said nothing.
		plan := planAnswer(reply.Text, reply.MessageIDs, reply.Messages)
		if plan.text == "" {
			m.post(event{kind: evRunEnd})
			return
		}
		repliedAt = time.Since(start)
		firstAudioAt, speechErr = m.say(ctx, plan, start)
	}
	if ctx.Err() != nil {
		return
	}
	if speechErr != nil {
		fail("tts-failed", speechErr)
		return
	}
	slog.Info("muse turn answered", "heard_ms", heardAt.Milliseconds(), "replied_ms", repliedAt.Milliseconds(),
		"first_audio_ms", firstAudioAt.Milliseconds(), "spoken_ms", time.Since(start).Milliseconds())
}

// say reports the answer and streams its voice: the text, a continue for a question, the audio in
// chunks of at least museChunk, then the stream's end and the run's. It returns when the first
// audio was handed over, and what went wrong if the voice did not finish. Nothing is posted once
// ctx has ended.
//
// The voice is Muse's own first, fetched as sound under the answer's message ids. A voice that
// cannot be fetched before any of it was played has the same answer said from its words instead:
// in a speech endpoint's voice when there is a key for one, else in the device's own, which also
// steps in when the endpoint fails before any of its voice was played (a bad or spent key, no
// network). The words are already on the screen, and a reply that is only read is not what was
// asked for. Once a voice has started there is no going back over what was said, in either
// source, and the turn fails as it always did.
func (m *viaMuse) say(ctx context.Context, plan answerPlan, start time.Time) (firstAudio time.Duration, err error) {
	// The plan has the answer's pictures out of its words already, before either the
	// speaking or the showing of them, travelling with the words as data (images.go).
	text, ids := plan.text, plan.ids
	m.post(event{kind: evReplyText, text: text, images: plan.images, captions: plan.captions})
	// An answer that asks something wants one, and gets it without the wake word again: what Home
	// Assistant's pipeline reports as continue_conversation.
	if strings.HasSuffix(text, "?") {
		m.post(event{kind: evContinue})
	}

	held := make([]int16, 0, 2*museChunk)
	// The handing over is paced to the playing (replyPaceLead): fed is how much sound has
	// been handed over and fedFrom when the first of it was, and a chunk that would put the
	// handing over further ahead of the hearing than the lead waits — on this goroutine,
	// which is the turn's own, and only until the turn ends. Nothing here holds a lock or a
	// queue while it waits: the conversation goes on draining what it has at the playing's
	// pace, and an interruption ends the wait with the turn.
	var fedFrom time.Time
	var fed time.Duration
	flush := func() error {
		if len(held) == 0 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if firstAudio == 0 {
			firstAudio = time.Since(start)
			fedFrom = time.Now()
		}
		fed += time.Duration(len(held)) * time.Second / mic.Rate
		if wait := fed - time.Since(fedFrom) - replyPaceLead; wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
		}
		m.post(event{kind: evStreamAudio, audio: bytesOf(held)})
		held = held[:0]
		return nil
	}
	out := func(samples []int16) error {
		held = append(held, samples...)
		if len(held) >= museChunk {
			return flush()
		}
		return ctx.Err()
	}
	speak := func(v speech.Voice) error { return m.speak(ctx, v, text, out) }

	// The keeping first (replycache.go): an answer whose words are kept is said from
	// the keeping, in Muse's voice as it was, with no fetching at all. A keeping that
	// fails before any of it was played is no keeping — the answer is fetched as if
	// there were none.
	key := normalizeReplyKey(text)
	said := false
	if m.cache != nil {
		if kept, ok := m.cache.get(key); ok {
			err = feedSamples(kept, out)
			switch {
			case err == nil:
				said = true
				slog.Info("muse: the answer's sound was kept, so it is said from the keeping", "samples", len(kept))
			case ctx.Err() != nil:
				return firstAudio, err
			case firstAudio != 0:
				return firstAudio, err
			default:
				held = held[:0]
				err = nil
			}
		}
	}
	if !said && len(ids) > 0 {
		// What Muse's voice says is recorded as it goes over, and kept under the
		// answer's words when it has all been said. The fallback voices below are
		// never recorded: their sound is not Muse's, and the keeping is of hers.
		voiceOut := out
		var recorded []int16
		if m.cache != nil {
			voiceOut = func(samples []int16) error {
				if err := out(samples); err != nil {
					return err
				}
				recorded = append(recorded, samples...)
				return nil
			}
		}
		err = m.sayVoice(ctx, ids, voiceOut)
		switch {
		case err == nil:
			said = true
			if m.cache != nil {
				m.cache.put(key, recorded)
			}
		case ctx.Err() != nil:
			return firstAudio, err
		case firstAudio != 0:
			// Muse's voice began and failed part way: no starting over in another voice.
			return firstAudio, err
		default:
			slog.Warn("muse: the answer's own voice could not be fetched, so it is spoken from its words", "err", err)
			held = held[:0]
			err = nil
		}
	}
	if !said {
		v := m.voice()
		err = speak(v)
		if err != nil && ctx.Err() == nil && !v.Local() && firstAudio == 0 {
			slog.Warn("muse: the speech endpoint failed, so the answer is in the built-in voice", "voice", v, "err", err)
			held = held[:0]
			if lerr := speak(speech.BuiltIn); lerr != nil {
				err = fmt.Errorf("%w; %w", err, lerr)
			} else {
				err = nil
			}
		}
		if err != nil || ctx.Err() != nil {
			return firstAudio, err
		}
	}
	if err := flush(); err != nil {
		return firstAudio, err
	}
	m.post(event{kind: evStreamEnd})
	m.post(event{kind: evRunEnd})
	return firstAudio, nil
}

// feedSamples hands kept samples to out a museChunk at a time, the size a voice
// arrives in, so a kept answer is queued the way a fetched one is.
func feedSamples(samples []int16, out func(samples []int16) error) error {
	for len(samples) > 0 {
		n := min(museChunk, len(samples))
		if err := out(samples[:n]); err != nil {
			return err
		}
		samples = samples[n:]
	}
	return nil
}

// sayVoice says the answer in Muse's own voice, message by message, as the sound arrives.
func (m *viaMuse) sayVoice(ctx context.Context, ids []string, out func(samples []int16) error) error {
	for _, id := range ids {
		if err := voiceOf(ctx, m.link, id, out); err != nil {
			return err
		}
	}
	return nil
}

// wavFile wraps 16 kHz 16-bit mono samples as the voice note Muse takes.
func wavFile(samples []int16) []byte {
	data := 2 * len(samples)
	b := make([]byte, 0, 44+data)
	b = append(b, "RIFF"...)
	b = binary.LittleEndian.AppendUint32(b, uint32(36+data))
	b = append(b, "WAVEfmt "...)
	b = binary.LittleEndian.AppendUint32(b, 16)
	b = binary.LittleEndian.AppendUint16(b, 1) // PCM
	b = binary.LittleEndian.AppendUint16(b, 1) // mono
	b = binary.LittleEndian.AppendUint32(b, mic.Rate)
	b = binary.LittleEndian.AppendUint32(b, mic.Rate*2)
	b = binary.LittleEndian.AppendUint16(b, 2)
	b = binary.LittleEndian.AppendUint16(b, 16)
	b = append(b, "data"...)
	b = binary.LittleEndian.AppendUint32(b, uint32(data))
	return append(b, bytesOf(samples)...)
}
