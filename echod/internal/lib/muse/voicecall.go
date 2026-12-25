// Ported from linux/src/musegadget/voice_call.py in Meta's Muse Gadget SDK, Copyright (c) Meta
// Platforms, Inc. and affiliates, licensed under the Apache License, Version 2.0 (LICENSE in this
// directory). Modified: rewritten in Go, and cut down to the protocol alone: no audio is captured
// or played here, so the caller paces the microphone frames and owns the speaker, the playback
// queue and the barge-in. The ESP32 client in the same SDK (esp32/components/muse) speaks the
// same wire.

package muse

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	voiceRealtimePath = "/voice/realtime"
	voiceEndCallPath  = "/voice/end-call"
	// voiceAppID is the app the reference voice clients name on the Noise upgrade query.
	voiceAppID = "hatch-web"

	// maxVoiceLine bounds one line of the call's NDJSON, as the reference client's does.
	maxVoiceLine = 1 << 20
	// maxVoiceAudio bounds one decoded audio delta: four seconds of the call's audio.
	maxVoiceAudio = 24000 * 2 * 4
	// voiceFrameBytes is one 40 ms frame of the call's audio: 960 samples of PCM16.
	voiceFrameBytes = 960 * 2
)

// VoiceEvent is news of a voice call: Ready, AudioDelta, and the rest below. Events arrive in
// the order Muse sent them, on a goroutine of the call's own, so a slow hearer never holds
// the session's reader — and never calls the call's methods from inside a session callback.
type VoiceEvent interface{ voiceEvent() }

// Ready is the call admitted: Muse is listening. SessionID and ThreadID are the call's own,
// which the end-call names again.
type Ready struct {
	SessionID string
	ThreadID  string
}

// AudioDelta is a piece of Muse's reply as sound: PCM16LE, mono, 24 kHz, already decoded.
type AudioDelta struct{ PCM []byte }

// TranscriptDelta is a piece of the words of Muse's reply, as they are spoken.
type TranscriptDelta struct{ Text string }

// TranscriptDone is the whole text of one spoken reply.
type TranscriptDone struct{ Text string }

// ResponseStarted is Muse beginning a spoken reply.
type ResponseStarted struct{ ID string }

// ResponseDone is a spoken reply over, with the status Muse reported for it, such as
// "completed" or "cancelled". Audio of the reply can still arrive after it.
type ResponseDone struct {
	ID     string
	Status string
}

// TurnStarted is a caller's turn taken up by Muse.
type TurnStarted struct {
	SubmissionID string
	ItemID       string
}

// TurnSettled is a caller turn's work settled: nothing of it is still on its way.
type TurnSettled struct{ ResponseID string }

// InputHold is the server pausing the caller's audio, or letting it go again. While held, what
// the microphone hears is not Muse's to take as speech.
type InputHold struct{ Held bool }

// InputSuppressed is the server setting the caller's current input aside, as for speech in the
// background. It carries nothing of what was said.
type InputSuppressed struct{}

// SessionStop is Muse ending the call, as it does when the caller says goodbye to a client
// that offered to be ended that way. The call is not over until End has been called.
type SessionStop struct{}

// PlaybackFlushed is reply audio already handed over being discarded where it is queued:
// an interruption fenced the reply it belonged to. Whoever plays the call's audio flushes
// its playback queue on this, as the reference client's hearers do on theirs.
type PlaybackFlushed struct{}

func (Ready) voiceEvent()           {}
func (AudioDelta) voiceEvent()      {}
func (TranscriptDelta) voiceEvent() {}
func (TranscriptDone) voiceEvent()  {}
func (ResponseStarted) voiceEvent() {}
func (ResponseDone) voiceEvent()    {}
func (TurnStarted) voiceEvent()     {}
func (TurnSettled) voiceEvent()     {}
func (InputHold) voiceEvent()       {}
func (InputSuppressed) voiceEvent() {}
func (SessionStop) voiceEvent()     {}
func (PlaybackFlushed) voiceEvent() {}

// voiceStart is the admission record. There is no screen key: this device has one, and leaving
// the key out is how that is said. There is no device class either: the wearable class drops
// speech it takes as not addressed to it, which loses a call's opening sentences.
type voiceStart struct {
	Type     string `json:"type"`
	CallID   string `json:"call_id"`
	DeviceID string `json:"device_id"`
	Media    string `json:"call_media_type"`
	Greeting bool   `json:"proactive_greeting_enabled"`
	ThreadID string `json:"thread_id,omitempty"`
}

type voiceAppend struct {
	Type  string `json:"type"`
	Audio string `json:"audio"`
}

// voiceEndCall is the end-call's body. The times are the call's own, in the shape the reference
// clients write them.
type voiceEndCall struct {
	CallID    string `json:"call_id"`
	StartedAt string `json:"call_started_at"`
	EndedAt   string `json:"call_ended_at"`
	ThreadID  string `json:"thread_id,omitempty"`
}

// voiceTimestamp is a call time as the reference clients write it: UTC, to the millisecond.
func voiceTimestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000+00:00")
}

// voiceWire is one line of the call's stream. Fields are read loosely, like chatEvent's: a field
// of the wrong type reads as absent, which is how the reference clients take them.
type voiceWire struct {
	Type       string `json:"type"`
	CallID     string `json:"call_id"`
	SessionID  string `json:"session_id"`
	ThreadID   string `json:"thread_id"`
	Delta      string `json:"delta"`
	Transcript string `json:"transcript"`
	Held       *bool  `json:"held"`
	Response   *struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	} `json:"response"`
	SubmissionMessageID string `json:"submission_message_id"`
	ItemID              string `json:"item_id"`
	ResponseMessageID   string `json:"response_message_id"`
	// ResponseID is what continuous_audio_video.delta names its provider stream by: the
	// identity the reply gate fences on. The plain audio deltas carry none.
	ResponseID string `json:"response_id"`
	// Item is what conversation.item.added carries; a session_control item named stop is Muse
	// hanging up. Its call_id is a control id, not this call's.
	Item *struct {
		Type   string `json:"type"`
		Name   string `json:"name"`
		CallID string `json:"call_id"`
	} `json:"item"`
	// AudioDelta is what continuous_audio_video.delta carries: the other shape reply audio
	// takes, beside the delta of response.output_audio.delta.
	AudioDelta *struct {
		AudioFrames string `json:"audio_frames"`
		Format      *struct {
			Type string `json:"type"`
			Rate int    `json:"rate"`
		} `json:"format"`
		NumChannels int `json:"num_channels"`
	} `json:"audio_delta"`
	Error *struct {
		Code string `json:"code"`
	} `json:"error"`
}

// VoiceCall is one realtime voice call with Muse, over a voice-only session of its own. The
// protocol lives here; the sound does not. The caller sends the microphone up with AppendAudio
// in 40 ms frames at its own pace and plays what AudioDelta events bring.
type VoiceCall struct {
	s       *session
	callID  string
	onEvent func(VoiceEvent)

	ctx    context.Context
	cancel context.CancelFunc

	stream  int64
	started time.Time

	runDone chan struct{}
	runErr  error // written before runDone closes

	readyDone chan struct{}
	readyOnce sync.Once

	mu        sync.Mutex
	ready     bool
	threadID  string // the call's thread: the one asked for, then the one admitted
	fatal     error  // the first thing that ended the call early, if anything did
	mediaOver bool   // the VM ended the call's stream
	stopped   bool   // a SessionStop has been delivered
	ended     bool   // End has run
	endErr    error

	// gate fences a reply's sound and words after an interruption, and held is what it
	// holds back while a caller turn waits to be confirmed. heardAudio is whether any
	// reply audio has been handed over since the last flush was reported: a flush is
	// only worth reporting when something may be queued where the hearer plays it.
	gate           *replyGate
	held           []heldPiece
	heldAudioBytes int
	heldTextBytes  int
	heardAudio     bool

	endMu sync.Mutex

	evMu      sync.Mutex
	queue     []VoiceEvent
	poke      chan struct{}
	over      chan struct{}
	closeOnce sync.Once
}

// StartVoiceCall opens a realtime voice call with Muse, over a voice-only session to the VM
// the client is serving, and returns once Muse has confirmed the call and is listening. It
// takes the door and the bearer from the session Run is serving: while the client is offline
// there is no call, and ErrOffline says so. The call lasts until End or Close, or until ctx
// ends. on, which may be nil, hears the call's VoiceEvents.
func (c *Client) StartVoiceCall(ctx context.Context, on func(VoiceEvent)) (*VoiceCall, error) {
	if on == nil {
		on = func(VoiceEvent) {}
	}
	c.mu.Lock()
	target := c.voice
	c.mu.Unlock()
	if target == nil {
		return nil, ErrOffline
	}
	url, err := noiseURL(target.host, target.vmID, c.allowPlaintext, voiceAppID)
	if err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithCancel(ctx)
	vc := &VoiceCall{
		callID:    uuid4(),
		onEvent:   on,
		ctx:       callCtx,
		cancel:    cancel,
		threadID:  c.cfg.ChatSessionID,
		runDone:   make(chan struct{}),
		readyDone: make(chan struct{}),
		poke:      make(chan struct{}, 1),
		over:      make(chan struct{}),
		gate:      newReplyGate(),
	}
	// The gate's decisions go to the call's log: a reply lost inside it is
	// otherwise invisible from outside, its sound neither played nor counted.
	vc.gate.log = c.log
	vc.s = newSession(sessionParams{
		url:        url,
		bearer:     target.bearer,
		userAgent:  c.userAgent,
		tls:        c.cfg.TLS,
		nodeID:     target.nodeID,
		log:        c.log,
		t:          c.t,
		voiceOnly:  true,
		knockEvery: target.knockEvery,
		knocks:     target.knocks,
	})
	if err := vc.start(target.nodeID); err != nil {
		vc.Close()
		return nil, err
	}
	return vc, nil
}

// CallID is the id this call was admitted under, which the end-call names again.
func (vc *VoiceCall) CallID() string { return vc.callID }

func (vc *VoiceCall) start(deviceID string) error {
	vc.started = time.Now()
	go func() {
		_, err := vc.s.run(vc.ctx)
		vc.runErr = err
		close(vc.runDone)
	}()
	go vc.dispatch()

	// The transport first: no stream can be opened until the handshake is done, and with no
	// link.register there is nothing else to wait for.
	timer := time.NewTimer(vc.s.p.t.voiceReady)
	select {
	case <-vc.s.transportReady:
	case <-vc.runDone:
		timer.Stop()
		return vc.failure("the voice connection ended before the call could start")
	case <-vc.ctx.Done():
		timer.Stop()
		return vc.ctx.Err()
	case <-timer.C:
		return errors.New("muse: the voice connection did not open")
	}
	timer.Stop()

	stream, err := vc.s.open(frame{
		kind:    frameRequest,
		verb:    http.MethodPost,
		path:    voiceRealtimePath + "?call_id=" + vc.callID,
		headers: []header{{"Content-Type", "application/x-ndjson; charset=utf-8"}},
	}, &voiceSink{vc: vc})
	if err != nil {
		return err
	}
	vc.stream = stream

	if err := vc.sendEvent(voiceStart{
		Type:   "hatch.voice.call.start",
		CallID: vc.callID, DeviceID: deviceID, Media: "audio",
		ThreadID: vc.threadID,
	}); err != nil {
		return err
	}
	// Right after the admission record: this client ends the call on a session_control stop,
	// so Muse may hang up that way when the caller says goodbye. A VM that does not know the
	// key ignores the offer.
	if err := vc.sendEvent(map[string]any{"type": "hatch.voice.capability.offer", "end_call_stop": 1}); err != nil {
		return err
	}

	// Nothing is sent up the call until Muse has confirmed it: audio before readiness is a
	// protocol error, not a head start.
	timer.Reset(vc.s.p.t.voiceReady)
	defer timer.Stop()
	select {
	case <-vc.readyDone:
	case <-vc.runDone:
		return vc.failure("the voice connection ended before Muse was ready")
	case <-vc.ctx.Done():
		return vc.ctx.Err()
	case <-timer.C:
		return errors.New("muse: Muse did not confirm the call")
	}
	return vc.fatalErr()
}

// failure says why a start did not finish: the call's own fatal error if it has one, the
// session's if it ended, and otherwise the plain words given.
func (vc *VoiceCall) failure(plain string) error {
	if err := vc.fatalErr(); err != nil {
		return err
	}
	if vc.runErr != nil {
		return vc.runErr
	}
	return errors.New("muse: " + plain)
}

func (vc *VoiceCall) fatalErr() error {
	vc.mu.Lock()
	defer vc.mu.Unlock()
	return vc.fatal
}

// fail records the first fatal error and frees anyone waiting on the call. It runs on the
// session's reader, so it only records and signals: nothing is sent from here.
func (vc *VoiceCall) fail(err error) {
	vc.mu.Lock()
	if vc.fatal == nil {
		vc.fatal = err
	}
	vc.mu.Unlock()
	vc.signalReady()
}

func (vc *VoiceCall) signalReady() {
	vc.readyOnce.Do(func() { close(vc.readyDone) })
}

// sendEvent writes one event as one line of the call's stream.
func (vc *VoiceCall) sendEvent(event any) error {
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	return vc.s.write(frame{stream: vc.stream, kind: frameBody, data: append(data, '\n')})
}

// AppendAudio sends a piece of the caller's voice: PCM16LE, mono, 24 kHz. A piece longer than
// one 40 ms frame goes up as several appends, as the wire takes at most a frame at a time. The
// pacing is the caller's: this only sends. Nothing is committed by hand — the server hears
// where a turn ends.
func (vc *VoiceCall) AppendAudio(pcm []byte) error {
	vc.mu.Lock()
	ready, over, ended, fatal := vc.ready, vc.mediaOver, vc.ended, vc.fatal
	vc.mu.Unlock()
	switch {
	case fatal != nil:
		return fatal
	case ended:
		return errors.New("muse: the call has ended")
	case over:
		return errors.New("muse: the call's stream has ended")
	case !ready:
		return errors.New("muse: the call is not ready yet")
	}
	for len(pcm) > 0 {
		n := min(len(pcm), voiceFrameBytes)
		if err := vc.sendEvent(voiceAppend{
			Type:  "input_audio_buffer.append",
			Audio: base64.StdEncoding.EncodeToString(pcm[:n]),
		}); err != nil {
			return err
		}
		pcm = pcm[n:]
	}
	return nil
}

// CancelResponse is a barge-in from this end: the caller talked over the reply. The reply
// is fenced first — its sound still on its way is dropped as it arrives, and what was
// already handed over is reported flushed — and then Muse is asked to stop the reply,
// naming it, as the reference client does. With no reply open there is nothing to name
// and nothing is sent: the fence alone stands.
func (vc *VoiceCall) CancelResponse() error {
	if err := vc.fatalErr(); err != nil {
		return err
	}
	vc.mu.Lock()
	open := vc.gate.openResponse
	over := vc.mediaOver
	vc.gate.interrupt("")
	vc.mu.Unlock()
	vc.applyFlush()
	if open == "" || over {
		return nil
	}
	return vc.sendEvent(map[string]any{"type": "response.cancel", "response_id": open})
}

// heldPiece is one piece of a reply the gate is holding back while the caller turn it
// answers waits to be confirmed: reply audio, or words, which are released in order with
// the audio they belong to.
type heldPiece struct {
	pcm       []byte     // reply audio; nil for words
	event     VoiceEvent // TranscriptDelta or TranscriptDone; nil for audio
	provider  string     // the provider the audio came from
	providers []string   // the providers the words belong with
	size      int        // the words' size in bytes; audio sizes itself
}

const (
	// A held reply is bounded as the reference client's waiting room is: five seconds
	// of audio, 64 KiB of words, and a piece count generous enough for fragments.
	maxHeldAudioBytes = 24000 * 2 * 5
	maxHeldTextBytes  = 64 * 1024
	maxHeldPieces     = 4096
)

// hold keeps a piece back. An error is the call's to fail on: an unconfirmed reply that
// runs past its bounds is a peer misbehaving, as in the reference client.
func (vc *VoiceCall) hold(p heldPiece) error {
	audio := p.pcm != nil
	size := len(p.pcm)
	if !audio {
		size = p.size
	}
	vc.mu.Lock()
	defer vc.mu.Unlock()
	if len(vc.held) >= maxHeldPieces ||
		audio && vc.heldAudioBytes+size > maxHeldAudioBytes ||
		!audio && vc.heldTextBytes+size > maxHeldTextBytes {
		return errors.New("muse: an unconfirmed voice reply ran past its bounds")
	}
	vc.held = append(vc.held, p)
	if audio {
		vc.heldAudioBytes += size
		vc.heardAudio = true
	} else {
		vc.heldTextBytes += size
	}
	return nil
}

// clearHeldLocked discards everything held. The caller holds vc.mu.
func (vc *VoiceCall) clearHeldLocked() {
	vc.held = nil
	vc.heldAudioBytes, vc.heldTextBytes = 0, 0
}

func (vc *VoiceCall) clearHeld() {
	vc.mu.Lock()
	vc.clearHeldLocked()
	vc.mu.Unlock()
}

// discardHeld clears what is held and says so in the log: a fence resolved
// against the held reply — blocked by another caller's turn, or cleared by a
// suppression — and the sound and words it was holding go nowhere. Without
// the line, a held reply that never plays leaves no trace at all.
func (vc *VoiceCall) discardHeld() {
	vc.mu.Lock()
	pieces, audioBytes := len(vc.held), vc.heldAudioBytes
	vc.clearHeldLocked()
	vc.mu.Unlock()
	if pieces > 0 {
		vc.s.p.log.Info("muse gate: held reply discarded", "pieces", pieces, "audio_bytes", audioBytes)
	}
}

// pruneHeldLocked is a waiting flush while the fence still holds: held audio goes, and
// held words stay only while one of their providers is not stale, or they have none.
// The caller holds vc.mu.
func (vc *VoiceCall) pruneHeldLocked() {
	kept := vc.held[:0]
	text := 0
	for _, p := range vc.held {
		if p.pcm != nil {
			continue
		}
		keep := len(p.providers) == 0
		for _, id := range p.providers {
			if vc.gate.ids[id] != gateStale {
				keep = true
				break
			}
		}
		if keep {
			kept = append(kept, p)
			text += p.size
		}
	}
	// The pieces past the kept ones are the discarded ones; clear them so the audio
	// they hold is let go.
	for i := len(kept); i < len(vc.held); i++ {
		vc.held[i] = heldPiece{}
	}
	vc.held = kept
	vc.heldAudioBytes, vc.heldTextBytes = 0, text
}

// releaseHeld hands over everything held, in the order it arrived: a caller turn has
// been confirmed, and the reply held for it is the caller's to hear.
func (vc *VoiceCall) releaseHeld() {
	vc.mu.Lock()
	held := vc.held
	audio := vc.heldAudioBytes > 0
	audioBytes := vc.heldAudioBytes
	vc.clearHeldLocked()
	if audio {
		vc.heardAudio = true
	}
	vc.mu.Unlock()
	if len(held) > 0 {
		vc.s.p.log.Info("muse gate: held reply released", "pieces", len(held), "audio_bytes", audioBytes)
	}
	for _, p := range held {
		if p.pcm != nil {
			vc.deliver(AudioDelta{PCM: p.pcm})
		} else if p.event != nil {
			vc.deliver(p.event)
		}
	}
}

// applyFlush carries out the flushes the gate has asked for: what it fences out of the
// playback queue is discarded there (and reported, when anything may be queued), and
// what it fences out of the held pieces is pruned or cleared here.
func (vc *VoiceCall) applyFlush() {
	vc.mu.Lock()
	playing, waiting := vc.gate.takeFlush()
	switch {
	case playing:
		vc.clearHeldLocked()
	case waiting:
		if vc.gate.holding() {
			vc.pruneHeldLocked()
		} else {
			vc.clearHeldLocked()
		}
	}
	heard := vc.heardAudio
	if playing {
		vc.heardAudio = false
	}
	vc.mu.Unlock()
	if playing && heard {
		vc.deliver(PlaybackFlushed{})
	}
}

// End ends the call the way the reference clients do: an explicit end-call the server
// acknowledges, then the media stream is half-closed. Closing the media alone does not end a
// call, so End is for every way out of one, a SessionStop included. A second End reports the
// first's outcome.
func (vc *VoiceCall) End(ctx context.Context) error {
	vc.endMu.Lock()
	defer vc.endMu.Unlock()
	vc.mu.Lock()
	if vc.ended {
		err := vc.endErr
		vc.mu.Unlock()
		return err
	}
	vc.ended = true
	vc.mu.Unlock()
	err := vc.end(ctx)
	vc.mu.Lock()
	vc.endErr = err
	vc.mu.Unlock()
	return err
}

func (vc *VoiceCall) end(ctx context.Context) error {
	endedAt := time.Now()
	if !endedAt.After(vc.started) {
		endedAt = vc.started.Add(time.Millisecond)
	}
	vc.mu.Lock()
	threadID := vc.threadID
	vc.mu.Unlock()
	body, err := json.Marshal(voiceEndCall{
		CallID:    vc.callID,
		StartedAt: voiceTimestamp(vc.started),
		EndedAt:   voiceTimestamp(endedAt),
		ThreadID:  threadID,
	})
	if err != nil {
		return err
	}
	req := &request{done: make(chan struct{})}
	stream, err := vc.s.open(frame{
		kind:    frameRequest,
		verb:    http.MethodPost,
		path:    voiceEndCallPath,
		headers: vc.s.jsonHeaders(),
		data:    body,
		endBody: true,
	}, req)
	if err != nil {
		return err
	}
	defer vc.s.forget(stream)
	timer := time.NewTimer(vc.s.p.t.request)
	defer timer.Stop()
	select {
	case <-req.done:
	case <-ctx.Done():
		return ctx.Err()
	case <-vc.s.ended:
		return fmt.Errorf("%w: the connection dropped during the end-call", ErrOffline)
	case <-timer.C:
		return errors.New("muse: the end-call was not answered")
	}
	if req.err != nil {
		return req.err
	}
	if req.status < 200 || req.status >= 300 {
		return fmt.Errorf("muse: the end-call was refused: HTTP %d", req.status)
	}
	var ack struct {
		OK     bool `json:"ok"`
		Result *struct {
			OK bool `json:"ok"`
		} `json:"result"`
	}
	if json.Unmarshal(req.body, &ack) != nil || !ack.OK || ack.Result == nil || !ack.Result.OK {
		return errors.New("muse: the end-call was not acknowledged")
	}
	// Half-close the media stream: no more audio goes up it.
	_ = vc.s.write(frame{stream: vc.stream, kind: frameBody, endBody: true})
	return nil
}

// Close tears the call's session down, for every way out that is not an End. It is safe to
// call more than once, and after End.
func (vc *VoiceCall) Close() {
	vc.cancel()
	select {
	case <-vc.runDone:
	case <-time.After(5 * time.Second):
	}
	vc.closeOnce.Do(func() { close(vc.over) })
}

// deliver queues an event for the call's own goroutine to hand on.
func (vc *VoiceCall) deliver(event VoiceEvent) {
	vc.evMu.Lock()
	vc.queue = append(vc.queue, event)
	vc.evMu.Unlock()
	select {
	case vc.poke <- struct{}{}:
	default:
	}
}

// dispatch delivers the call's events in order. It is the only caller of onEvent.
func (vc *VoiceCall) dispatch() {
	for {
		select {
		case <-vc.over:
			return
		case <-vc.poke:
		}
		for {
			vc.evMu.Lock()
			if len(vc.queue) == 0 {
				vc.evMu.Unlock()
				break
			}
			event := vc.queue[0]
			vc.queue = vc.queue[1:]
			vc.evMu.Unlock()
			vc.onEvent(event)
		}
	}
}

// line takes one line of the call's stream. It runs on the session's reader, under its lock,
// so it only parses, records and queues.
func (vc *VoiceCall) line(line []byte) {
	if len(line) == 0 {
		return
	}
	var ev voiceWire
	if json.Unmarshal(line, &ev) != nil {
		// A line that is not JSON is dropped, as the chat stream's are.
		return
	}

	// Where the reply gate stands before this event, for the things only a change
	// across the event can say: a held reply released or discarded, and a suppression
	// that cleared the caller item the fence stood on.
	vc.mu.Lock()
	prevItem := vc.gate.item
	wasHolding := vc.gate.holding()
	wasConfirmed := vc.gate.confirmed
	vc.mu.Unlock()

	switch ev.Type {
	case "hatch.voice.session":
		vc.confirm(ev)
	case "hatch.voice.switch_input_hold":
		if ev.Held != nil {
			vc.deliver(InputHold{Held: *ev.Held})
		}
	case "hatch.voice.turn_started":
		vc.deliver(TurnStarted{SubmissionID: ev.SubmissionMessageID, ItemID: ev.ItemID})
	case "hatch.voice.turn_settled":
		vc.deliver(TurnSettled{ResponseID: ev.ResponseMessageID})
	case "conversation.item.added":
		vc.itemAdded(ev)
	case "response.created":
		if ev.Response != nil {
			vc.deliver(ResponseStarted{ID: ev.Response.ID})
		}
	case "response.done", "response.completed":
		if ev.Response != nil {
			vc.deliver(ResponseDone{ID: ev.Response.ID, Status: ev.Response.Status})
		}
	case "response.output_audio_transcript.delta":
		if ev.Delta != "" {
			vc.words(TranscriptDelta{Text: ev.Delta}, ev.Delta)
		}
	case "response.output_audio_transcript.done":
		vc.words(TranscriptDone{Text: ev.Transcript}, ev.Transcript)
	case "response.output_audio.delta", "response.audio.delta", "continuous_audio_video.delta":
		vc.audio(ev)
	case "error":
		// An error before readiness, or one that says the session is dead, ends the call.
		// Any other is advisory and the call goes on. Its text is never logged or kept: it may
		// carry the caller's own words.
		vc.mu.Lock()
		ready := vc.ready
		vc.mu.Unlock()
		if !ready || (ev.Error != nil && ev.Error.Code == "session_dead") {
			vc.fail(errors.New("muse: the voice session failed"))
		}
	}

	// The gate hears every event, as the reference client's does: the caller's speech
	// starting, a turn taken up, a suppression. What it fences is carried out here —
	// flushes first, then the held reply a confirmation releases or a block discards.
	responseID := ""
	if ev.Response != nil {
		responseID = ev.Response.ID
	}
	vc.mu.Lock()
	gerr := vc.gate.event(ev.Type, ev.ItemID, ev.SubmissionMessageID, responseID)
	vc.mu.Unlock()
	if gerr != nil {
		vc.fail(gerr)
		return
	}
	vc.applyFlush()
	vc.mu.Lock()
	holding := vc.gate.holding()
	confirmed := vc.gate.confirmed
	cleared := vc.gate.item == ""
	vc.mu.Unlock()
	switch {
	case !wasConfirmed && confirmed:
		// The fence is satisfied — a turn confirmed, adopted, or a reply
		// admitted: what was held for it is the caller's to hear. This is not
		// only the holding-to-confirmed step the reference takes: a fence
		// standing on no item is never holding, so its held reply is released
		// here or nowhere.
		vc.releaseHeld()
	case wasHolding && !holding:
		vc.discardHeld()
	}
	// A suppression is the hearer's only when it cleared the item the fence stood on:
	// a stale or unmatched one says nothing about this caller's input.
	if ev.Type == "hatch.voice.input_suppressed" && prevItem != "" && cleared {
		vc.deliver(InputSuppressed{})
	}
}

// words hands a reply's words on, as the gate judges them: with its audio when that
// plays, behind it while it waits, and not at all when it is fenced away.
func (vc *VoiceCall) words(ev VoiceEvent, text string) {
	vc.mu.Lock()
	verdict := vc.gate.words()
	providers := append([]string(nil), vc.gate.wordsIDs...)
	vc.mu.Unlock()
	switch verdict {
	case verdictPlay:
		vc.deliver(ev)
	case verdictHold:
		if err := vc.hold(heldPiece{event: ev, providers: providers, size: len(text)}); err != nil {
			vc.fail(err)
		}
	}
}

// itemAdded watches conversation items for the one that is Muse hanging up.
func (vc *VoiceCall) itemAdded(ev voiceWire) {
	if ev.Item == nil || ev.Item.Type != "session_control" ||
		!strings.EqualFold(strings.TrimSpace(ev.Item.Name), "stop") ||
		len(ev.Item.CallID) == 0 || len(ev.Item.CallID) > 128 {
		return
	}
	vc.mu.Lock()
	if !vc.ready {
		vc.mu.Unlock()
		vc.fail(errors.New("muse: a stop arrived before the call was ready"))
		return
	}
	first := !vc.stopped
	vc.stopped = true
	vc.mu.Unlock()
	if first {
		vc.deliver(SessionStop{})
	}
}

// confirm takes the readiness record: it has to name this call and a session, and the thread
// it names has to be the one the call asked for.
func (vc *VoiceCall) confirm(ev voiceWire) {
	vc.mu.Lock()
	if vc.ready {
		vc.mu.Unlock()
		vc.fail(errors.New("muse: the call was confirmed twice"))
		return
	}
	if ev.CallID != vc.callID || ev.SessionID == "" || (vc.threadID != "" && ev.ThreadID != vc.threadID) {
		vc.mu.Unlock()
		vc.fail(errors.New("muse: the call's confirmation did not match the call"))
		return
	}
	vc.ready = true
	if ev.ThreadID != "" {
		vc.threadID = ev.ThreadID
	}
	threadID := vc.threadID
	vc.mu.Unlock()
	vc.deliver(Ready{SessionID: ev.SessionID, ThreadID: threadID})
	vc.signalReady()
}

// audio takes one delta of reply audio, in either of its two shapes.
func (vc *VoiceCall) audio(ev voiceWire) {
	var encoded string
	if ev.Type == "continuous_audio_video.delta" {
		if ev.AudioDelta == nil {
			return
		}
		if format := ev.AudioDelta.Format; format != nil &&
			(format.Rate != 24000 || (format.Type != "" && format.Type != "audio/pcm")) {
			vc.fail(errors.New("muse: the call's audio is not PCM at 24 kHz"))
			return
		}
		if ev.AudioDelta.NumChannels != 0 && ev.AudioDelta.NumChannels != 1 {
			vc.fail(errors.New("muse: the call's audio is not mono"))
			return
		}
		encoded = ev.AudioDelta.AudioFrames
	} else {
		encoded = ev.Delta
	}
	pcm, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(pcm)%2 != 0 || len(pcm) > maxVoiceAudio {
		vc.fail(errors.New("muse: a piece of the call's audio did not decode"))
		return
	}
	if len(pcm) == 0 {
		return
	}
	vc.mu.Lock()
	ready := vc.ready
	vc.mu.Unlock()
	if !ready {
		// Silence before readiness is a keepalive and is dropped. Sound is a protocol error:
		// nothing may be played from a call that has not been admitted.
		if !isSilence(pcm) {
			vc.fail(errors.New("muse: audio arrived before the call was ready"))
		}
		return
	}
	// The gate judges the piece: an interrupted reply's sound is dropped as it arrives —
	// it can keep coming long after the reply was cancelled — a new reply's is held
	// until its caller turn is confirmed, and the rest plays. A flush the gate asks
	// for in passing goes out before the piece itself, so what it discards is gone
	// before anything newer is queued behind it.
	provider, hasProvider := "", false
	if ev.Type == "continuous_audio_video.delta" {
		provider, hasProvider = gateIdentifier(ev.ResponseID)
	}
	vc.mu.Lock()
	verdict, gerr := vc.gate.audio(provider, hasProvider)
	if verdict == verdictPlay {
		vc.heardAudio = true
	}
	vc.mu.Unlock()
	if gerr != nil {
		vc.fail(gerr)
		return
	}
	vc.applyFlush()
	switch verdict {
	case verdictHold:
		if err := vc.hold(heldPiece{pcm: pcm, provider: provider}); err != nil {
			vc.fail(err)
		}
	case verdictPlay:
		vc.deliver(AudioDelta{PCM: pcm})
	}
}

func isSilence(pcm []byte) bool {
	for _, b := range pcm {
		if b != 0 {
			return false
		}
	}
	return true
}

// voiceSink takes the frames of the call's stream and turns them back into lines. It is called
// with the session's lock held, so it only buffers and parses.
type voiceSink struct {
	vc  *VoiceCall
	buf []byte
}

func (sk *voiceSink) onFrame(f frame) {
	vc := sk.vc
	if f.kind == frameReset {
		vc.fail(fmt.Errorf("muse: the call's stream was reset: %s", f.reason))
		return
	}
	if f.kind == frameResponse && f.status >= 400 {
		// Admission errors are fatal, as the reference clients have them.
		vc.fail(fmt.Errorf("muse: the VM refused the call: HTTP %d", f.status))
		return
	}
	sk.buf = append(sk.buf, f.data...)
	for {
		end := bytes.IndexByte(sk.buf, '\n')
		if end < 0 {
			break
		}
		line := sk.buf[:end]
		sk.buf = sk.buf[end+1:]
		vc.line(line)
	}
	sk.buf = append([]byte(nil), sk.buf...)
	if len(sk.buf) > maxVoiceLine {
		vc.fail(errors.New("muse: a line of the call was too long"))
		return
	}
	if f.endBody {
		// The media ending is not the call ending: End still has to be said. But nothing more
		// arrives, and a call that was never confirmed has simply failed.
		vc.mu.Lock()
		vc.mediaOver = true
		ready := vc.ready
		vc.mu.Unlock()
		if !ready {
			vc.fail(errors.New("muse: the call's stream ended before Muse was ready"))
		}
	}
}
