//go:build spot

package display

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"

	gadget "github.com/HuskerMinion/techo5/echod/internal/feature/muse"
)

// The screen's view of a call: up while the call is up, with its words; a failure
// shown from the moment the call stands at failed, and after it is gone for museFailShow from
// when the screen caught it; an ended call is nothing at all.
func TestMuseCallViewFrom(t *testing.T) {
	now := time.Now()
	boom := errors.New("boom")

	if v := museCallViewFrom(gadget.CallStatus{}, false, nil, time.Time{}, now); v.up || v.failed {
		t.Errorf("no call and no failure: got %+v", v)
	}

	v := museCallViewFrom(gadget.CallStatus{Phase: gadget.CallDialing}, true, nil, time.Time{}, now)
	if !v.up || v.phase != gadget.CallDialing {
		t.Errorf("dialing: got %+v", v)
	}

	v = museCallViewFrom(gadget.CallStatus{Phase: gadget.CallSpeaking, Reply: "Hello there"}, true, nil, time.Time{}, now)
	if !v.up || v.reply != "Hello there" {
		t.Errorf("speaking: got %+v", v)
	}

	if v := museCallViewFrom(gadget.CallStatus{Phase: gadget.CallEnded}, true, nil, time.Time{}, now); v.up || v.failed {
		t.Errorf("ended: got %+v", v)
	}

	v = museCallViewFrom(gadget.CallStatus{Phase: gadget.CallFailed, Err: boom}, true, nil, time.Time{}, now)
	if !v.failed || v.err != boom {
		t.Errorf("failed while held: got %+v", v)
	}

	v = museCallViewFrom(gadget.CallStatus{}, false, boom, now.Add(-time.Second), now)
	if !v.failed || v.err != boom {
		t.Errorf("failure being shown: got %+v", v)
	}

	if v := museCallViewFrom(gadget.CallStatus{}, false, boom, now.Add(-museFailShow), now); v.failed {
		t.Errorf("failure shown its time: got %+v", v)
	}

	// A call up over a failure still being shown: the call is what the face is.
	v = museCallViewFrom(gadget.CallStatus{Phase: gadget.CallLive}, true, boom, now, now)
	if !v.up || v.failed {
		t.Errorf("call up over a failure: got %+v", v)
	}
}

// A call phase wears a turn phase's picture on the turn's own assignment: the working
// animation while the call is placed, the idle one the rest of the call.
func TestMuseCallAvatarPhase(t *testing.T) {
	if got := museCallAvatarPhase(gadget.CallDialing); got != "thinking" {
		t.Errorf("dialing wears %q, want thinking (the working animation)", got)
	}
	for _, p := range []gadget.CallPhase{gadget.CallLive, gadget.CallSpeaking, gadget.CallEnded, gadget.CallFailed} {
		if got := museCallAvatarPhase(p); got != "listening" {
			t.Errorf("%v wears %q, want listening (the idle animation)", p, got)
		}
	}
}

// A line under the plain clock's date clears the Call button at the foot of the face, or
// gives way to it: the weather stands above it; the lines that would run into it do not.
// The baselines are the plain clock's own (clockFacePlain): weather at 332 under the big
// time, a timer's count after the weather, a missed ring after that. (The clock with the
// Muse up has no stack under its date to clear: its button is the badge on the disc.)
func TestMuseClockButtonClear(t *testing.T) {
	for _, line := range []int{332, 360, 370} {
		if !museClockButtonClear(line) {
			t.Errorf("line at %d does not clear the button, want it drawn above it", line)
		}
	}
	for _, line := range []int{398, 404, 432} {
		if museClockButtonClear(line) {
			t.Errorf("line at %d clears the button, want it given way", line)
		}
	}
	// The edge itself, worked out from the button: a line's foot is a little under its
	// baseline, and the button's top is its middle less its radius.
	top := museCallButtonAt.y - museCallButtonAt.r
	if !museClockButtonClear(top - 9) {
		t.Error("a line ending just above the button does not clear it")
	}
	if museClockButtonClear(top - 8) {
		t.Error("a line reaching the button's top clears it")
	}
}

// The clock face offers the call while Muse is online: the same button, drawn on the
// idle face and nowhere it is not the clock standing there.
func TestMuseClockCallButtonDrawn(t *testing.T) {
	r := newRoundRenderer(image.NewRGBA(image.Rect(0, 0, side, side)))

	r.draw(roundScene{now: time.Now(), phase: "idle", museOnline: true})
	if !r.museClockBtnDrawn {
		t.Error("an idle clock with Muse online drew no Call button")
	}
	if r.museBtnDrawn {
		t.Error("the clock drew the conversation's Call button flag")
	}

	r.draw(roundScene{now: time.Now(), phase: "idle"})
	if r.museClockBtnDrawn {
		t.Error("a clock with Muse offline drew the Call button")
	}

	r.draw(roundScene{now: time.Now(), phase: "idle", museOnline: true, menuOpen: true})
	if r.museClockBtnDrawn {
		t.Error("a clock under the ring menu drew the Call button")
	}

	// A conversation is not the clock: its button is its own, and the clock's flag stays down.
	r.draw(roundScene{now: time.Now(), phase: "lingering", reply: "An answer.", museOnline: true})
	if !r.museBtnDrawn || r.museClockBtnDrawn {
		t.Errorf("a conversation: conversation flag %v, clock flag %v", r.museBtnDrawn, r.museClockBtnDrawn)
	}

	// A call up is its own face, over the clock: no button under it stays drawn.
	r.draw(roundScene{now: time.Now(), phase: "idle", museOnline: true,
		museCall: museCallView{up: true, phase: gadget.CallLive}})
	if r.museClockBtnDrawn {
		t.Error("a call up over the clock left the Call button drawn")
	}
}

// The grown buttons keep their clearances: the clock badge's foot stands 10 clear
// above the weather line under the disc — the weather icon's top (its baseline less
// its rise, 9+15) — the badge ridden 10 up once the weather came to be shown, where
// its foot once stood level with that top — the day's stack under the disc rides
// inside the rim, and the call's End button, tap zone and all, ends inside the
// panel's foot.
func TestMuseButtonGeometry(t *testing.T) {
	if foot := museClockBadgeAt.y + museClockBadgeAt.r; foot != clockWeatherBase-34 {
		t.Errorf("the badge's foot is at %d, want %d (10 clear above the weather line's top)", foot, clockWeatherBase-34)
	}
	if museClockBadgeAt.r != 32 {
		t.Errorf("the badge's radius is %d, want 32", museClockBadgeAt.r)
	}
	if museClockBadgeAt.y != 296 {
		t.Errorf("the badge's middle is at %d, want 296 (10 above where it stood, clear of the weather line)", museClockBadgeAt.y)
	}
	// More of the badge lies over the Muse's disc than did: the disc's foot less
	// the badge's top, 20 to 24 of it — the price of riding up clear of the
	// weather line, which the owner accepts.
	if over := clockAvatarDiscTop + clockAvatarDiscSize - (museClockBadgeAt.y - museClockBadgeAt.r); over < 20 || over > 24 {
		t.Errorf("the badge lies %d over the disc, want 20 to 24", over)
	}
	if museEndButtonAt.r != 35 {
		t.Errorf("the End button's radius is %d, want 35", museEndButtonAt.r)
	}
	if museEndButtonAt.y != 398 {
		t.Errorf("the End button stands at %d, want 398 (16 above where it stood)", museEndButtonAt.y)
	}
	if museCallButtonAt.y-museEndButtonAt.y != 16 {
		t.Errorf("the End button is %d above the Call button, want 16", museCallButtonAt.y-museEndButtonAt.y)
	}
	if foot := museEndButtonAt.y + museEndButtonAt.r + 4; foot > side {
		t.Errorf("the End button's tap zone ends at %d, past the panel's foot %d", foot, side)
	}
	if museCallButtonAt.r != 25 {
		t.Errorf("the conversation's Call button changed: r=%d, want 25", museCallButtonAt.r)
	}
	// The stack the badge pushed down still stands inside the rim: the date's
	// baseline and the foot line's, with the rim's inner edge at 462 in the middle.
	if clockDateBase > center+rimIn || clockFootBase > center+rimIn {
		t.Errorf("the day's stack runs past the rim: date %d, foot %d, rim's inner edge %d",
			clockDateBase, clockFootBase, center+rimIn)
	}
}

// The clock's badge is hit where it is drawn, with a finger's room around it, and
// nowhere else — and it is not the foot button: the two never answer for each other.
func TestOnMuseClockBadge(t *testing.T) {
	b := museClockBadgeAt
	if !onMuseClockBadge(b.x, b.y) {
		t.Error("the middle of the badge is not on it")
	}
	if !onMuseClockBadge(b.x, b.y+b.r+10) {
		t.Error("a finger's width past the badge's edge is not on it")
	}
	if onMuseClockBadge(b.x, b.y+b.r+20) {
		t.Error("well past the badge is on it")
	}
	if onMuseClockBadge(museCallButtonAt.x, museCallButtonAt.y) {
		t.Error("the foot button is on the badge")
	}
	if onMuseCallButton(b.x, b.y) {
		t.Error("the badge is on the foot button")
	}
}

// The clock with the Muse up offers the call from the badge on the disc's lower edge,
// not from the foot button the plain clock wears; offline it offers neither.
func TestMuseClockBadgeDrawn(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "still.jpg")
	old := avatarStillFile
	avatarStillFile = path
	t.Cleanup(func() { avatarStillFile = old })

	src := image.NewRGBA(image.Rect(0, 0, 200, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 200; x++ {
			src.SetRGBA(x, y, color.RGBA{200, 40, 40, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, src, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	r := newRoundRenderer(image.NewRGBA(image.Rect(0, 0, side, side)))
	r.draw(roundScene{now: time.Now(), phase: "idle", museOnline: true})
	if !r.museBadgeDrawn {
		t.Error("a clock with the Muse up and Muse online drew no badge")
	}
	if r.museClockBtnDrawn {
		t.Error("a clock with the Muse up drew the plain clock's foot button")
	}

	r.draw(roundScene{now: time.Now(), phase: "idle"})
	if r.museBadgeDrawn || r.museClockBtnDrawn {
		t.Error("a clock with Muse offline drew a Call button")
	}
}

// The Call button is hit where it is drawn, with a finger's room around it, and nowhere else.
func TestOnMuseCallButton(t *testing.T) {
	b := museCallButtonAt
	if !onMuseCallButton(b.x, b.y) {
		t.Error("the middle of the button is not on it")
	}
	if !onMuseCallButton(b.x+b.r+10, b.y) {
		t.Error("a finger's width past the edge is not on it")
	}
	if onMuseCallButton(b.x+b.r+20, b.y) {
		t.Error("well past the button is on it")
	}
	if onMuseCallButton(center, 100) {
		t.Error("the top of the face is on it")
	}
}

// The faces as drawn: a conversation with Muse online offers the button, and a call up
// leaves its End button where a tap can find it.
func TestMuseCallFacesDrawn(t *testing.T) {
	r := newRoundRenderer(image.NewRGBA(image.Rect(0, 0, side, side)))

	r.draw(roundScene{now: time.Now(), phase: "lingering", reply: "An answer.", museOnline: true})
	if !r.museBtnDrawn {
		t.Error("a lingering answer with Muse online drew no Call button")
	}

	r.draw(roundScene{now: time.Now(), phase: "idle"})
	if r.museBtnDrawn {
		t.Error("an idle face drew the Call button")
	}

	r.draw(roundScene{now: time.Now(), phase: "replying", reply: "…", museOnline: false})
	if r.museBtnDrawn {
		t.Error("a conversation with Muse offline drew the Call button")
	}

	r.draw(roundScene{now: time.Now(), museCall: museCallView{up: true, phase: gadget.CallSpeaking, reply: "Hello there"}})
	if r.museEndAt.Empty() {
		t.Fatal("a call up drew no End button")
	}
	c := r.museEndAt
	if !r.museEndTapped((c.Min.X+c.Max.X)/2, (c.Min.Y+c.Max.Y)/2) {
		t.Error("the End button's middle is not on it")
	}
	// The End button stands at the foot of the face like the start button, grown, and
	// ridden up from the start button's place to balance its space above and below
	// (museEndButtonAt).
	if got := image.Pt((c.Min.X+c.Max.X)/2, (c.Min.Y+c.Max.Y)/2); got != image.Pt(museEndButtonAt.x, museEndButtonAt.y) {
		t.Errorf("the End button stands at %v, want its place %v", got, museEndButtonAt)
	}
	if r.museEndTapped(center, 60) {
		t.Error("the top of the call face is on the End button")
	}

	// The next face is not a call: the button must not stay tappable under it.
	r.draw(roundScene{now: time.Now(), phase: "idle"})
	if !r.museEndAt.Empty() {
		t.Error("the End button stayed tappable under a face that did not draw it")
	}
}
