package voice

import (
	"path/filepath"
	"sync/atomic"
	"testing"

	esphome "github.com/ygelfand/go-esphome-device"

	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/led"
)

// The earcon is asked for as a turn stops listening and starts waiting — once, on the
// transition — and not again while the wait goes on; and its switch turns the ask off.
func TestThinkingEarconOnTheTransition(t *testing.T) {
	var asked atomic.Int32
	old := chimeThinking
	chimeThinking = func() { asked.Add(1) }
	t.Cleanup(func() { chimeThinking = old })
	SetEarconEnabled(true)
	t.Cleanup(func() { SetEarconEnabled(true) })

	config.Use(filepath.Join(t.TempDir(), "state.json"))
	c := newConversation(&esphome.VoiceSatellite{})
	c.claim = c.leds.Claim(led.PriorityTurn)
	t.Cleanup(func() {
		c.handle(event{kind: evCancel})
		c.claim.Release()
	})

	c.enter(phaseListening)
	c.think()
	if got := asked.Load(); got != 1 {
		t.Fatalf("the earcon was asked for %d times on entering thinking, want 1", got)
	}
	c.think() // a think arrived at while already thinking is no new wait
	if got := asked.Load(); got != 1 {
		t.Fatalf("the earcon was asked for %d times while already thinking, want 1", got)
	}

	SetEarconEnabled(false)
	c.enter(phaseListening)
	c.think()
	if got := asked.Load(); got != 1 {
		t.Fatalf("with the earcon off, it was asked for %d times in all, want 1", got)
	}
}
