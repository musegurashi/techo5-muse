package muse

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestVoiceNoiseURL(t *testing.T) {
	got, err := noiseURL("hatch.metaaivm.com", "vm 1", false, voiceAppID)
	want := "wss://hatch.metaaivm.com/v1/noise?vm_id=vm%201&app_id=hatch-web"
	if err != nil || got != want {
		t.Errorf("noiseURL with an app id = %q, %v; want %q", got, err, want)
	}
}

// TestVoiceCall runs a whole call against the fake: the admission, the events both ways, and
// the end-call, over a voice-only session that registers nothing.
func TestVoiceCall(t *testing.T) {
	h, main := online(t, func(_ *harness, _ *State, cfg *Config) {
		cfg.ChatSessionID = "thread-voice"
	})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	events := make(chan VoiceEvent, 32)
	call, err := h.client.StartVoiceCall(ctx, func(ev VoiceEvent) { events <- ev })
	if err != nil {
		t.Fatalf("StartVoiceCall: %v", err)
	}
	defer call.Close()

	vm := h.vm() // the voice connection, after the registered one

	// The voice connection named the voice app on its upgrade, and the registered one did not.
	if !strings.Contains(vm.query, "app_id=hatch-web") {
		t.Errorf("voice upgrade query = %q", vm.query)
	}
	if strings.Contains(main.query, "app_id") {
		t.Errorf("main upgrade query = %q", main.query)
	}
	// It opened no control stream and registered nothing: the other session's registration
	// stands.
	if vm.control != 0 {
		t.Errorf("the voice session opened a control stream (%d)", vm.control)
	}
	select {
	case reg := <-vm.registers:
		t.Errorf("the voice session registered: %v", reg)
	default:
	}

	// The admission record, then the capability offer, in that order.
	start := receive(t, vm.voiceEvents, "call start")
	if start["type"] != "hatch.voice.call.start" || start["call_id"] != call.CallID() ||
		start["device_id"] != "homelink-a1b2c3" || start["call_media_type"] != "audio" ||
		start["proactive_greeting_enabled"] != false || start["thread_id"] != "thread-voice" {
		t.Errorf("start record = %v", start)
	}
	if _, named := start["screen"]; named {
		t.Errorf("the start record named a screen: %v", start)
	}
	offer := receive(t, vm.voiceEvents, "capability offer")
	if offer["type"] != "hatch.voice.capability.offer" || offer["end_call_stop"] != 1.0 {
		t.Errorf("capability offer = %v", offer)
	}

	// Readiness came back as the first event.
	if ready, ok := receive(t, events, "ready").(Ready); !ok ||
		ready.SessionID != "voice-session-1" || ready.ThreadID != "thread-voice" {
		t.Errorf("first event = %#v", ready)
	}

	// Audio goes up decoded at the far end, a frame at a time however much is handed over.
	pcm := make([]byte, 0, voiceFrameBytes+4)
	for i := 0; i < voiceFrameBytes/2+2; i++ {
		pcm = append(pcm, byte(i), byte(i>>8))
	}
	if err := call.AppendAudio(pcm); err != nil {
		t.Fatalf("AppendAudio: %v", err)
	}
	up := append(receive(t, vm.voicePCM, "first frame"), receive(t, vm.voicePCM, "second frame")...)
	if !bytes.Equal(up, pcm) {
		t.Errorf("audio up = %d bytes, want the %d sent", len(up), len(pcm))
	}
	for range 2 {
		if line := receive(t, vm.voiceEvents, "append"); line["type"] != "input_audio_buffer.append" {
			t.Errorf("media stream saw %v, want an append", line["type"])
		}
	}

	// And the events of a reply come down, in order, audio decoded.
	reply := []byte{9, 0, 8, 0, 7, 0}
	vm.voiceEvent(map[string]any{"type": "hatch.voice.turn_started",
		"submission_message_id": "sub-1", "item_id": "item-1"})
	vm.voiceEvent(map[string]any{"type": "hatch.voice.switch_input_hold", "held": true})
	vm.voiceEvent(map[string]any{"type": "response.created",
		"response": map[string]any{"id": "resp-1"}})
	vm.voiceEvent(map[string]any{"type": "response.output_audio_transcript.delta", "delta": "hello"})
	vm.voiceEvent(map[string]any{"type": "response.output_audio.delta",
		"delta": base64.StdEncoding.EncodeToString(reply)})
	vm.voiceEvent(map[string]any{"type": "continuous_audio_video.delta",
		"audio_delta": map[string]any{"audio_frames": base64.StdEncoding.EncodeToString(reply)}})
	vm.voiceEvent(map[string]any{"type": "response.output_audio_transcript.done", "transcript": "hello there"})
	vm.voiceEvent(map[string]any{"type": "response.done",
		"response": map[string]any{"id": "resp-1", "status": "completed"}})
	vm.voiceEvent(map[string]any{"type": "hatch.voice.turn_settled", "response_message_id": "sub-1"})
	// The caller's speech fences the call, and a suppression that names that caller's
	// item clears it: the flush is reported, and so is the suppression. A suppression
	// that clears nothing is not the hearer's, and the fence test has it.
	vm.voiceEvent(map[string]any{"type": "input_audio_buffer.speech_started", "item_id": "item-9"})
	vm.voiceEvent(map[string]any{"type": "hatch.voice.input_suppressed", "item_id": "item-9"})
	vm.voiceEvent(map[string]any{"type": "an.event.nobody.knows", "with": "fields"})

	want := []VoiceEvent{
		TurnStarted{SubmissionID: "sub-1", ItemID: "item-1"},
		InputHold{Held: true},
		ResponseStarted{ID: "resp-1"},
		TranscriptDelta{Text: "hello"},
		AudioDelta{PCM: reply},
		AudioDelta{PCM: reply},
		TranscriptDone{Text: "hello there"},
		ResponseDone{ID: "resp-1", Status: "completed"},
		TurnSettled{ResponseID: "sub-1"},
		PlaybackFlushed{},
		InputSuppressed{},
	}
	for i, w := range want {
		got := receive(t, events, "call event")
		if !voiceEventEqual(got, w) {
			t.Errorf("event %d = %#v, want %#v", i, got, w)
		}
	}

	// A cancel with no reply open names nothing and sends nothing: the reply it would
	// stop is already over. The fence test has the cancel that names one.
	if err := call.CancelResponse(); err != nil {
		t.Fatalf("CancelResponse: %v", err)
	}
	select {
	case line := <-vm.voiceEvents:
		t.Errorf("a cancel went up with no reply open: %v", line)
	default:
	}

	// Muse hangs up: a session_control item named stop. The call still wants its end-call.
	vm.voiceEvent(map[string]any{"type": "conversation.item.added", "item": map[string]any{
		"type": "session_control", "name": "stop", "call_id": "ctl-1"}})
	if got := receive(t, events, "session stop"); got != (SessionStop{}) {
		t.Errorf("event = %#v, want SessionStop", got)
	}

	if err := call.End(ctx); err != nil {
		t.Fatalf("End: %v", err)
	}
	end := receive(t, vm.endCalls, "end-call")
	if end["call_id"] != call.CallID() || end["thread_id"] != "thread-voice" {
		t.Errorf("end-call = %v", end)
	}
	startedAt, err1 := time.Parse(time.RFC3339, end["call_started_at"].(string))
	endedAt, err2 := time.Parse(time.RFC3339, end["call_ended_at"].(string))
	if err1 != nil || err2 != nil || endedAt.Before(startedAt) {
		t.Errorf("end-call times = %v .. %v (%v, %v)", end["call_started_at"], end["call_ended_at"], err1, err2)
	}
	// A second End reports the first's outcome and sends nothing again.
	if err := call.End(ctx); err != nil {
		t.Fatalf("second End: %v", err)
	}
	select {
	case again := <-vm.endCalls:
		t.Errorf("a second end-call went out: %v", again)
	default:
	}
}

// TestVoiceCallBargeInFencesReply is the interrupted reply: a cancel names the open
// response, and the sound of that reply — which keeps arriving after it was cancelled —
// never reaches the hearer, in either of its shapes, nor do its words. The reply to the
// caller's interrupting turn is held until the server confirms the turn, then released.
func TestVoiceCallBargeInFencesReply(t *testing.T) {
	h, _ := online(t, func(_ *harness, _ *State, cfg *Config) {
		cfg.ChatSessionID = "thread-voice"
	})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	events := make(chan VoiceEvent, 32)
	call, err := h.client.StartVoiceCall(ctx, func(ev VoiceEvent) { events <- ev })
	if err != nil {
		t.Fatalf("StartVoiceCall: %v", err)
	}
	defer call.Close()

	vm := h.vm()
	receive(t, vm.voiceEvents, "call start")
	receive(t, vm.voiceEvents, "capability offer")
	if ready, ok := receive(t, events, "ready").(Ready); !ok || ready.SessionID != "voice-session-1" {
		t.Fatalf("first event = %#v", ready)
	}

	reply := []byte{9, 0, 8, 0, 7, 0}
	encoded := base64.StdEncoding.EncodeToString(reply)
	cav := func(id string) map[string]any {
		return map[string]any{"type": "continuous_audio_video.delta", "response_id": id,
			"audio_delta": map[string]any{"audio_frames": encoded}}
	}
	next := func(want VoiceEvent) {
		t.Helper()
		if got := receive(t, events, "call event"); !voiceEventEqual(got, want) {
			t.Errorf("event = %#v, want %#v", got, want)
		}
	}

	// A caller turn, then a reply: both shapes of its audio come through.
	vm.voiceEvent(map[string]any{"type": "hatch.voice.turn_started",
		"submission_message_id": "sub-1", "item_id": "item-1"})
	vm.voiceEvent(map[string]any{"type": "response.created",
		"response": map[string]any{"id": "resp-1"}})
	vm.voiceEvent(cav("prov-1"))
	vm.voiceEvent(map[string]any{"type": "response.output_audio.delta", "delta": encoded})
	next(TurnStarted{SubmissionID: "sub-1", ItemID: "item-1"})
	next(ResponseStarted{ID: "resp-1"})
	next(AudioDelta{PCM: reply})
	next(AudioDelta{PCM: reply})

	// The caller talks over it. The cancel names the open response, and the flush of
	// what was already handed over is reported.
	if err := call.CancelResponse(); err != nil {
		t.Fatalf("CancelResponse: %v", err)
	}
	if line := receive(t, vm.voiceEvents, "cancel"); line["type"] != "response.cancel" ||
		line["response_id"] != "resp-1" {
		t.Errorf("cancel = %v, want response.cancel naming resp-1", line)
	}
	next(PlaybackFlushed{})

	// The cancelled reply's audio keeps arriving for a while. None of it is delivered:
	// not the provider's, not the shapeless kind, and not its words. Only its end is.
	vm.voiceEvent(cav("prov-1"))
	vm.voiceEvent(map[string]any{"type": "response.output_audio.delta", "delta": encoded})
	vm.voiceEvent(map[string]any{"type": "response.output_audio_transcript.delta", "delta": "more"})
	vm.voiceEvent(map[string]any{"type": "response.done",
		"response": map[string]any{"id": "resp-1", "status": "cancelled"}})
	next(ResponseDone{ID: "resp-1", Status: "cancelled"})

	// The caller's own speech fences the call again, under their new item. The reply
	// to it begins before its turn is confirmed and is held; the confirmation releases
	// it, and from there the reply flows.
	vm.voiceEvent(map[string]any{"type": "input_audio_buffer.speech_started", "item_id": "item-2"})
	vm.voiceEvent(map[string]any{"type": "response.created",
		"response": map[string]any{"id": "resp-2"}})
	vm.voiceEvent(cav("prov-2"))
	vm.voiceEvent(map[string]any{"type": "hatch.voice.turn_started",
		"submission_message_id": "sub-2", "item_id": "item-2"})
	vm.voiceEvent(cav("prov-2"))
	vm.voiceEvent(map[string]any{"type": "response.output_audio_transcript.delta", "delta": "answer"})
	next(ResponseStarted{ID: "resp-2"})
	next(TurnStarted{SubmissionID: "sub-2", ItemID: "item-2"})
	next(AudioDelta{PCM: reply}) // the held piece, released by the confirmation
	next(AudioDelta{PCM: reply})
	next(TranscriptDelta{Text: "answer"})

	if err := call.End(ctx); err != nil {
		t.Fatalf("End: %v", err)
	}
}

// bargeInCall is the shared opening of the barge-in tests below: a call up, a
// first reply playing in both of its audio shapes, and the caller talking over
// it — the cancel sent, the flush reported. What the server does next is each
// test's own, and the real one's order is looser than the tidy one
// TestVoiceCallBargeInFencesReply models: on the device, the first reply after
// a barge-in arrived with its words but no sound, in each of the orders below.
type bargeInCall struct {
	call   *VoiceCall
	vm     *fakeVM
	events chan VoiceEvent
	reply  []byte
}

func (b *bargeInCall) next(t *testing.T, want VoiceEvent) {
	t.Helper()
	if got := receive(t, b.events, "call event"); !voiceEventEqual(got, want) {
		t.Errorf("event = %#v, want %#v", got, want)
	}
}

func (b *bargeInCall) cav(id string) map[string]any {
	return map[string]any{"type": "continuous_audio_video.delta", "response_id": id,
		"audio_delta": map[string]any{"audio_frames": base64.StdEncoding.EncodeToString(b.reply)}}
}

func (b *bargeInCall) plain() map[string]any {
	return map[string]any{"type": "response.output_audio.delta",
		"delta": base64.StdEncoding.EncodeToString(b.reply)}
}

func startBargeInCall(t *testing.T) *bargeInCall {
	t.Helper()
	h, _ := online(t, func(_ *harness, _ *State, cfg *Config) {
		cfg.ChatSessionID = "thread-voice"
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	events := make(chan VoiceEvent, 32)
	call, err := h.client.StartVoiceCall(ctx, func(ev VoiceEvent) { events <- ev })
	if err != nil {
		t.Fatalf("StartVoiceCall: %v", err)
	}
	t.Cleanup(call.Close)
	b := &bargeInCall{call: call, vm: h.vm(), events: events, reply: []byte{9, 0, 8, 0, 7, 0}}

	receive(t, b.vm.voiceEvents, "call start")
	receive(t, b.vm.voiceEvents, "capability offer")
	if ready, ok := receive(t, events, "ready").(Ready); !ok || ready.SessionID != "voice-session-1" {
		t.Fatalf("first event = %#v", ready)
	}
	b.vm.voiceEvent(map[string]any{"type": "hatch.voice.turn_started",
		"submission_message_id": "sub-1", "item_id": "item-1"})
	b.vm.voiceEvent(map[string]any{"type": "response.created",
		"response": map[string]any{"id": "resp-1"}})
	b.vm.voiceEvent(b.cav("prov-1"))
	b.vm.voiceEvent(b.plain())
	b.next(t, TurnStarted{SubmissionID: "sub-1", ItemID: "item-1"})
	b.next(t, ResponseStarted{ID: "resp-1"})
	b.next(t, AudioDelta{PCM: b.reply})
	b.next(t, AudioDelta{PCM: b.reply})

	if err := call.CancelResponse(); err != nil {
		t.Fatalf("CancelResponse: %v", err)
	}
	if line := receive(t, b.vm.voiceEvents, "cancel"); line["type"] != "response.cancel" ||
		line["response_id"] != "resp-1" {
		t.Fatalf("cancel = %v, want response.cancel naming resp-1", line)
	}
	b.next(t, PlaybackFlushed{})
	// The cancelled reply's tail keeps coming for a while, in both shapes. None
	// of it is the hearer's, whichever of the orders below the answer takes.
	b.vm.voiceEvent(b.cav("prov-1"))
	b.vm.voiceEvent(b.plain())
	b.vm.voiceEvent(map[string]any{"type": "response.done",
		"response": map[string]any{"id": "resp-1", "status": "cancelled"}})
	b.next(t, ResponseDone{ID: "resp-1", Status: "cancelled"})
	return b
}

// The server takes the interrupting turn up without ever naming its speech:
// no speech_started comes at all. The reply to it is still the hearer's — the
// turn is adopted, being one no speech has named — in both audio shapes, and
// its words with them.
func TestVoiceCallBargeInTurnWithoutSpeechStart(t *testing.T) {
	b := startBargeInCall(t)
	b.vm.voiceEvent(map[string]any{"type": "hatch.voice.turn_started",
		"submission_message_id": "sub-2", "item_id": "item-2"})
	b.vm.voiceEvent(map[string]any{"type": "response.created",
		"response": map[string]any{"id": "resp-2"}})
	b.vm.voiceEvent(b.cav("prov-2"))
	b.vm.voiceEvent(b.plain())
	b.vm.voiceEvent(map[string]any{"type": "response.output_audio_transcript.delta", "delta": "answer"})
	b.next(t, TurnStarted{SubmissionID: "sub-2", ItemID: "item-2"})
	b.next(t, ResponseStarted{ID: "resp-2"})
	b.next(t, AudioDelta{PCM: b.reply})
	b.next(t, AudioDelta{PCM: b.reply})
	b.next(t, TranscriptDelta{Text: "answer"})
}

// The reply begins before anything names a turn — no turn_started comes at
// all, as a reply later in the device's call also began. Its beginning admits
// it: the server has moved past the cancelled response, and this is what it
// says instead.
func TestVoiceCallBargeInReplyWithoutTurn(t *testing.T) {
	b := startBargeInCall(t)
	b.vm.voiceEvent(map[string]any{"type": "response.created",
		"response": map[string]any{"id": "resp-2"}})
	b.vm.voiceEvent(b.cav("prov-2"))
	b.vm.voiceEvent(map[string]any{"type": "response.output_audio_transcript.delta", "delta": "answer"})
	b.next(t, ResponseStarted{ID: "resp-2"})
	b.next(t, AudioDelta{PCM: b.reply})
	b.next(t, TranscriptDelta{Text: "answer"})
}

// The reply's sound runs ahead of all of its naming: it starts before its
// response is announced, before the caller's speech is named, and before its
// turn is taken up. It is held, not condemned; the announcement admits it and
// releases what ran ahead, and the naming and the turn that follow leave it
// standing.
func TestVoiceCallBargeInSoundAheadOfItsNaming(t *testing.T) {
	b := startBargeInCall(t)
	b.vm.voiceEvent(b.cav("prov-2"))
	b.vm.voiceEvent(map[string]any{"type": "response.created",
		"response": map[string]any{"id": "resp-2"}})
	b.vm.voiceEvent(map[string]any{"type": "input_audio_buffer.speech_started", "item_id": "item-2"})
	b.vm.voiceEvent(map[string]any{"type": "hatch.voice.turn_started",
		"submission_message_id": "sub-2", "item_id": "item-2"})
	b.vm.voiceEvent(b.cav("prov-2"))
	b.next(t, ResponseStarted{ID: "resp-2"})
	b.next(t, AudioDelta{PCM: b.reply}) // the piece that ran ahead, released
	b.next(t, TurnStarted{SubmissionID: "sub-2", ItemID: "item-2"})
	b.next(t, AudioDelta{PCM: b.reply})
}

// TestVoiceCallNeverReady is a call Muse does not confirm: the start fails, and in bounded
// time.
func TestVoiceCallNeverReady(t *testing.T) {
	h, _ := online(t, func(h *harness, _ *State, _ *Config) {
		h.fake.holdVoice = true
	})
	h.client.t.voiceReady = 300 * time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := h.client.StartVoiceCall(ctx, nil); err == nil {
		t.Fatal("StartVoiceCall succeeded with no confirmation")
	}
	// The voice session went away again rather than lingering.
	vm := h.vm()
	select {
	case reg := <-vm.registers:
		t.Errorf("the voice session registered: %v", reg)
	default:
	}
	if vm.control != 0 {
		t.Errorf("the voice session opened a control stream (%d)", vm.control)
	}
}

func voiceEventEqual(a, b VoiceEvent) bool {
	switch want := b.(type) {
	case AudioDelta:
		got, ok := a.(AudioDelta)
		return ok && bytes.Equal(got.PCM, want.PCM)
	default:
		return a == b
	}
}
