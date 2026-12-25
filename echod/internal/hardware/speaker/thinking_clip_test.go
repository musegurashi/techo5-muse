package speaker

import (
	"testing"
	"time"
)

// The thinking earcon's stock is the tone made for it: two soft notes, 240 ms in all,
// there to be fetched the way any clip is.
func TestThinkingClipIsStocked(t *testing.T) {
	if ms := ClipThinking.Ms(); ms != 240 {
		t.Errorf("the thinking clip runs %d ms, want 240", ms)
	}
	notes := ThinkingSound()
	if len(notes) != 1 || notes[0].Clip != ClipThinking {
		t.Errorf("the thinking sound is %v, want the thinking clip alone", notes)
	}
	if got := Length(notes); got != 240*time.Millisecond {
		t.Errorf("the thinking sound lasts %v, want 240ms", got)
	}
}
