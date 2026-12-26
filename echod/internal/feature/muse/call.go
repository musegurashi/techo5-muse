package gadget

import (
	"context"
	"encoding/binary"
	"errors"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/feature/mute"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/mic"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/speaker"
	"github.com/HuskerMinion/techo5/echod/internal/lib/hook"
	"github.com/HuskerMinion/techo5/echod/internal/lib/muse"
	"github.com/HuskerMinion/techo5/echod/internal/lib/safe"
	"github.com/HuskerMinion/techo5/echod/internal/lib/speech"
)

// A realtime voice call with Muse, driven end to end: the protocol is lib/muse's VoiceCall
// (stage 1), and what lives here is the sound and the state machine around it — the microphone
// paced up the call, Muse's voice out of the speaker, the half-duplex gate between them, and a
// barge-in for whoever talks over a reply. The screen (stage 3) starts a call with StartCall and
// follows it through Status and Changed; nothing here knows there is a screen.
//
// The shape follows the reference client in Meta's Muse Gadget SDK (linux/src/musegadget/
// voice_call.py), cut down to this device: half duplex by default, playback flushed on barge-in,
// the server's input hold respected, and the call ended explicitly on every way out.

const (
	// callRate is the call's audio rate, and callFrameSamples one 40 ms frame of it.
	callRate         = 24000
	callFrameSamples = callRate / 25
	callFrameBytes   = callFrameSamples * 2
	callFrameDur     = 40 * time.Millisecond

	// callSettle is how long the microphone stays gated after audible reply audio has played:
	// the room's echo of the last word, which nobody answers inside of. The reference client's
	// SETTLE_SECONDS.
	callSettle = 200 * time.Millisecond

	// audibleRMS is how loud a frame of reply audio has to be to count as Muse speaking, and so
	// to hold the gate and the speaking state. Silence the server sends to keep the stream warm
	// is not speech and holds nothing. The reference client's threshold.
	audibleRMS = 300

	// bargeRMS and bargeFrames are a barge-in: the microphone loud, at a talker's level rather
	// than the room's, for this many 20 ms frames in a row while a reply is sounding. The levels
	// were first measured on the old base — a talker near the device around 1500, the room at
	// 300 to 700 — but the ported base feeds the call the microphone leveler's gained audio, and
	// re-measurement on it (2026-12-26) put the reply's own echo at peaks of 1200 to 1700 and a
	// talker at 6100: at the old threshold the echo cut replies off mid-sentence. The threshold
	// now sits between the echo's ceiling and the talker, with a frame more of patience.
	bargeRMS    = 2500
	bargeFrames = 4
	// bargeCooldown is how long after one barge-in before another can fire: the talker who
	// interrupted carries on talking, and a second cancel for the same breath is noise.
	bargeCooldown = time.Second

	// flushTail is how long the gate stays shut after a flush from the protocol's side
	// (a PlaybackFlushed): Drain empties the queue, but the card's own ring
	// (speaker.OutputLatency) and the driver's tail (speaker.HardwareTail) still sound
	// for a while, and the microphone must not send that echo up as speech. The
	// allowance is conservative: the server has already heard that caller, so nothing
	// is lost by waiting.
	flushTail = 400 * time.Millisecond

	// bargeTail is the same tail after a barge-in heard at this end, and no more than
	// the tail itself: what the card still sounds once its queue is drained. A local
	// barge-in's words are the caller's turn, and they wait on this gate — but they are
	// not lost to it, being replayed from the ring (sendPump), so the gate's length
	// costs delay, not words.
	bargeTail = speaker.OutputLatency + speaker.HardwareTail

	// bargeRingFrames is how much of the microphone the send pump keeps, gated or
	// not: a barge-in's words are spoken while the gate is shut, and go up from here
	// once it opens. A second and a fifth of sound, at the microphone's 20 ms frames.
	bargeRingFrames = 60
	// bargeLeadFrames is how far before a barge-in's loud run its replay begins: a
	// voice's first frame is not always over the threshold, and a turn that reaches
	// the server starting mid-word endpoints badly.
	bargeLeadFrames = 2
	// bargeReplayExpiry is how long a barge-in's replay stays worth sending: a reply
	// that runs longer than this has made the interruption ancient history, and
	// speech that old, sent then, would only confuse the turn it lands in.
	bargeReplayExpiry = 10 * time.Second

	// endCallTimeout bounds the end-call at teardown, which runs after the call's own context
	// may already be over.
	endCallTimeout = 10 * time.Second

	// maxPendingFrames is how much unsent microphone audio may pile up at the pacer before the
	// oldest is dropped: a live microphone that outruns the wire is a clock fault somewhere, and
	// stale speech sent late is worse than speech dropped.
	maxPendingFrames = 4
)

// silencePCM is one frame of the call's audio saying nothing, sent when the microphones are
// muted: the server's endpointing needs the stream to keep coming, and a muted room is quiet,
// not absent.
var silencePCM = make([]byte, callFrameBytes)

// CallPhase is where a call stands, for whoever shows it.
type CallPhase int

const (
	CallDialing CallPhase = iota
	CallLive
	CallSpeaking
	CallEnded
	CallFailed
)

func (p CallPhase) String() string {
	switch p {
	case CallDialing:
		return "dialing"
	case CallLive:
		return "live"
	case CallSpeaking:
		return "speaking"
	case CallEnded:
		return "ended"
	case CallFailed:
		return "failed"
	}
	return "unknown"
}

// CallStatus is a call as whoever shows it needs it: where it stands, the words of the reply
// being spoken, and why it failed if it did. The words are Muse's own speech, for the screen;
// they are never logged here.
type CallStatus struct {
	Phase CallPhase
	Reply string
	Err   error
}

// voiceCall is the protocol side of a call: muse.VoiceCall, or a test's stand-in.
type voiceCall interface {
	AppendAudio(pcm []byte) error
	CancelResponse() error
	End(ctx context.Context) error
	Close()
}

// callStarter opens a protocol call: the running client's StartVoiceCall, which returns once
// Muse has confirmed the call and is listening.
type callStarter func(ctx context.Context, on func(muse.VoiceEvent)) (voiceCall, error)

// frameSource is the microphone as the call hears it: mono frames at 16 kHz, broadcast, so
// listening takes the microphones from nobody. mic.Source in production.
type frameSource interface {
	Listen(name string) (<-chan []int16, func())
}

// callOutput is the speaker as the call uses it. Write never blocks and drops what does not
// fit; PlayingUntil is when everything queued so far will have been heard, which is what the
// gate and the flush are measured against.
type callOutput interface {
	Run(ctx context.Context)
	Write(samples []int16)
	Flush()
	PlayingUntil() time.Time
}

// Call is one realtime voice call, from StartCall until it ends. Its methods are safe to call
// from any goroutine.
type Call struct {
	// Changed fires on every change of Status, on whichever goroutine made it, so listeners
	// must not block.
	Changed hook.Hook[struct{}]

	start callStarter
	mic   frameSource
	out   callOutput
	muted func() bool
	onEnd func()

	done     chan struct{}
	hangupCh chan struct{}
	stopCh   chan struct{}
	errCh    chan error
	audio    chan []byte // reply audio on its way to the play pump

	hangupOnce sync.Once

	mu     sync.Mutex
	status CallStatus

	held         atomic.Bool // the server has the caller's audio on hold
	audibleUntil atomic.Int64
	sentFrames   atomic.Int64
	droppedAudio atomic.Int64
}

// StartCall begins a realtime voice call with Muse and returns it on its way: the call is
// dialing, and its Status follows it from there. Only one call is up at a time. Starting one
// takes the speaker from whatever holds it, the way a phone call does; what a turn in progress
// makes of that is the screen's business (stage 3), not the call's.
func (f *Feature) StartCall(ctx context.Context) (*Call, error) {
	f.mu.Lock()
	busy := f.call != nil
	r := f.client
	f.mu.Unlock()
	if busy {
		return nil, errors.New("muse: a call is already up")
	}
	if r == nil {
		return nil, muse.ErrOffline
	}
	call := newCall(callDeps{
		start: func(ctx context.Context, on func(muse.VoiceEvent)) (voiceCall, error) {
			return r.c.StartVoiceCall(ctx, on)
		},
		mic: mic.Get(),
		out: newSpeakerOut(),
		muted: func() bool {
			m, _ := mute.Get().Muted()
			return m
		},
	})
	f.mu.Lock()
	if f.call != nil {
		f.mu.Unlock()
		return nil, errors.New("muse: a call is already up")
	}
	f.call = call
	f.mu.Unlock()
	call.onEnd = func() {
		f.mu.Lock()
		if f.call == call {
			f.call = nil
		}
		f.mu.Unlock()
	}
	safe.Go("muse call", func() { call.run(ctx) })
	return call, nil
}

// CallStatus is the call up now, if one is: for the screen to show where it stands without
// holding the call itself.
func (f *Feature) CallStatus() (CallStatus, bool) {
	f.mu.Lock()
	call := f.call
	f.mu.Unlock()
	if call == nil {
		return CallStatus{}, false
	}
	return call.Status(), true
}

// callDeps is a call's working parts, fakes in a test.
type callDeps struct {
	start callStarter
	mic   frameSource
	out   callOutput
	muted func() bool
}

func newCall(d callDeps) *Call {
	return &Call{
		start:    d.start,
		mic:      d.mic,
		out:      d.out,
		muted:    d.muted,
		done:     make(chan struct{}),
		hangupCh: make(chan struct{}),
		stopCh:   make(chan struct{}, 1),
		errCh:    make(chan error, 1),
		audio:    make(chan []byte, 32),
		status:   CallStatus{Phase: CallDialing},
	}
}

// Status is where the call stands now.
func (c *Call) Status() CallStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

// Done closes once the call is over, on every way out.
func (c *Call) Done() <-chan struct{} { return c.done }

// Hangup ends the call from this end: queued reply audio is discarded and the end is said
// properly to Muse, as for every other way out.
func (c *Call) Hangup() {
	c.hangupOnce.Do(func() { close(c.hangupCh) })
}

// run is the call: open the protocol, run the pumps, and end it the one way every exit shares.
func (c *Call) run(ctx context.Context) {
	defer close(c.done)
	defer func() {
		if c.onEnd != nil {
			c.onEnd()
		}
	}()

	vc, err := c.start(ctx, c.onEvent)
	if err != nil {
		slog.Warn("muse call: could not start", "err", err)
		c.setStatus(CallStatus{Phase: CallFailed, Err: err})
		return
	}
	c.setPhase(CallLive)
	slog.Info("muse call: live")

	pumps, stopPumps := context.WithCancel(ctx)
	defer stopPumps()
	safe.Go("muse call send", func() { c.sendPump(pumps, vc) })
	safe.Go("muse call play", func() { c.playPump(pumps) })
	safe.Go("muse call speaker", func() { c.out.Run(pumps) })
	safe.Go("muse call state", func() { c.watchState(pumps) })

	var failed error
	select {
	case <-ctx.Done():
	case <-c.hangupCh:
	case <-c.stopCh: // Muse said goodbye (a SessionStop): the end is still ours to say.
	case failed = <-c.errCh:
	}

	stopPumps()
	c.out.Flush()
	ectx, cancel := context.WithTimeout(context.Background(), endCallTimeout)
	endErr := vc.End(ectx)
	cancel()
	vc.Close()
	if endErr != nil {
		slog.Warn("muse call: the end-call failed", "err", endErr)
	}
	slog.Info("muse call: over", "sent_frames", c.sentFrames.Load(), "dropped_audio", c.droppedAudio.Load())
	switch {
	case failed != nil:
		c.setStatus(CallStatus{Phase: CallFailed, Err: failed})
	case endErr != nil && ctx.Err() == nil:
		c.setStatus(CallStatus{Phase: CallFailed, Err: endErr})
	default:
		c.setPhase(CallEnded)
	}
}

// fail reports a pump's failure to the run loop, which ends the call for it.
func (c *Call) fail(err error) {
	select {
	case c.errCh <- err:
	default:
	}
}

// onEvent hears the protocol call's events. It runs on the call's own dispatch goroutine, so
// it only records and queues: nothing here calls the call's methods, and nothing blocks.
func (c *Call) onEvent(ev muse.VoiceEvent) {
	switch ev := ev.(type) {
	case muse.AudioDelta:
		pcm := append([]byte(nil), ev.PCM...)
		select {
		case c.audio <- pcm:
		default:
			c.droppedAudio.Add(1)
		}
	case muse.TranscriptDelta:
		c.mu.Lock()
		c.status.Reply += ev.Text
		c.mu.Unlock()
		c.Changed.Emit(struct{}{})
	case muse.TranscriptDone:
		if ev.Text == "" {
			return
		}
		c.mu.Lock()
		c.status.Reply = ev.Text
		c.mu.Unlock()
		c.Changed.Emit(struct{}{})
	case muse.ResponseStarted:
		slog.Info("muse call: reply started")
		c.mu.Lock()
		c.status.Reply = ""
		c.mu.Unlock()
		c.Changed.Emit(struct{}{})
	case muse.TurnStarted:
		// The server has taken a caller's turn up: the event a barge-in's replay is
		// waiting on, logged so a call that goes unanswered can be told from one
		// whose turn was never taken.
		slog.Info("muse call: turn started")
	case muse.InputSuppressed:
		slog.Info("muse call: input suppressed")
	case muse.PlaybackFlushed:
		// The protocol fenced a reply whose sound had already been handed over — the
		// server heard the caller over it, or a newer reply replaced it. What is queued
		// here goes, the same as for a barge-in heard locally.
		c.flushPlayback(flushTail)
	case muse.InputHold:
		c.held.Store(ev.Held)
	case muse.SessionStop:
		select {
		case c.stopCh <- struct{}{}:
		default:
		}
	}
}

// gated is whether the microphone is held back now: the server has it on hold, or audible reply
// audio is still sounding, or within the settle after it.
func (c *Call) gated(now time.Time) bool {
	if c.held.Load() {
		return true
	}
	until := time.Unix(0, c.audibleUntil.Load())
	return now.Before(until.Add(callSettle))
}

// speaking is whether Muse's reply is audibly sounding now.
func (c *Call) speaking(now time.Time) bool {
	return now.Before(time.Unix(0, c.audibleUntil.Load()))
}

// watchState follows the one state that no event announces: a reply draining out of the
// speaker, which is when speaking becomes live again.
func (c *Call) watchState(ctx context.Context) {
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			c.followSpeaking(c.speaking(now))
		}
	}
}

// followSpeaking moves between live and speaking, and only there: a call on its way out
// (ended, failed) is never brought back by a tick that read its phase just before teardown.
func (c *Call) followSpeaking(speaking bool) {
	c.mu.Lock()
	var next CallPhase
	switch {
	case speaking && c.status.Phase == CallLive:
		next = CallSpeaking
	case !speaking && c.status.Phase == CallSpeaking:
		next = CallLive
	default:
		c.mu.Unlock()
		return
	}
	c.status.Phase = next
	c.mu.Unlock()
	c.Changed.Emit(struct{}{})
}

func (c *Call) setPhase(p CallPhase) {
	c.mu.Lock()
	if c.status.Phase == p {
		c.mu.Unlock()
		return
	}
	c.status.Phase = p
	c.mu.Unlock()
	c.Changed.Emit(struct{}{})
}

func (c *Call) setStatus(s CallStatus) {
	c.mu.Lock()
	c.status = s
	c.mu.Unlock()
	c.Changed.Emit(struct{}{})
}

// sendPump is the microphone up the call: frames at 16 kHz from the source, stretched to the
// call's 24 kHz, gathered into 40 ms frames and sent on a clock. While the gate is shut the
// capture is discarded rather than sent late — a live microphone is heard as it speaks or not
// at all — with one exception: a barge-in's words, spoken over a reply precisely because the
// gate is shut. The pump keeps a short ring of the capture, gated or not, and when a barge-in
// has fired and the gate opens again, what the caller said over the reply is sent from the
// ring first, from just before its first loud frame, and the live capture follows it. Without
// that, the cancel reaches the server but the speech it was cancelling for never does: no
// turn forms, and the caller's interruption is answered with silence.
func (c *Call) sendPump(ctx context.Context, vc voiceCall) {
	frames, unlisten := c.mic.Listen("muse call")
	defer unlisten()

	up := &upsampler{}
	var pending []int16 // at the call's rate, waiting for a whole frame
	burst := 0          // pending's head, in samples: a barge-in's replay, exempt from the cap
	loud := 0           // consecutive loud frames, toward a barge-in
	var loudStart int64 // the frame number the current loud run began at
	var lastBarge time.Time
	muted := false
	var muteAt time.Time

	// The ring: the last bargeRingFrames of the capture, by frame number, kept
	// whether the gate is open or shut. Frames are copied: the source's are its own
	// to reuse.
	var ring [][]int16
	var ringBase int64 // the frame number of ring[0]
	var frameNo int64
	replay := false // a barge-in's words wait in the ring for the gate to open
	var replayFrom int64
	var replayAt time.Time

	slot := time.Now()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case f, ok := <-frames:
			if !ok {
				c.fail(errors.New("muse call: the microphones stopped"))
				return
			}
			now := time.Now()
			frameNo++
			ring = append(ring, append([]int16(nil), f...))
			if len(ring) > bargeRingFrames {
				ring = ring[1:]
			}
			ringBase = frameNo - int64(len(ring)) + 1
			if c.speaking(now) && frameRMS(f) >= bargeRMS {
				if loud == 0 {
					loudStart = frameNo
				}
				loud++
			} else {
				loud = 0
			}
			if loud >= bargeFrames && now.Sub(lastBarge) > bargeCooldown {
				loud = 0
				lastBarge = now
				c.bargeIn(vc)
				replay = true
				replayFrom = max(loudStart-bargeLeadFrames, ringBase)
				replayAt = now
			}
			if c.gated(now) {
				continue // gated capture is dropped, never replayed stale — but the ring has it
			}
			if replay {
				replay = false
				if now.Sub(replayAt) <= bargeReplayExpiry {
					seeded := 0
					for i := replayFrom - ringBase; i < int64(len(ring)); i++ {
						s := up.Run(ring[i])
						pending = append(pending, s...)
						seeded += len(s)
					}
					burst += seeded
					slog.Info("muse call: listening resumed", "replayed_ms", seeded*1000/callRate)
				}
			}
			pending = append(pending, up.Run(f)...)
			if limit := burst + maxPendingFrames*callFrameSamples; len(pending) > limit {
				// Over the cap, what goes is the live capture between the replay and
				// the newest: the replay at the head and the present moment at the
				// tail are the two ends a turn is made of.
				drop := len(pending) - limit
				kept := make([]int16, 0, limit)
				kept = append(kept, pending[:burst]...)
				kept = append(kept, pending[burst+drop:]...)
				pending = kept
			}
		case tick := <-timer.C:
			started := tick
			sent := tick
			switch {
			case c.gated(tick):
				// What gathered just before the gate shut is the last breath before Muse
				// spoke: it goes nowhere.
				pending = pending[:0]
				burst = 0
			case len(pending) >= callFrameSamples:
				frame := pending[:callFrameSamples]
				pending = pending[callFrameSamples:]
				burst = max(0, burst-callFrameSamples)
				if tick.Sub(muteAt) > 250*time.Millisecond {
					muted, muteAt = c.muted(), tick
				}
				pcm := samplesPCM(frame)
				if muted {
					pcm = silencePCM
				}
				started = time.Now()
				if err := vc.AppendAudio(pcm); err != nil {
					c.fail(err)
					return
				}
				sent = time.Now()
				c.sentFrames.Add(1)
			}
			slot = nextSlot(slot, started, sent, callFrameDur)
			timer.Reset(max(0, time.Until(slot)))
		}
	}
}

// bargeIn is the caller talking over a reply: what is queued to play is discarded, the gate
// stays shut for the tail the card still sounds, and Muse is asked to stop. The caller's
// own words are the send pump's to send: it heard them over the reply and replays them
// from its ring once the gate opens (sendPump), which is what makes this a conversation
// rather than a cancellation — a cancel with nothing after it is a turn the server never
// hears, and no answer ever comes to it.
func (c *Call) bargeIn(vc voiceCall) {
	c.flushPlayback(bargeTail)
	if err := vc.CancelResponse(); err != nil {
		slog.Warn("muse call: could not cancel the reply", "err", err)
	}
	slog.Info("muse call: barge-in")
}

// flushPlayback discards a reply's sound wherever it is still queued: pieces the play
// pump has not written yet go first, then the speaker's own queue, and the gate stays
// shut for tail past the flush. Flushing only the speaker would let a piece already
// handed to the pump sound a moment later, as if nothing had happened.
func (c *Call) flushPlayback(tail time.Duration) {
	for {
		select {
		case <-c.audio:
			c.droppedAudio.Add(1)
		default:
			c.out.Flush()
			c.audibleUntil.Store(time.Now().Add(tail).UnixNano())
			return
		}
	}
}

// playPump is Muse's voice to the speaker: reply audio at 24 kHz brought down to the voice
// path's 16 kHz by the same downsampler the speech endpoint's voice takes, and handed to the
// output. An audible piece stretches the gate to when it will have been heard.
func (c *Call) playPump(ctx context.Context) {
	down := &speech.Downsampler{}
	for {
		select {
		case <-ctx.Done():
			return
		case pcm := <-c.audio:
			samples := pcmSamples(pcm)
			audible := frameRMS(samples) >= audibleRMS
			if out := down.Write(samples); len(out) > 0 {
				c.out.Write(out)
			}
			if audible {
				if until := c.out.PlayingUntil(); until.After(time.Unix(0, c.audibleUntil.Load())) {
					c.audibleUntil.Store(until.UnixNano())
				}
			}
		}
	}
}

// nextSlot is when the next frame is due, after the frame due at slot: the schedule holds
// while a frame starts within a quarter frame of its slot and its send ends before the next
// one, so the time each pass takes never adds up; after a longer wait — a gate, a slow send —
// it restarts from sent, so frames never bunch up to catch up. The reference client's rule.
func nextSlot(slot, started, sent time.Time, frame time.Duration) time.Time {
	onTime := started.Sub(slot) <= frame/4 && sent.Sub(slot) <= frame
	if onTime {
		return slot.Add(frame)
	}
	return sent.Add(frame)
}

// frameRMS is a frame's loudness, the root mean square of its samples.
func frameRMS(samples []int16) float64 {
	if len(samples) == 0 {
		return 0
	}
	var sum float64
	for _, s := range samples {
		sum += float64(s) * float64(s)
	}
	return math.Sqrt(sum / float64(len(samples)))
}

// samplesPCM writes samples as the call's wire audio: little-endian 16-bit.
func samplesPCM(samples []int16) []byte {
	b := make([]byte, 2*len(samples))
	for i, s := range samples {
		binary.LittleEndian.PutUint16(b[2*i:], uint16(s))
	}
	return b
}

// pcmSamples reads the call's wire audio back into samples.
func pcmSamples(pcm []byte) []int16 {
	samples := make([]int16, len(pcm)/2)
	for i := range samples {
		samples[i] = int16(binary.LittleEndian.Uint16(pcm[2*i:]))
	}
	return samples
}

// upsampler stretches the microphone's 16 kHz to the call's 24 kHz across frame boundaries:
// three samples out for every two in, by linear interpolation on the true time grid — output j
// sits at input time 2j/3 — the mirror of speech.Downsampler, in the same plain style the rest
// of the device uses for a voice.
type upsampler struct {
	prev int16
	have bool
	t3   int // the next output's place in the interval from prev, in thirds of a sample
}

// Run takes the next samples at 16 kHz and returns what they make at 24 kHz.
func (u *upsampler) Run(in []int16) []int16 {
	var out []int16
	for _, s := range in {
		if !u.have {
			u.prev, u.have, u.t3 = s, true, 2
			out = append(out, s)
			continue
		}
		for u.t3 < 3 {
			out = append(out, int16(int32(u.prev)+(int32(s)-int32(u.prev))*int32(u.t3)/3))
			u.t3 += 2
		}
		u.t3 -= 3
		u.prev = s
	}
	return out
}

// speakerOut is the call's output in production: a claim on the speaker for the call's whole
// length, on the pattern of a phone call's — anything that takes the speaker in the meantime
// (an announcement) has it until it is done, what arrives meanwhile is dropped, and then the
// call takes the speaker back.
type speakerOut struct {
	ch chan []int16

	mu    sync.Mutex
	p     *speaker.Player // the claim's player, nil while another sound holds the speaker
	until time.Time       // when everything queued so far will have been heard
	inch  int             // samples waiting in ch, at the voice rate
}

func newSpeakerOut() *speakerOut {
	return &speakerOut{ch: make(chan []int16, 64)}
}

// Run holds the claim until ctx ends.
func (o *speakerOut) Run(ctx context.Context) {
	sound := speaker.Sound()
	for ctx.Err() == nil {
		claim := sound.Claim("muse call", func(cctx context.Context, p *speaker.Player) error {
			o.setPlayer(p)
			defer o.setPlayer(nil)
			for {
				select {
				case <-cctx.Done():
					return nil
				case <-ctx.Done():
					return nil
				case s := <-o.ch:
					o.took(len(s))
					p.PlayVoice(s)
					o.extend()
				}
			}
		})
		select {
		case <-claim.Done():
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			return
		}
		// Something else took the speaker. What arrives meanwhile is dropped, and the call
		// takes the speaker back once it is free.
		for ctx.Err() == nil && sound.Busy() {
			select {
			case s := <-o.ch:
				o.took(len(s))
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
}

// Write queues samples for the speaker. It never blocks: a speaker a whole reply behind gets
// silence where the reply was, not a stalled call.
func (o *speakerOut) Write(samples []int16) {
	cp := append([]int16(nil), samples...)
	select {
	case o.ch <- cp:
		o.mu.Lock()
		o.inch += len(cp)
		o.mu.Unlock()
		o.extend()
	default:
	}
}

// Flush discards everything queued but not yet played, for a barge-in or the call's end. What
// the card itself still holds sounds on for its own tail, which PlayingUntil keeps.
func (o *speakerOut) Flush() {
	for {
		select {
		case s := <-o.ch:
			o.took(len(s))
		default:
			goto drained
		}
	}
drained:
	o.mu.Lock()
	p := o.p
	o.until = time.Now().Add(speaker.OutputLatency + speaker.HardwareTail)
	o.mu.Unlock()
	if p != nil {
		p.Drain()
	}
}

// PlayingUntil is when everything queued so far will have been heard.
func (o *speakerOut) PlayingUntil() time.Time {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.until
}

// extend brings until up to what is now queued: what waits in ch at the voice rate, plus what
// the player itself holds at the card's rate, plus the driver's tail after the queue runs out.
func (o *speakerOut) extend() {
	o.mu.Lock()
	defer o.mu.Unlock()
	until := time.Now().Add(speaker.HardwareTail)
	if o.inch > 0 {
		until = until.Add(time.Duration(o.inch) * time.Second / speaker.VoiceRate)
	}
	if o.p != nil {
		until = until.Add(time.Duration(o.p.Queued()) * time.Second / speaker.Rate)
	}
	if until.After(o.until) {
		o.until = until
	}
}

func (o *speakerOut) setPlayer(p *speaker.Player) {
	o.mu.Lock()
	o.p = p
	o.mu.Unlock()
}

func (o *speakerOut) took(n int) {
	o.mu.Lock()
	o.inch -= n
	o.mu.Unlock()
}
