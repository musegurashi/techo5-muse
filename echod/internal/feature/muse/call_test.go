package gadget

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/lib/muse"
)

// fakeVoiceCall is the protocol side of a call in a test: it records what the controller sends
// up and answers as it is told to.
type fakeVoiceCall struct {
	mu        sync.Mutex
	frames    [][]byte
	cancels   int
	ends      int
	closes    int
	appendErr error
}

func (f *fakeVoiceCall) AppendAudio(pcm []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.appendErr != nil {
		return f.appendErr
	}
	f.frames = append(f.frames, append([]byte(nil), pcm...))
	return nil
}

func (f *fakeVoiceCall) CancelResponse() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancels++
	return nil
}

func (f *fakeVoiceCall) End(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ends++
	return nil
}

func (f *fakeVoiceCall) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closes++
}

func (f *fakeVoiceCall) sent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.frames)
}

func (f *fakeVoiceCall) counts() (cancels, ends int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cancels, f.ends
}

// fakeMic is a microphone the test feeds by hand: 16 kHz frames on a channel.
type fakeMic struct{ ch chan []int16 }

func (m *fakeMic) Listen(string) (<-chan []int16, func()) { return m.ch, func() {} }

// fakeOut is the speaker in a test: it records what it was given, and PlayingUntil is the
// test's to set — directly, or as a hold after every write.
type fakeOut struct {
	mu      sync.Mutex
	writes  int
	flushes int
	until   time.Time
	holdFor time.Duration
}

func (o *fakeOut) Run(ctx context.Context) { <-ctx.Done() }

func (o *fakeOut) Write(samples []int16) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.writes++
	if o.holdFor > 0 {
		o.until = time.Now().Add(o.holdFor)
	}
}

func (o *fakeOut) Flush() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.flushes++
	o.until = time.Now()
}

func (o *fakeOut) PlayingUntil() time.Time {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.until
}

func (o *fakeOut) counts() (writes, flushes int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.writes, o.flushes
}

// callRig is a call up against fakes, with the protocol events in the test's hand.
type callRig struct {
	call   *Call
	vc     *fakeVoiceCall
	mic    *fakeMic
	out    *fakeOut
	on     func(muse.VoiceEvent)
	cancel context.CancelFunc
}

func newCallRig(t *testing.T, muted bool) *callRig {
	t.Helper()
	rig := &callRig{
		vc:  &fakeVoiceCall{},
		mic: &fakeMic{ch: make(chan []int16, 256)},
		out: &fakeOut{},
	}
	rig.call = newCall(callDeps{
		start: func(_ context.Context, on func(muse.VoiceEvent)) (voiceCall, error) {
			rig.on = on
			return rig.vc, nil
		},
		mic:   rig.mic,
		out:   rig.out,
		muted: func() bool { return muted },
	})
	ctx, cancel := context.WithCancel(context.Background())
	rig.cancel = cancel
	go rig.call.run(ctx)
	t.Cleanup(func() {
		cancel()
		rig.call.Hangup()
		select {
		case <-rig.call.Done():
		case <-time.After(5 * time.Second):
			t.Error("call did not end")
		}
	})
	waitFor(t, "call live", func() bool { return rig.call.Status().Phase == CallLive })
	return rig
}

// feed sends n microphone frames of a constant level, at the microphone's own pace.
// It returns an error rather than failing the test itself, so it can run in a
// goroutine: a goroutine cannot call t.Fatal (go vet's testinggoroutine check).
func (r *callRig) feed(n int, level int16) error {
	frame := make([]int16, 320)
	for i := range frame {
		frame[i] = level
	}
	for range n {
		select {
		case r.mic.ch <- frame:
		case <-time.After(2 * time.Second):
			return errors.New("microphone frames not taken")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return nil
}

// feedNow is feed for the test's own goroutine, where a stall fails the test.
func (r *callRig) feedNow(t *testing.T, n int, level int16) {
	t.Helper()
	if err := r.feed(n, level); err != nil {
		t.Fatal(err)
	}
}

// feedBG feeds in the background while the test body watches something else. A
// stall cannot fail the test from here; it surfaces as the body's own waitFor
// timing out, since nothing it waits for can arrive without the frames.
func (r *callRig) feedBG(n int, level int16) {
	go func() { _ = r.feed(n, level) }()
}

// feedUntil feeds frames until cond holds or the deadline passes.
func (r *callRig) feedUntil(t *testing.T, level int16, cond func() bool, what string) {
	t.Helper()
	frame := make([]int16, 320)
	for i := range frame {
		frame[i] = level
	}
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		select {
		case r.mic.ch <- frame:
		default:
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestCallSendsMicFrames(t *testing.T) {
	rig := newCallRig(t, false)
	rig.feedBG(25, 2000)
	waitFor(t, "frames sent", func() bool { return rig.vc.sent() >= 3 })

	rig.vc.mu.Lock()
	for i, f := range rig.vc.frames {
		if len(f) != callFrameBytes {
			t.Fatalf("frame %d is %d bytes, want %d", i, len(f), callFrameBytes)
		}
		for _, s := range pcmSamples(f) {
			if s != 2000 {
				t.Fatalf("frame %d has sample %d, want the constant 2000", i, s)
			}
		}
	}
	rig.vc.mu.Unlock()

	rig.call.Hangup()
	select {
	case <-rig.call.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("call did not end after hangup")
	}
	if st := rig.call.Status(); st.Phase != CallEnded {
		t.Fatalf("phase = %v, want ended", st.Phase)
	}
	if _, ends := rig.vc.counts(); ends != 1 {
		t.Fatalf("End called %d times, want 1", ends)
	}
}

func TestCallGateHoldsMicDuringReply(t *testing.T) {
	rig := newCallRig(t, false)
	rig.out.holdFor = 600 * time.Millisecond

	rig.feedBG(10, 2000)
	waitFor(t, "baseline frames sent", func() bool { return rig.vc.sent() >= 2 })

	// Muse speaks: a loud piece of reply audio. The gate shuts for as long as it sounds,
	// plus the settle.
	rig.on(muse.AudioDelta{PCM: samplesPCM(constSamples(960, 8000))})
	waitFor(t, "reply written to the speaker", func() bool {
		w, _ := rig.out.counts()
		return w >= 1
	})
	sentAtGate := rig.vc.sent()
	rig.feedNow(t, 15, 2000) // 300 ms of talk while gated
	if got := rig.vc.sent(); got != sentAtGate {
		t.Fatalf("sent %d frames while gated, want none past %d", got, sentAtGate)
	}

	// The gate opens again once the reply has played out and settled.
	rig.feedUntil(t, 2000, func() bool { return rig.vc.sent() > sentAtGate }, "gate to reopen")
}

func TestCallBargeIn(t *testing.T) {
	rig := newCallRig(t, false)
	rig.out.holdFor = 2 * time.Second

	rig.on(muse.AudioDelta{PCM: samplesPCM(constSamples(960, 8000))})
	waitFor(t, "reply written to the speaker", func() bool {
		w, _ := rig.out.counts()
		return w >= 1
	})
	waitFor(t, "speaking state", func() bool { return rig.call.Status().Phase == CallSpeaking })

	// The caller talks over the reply, loudly and for more than a breath.
	rig.feedUntil(t, 8000, func() bool {
		_, flushes := rig.out.counts()
		cancels, _ := rig.vc.counts()
		return flushes >= 1 && cancels >= 1
	}, "barge-in to flush playback and cancel the reply")
}

// TestCallBargeInReopensGate is the other half of a barge-in: once the reply's sound is
// discarded, the caller's own voice has to reach Muse again — the gate reopens after
// the flush tail and the settle, and what they go on saying is sent, not dropped.
func TestCallBargeInReopensGate(t *testing.T) {
	rig := newCallRig(t, false)
	rig.out.holdFor = 2 * time.Second

	rig.on(muse.AudioDelta{PCM: samplesPCM(constSamples(960, 8000))})
	waitFor(t, "reply written to the speaker", func() bool {
		w, _ := rig.out.counts()
		return w >= 1
	})
	rig.feedUntil(t, 8000, func() bool {
		cancels, _ := rig.vc.counts()
		return cancels >= 1
	}, "barge-in to cancel the reply")

	sentAtBarge := rig.vc.sent()
	rig.feedUntil(t, 2000, func() bool { return rig.vc.sent() > sentAtBarge },
		"the gate to reopen and the caller's voice to go up")
}

// TestCallBargeInSendsTheInterruption is the device failure as a test: the caller
// talks over a reply — one bounded utterance, the whole of their interruption — and
// then says no more. The reply stops (TestCallBargeIn), but the interruption itself
// has to reach Muse as well: it was spoken while the gate was shut, and a gate that
// drops what it hears while shut drops the interruption with it, so no turn ever
// forms at the server and no answer ever comes — which is what the device did. What
// was said over the reply goes up once the flush's tail has sounded, from its first
// frames, and the answer to it plays.
func TestCallBargeInSendsTheInterruption(t *testing.T) {
	rig := newCallRig(t, false)
	rig.out.holdFor = 2 * time.Second

	rig.on(muse.AudioDelta{PCM: samplesPCM(constSamples(960, 8000))})
	waitFor(t, "reply written to the speaker", func() bool {
		w, _ := rig.out.counts()
		return w >= 1
	})
	waitFor(t, "speaking state", func() bool { return rig.call.Status().Phase == CallSpeaking })

	// The interruption: eight loud frames — 160 ms of speech over the reply — and
	// then quiet. Nothing more is said; if the interruption itself is not sent,
	// nothing can be answered.
	rig.feedNow(t, 8, 8000)
	rig.feedUntil(t, 0, func() bool {
		cancels, _ := rig.vc.counts()
		return cancels >= 1
	}, "barge-in to cancel the reply")

	loud := func() bool {
		rig.vc.mu.Lock()
		defer rig.vc.mu.Unlock()
		for _, f := range rig.vc.frames {
			for _, s := range pcmSamples(f) {
				if s > 4000 {
					return true
				}
			}
		}
		return false
	}
	rig.feedUntil(t, 0, loud, "the interrupting speech itself to be sent up")

	// And the answer to it, when it comes, plays.
	rig.on(muse.AudioDelta{PCM: samplesPCM(constSamples(960, 8000))})
	waitFor(t, "the new reply to be written to the speaker", func() bool {
		w, _ := rig.out.counts()
		return w >= 2
	})
}

// TestCallPlaybackFlushed is a fence from the protocol's side — the server heard the
// caller over the reply, or a newer reply replaced it: the sound already handed to the
// speaker goes, and the gate reopens for the caller's voice.
func TestCallPlaybackFlushed(t *testing.T) {
	rig := newCallRig(t, false)
	rig.out.holdFor = 2 * time.Second

	rig.on(muse.AudioDelta{PCM: samplesPCM(constSamples(960, 8000))})
	waitFor(t, "reply written to the speaker", func() bool {
		w, _ := rig.out.counts()
		return w >= 1
	})
	waitFor(t, "speaking state", func() bool { return rig.call.Status().Phase == CallSpeaking })

	rig.on(muse.PlaybackFlushed{})
	waitFor(t, "playback flushed", func() bool {
		_, flushes := rig.out.counts()
		return flushes >= 1
	})

	sentAtFlush := rig.vc.sent()
	rig.feedUntil(t, 2000, func() bool { return rig.vc.sent() > sentAtFlush },
		"the gate to reopen and the caller's voice to go up")
}

func TestCallSessionStopEnds(t *testing.T) {
	rig := newCallRig(t, false)
	rig.on(muse.SessionStop{})
	select {
	case <-rig.call.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("call did not end on SessionStop")
	}
	if _, ends := rig.vc.counts(); ends != 1 {
		t.Fatalf("End called %d times, want 1: a stop still has to be ended properly", ends)
	}
	if st := rig.call.Status(); st.Phase != CallEnded {
		t.Fatalf("phase = %v, want ended", st.Phase)
	}
}

func TestCallInputHold(t *testing.T) {
	rig := newCallRig(t, false)
	rig.feedBG(10, 2000)
	waitFor(t, "baseline frames sent", func() bool { return rig.vc.sent() >= 2 })

	rig.on(muse.InputHold{Held: true})
	sentAtHold := rig.vc.sent()
	rig.feedNow(t, 15, 2000)
	if got := rig.vc.sent(); got != sentAtHold {
		t.Fatalf("sent %d frames while held, want none past %d", got, sentAtHold)
	}

	rig.on(muse.InputHold{Held: false})
	rig.feedUntil(t, 2000, func() bool { return rig.vc.sent() > sentAtHold }, "hold to lift")
}

func TestCallMutedSendsSilence(t *testing.T) {
	rig := newCallRig(t, true)
	rig.feedBG(10, 8000)
	waitFor(t, "a frame sent", func() bool { return rig.vc.sent() >= 1 })
	rig.vc.mu.Lock()
	defer rig.vc.mu.Unlock()
	for i, s := range pcmSamples(rig.vc.frames[0]) {
		if s != 0 {
			t.Fatalf("sample %d of a muted frame is %d, want silence", i, s)
		}
	}
}

func TestCallAppendFailureEndsCall(t *testing.T) {
	rig := newCallRig(t, false)
	rig.vc.mu.Lock()
	rig.vc.appendErr = errors.New("the wire is down")
	rig.vc.mu.Unlock()
	rig.feedBG(10, 2000)
	select {
	case <-rig.call.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("call did not end when sending failed")
	}
	if st := rig.call.Status(); st.Phase != CallFailed {
		t.Fatalf("phase = %v, want failed", st.Phase)
	}
}

func constSamples(n int, level int16) []int16 {
	s := make([]int16, n)
	for i := range s {
		s[i] = level
	}
	return s
}

func TestUpsampler(t *testing.T) {
	u := &upsampler{}
	out := u.Run(constSamples(100, 1000))
	if len(out) != 149 {
		t.Fatalf("100 samples in made %d out, want 149 (3 for every 2)", len(out))
	}
	for i, s := range out {
		if s != 1000 {
			t.Fatalf("out[%d] = %d, want the constant 1000", i, s)
		}
	}

	// A ramp stays a ramp, on the true time grid: out[1] sits at input time 2/3.
	u = &upsampler{}
	out = u.Run([]int16{0, 300, 600, 900})
	want := []int16{0, 200, 400, 600, 800}
	if len(out) != len(want) {
		t.Fatalf("ramp made %d samples, want %d", len(out), len(want))
	}
	for i := range want {
		if out[i] != want[i] {
			t.Fatalf("out[%d] = %d, want %d", i, out[i], want[i])
		}
	}

	// State carries across calls: two halves make the same stream as the whole.
	u = &upsampler{}
	whole := (&upsampler{}).Run(constSamples(50, 7))
	split := append(u.Run(constSamples(25, 7)), u.Run(constSamples(25, 7))...)
	if len(split) != len(whole) {
		t.Fatalf("split made %d samples, whole made %d", len(split), len(whole))
	}
	for i := range whole {
		if split[i] != whole[i] {
			t.Fatalf("split[%d] = %d, whole has %d", i, split[i], whole[i])
		}
	}
}

func TestNextSlot(t *testing.T) {
	base := time.Now()
	frame := 40 * time.Millisecond
	// On time: the schedule holds, whatever the send cost inside the frame.
	if got := nextSlot(base, base.Add(5*time.Millisecond), base.Add(30*time.Millisecond), frame); !got.Equal(base.Add(frame)) {
		t.Fatalf("on-time slot = %v, want %v", got, base.Add(frame))
	}
	// A late start restarts the schedule from the send, so frames never bunch up.
	sent := base.Add(90 * time.Millisecond)
	if got := nextSlot(base, base.Add(50*time.Millisecond), sent, frame); !got.Equal(sent.Add(frame)) {
		t.Fatalf("late slot = %v, want %v", got, sent.Add(frame))
	}
	// A send that overruns its frame restarts it too.
	if got := nextSlot(base, base, sent, frame); !got.Equal(sent.Add(frame)) {
		t.Fatalf("overrun slot = %v, want %v", got, sent.Add(frame))
	}
}
