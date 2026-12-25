package voice

import (
	"sync/atomic"

	"github.com/HuskerMinion/techo5/echod/internal/feature/mute"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/speaker"
)

// The thinking earcon: the moment a question has been sent and the wait for its answer
// begins, the device says so with a sound — two soft notes, a quarter of a second — so
// the seconds an answer can take (a Muse answer, seconds of generating) do not start
// in a silence that reads as nothing having been heard. It is the device's own sound,
// made here, and never a voice: it cannot be mistaken for the answer starting, and an
// answer arriving on its heels mixes over its tail without either being spoiled.

// earconOn is the earcon's switch: on, always, unless a test turns it off. There is no
// setting for it; this is where one would go.
var earconOn atomic.Bool

func init() { earconOn.Store(true) }

// SetEarconEnabled turns the thinking earcon on or off, for a test.
func SetEarconEnabled(on bool) { earconOn.Store(on) }

// chimeThinking sounds the earcon. A variable, so a test can count the asking instead
// of sounding it.
var chimeThinking = func() { speaker.Sound().Chime(speaker.ThinkingSound()) }

// soundAllowed is whether a sound of the device's own may be made now: not while the
// microphones are muted — the sound would say the device heard what it was told not to
// listen to — and not while a call has the speaker and the microphones for a conversation
// of its own (voice.go's BlockTurns).
func soundAllowed() bool {
	if muted, _ := mute.Get().Muted(); muted {
		return false
	}
	return !turnBlocked()
}

// thinkingEarcon asks for the earcon, once, as a turn stops listening and starts waiting.
// The conversation calls it on the transition into thinking, and nowhere else.
func thinkingEarcon() {
	if !earconOn.Load() || !soundAllowed() {
		return
	}
	chimeThinking()
}
