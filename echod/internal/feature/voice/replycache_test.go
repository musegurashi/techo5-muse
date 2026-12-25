package voice

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/lib/muse"
	"github.com/HuskerMinion/techo5/echod/internal/lib/speech"
)

// The key an answer's sound is kept under does not care about its spaces or the
// punctuation it trails off with: the same answer told twice is the same key.
func TestNormalizeReplyKey(t *testing.T) {
	for text, want := range map[string]string{
		"お調べします":       "お調べします",
		"お調べします。":      "お調べします",
		" お調べします。\n":   "お調べします",
		"答えは 42 です。":   "答えは42です",
		"答えは42です":      "答えは42です",
		"分かりませんでした。。":  "分かりませんでした",
		"本当ですか？":       "本当ですか",
		"、で始まる答え":      "、で始まる答え", // only the trailing punctuation goes
		"途中の、句読点。は残る。": "途中の、句読点。は残る",
	} {
		if got := normalizeReplyKey(text); got != want {
			t.Errorf("normalizeReplyKey(%q) = %q, want %q", text, got, want)
		}
	}
	if normalizeReplyKey("お調べします") != normalizeReplyKey("お調べします。") {
		t.Error("the filler's key and a priming answer's key differ")
	}
}

// A kept sound is had back whole; one never kept is a miss.
func TestReplyCacheHitAndMiss(t *testing.T) {
	c := newReplyCache(t.TempDir())
	key := normalizeReplyKey("こんにちは。")
	if _, ok := c.get(key); ok {
		t.Fatal("a miss before anything is kept")
	}
	samples := []int16{1, -2, 300, -4000, 32767}
	c.put(key, samples)
	got, ok := c.get(key)
	if !ok {
		t.Fatal("a miss after keeping")
	}
	if len(got) != len(samples) {
		t.Fatalf("kept %d samples, want %d", len(got), len(samples))
	}
	for i := range samples {
		if got[i] != samples[i] {
			t.Fatalf("sample %d is %d, want %d", i, got[i], samples[i])
		}
	}
	if _, ok := c.get(normalizeReplyKey("さようなら")); ok {
		t.Error("a hit for an answer never kept")
	}
}

// Past the cap, the oldest-kept go first — and one asked for again lately is not the
// oldest any more.
func TestReplyCacheEvictsOldest(t *testing.T) {
	c := newReplyCache(t.TempDir())
	c.max = 100 // bytes: three sounds of 20 samples (40 bytes) do not all fit
	sound := make([]int16, 20)
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

	c.put("a", sound)
	c.put("b", sound)
	// Age them apart, then ask for a again: b is now the one nobody wants.
	for key, at := range map[string]time.Time{"a": old, "b": old.Add(time.Hour)} {
		if err := os.Chtimes(c.file(key), at, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := c.get("a"); !ok {
		t.Fatal("a was not kept")
	}
	c.put("c", sound) // 120 bytes in all: one must go, and it is b
	if _, ok := c.get("b"); ok {
		t.Error("b survived the eviction it was oldest for")
	}
	if _, ok := c.get("a"); !ok {
		t.Error("a went, though it was asked for last")
	}
	if _, ok := c.get("c"); !ok {
		t.Error("c was not kept")
	}
}

// One sound longer than the whole keeping is not kept: it could only be kept by
// emptying the shelf for it.
func TestReplyCacheRefusesOversize(t *testing.T) {
	c := newReplyCache(t.TempDir())
	c.max = 10
	c.put("big", make([]int16, 20))
	if _, ok := c.get("big"); ok {
		t.Error("an oversize sound was kept")
	}
}

// An answer said in Muse's voice is kept under its words, and the next time those
// words come round the sound is played from the keeping: no fetching, and no other
// voice asked. The priming shape is the owner's own way in — a turn whose whole
// answer is "お調べします" leaves the filler on the shelf.
func TestAnswerInMuseVoiceIsKeptAndReplayed(t *testing.T) {
	sample := sampleMP3(t)
	cache := newReplyCache(t.TempDir())
	fetches := 0
	link := fakeLink{
		ask: func(_ context.Context, _ []byte, on func(muse.ReplyEvent)) (muse.Reply, error) {
			on(muse.Settled{Text: "お調べします", MessageIDs: []string{"m1"}})
			return muse.Reply{Text: "お調べします", MessageIDs: []string{"m1"}}, nil
		},
		tts: func(ctx context.Context, id string, onChunk func([]byte) error) error {
			fetches++
			return serveMP3(sample)(ctx, id, onChunk)
		},
	}
	spoke := false
	speak := func(context.Context, speech.Voice, string, func([]int16) error) error {
		spoke = true
		return errors.New("the words were spoken, and should not have been")
	}

	p := &posted{}
	m := newViaMuse(link, builtIn, speak, p.post)
	m.cache = cache
	m.answer(context.Background(), someAudio)
	if fetches != 1 {
		t.Fatalf("the first telling fetched %d times, want 1", fetches)
	}
	if _, ok := cache.get(normalizeReplyKey("お調べします")); !ok {
		t.Fatal("the answer's sound was not kept under its words")
	}

	p2 := &posted{}
	m2 := newViaMuse(link, builtIn, speak, p2.post)
	m2.cache = cache
	m2.answer(context.Background(), someAudio)
	if fetches != 1 {
		t.Errorf("the second telling fetched again: %d fetches in all", fetches)
	}
	if spoke {
		t.Error("an answer was spoken from its words as well as in Muse's voice")
	}
	audio := 0
	for _, e := range p2.all() {
		if e.kind == evStreamAudio {
			audio++
		}
		if e.kind == evError {
			t.Fatalf("the second telling failed: %v", e)
		}
	}
	if audio == 0 {
		t.Error("the second telling played no sound from the keeping")
	}
}

// An answer said from its words — Muse's voice unfetchable — is not kept: the
// keeping is of her voice, and a fallback's sound under her words would be a
// different voice answering to them.
func TestAnswerFromWordsIsNotKept(t *testing.T) {
	cache := newReplyCache(t.TempDir())
	m := newViaMuse(fakeLink{
		ask: func(_ context.Context, _ []byte, on func(muse.ReplyEvent)) (muse.Reply, error) {
			on(muse.Settled{Text: "お調べします", MessageIDs: []string{"m1"}})
			return muse.Reply{Text: "お調べします", MessageIDs: []string{"m1"}}, nil
		},
		tts: func(context.Context, string, func([]byte) error) error {
			return errors.New("muse: Muse refused the sound of a reply: HTTP 404")
		},
	}, builtIn, speaking(2*museChunk, museChunk), (&posted{}).post)
	m.cache = cache
	m.answer(context.Background(), someAudio)
	if _, ok := cache.get(normalizeReplyKey("お調べします")); ok {
		t.Error("a fallback voice's sound was kept under the answer's words")
	}
}
