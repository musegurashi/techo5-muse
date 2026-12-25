package voice

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/lib/muse"
	"github.com/HuskerMinion/techo5/echod/internal/lib/speech"
)

// TestMain stands the reply pacing down for the suite: an answer's sound is handed
// over paced to its playing (replyPaceLead), which would have every test that says
// a long answer wait out its length in real time. The pacing has a test of its own
// (TestKeptAnswerIsHandedOverAtPlayingPace), which sets the lead for itself.
func TestMain(m *testing.M) {
	replyPaceLead = time.Hour
	os.Exit(m.Run())
}

// posted collects what the backend reports, under a lock because the answer runs on its own
// goroutine.
type posted struct {
	mu     sync.Mutex
	events []event
}

func (p *posted) post(e event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, e)
}

func (p *posted) all() []event {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]event(nil), p.events...)
}

func (p *posted) kinds() []eventKind {
	var out []eventKind
	for _, e := range p.all() {
		out = append(out, e.kind)
	}
	return out
}

// fakeLink is Muse answering however the test says.
type fakeLink struct {
	unpaired bool
	ask      func(ctx context.Context, wav []byte, on func(muse.ReplyEvent)) (muse.Reply, error)
	// tts serves a reply message's sound; nil is a link with no sound to fetch.
	tts func(ctx context.Context, messageID string, onChunk func([]byte) error) error
}

func (l fakeLink) Ready() bool  { return true }
func (l fakeLink) Paired() bool { return !l.unpaired }

func (l fakeLink) Ask(ctx context.Context, wav []byte, on func(muse.ReplyEvent)) (muse.Reply, error) {
	return l.ask(ctx, wav, on)
}

func (l fakeLink) StreamTTS(ctx context.Context, messageID string, onChunk func([]byte) error) error {
	if l.tts == nil {
		return muse.ErrOffline
	}
	return l.tts(ctx, messageID, onChunk)
}

// speaking is a voice of n samples at 16 kHz handed over per at a time, as a read brings them.
func speaking(n, per int) speakFunc {
	return func(ctx context.Context, _ speech.Voice, text string, out func([]int16) error) error {
		for n > 0 {
			k := min(per, n)
			if err := out(make([]int16, k)); err != nil {
				return err
			}
			n -= k
		}
		return nil
	}
}

// builtIn is the settings choosing the device's own voice.
func builtIn() speech.Voice { return speech.BuiltIn }

func sameKinds(a, b []eventKind) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Twenty milliseconds of something said, as the microphone hands it over.
var someAudio = bytesOf(make([]int16, 320))

// A turn is reported the way Home Assistant's is: heard, then the reply and the question it asks,
// then the voice, then the ends. The voice note is a WAV of what was heard, and a second settle
// changes nothing.
func TestMuseTurnIsReportedInOrder(t *testing.T) {
	var got []event
	var wav []byte
	settles := 0
	m := newViaMuse(fakeLink{ask: func(ctx context.Context, w []byte, on func(muse.ReplyEvent)) (muse.Reply, error) {
		wav = w
		on(muse.Heard{Text: " set a timer "})
		on(muse.Settled{Text: "**Done.** Anything else?"})
		settles++
		on(muse.Settled{Text: "Done. Anything else? Also, the weather is fine."})
		settles++
		return muse.Reply{Text: "Done. Anything else? Also, the weather is fine.", Heard: "set a timer"}, nil
	}}, builtIn, speaking(3*museChunk, museChunk), func(e event) { got = append(got, e) })

	m.answer(context.Background(), someAudio)

	var kinds []eventKind
	for _, e := range got {
		kinds = append(kinds, e.kind)
	}
	want := []eventKind{evHeard, evReplyText, evContinue, evStreamAudio, evStreamAudio, evStreamAudio, evStreamEnd, evRunEnd}
	if !sameKinds(kinds, want) {
		t.Fatalf("events %v, want %v", kinds, want)
	}
	if got[0].text != "set a timer" || got[1].text != "Done. Anything else?" {
		t.Errorf("heard %q, replied %q", got[0].text, got[1].text)
	}
	for _, e := range got[3:6] {
		if len(e.audio) != 2*museChunk {
			t.Errorf("a chunk of %d bytes, want %d", len(e.audio), 2*museChunk)
		}
	}
	if settles != 2 {
		t.Errorf("the link saw %d settles", settles)
	}
	if string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" || binary.LittleEndian.Uint32(wav[24:28]) != 16000 ||
		int(binary.LittleEndian.Uint32(wav[40:44])) != len(someAudio) || len(wav) != 44+len(someAudio) {
		t.Errorf("the voice note is not the WAV expected: %d bytes, header %q", len(wav), wav[:44])
	}
}

// Nothing heard and nothing answered ends the turn; Muse failing, or the voice failing, fails it
// with the pipeline's own codes.
func TestMuseEmptyAndFailedTurns(t *testing.T) {
	for name, c := range map[string]struct {
		ask   func(ctx context.Context, wav []byte, on func(muse.ReplyEvent)) (muse.Reply, error)
		speak speakFunc
		want  []eventKind
		code  string
	}{
		"nothing said": {
			ask:   func(context.Context, []byte, func(muse.ReplyEvent)) (muse.Reply, error) { return muse.Reply{}, nil },
			speak: speaking(museChunk, museChunk),
			want:  []eventKind{evRunEnd},
		},
		"answered without settling": {
			ask: func(_ context.Context, _ []byte, on func(muse.ReplyEvent)) (muse.Reply, error) {
				on(muse.Heard{Text: "hello"})
				return muse.Reply{Text: "Hi.", Heard: "hello"}, nil
			},
			speak: speaking(museChunk, museChunk),
			want:  []eventKind{evHeard, evReplyText, evStreamAudio, evStreamEnd, evRunEnd},
		},
		"muse failed": {
			ask: func(context.Context, []byte, func(muse.ReplyEvent)) (muse.Reply, error) {
				return muse.Reply{}, errors.New("muse: Muse did not reply")
			},
			speak: speaking(museChunk, museChunk),
			want:  []eventKind{evError},
			code:  "intent-failed",
		},
		"voice failed": {
			ask: func(_ context.Context, _ []byte, on func(muse.ReplyEvent)) (muse.Reply, error) {
				on(muse.Heard{Text: "hello"})
				on(muse.Settled{Text: "Hi."})
				return muse.Reply{Text: "Hi."}, nil
			},
			speak: func(context.Context, speech.Voice, string, func([]int16) error) error {
				return errors.New("speech: the built-in voice: not found")
			},
			want: []eventKind{evHeard, evReplyText, evError},
			code: "tts-failed",
		},
	} {
		p := &posted{}
		m := newViaMuse(fakeLink{ask: c.ask}, builtIn, c.speak, p.post)
		m.answer(context.Background(), someAudio)
		if got := p.kinds(); !sameKinds(got, c.want) {
			t.Errorf("%s: events %v, want %v", name, got, c.want)
			continue
		}
		if c.code != "" {
			if last := p.all()[len(c.want)-1]; last.code != c.code {
				t.Errorf("%s: failed with %q, want %q", name, last.code, c.code)
			}
		}
	}
}

// Small reads of a voice are gathered into chunks of at least a hundred milliseconds, and what is
// left at the end goes out as it is.
func TestMuseChunksAreCoalesced(t *testing.T) {
	p := &posted{}
	// 35 reads of 10 ms: 350 ms, which is 5600 samples.
	m := newViaMuse(fakeLink{ask: func(_ context.Context, _ []byte, on func(muse.ReplyEvent)) (muse.Reply, error) {
		on(muse.Settled{Text: "Hi."})
		return muse.Reply{Text: "Hi."}, nil
	}}, builtIn, speaking(35*160, 160), p.post)
	m.answer(context.Background(), someAudio)

	var sizes []int
	for _, e := range p.all() {
		if e.kind == evStreamAudio {
			sizes = append(sizes, len(e.audio)/2)
		}
	}
	want := []int{museChunk, museChunk, museChunk, 800}
	if len(sizes) != len(want) {
		t.Fatalf("chunks of %v samples, want %v", sizes, want)
	}
	for i := range want {
		if sizes[i] != want[i] {
			t.Errorf("chunks of %v samples, want %v", sizes, want)
			break
		}
	}
}

// Stop ends the turn wherever it is: still waiting on Muse, or halfway through the voice. Nothing
// is reported after it, and both the ask and the voice are cut.
func TestMuseStopPostsNothingAfter(t *testing.T) {
	for name, c := range map[string]struct {
		ask   func(ctx context.Context, wav []byte, on func(muse.ReplyEvent)) (muse.Reply, error)
		speak speakFunc
	}{
		"waiting on muse": {
			ask: func(ctx context.Context, _ []byte, on func(muse.ReplyEvent)) (muse.Reply, error) {
				<-ctx.Done()
				on(muse.Settled{Text: "Too late."})
				return muse.Reply{}, ctx.Err()
			},
			speak: speaking(museChunk, museChunk),
		},
		"speaking": {
			ask: func(ctx context.Context, _ []byte, on func(muse.ReplyEvent)) (muse.Reply, error) {
				on(muse.Settled{Text: "A long answer."})
				return muse.Reply{Text: "A long answer."}, nil
			},
			speak: func(ctx context.Context, _ speech.Voice, _ string, out func([]int16) error) error {
				if err := out(make([]int16, 2400)); err != nil {
					return err
				}
				<-ctx.Done()
				_ = out(make([]int16, 2400))
				return ctx.Err()
			},
		},
	} {
		p := &posted{}
		m := newViaMuse(fakeLink{ask: c.ask}, builtIn, c.speak, p.post)
		if err := m.Start(""); err != nil {
			t.Fatal(err)
		}
		if err := m.Audio(someAudio); err != nil {
			t.Fatal(err)
		}
		ctx, pcm := m.take()
		done := make(chan struct{})
		go func() { defer close(done); m.answer(ctx, pcm) }()

		// Give the answer time to reach where it waits, then stop it there.
		time.Sleep(50 * time.Millisecond)
		before := len(p.all())
		if err := m.Stop(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: the answer did not end after Stop", name)
		}
		if after := len(p.all()); after != before {
			t.Errorf("%s: %d events posted after Stop: %v", name, after-before, p.kinds()[before:])
		}
		for _, e := range p.all() {
			if e.kind == evError || e.kind == evRunEnd || e.kind == evStreamEnd {
				t.Errorf("%s: a stopped turn reported %v", name, e.kind)
			}
		}
	}
}

// Which voice says the answer: the device's own when that is what the settings come to, and also
// when the endpoint fails before any of its voice was played, a short held piece included. Once
// the endpoint's voice has started, its failure is the turn's; and with no voice left at all the
// answer is still on the screen and the turn fails as a voice does.
func TestMuseVoiceAndItsFallback(t *testing.T) {
	refused := errors.New("speech: 401 Unauthorized: bad key")
	absent := errors.New("speech: the built-in voice: not found")
	// cloud says n samples and then fails with err; the device's own says half a second, or fails.
	engines := func(asked *[]speech.Voice, n int, err, localErr error) speakFunc {
		return func(ctx context.Context, v speech.Voice, text string, out func([]int16) error) error {
			*asked = append(*asked, v)
			if v.Local() {
				if localErr != nil {
					return localErr
				}
				return speaking(5*museChunk, museChunk)(ctx, v, text, out)
			}
			if n > 0 {
				if oerr := out(make([]int16, n)); oerr != nil {
					return oerr
				}
			}
			return err
		}
	}
	spoke := []eventKind{evReplyText, evStreamAudio, evStreamAudio, evStreamAudio, evStreamAudio, evStreamAudio, evStreamEnd, evRunEnd}
	for name, c := range map[string]struct {
		voice    speech.Voice
		n        int
		err      error
		localErr error
		asked    []speech.Voice
		want     []eventKind
		msg      []string
	}{
		"built in":                   {voice: speech.BuiltIn, asked: []speech.Voice{speech.BuiltIn}, want: spoke},
		"the endpoint":               {voice: "coral", n: museChunk, asked: []speech.Voice{"coral"}, want: []eventKind{evReplyText, evStreamAudio, evStreamEnd, evRunEnd}},
		"refused":                    {voice: "coral", err: refused, asked: []speech.Voice{"coral", speech.BuiltIn}, want: spoke},
		"failed with a piece held":   {voice: "coral", n: museChunk / 2, err: refused, asked: []speech.Voice{"coral", speech.BuiltIn}, want: spoke},
		"failed after it started":    {voice: "coral", n: museChunk, err: refused, asked: []speech.Voice{"coral"}, want: []eventKind{evReplyText, evStreamAudio, evError}, msg: []string{"bad key"}},
		"refused and no voice here":  {voice: "coral", err: refused, localErr: absent, asked: []speech.Voice{"coral", speech.BuiltIn}, want: []eventKind{evReplyText, evError}, msg: []string{"bad key", "not found"}},
		"built in and no voice here": {voice: speech.BuiltIn, localErr: absent, asked: []speech.Voice{speech.BuiltIn}, want: []eventKind{evReplyText, evError}, msg: []string{"not found"}},
	} {
		p := &posted{}
		var asked []speech.Voice
		m := newViaMuse(fakeLink{ask: func(_ context.Context, _ []byte, on func(muse.ReplyEvent)) (muse.Reply, error) {
			on(muse.Settled{Text: "Hi."})
			return muse.Reply{Text: "Hi."}, nil
		}}, func() speech.Voice { return c.voice }, engines(&asked, c.n, c.err, c.localErr), p.post)
		m.answer(context.Background(), someAudio)

		if !slices.Equal(asked, c.asked) {
			t.Errorf("%s: asked %v, want %v", name, asked, c.asked)
		}
		if got := p.kinds(); !sameKinds(got, c.want) {
			t.Errorf("%s: events %v, want %v", name, got, c.want)
			continue
		}
		all := p.all()
		for _, e := range all {
			if e.kind == evStreamAudio && len(e.audio) != 2*museChunk {
				t.Errorf("%s: a chunk of %d bytes, want %d", name, len(e.audio), 2*museChunk)
			}
		}
		if last := all[len(all)-1]; last.kind == evError {
			if last.code != "tts-failed" {
				t.Errorf("%s: failed with %q", name, last.code)
			}
			for _, want := range c.msg {
				if !strings.Contains(last.msg, want) {
					t.Errorf("%s: the error %q does not say %q", name, last.msg, want)
				}
			}
		}
	}
}

// An answer that names its messages is said in Muse's own voice: the words are reported, the
// sound is fetched and played, and the device's voices are never asked.
func TestMuseAnswerInMuseVoice(t *testing.T) {
	sample := sampleMP3(t)
	p := &posted{}
	textSpoken := false
	m := newViaMuse(fakeLink{
		ask: func(_ context.Context, _ []byte, on func(muse.ReplyEvent)) (muse.Reply, error) {
			on(muse.Heard{Text: "hello"})
			on(muse.Settled{Text: "Hi there.", MessageIDs: []string{"m1"}})
			return muse.Reply{Text: "Hi there.", Heard: "hello", MessageIDs: []string{"m1"}}, nil
		},
		tts: serveMP3(sample),
	}, builtIn, func(context.Context, speech.Voice, string, func([]int16) error) error {
		textSpoken = true
		return errors.New("the words were spoken, and should not have been")
	}, p.post)
	m.answer(context.Background(), someAudio)

	if textSpoken {
		t.Error("the answer was spoken from its words as well as in Muse's voice")
	}
	kinds := p.kinds()
	if len(kinds) < 5 || kinds[0] != evHeard || kinds[1] != evReplyText ||
		kinds[len(kinds)-2] != evStreamEnd || kinds[len(kinds)-1] != evRunEnd {
		t.Fatalf("events %v", kinds)
	}
	audio := 0
	for _, e := range p.all() {
		if e.kind == evError {
			t.Fatalf("the turn failed: %v", e)
		}
		if e.kind == evStreamAudio {
			audio++
		}
	}
	if audio < 10 {
		t.Errorf("the voice came in %d chunks", audio)
	}
}

// A sound that cannot be fetched before any of it played has the answer said from its words
// instead, as an endpoint's failure always has.
func TestMuseVoiceFallsBackToWords(t *testing.T) {
	p := &posted{}
	m := newViaMuse(fakeLink{
		ask: func(_ context.Context, _ []byte, on func(muse.ReplyEvent)) (muse.Reply, error) {
			on(muse.Heard{Text: "hello"})
			on(muse.Settled{Text: "Hi.", MessageIDs: []string{"m1"}})
			return muse.Reply{Text: "Hi.", Heard: "hello", MessageIDs: []string{"m1"}}, nil
		},
		tts: func(context.Context, string, func([]byte) error) error {
			return errors.New("muse: Muse refused the sound of a reply: HTTP 404")
		},
	}, builtIn, speaking(2*museChunk, museChunk), p.post)
	m.answer(context.Background(), someAudio)

	want := []eventKind{evHeard, evReplyText, evStreamAudio, evStreamAudio, evStreamEnd, evRunEnd}
	if got := p.kinds(); !sameKinds(got, want) {
		t.Errorf("events %v, want %v", got, want)
	}
}

// A voice that fails after it has begun is the turn's failure: the answer is not started over
// in another voice over what was already heard.
func TestMuseVoiceFailingPartWayIsTheTurns(t *testing.T) {
	sample := sampleMP3(t)
	p := &posted{}
	textSpoken := false
	m := newViaMuse(fakeLink{
		ask: func(_ context.Context, _ []byte, on func(muse.ReplyEvent)) (muse.Reply, error) {
			on(muse.Settled{Text: "Two parts.", MessageIDs: []string{"m1", "m2"}})
			return muse.Reply{Text: "Two parts.", MessageIDs: []string{"m1", "m2"}}, nil
		},
		tts: func(ctx context.Context, id string, onChunk func([]byte) error) error {
			if id == "m2" {
				return errors.New("muse: the connection dropped while fetching a reply's sound")
			}
			return serveMP3(sample)(ctx, id, onChunk)
		},
	}, builtIn, func(context.Context, speech.Voice, string, func([]int16) error) error {
		textSpoken = true
		return nil
	}, p.post)
	m.answer(context.Background(), someAudio)

	if textSpoken {
		t.Error("the answer was started over from its words")
	}
	kinds := p.kinds()
	if kinds[len(kinds)-1] != evError {
		t.Fatalf("events %v", kinds)
	}
	if last := p.all()[len(kinds)-1]; last.code != "tts-failed" {
		t.Errorf("failed with %q, want tts-failed", last.code)
	}
}

// An answer in two messages — the words in one, the pictures in another that carries
// nothing else — is spoken from the words' message alone: no sound is fetched for the
// directive, nothing of it is said, and its pictures travel with the words as data,
// captioned by their alt words. Whichever message came first, the turn is the same.
func TestMuseDirectiveMessageIsNeverSpoken(t *testing.T) {
	sample := sampleMP3(t)
	spokenText := "候補を2つ見つけました。どちらも本好きの下剋上の関連本です。"
	spoken := muse.ReplyMessage{ID: "s1", Text: spokenText}
	directive := muse.ReplyMessage{ID: "d1", Text: "![本好きの下剋上 第一部](https://shop.example/a.jpg)\n![本好きの下剋上 第二部](https://shop.example/b.jpg)"}
	for name, messages := range map[string][]muse.ReplyMessage{
		"directive after":  {spoken, directive},
		"directive before": {directive, spoken},
	} {
		p := &posted{}
		var fetched []string
		textSpoken := false
		m := newViaMuse(fakeLink{
			ask: func(_ context.Context, _ []byte, on func(muse.ReplyEvent)) (muse.Reply, error) {
				on(muse.Heard{Text: "プレゼントを教えて"})
				on(muse.Settled{
					Text:       spokenText + "\n\n" + directive.Text,
					MessageIDs: []string{"s1", "d1"},
					Messages:   messages,
				})
				return muse.Reply{Text: spokenText, Heard: "プレゼントを教えて"}, nil
			},
			tts: func(ctx context.Context, id string, onChunk func([]byte) error) error {
				fetched = append(fetched, id)
				return serveMP3(sample)(ctx, id, onChunk)
			},
		}, builtIn, func(context.Context, speech.Voice, string, func([]int16) error) error {
			textSpoken = true
			return errors.New("the words were spoken, and should not have been")
		}, p.post)
		m.answer(context.Background(), someAudio)

		if textSpoken {
			t.Errorf("%s: the answer was spoken from its words as well as in Muse's voice", name)
		}
		if !slices.Equal(fetched, []string{"s1"}) {
			t.Errorf("%s: sound fetched for %v, want only the spoken message's", name, fetched)
		}
		var replyEvent *event
		audio := 0
		all := p.all()
		for i := range all {
			switch all[i].kind {
			case evError:
				t.Fatalf("%s: the turn failed: %v", name, all[i])
			case evReplyText:
				replyEvent = &all[i]
			case evStreamAudio:
				audio++
			}
		}
		if audio == 0 {
			t.Errorf("%s: the spoken message's voice never arrived", name)
		}
		if replyEvent == nil {
			t.Fatalf("%s: no reply was reported", name)
		}
		if replyEvent.text != spokenText {
			t.Errorf("%s: the shown words are %q, want the spoken message's alone", name, replyEvent.text)
		}
		if !slices.Equal(replyEvent.images, []string{"https://shop.example/a.jpg", "https://shop.example/b.jpg"}) {
			t.Errorf("%s: images %v", name, replyEvent.images)
		}
		if !slices.Equal(replyEvent.captions, []string{"本好きの下剋上 第一部", "本好きの下剋上 第二部"}) {
			t.Errorf("%s: captions %v, want the alt words", name, replyEvent.captions)
		}
		kinds := p.kinds()
		if kinds[len(kinds)-2] != evStreamEnd || kinds[len(kinds)-1] != evRunEnd {
			t.Errorf("%s: events end %v", name, kinds)
		}
	}
}

// A turn whose only message is a directive has nothing to say in it: no sound is
// fetched, no voice is asked, and the turn simply ends — the marks are never spoken.
func TestMuseDirectiveOnlyTurnSaysNothing(t *testing.T) {
	p := &posted{}
	directive := "![本好きの下剋上 第一部](https://shop.example/a.jpg)"
	fetched := false
	m := newViaMuse(fakeLink{
		ask: func(_ context.Context, _ []byte, on func(muse.ReplyEvent)) (muse.Reply, error) {
			on(muse.Settled{Text: directive, MessageIDs: []string{"d1"},
				Messages: []muse.ReplyMessage{{ID: "d1", Text: directive}}})
			return muse.Reply{Text: directive, MessageIDs: []string{"d1"},
				Messages: []muse.ReplyMessage{{ID: "d1", Text: directive}}}, nil
		},
		tts: func(context.Context, string, func([]byte) error) error {
			fetched = true
			return nil
		},
	}, builtIn, func(context.Context, speech.Voice, string, func([]int16) error) error {
		t.Error("a directive was spoken from its words")
		return nil
	}, p.post)
	m.answer(context.Background(), someAudio)

	if fetched {
		t.Error("sound was fetched for a directive message")
	}
	if got := p.kinds(); !sameKinds(got, []eventKind{evRunEnd}) {
		t.Errorf("events %v, want the turn to end quietly", got)
	}
}

// A kept answer is here whole the moment it is asked for: handed over as fast as it
// comes, it floods the queues between here and the speaker — the conversation's 32
// events, then the stream's 64 chunks — and what overflows them is dropped, which the
// hearer hears as the answer breaking up in the middle. That is the owner's report:
// an answer with pictures, asked a second time so its sound came from the keeping in
// one burst while the pictures were being fetched, lost chunks of itself on the way.
// The handing over is paced to the playing (replyPaceLead), so here a queue of the
// conversation's own depth, drained a chunk at a time at a player's pace, takes a
// four-second kept answer whole: nothing dropped, every chunk arrived, the ends
// arrived, and the saying took about as long as the hearing.
func TestKeptAnswerIsHandedOverAtPlayingPace(t *testing.T) {
	old := replyPaceLead
	replyPaceLead = 300 * time.Millisecond
	t.Cleanup(func() { replyPaceLead = old })

	const words = "a long kept answer"
	cache := newReplyCache(t.TempDir())
	cache.put(normalizeReplyKey(words), make([]int16, 40*museChunk)) // four seconds of it

	queue := make(chan event, 32)
	var drops atomic.Int32
	post := func(e event) {
		select {
		case queue <- e:
		default:
			drops.Add(1)
		}
	}
	got := make(chan []eventKind, 1)
	go func() {
		var kinds []eventKind
		for e := range queue {
			kinds = append(kinds, e.kind)
			time.Sleep(20 * time.Millisecond)
		}
		got <- kinds
	}()

	m := newViaMuse(fakeLink{ask: func(_ context.Context, _ []byte, on func(muse.ReplyEvent)) (muse.Reply, error) {
		on(muse.Settled{Text: words})
		return muse.Reply{Text: words}, nil
	}}, builtIn, speaking(0, museChunk), post)
	m.cache = cache

	start := time.Now()
	m.answer(context.Background(), someAudio)
	took := time.Since(start)
	close(queue)
	kinds := <-got

	if d := drops.Load(); d != 0 {
		t.Errorf("%d events were dropped on the way to the speaker, want none", d)
	}
	audio := 0
	for _, k := range kinds {
		if k == evStreamAudio {
			audio++
		}
	}
	if audio != 40 {
		t.Errorf("%d chunks of the answer arrived, want all 40", audio)
	}
	if n := len(kinds); n == 0 || kinds[n-1] != evRunEnd {
		t.Errorf("the events end %v, want the run's end last", kinds)
	}
	if took < 3*time.Second {
		t.Errorf("handing over four seconds of sound took %v: it was not paced", took)
	}
}

// What Muse says when it cannot take a turn tells an unpaired device from an unreachable Muse: the
// two want different things done about them.
func TestMuseExcuseSaysWhich(t *testing.T) {
	post := func(event) {}
	reach := newViaMuse(fakeLink{}, museVoice, nil, post).Excuse()
	pair := newViaMuse(fakeLink{unpaired: true}, museVoice, nil, post).Excuse()
	if reach == "" || pair == "" || reach == pair {
		t.Fatalf("excuses %q and %q", reach, pair)
	}
	if !strings.Contains(pair, "paired") {
		t.Errorf("the unpaired excuse does not say so: %q", pair)
	}
}
