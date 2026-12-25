package muse

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A spoken voice note asks for its answer in Muse's voice, and the answer's message id is
// what its sound is fetched under: the words come back as they do for a plain voice note, and
// the sound arrives in pieces as the VM sends them.
func TestAskVoiceNoteSpokenAndStreamTTS(t *testing.T) {
	h, vm := online(t, nil)
	reply, err := h.client.Ask(context.Background(), VoiceNoteSpoken(testWAV(40_000)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != "you said: a voice note" || reply.Heard != "a voice note" {
		t.Errorf("reply = %+v", reply)
	}
	if len(reply.MessageIDs) != 1 || reply.MessageIDs[0] != "assistant-msg-u1" {
		t.Fatalf("message ids = %v", reply.MessageIDs)
	}
	seen := receive(t, vm.chats, "the chat")
	if seen.body["output_modality"] != "voice" {
		t.Errorf("chat body = %v", seen.body)
	}

	var pieces [][]byte
	err = h.client.StreamTTS(context.Background(), reply.MessageIDs[0], func(chunk []byte) error {
		pieces = append(pieces, append([]byte(nil), chunk...))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pieces) != 3 {
		t.Errorf("the sound arrived in %d pieces, want 3", len(pieces))
	}
	var sound string
	for _, p := range pieces {
		sound += string(p)
	}
	if sound != "the sound of assistant-msg-u1" {
		t.Errorf("sound = %q", sound)
	}
	if len(h.fake.ttsHits) != 1 || h.fake.ttsHits[0] != ttsPath+"?message_id=assistant-msg-u1" {
		t.Errorf("tts asked at %v", h.fake.ttsHits)
	}
	h.noSecrets()
}

// When the newer TTS address is not there, the older one is asked, and the sound still comes.
func TestStreamTTSUsesTheOlderAddressWhenTheNewerRefuses(t *testing.T) {
	h, _ := online(t, func(h *harness, _ *State, _ *Config) { h.fake.ttsAPIRefused = true })
	var sound []byte
	err := h.client.StreamTTS(context.Background(), "assistant-msg-u9", func(chunk []byte) error {
		sound = append(sound, chunk...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(sound) != "the sound of assistant-msg-u9" {
		t.Errorf("sound = %q", sound)
	}
	want := []string{ttsPath + "?message_id=assistant-msg-u9", ttsLegacyPath + "?message_id=assistant-msg-u9"}
	if strings.Join(h.fake.ttsHits, " ") != strings.Join(want, " ") {
		t.Errorf("tts asked at %v, want %v", h.fake.ttsHits, want)
	}
}

// A reply whose sound is at neither address is an error that says so, and a fetch with no
// session or no message is refused before anything is asked.
func TestStreamTTSRefused(t *testing.T) {
	h, _ := online(t, func(h *harness, _ *State, _ *Config) { h.fake.ttsMissing = true })
	err := h.client.StreamTTS(context.Background(), "assistant-msg-u9", func([]byte) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Errorf("err = %v", err)
	}
	if len(h.fake.ttsHits) != 2 {
		t.Errorf("tts asked at %v, want both addresses tried", h.fake.ttsHits)
	}

	if err := h.client.StreamTTS(context.Background(), "", func([]byte) error { return nil }); err == nil {
		t.Error("no error for an empty message id")
	}
	idle, err := New(Config{Store: &memStore{f: h.fake, state: State{Identity: testIdentity}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := idle.StreamTTS(context.Background(), "assistant-msg-u9", func([]byte) error { return nil }); !errors.Is(err, ErrOffline) {
		t.Errorf("an idle client's err = %v", err)
	}
}

// A hearer who stops listening stops the fetch, with their own error.
func TestStreamTTSStopsWithTheHearer(t *testing.T) {
	h, _ := online(t, nil)
	stopped := errors.New("enough")
	err := h.client.StreamTTS(context.Background(), "assistant-msg-u9", func([]byte) error { return stopped })
	if !errors.Is(err, stopped) {
		t.Errorf("err = %v", err)
	}
}
