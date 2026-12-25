package voice

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/lib/muse"
)

// slowAsk is a link whose answer takes d to arrive: heard at once, settled after.
func slowAsk(d time.Duration) fakeLink {
	return fakeLink{ask: func(_ context.Context, _ []byte, on func(muse.ReplyEvent)) (muse.Reply, error) {
		on(muse.Heard{Text: "プレゼントをさがして"})
		if d > 0 {
			time.Sleep(d)
		}
		on(muse.Settled{Text: "見つかりました。"})
		return muse.Reply{Text: "見つかりました。", Heard: "プレゼントをさがして"}, nil
	}}
}

// audioBefore is the sound a turn posted before its event of kind, as bytes.
func audioBefore(p *posted, kind eventKind) []byte {
	var out []byte
	for _, e := range p.all() {
		if e.kind == kind {
			break
		}
		if e.kind == evStreamAudio {
			out = append(out, e.audio...)
		}
	}
	return out
}

// keptSamples is a kept phrase's sound: n samples of one value, so a test can tell
// one phrase's sound from another's.
func keptSamples(v int16, n int) []int16 {
	out := make([]int16, n)
	for i := range out {
		out[i] = v
	}
	return out
}

// A wait longer than the delay gets the filler, in Muse's voice out of the keeping,
// before the answer's words arrive — and the answer follows it in the same stream.
// Only the second of the phrases is in the keeping here, and it is the one said.
func TestFillerSaidWhileWaiting(t *testing.T) {
	old := fillerDelay
	fillerDelay = 50 * time.Millisecond
	t.Cleanup(func() { fillerDelay = old })

	cache := newReplyCache(t.TempDir())
	filler := keptSamples(100, 2*museChunk)
	cache.put(normalizeReplyKey("お調べします"), filler)

	p := &posted{}
	m := newViaMuse(slowAsk(250*time.Millisecond), builtIn, speaking(2*museChunk, museChunk), p.post)
	m.cache = cache
	m.answer(context.Background(), someAudio)

	if got := audioBefore(p, evReplyText); !bytes.Equal(got, bytesOf(filler)) {
		t.Errorf("the sound before the answer's words is %d bytes, want the filler's %d", len(got), len(bytesOf(filler)))
	}
	// The answer itself still arrives and is said, after the filler.
	kinds := p.kinds()
	if kinds[len(kinds)-1] != evRunEnd {
		t.Errorf("the turn ended with %v, want the whole sequence %v", kinds[len(kinds)-1], kinds)
	}
}

// A quick answer is never filled: the words arrive before the delay is out, and
// nothing is said into the stream ahead of them.
func TestFillerNotSaidForAQuickAnswer(t *testing.T) {
	old := fillerDelay
	fillerDelay = 2 * time.Second
	t.Cleanup(func() { fillerDelay = old })

	cache := newReplyCache(t.TempDir())
	cache.put(normalizeReplyKey("ちょっと待ってね"), make([]int16, museChunk))

	p := &posted{}
	m := newViaMuse(slowAsk(0), builtIn, speaking(2*museChunk, museChunk), p.post)
	m.cache = cache
	m.answer(context.Background(), someAudio)

	if got := audioBefore(p, evReplyText); len(got) != 0 {
		t.Errorf("a quick answer was filled with %d bytes of sound", len(got))
	}
	want := []eventKind{evHeard, evReplyText, evStreamAudio, evStreamAudio, evStreamEnd, evRunEnd}
	if got := p.kinds(); !sameKinds(got, want) {
		t.Errorf("events %v, want %v", got, want)
	}
}

// With both phrases in the keeping, the first of them is the one said: the list is
// in the order they are wanted, and a phrase recorded later does not displace the
// one that stands earlier in it.
func TestFillerPrefersTheFirstPhraseKept(t *testing.T) {
	old := fillerDelay
	fillerDelay = 50 * time.Millisecond
	t.Cleanup(func() { fillerDelay = old })

	cache := newReplyCache(t.TempDir())
	first := keptSamples(100, 2*museChunk)
	cache.put(normalizeReplyKey("ちょっと待ってね"), first)
	cache.put(normalizeReplyKey("お調べします"), keptSamples(200, 2*museChunk))

	p := &posted{}
	m := newViaMuse(slowAsk(250*time.Millisecond), builtIn, speaking(2*museChunk, museChunk), p.post)
	m.cache = cache
	m.answer(context.Background(), someAudio)

	if got := audioBefore(p, evReplyText); !bytes.Equal(got, bytesOf(first)) {
		t.Errorf("the sound before the answer's words is %d bytes, want the first phrase's %d", len(got), len(bytesOf(first)))
	}
}

// The first phrase alone in the keeping is said, as the second alone is (above):
// either one recorded is enough to fill a wait.
func TestFillerSaidFromTheFirstPhraseAlone(t *testing.T) {
	old := fillerDelay
	fillerDelay = 50 * time.Millisecond
	t.Cleanup(func() { fillerDelay = old })

	cache := newReplyCache(t.TempDir())
	first := keptSamples(100, 2*museChunk)
	cache.put(normalizeReplyKey("ちょっと待ってね"), first)

	p := &posted{}
	m := newViaMuse(slowAsk(250*time.Millisecond), builtIn, speaking(2*museChunk, museChunk), p.post)
	m.cache = cache
	m.answer(context.Background(), someAudio)

	if got := audioBefore(p, evReplyText); !bytes.Equal(got, bytesOf(first)) {
		t.Errorf("the sound before the answer's words is %d bytes, want the first phrase's %d", len(got), len(bytesOf(first)))
	}
}

// The filler's phrases are the owner's to set: with phrases of their own in the
// settings (brain.muse filler_phrases), those are the list, in their order — and
// the saying follows them, so a phrase from the settings is said even though a
// built-in one is also in the keeping.
func TestFillerPhrasesFromSettings(t *testing.T) {
	config.Use(filepath.Join(t.TempDir(), "state.json"))
	t.Cleanup(func() { config.Use(filepath.Join(t.TempDir(), "state.json")) })
	if err := config.Set().Brain().Set(config.Brain{
		Mode: config.BrainMuse,
		Muse: config.Muse{FillerPhrases: []string{"少々お待ちを", "まっててね"}},
	}); err != nil {
		t.Fatal(err)
	}
	if got, want := fillerPhrases(), []string{"少々お待ちを", "まっててね"}; !slices.Equal(got, want) {
		t.Errorf("the filler's phrases from the settings are %q, want %q", got, want)
	}

	old := fillerDelay
	fillerDelay = 50 * time.Millisecond
	t.Cleanup(func() { fillerDelay = old })

	cache := newReplyCache(t.TempDir())
	set := keptSamples(300, 2*museChunk)
	cache.put(normalizeReplyKey("少々お待ちを"), set)
	cache.put(normalizeReplyKey("ちょっと待ってね"), keptSamples(100, 2*museChunk))

	p := &posted{}
	m := newViaMuse(slowAsk(250*time.Millisecond), builtIn, speaking(2*museChunk, museChunk), p.post)
	m.cache = cache
	m.answer(context.Background(), someAudio)

	if got := audioBefore(p, evReplyText); !bytes.Equal(got, bytesOf(set)) {
		t.Errorf("the sound before the answer's words is %d bytes, want the set phrase's %d", len(got), len(bytesOf(set)))
	}
}

// With no phrases in the settings, the filler's list is the built-in pair, in
// their order: a device nobody has chosen for says what it always said.
func TestFillerPhrasesDefaultWhenUnset(t *testing.T) {
	config.Use(filepath.Join(t.TempDir(), "state.json"))
	t.Cleanup(func() { config.Use(filepath.Join(t.TempDir(), "state.json")) })
	if got, want := fillerPhrases(), fillerTexts; !slices.Equal(got, want) {
		t.Errorf("the filler's phrases with none set are %q, want the built-in %q", got, want)
	}
}

// A long wait with no filler in the keeping is filled with nothing: the device does
// not borrow another voice for it, and does not invent one.
func TestFillerNotSaidWithoutTheKeeping(t *testing.T) {
	old := fillerDelay
	fillerDelay = 50 * time.Millisecond
	t.Cleanup(func() { fillerDelay = old })

	p := &posted{}
	m := newViaMuse(slowAsk(250*time.Millisecond), builtIn, speaking(2*museChunk, museChunk), p.post)
	m.cache = newReplyCache(t.TempDir()) // an empty shelf
	m.answer(context.Background(), someAudio)

	if got := audioBefore(p, evReplyText); len(got) != 0 {
		t.Errorf("an unprimed keeping filled the wait with %d bytes of sound", len(got))
	}
}
