package voice

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// sampleMP3 is one of the public-domain samples go-mp3 ships with, from the module cache; the
// test skips when it is not at hand. The media player's tests read the same file the same way.
func sampleMP3(t *testing.T) []byte {
	t.Helper()
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/hajimehoshi/go-mp3").Output()
	if err != nil {
		t.Skip("go-mp3's module is not at hand:", err)
	}
	b, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(out)), "example", "mpeg2.mp3"))
	if err != nil {
		t.Skip("go-mp3's sample is not at hand:", err)
	}
	return b
}

// serveMP3 is a link fetching sound that serves b in three pieces, as a stream arrives.
func serveMP3(b []byte) func(context.Context, string, func([]byte) error) error {
	return func(_ context.Context, _ string, onChunk func([]byte) error) error {
		third := len(b) / 3
		for _, piece := range [][]byte{b[:third], b[third : 2*third], b[2*third:]} {
			if err := onChunk(piece); err != nil {
				return err
			}
		}
		return nil
	}
}

// The sample is 75 seconds at 22050 Hz; what comes out is that much sound at 16 kHz, in more
// than one piece, and a fetch that fails before any sound is the fetch's error back.
func TestVoiceOfDecodesAtTheConversationsRate(t *testing.T) {
	link := fakeLink{tts: serveMP3(sampleMP3(t))}
	var total, calls int
	err := voiceOf(context.Background(), link, "m1", func(samples []int16) error {
		if len(samples) == 0 {
			t.Error("an empty piece of sound")
		}
		total += len(samples)
		calls++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := 75 * 16000
	if total < want*98/100 || total > want*102/100 {
		t.Errorf("%d samples, want about %d", total, want)
	}
	if calls < 2 {
		t.Errorf("the sound came in %d pieces", calls)
	}

	refused := errors.New("muse: Muse refused the sound of a reply: HTTP 404")
	link = fakeLink{tts: func(context.Context, string, func([]byte) error) error { return refused }}
	if err := voiceOf(context.Background(), link, "m1", func([]int16) error { return nil }); err == nil {
		t.Error("no error for a refused fetch")
	}
}
