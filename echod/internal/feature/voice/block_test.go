package voice

import "testing"

// A turn is held off for exactly as long as something registered says it is: the realtime call
// with Muse that the screen registers (BlockTurns) has the microphones and the speaker for its
// whole length, and a wake word or a press inside it must start nothing.
func TestBlockTurns(t *testing.T) {
	blockers.mu.Lock()
	was := blockers.fns
	blockers.fns = nil
	blockers.mu.Unlock()
	defer func() {
		blockers.mu.Lock()
		blockers.fns = was
		blockers.mu.Unlock()
	}()

	if turnBlocked() {
		t.Fatal("nothing registered, yet a turn is blocked")
	}
	up := false
	BlockTurns(func() bool { return up })
	if turnBlocked() {
		t.Error("the call is down, yet a turn is blocked")
	}
	up = true
	if !turnBlocked() {
		t.Error("the call is up, yet a turn is not blocked")
	}
	// A second registration that says no does not lift the first one's say.
	BlockTurns(func() bool { return false })
	if !turnBlocked() {
		t.Error("one blocker down and one up: a turn is not blocked")
	}
	up = false
	if turnBlocked() {
		t.Error("every blocker down, yet a turn is blocked")
	}
}
