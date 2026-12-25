//go:build spot

package display

import (
	"context"
	"image"
	"image/color"
	"log/slog"
	"math"
	"time"

	gadget "github.com/HuskerMinion/techo5/echod/internal/feature/muse"
	"github.com/HuskerMinion/techo5/echod/internal/feature/voice"
	"github.com/HuskerMinion/techo5/echod/internal/hardware/touch"
	"github.com/HuskerMinion/techo5/echod/internal/lib/safe"
)

// A realtime voice call with Muse (feature/muse's Call, stages 1–2 of the call work): the
// screen's half of it. A conversation offers the call while an answer is arriving or stands on
// the face — the green button at its foot — and while a call is up its face is over everything
// but a phone call and a ring: the Muse's picture, the words being spoken, and the way out.
// A call that failed says why, briefly, before the face goes back to what it was.

// colCall is the call green: the badge, the button and the call face's accents (it was
// the phone face's, in phone_spot.go, before upstream's phone work moved on).
var colCall = color.RGBA{46, 204, 113, 255}

const (
	// museFailShow is how long the face says why a call failed before it goes back.
	museFailShow = 4 * time.Second

	// The call face's disc: 300 across, its middle at (240, 190) — the Muse is the
	// face, larger than anywhere else it stands.
	callAvatarDiscSize = 300
	callAvatarDiscTop  = 40

	// callFailBase is the CALL FAILED baseline under the disc, and the reason's words
	// flow under it (text_flow_spot.go) as far as callFailBottom.
	callFailBase   = 374
	callFailBottom = 452
)

// museCallView is a call as the screen shows it: up (and where it stands, and the words
// of the reply being spoken), or failed (and why). The zero value is no call and nothing
// to say about one.
type museCallView struct {
	up     bool
	failed bool
	phase  gadget.CallPhase
	reply  string
	err    error
}

// museCallViewOf is the screen's view from the call the screen is holding and the failure it
// is showing. A call that has ended is no longer up — its ending is the watcher's business
// (startMuseCall) — but a call already standing at failed is shown as failed at once, so the
// reason does not wait on the watcher to catch up.
func museCallViewOf(call *gadget.Call, failErr error, failAt, now time.Time) museCallView {
	if call == nil {
		return museCallViewFrom(gadget.CallStatus{}, false, failErr, failAt, now)
	}
	return museCallViewFrom(call.Status(), true, failErr, failAt, now)
}

// museCallViewFrom is museCallViewOf worked out from a call's status rather than the call
// itself, so the derivation can be tested without one.
func museCallViewFrom(st gadget.CallStatus, has bool, failErr error, failAt, now time.Time) museCallView {
	if has {
		switch st.Phase {
		case gadget.CallEnded:
			// Over: the face goes back to what it was.
		case gadget.CallFailed:
			return museCallView{failed: true, phase: st.Phase, err: st.Err}
		default:
			return museCallView{up: true, phase: st.Phase, reply: st.Reply}
		}
	}
	if failErr != nil && now.Sub(failAt) < museFailShow {
		return museCallView{failed: true, phase: gadget.CallFailed, err: failErr}
	}
	return museCallView{}
}

// museCallAvatarPhase is the turn phase whose picture a call phase wears, on the turn's own
// assignment (avatar_anim_spot.go): thinking wears the working animation — the Muse at its
// laptop — and the rest of a turn wears the idle one. A call being placed is the Muse being
// reached, which is thinking's shape; a call up, listening or speaking, is the idle one's.
func museCallAvatarPhase(p gadget.CallPhase) string {
	if p == gadget.CallDialing {
		return "thinking"
	}
	return "listening"
}

// museCallRim is the call face's ring: the call green, pulsing while the call is placed, the
// replying green while Muse is speaking, red over a failure.
func (r *roundRenderer) museCallRim(v museCallView, now time.Time) {
	switch {
	case v.failed:
		r.arc(rimIn, rimOut, 0, 2*math.Pi, colMuted)
	case v.phase == gadget.CallDialing:
		pulse := 0.45 + 0.55*math.Abs(math.Sin(float64(now.UnixMilli())/400))
		r.arc(rimIn, rimOut, 0, 2*math.Pi, fade(colCall, pulse))
	case v.phase == gadget.CallSpeaking:
		r.arc(rimIn, rimOut, 0, 2*math.Pi, colReplying)
	default:
		r.arc(rimIn, rimOut, 0, 2*math.Pi, colCall)
	}
}

// museCallFace is a call with Muse up: the Muse large in the middle of the face, the
// words of the reply being spoken as a caption over the picture's lower part, and the
// way out at the foot — a red disc with the handset put down, the start button's twin in
// its place. No state word and no clock: the ring says where the call stands (a pulse
// while it is placed, green while it is up), and the working animation says the Muse
// is being reached. A failure wears the still, says why under it, and offers no button:
// there is nothing left to end.
func (r *roundRenderer) museCallFace(s roundScene) {
	v := s.museCall
	r.museCallRim(v, s.now)
	if v.failed {
		if disc := r.callAvatarStill(); disc != nil {
			r.drawAvatarDisc(disc, callAvatarDiscSize, callAvatarDiscTop)
		}
		r.centered(r.label, "CALL FAILED", callFailBase, colMuted)
		if v.err != nil {
			top := callFailBase + 30
			lines := flowLines(r.small, colDim, r.wrapFlow(r.small, v.err.Error(), top, callFailBottom))
			r.drawFlowPx(lines, 0, top, callFailBottom)
		}
		return
	}
	if disc := r.callAvatarDisc(museCallAvatarPhase(v.phase), s.now); disc != nil {
		r.drawAvatarDisc(disc, callAvatarDiscSize, callAvatarDiscTop)
	}
	if v.reply != "" {
		r.museCaption(v.reply)
	}
	b := museEndButtonAt
	box := image.Rect(b.x-b.r, b.y-b.r, b.x+b.r, b.y+b.r)
	rad := float64(b.r)
	r.roundShadow(box, rad, 8, 2, shadowAlpha())
	r.roundFill(box, rad, shift(colMuted, 10), shift(colMuted, -20))
	r.mdiIcon("phone-hangup", b.x-22, b.y-22, 44, colText)
	r.setMuseEndAt(image.Rect(b.x-b.r-4, b.y-b.r-4, b.x+b.r+4, b.y+b.r+4))
}

// The caption over the call: the words of the reply being spoken, on a dark wash across
// the picture's lower part so they can be read over it. The band hugs the words — a line
// of them is a pill at the disc's foot, three a taller band — and the newest words stand
// at its foot, the lines above them the ones just spoken: a caption follows the voice,
// where a finished turn's words scroll to be read through (text_flow_spot.go).
const (
	museCaptionW     = 344 // the caption's text width, inside its band
	museCaptionLines = 3   // the most of the reply the band holds
	museCaptionBase  = 320 // the last line's baseline, over the disc's lower part
)

// museCaption draws the reply being spoken as the call face's caption.
func (r *roundRenderer) museCaption(reply string) {
	lines := r.wrapFlowFixed(r.body, reply, museCaptionW)
	if len(lines) > museCaptionLines {
		lines = lines[len(lines)-museCaptionLines:]
	}
	lineH := flowLineH(r.body)
	base := museCaptionBase - (len(lines)-1)*lineH
	band := image.Rect(center-196, base-32, center+196, museCaptionBase+16)
	r.wash(band, 20, color.RGBA{0, 0, 0, 150})
	for i, line := range lines {
		r.centered(r.body, line, base+i*lineH, colText)
	}
}

// wash lays a translucent color over a rounded rectangle, so words can be read over a
// picture: every pixel blended by the color's own alpha, the corners rounded.
func (r *roundRenderer) wash(b image.Rectangle, rad float64, c color.RGBA) {
	x0, y0, x1, y1 := rectF(b)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			cover := clamp01(0.5 - rrDist(float64(x)+0.5, float64(y)+0.5, x0, y0, x1, y1, rad))
			r.blend(x, y, c, cover)
		}
	}
}

// museCallButtonAt is the conversation face's Call button: a small green one at the foot of
// the circle, where the last line of an answer would go, the clock's Call button's shape
// (callButtonFace) at a size down.
var museCallButtonAt = struct{ x, y, r int }{center, 414, 25}

// museEndButtonAt is a call's End button: where the conversation's Call button stands,
// grown — ending the call is the one act on a call's face, and a missed tap there costs
// more than a missed tap anywhere. Grown again (r=31 to r=35) at the same asking as the
// clock's badge, then ridden 16 up (its middle from 414 to 398) at the owner's word: it
// stood lopsided on the call face, a wide space above it to the Muse's disc (whose foot
// is 340) and a narrow one below to the panel's foot, and now the two are nearer even —
// 23 above the disc's foot to its top, 43 below its foot, tap zone and all, to 480.
var museEndButtonAt = struct{ x, y, r int }{center, 398, 35}

// onMuseCallButton is whether a tap at x, y is on it, with a little room around it for a
// finger, as onCallButton allows its own.
func onMuseCallButton(x, y int) bool {
	dx, dy := x-museCallButtonAt.x, y-museCallButtonAt.y
	reach := museCallButtonAt.r + 14
	return dx*dx+dy*dy <= reach*reach
}

// The clock face offers the call too, from the same button in the same place — the foot of
// the circle — so a finger learns one place for it, and reaching Muse from the idle face
// does not take a question first to bring a conversation up. museClockButtonClear is
// whether a line under the clock's date, standing at baseline, clears the button: the
// lines that would run into it give way to it, as the last line of an answer gives way on
// the conversation face. The weather stands above it on either clock, and a timer's count
// on the tall one; a timer is on the rim either way.
func museClockButtonClear(baseline int) bool {
	return baseline+8 < museCallButtonAt.y-museCallButtonAt.r
}

// museCallButton draws the conversation face's Call button.
func (r *roundRenderer) museCallButton() {
	b := museCallButtonAt
	box := image.Rect(b.x-b.r, b.y-b.r, b.x+b.r, b.y+b.r)
	rad := float64(b.r)
	r.roundShadow(box, rad, 8, 2, shadowAlpha())
	r.roundFill(box, rad, shift(colCall, 10), shift(colCall, -20))
	r.mdiIcon("phone", b.x-17, b.y-17, 34, colText)
}

// museClockBadgeAt is the clock's Call badge: the same green button, smaller, standing
// on the lower edge of the Muse's disc on the clock with the Muse up — straddling
// the rim. Grown from r=28 to r=32 and ridden 10 lower (its middle from 280 to 290),
// it sat half over the picture, which the owner found too much: ridden 16 lower again
// (its middle to 306), only 12 of it lay over the disc — the disc's foot is at 286,
// the badge's top at 274 — and its foot reached 338, level with the weather line's
// top under the disc. Once the weather came to be shown, that foot stood too close
// over the line, so the badge rides 10 back up (its middle to 296): its foot now
// reaches 328, 10 clear above the weather's top at 338, and 22 of it lies over the
// disc — the badge's top at 264 — which the owner accepts for the clearance. The
// day's stack under the disc does not move with it this time (render_spot.go's
// clockWeatherBase and its fellows). The plain clock, with no picture to stand on,
// offers the button at the foot of the face instead (museCallButtonAt).
var museClockBadgeAt = struct{ x, y, r int }{center, 296, 32}

// onMuseClockBadge is whether a tap at x, y is on the clock's badge, with a little room
// around it for a finger, as onMuseCallButton allows its own.
func onMuseClockBadge(x, y int) bool {
	dx, dy := x-museClockBadgeAt.x, y-museClockBadgeAt.y
	reach := museClockBadgeAt.r + 14
	return dx*dx+dy*dy <= reach*reach
}

// museClockBadge draws the clock's Call badge.
func (r *roundRenderer) museClockBadge() {
	b := museClockBadgeAt
	box := image.Rect(b.x-b.r, b.y-b.r, b.x+b.r, b.y+b.r)
	rad := float64(b.r)
	r.roundShadow(box, rad, 8, 2, shadowAlpha())
	r.roundFill(box, rad, shift(colCall, 10), shift(colCall, -20))
	r.mdiIcon("phone", b.x-19, b.y-19, 38, colText)
}

func (r *roundRenderer) setMuseEndAt(b image.Rectangle) { r.drawnMuseEnd = b }

// publishMuseTaps makes the finished frame's End button the one a tap is matched against, as
// publishCameraTaps does for the camera's controls.
func (r *roundRenderer) publishMuseTaps() {
	r.zmu.Lock()
	r.museEndAt = r.drawnMuseEnd
	r.zmu.Unlock()
}

// clearMuseTaps forgets where the End button was in the frame being drawn: a face that does
// not draw it must not leave it tappable once it is done. Called at the start of every frame.
func (r *roundRenderer) clearMuseTaps() {
	r.setMuseEndAt(image.Rectangle{})
}

// museEndTapped reports whether a tap at x, y is on the End button drawn in the frame last
// drawn. The box is grown a little, as the camera controls' are: it is small and a finger is not.
func (r *roundRenderer) museEndTapped(x, y int) bool {
	r.zmu.Lock()
	defer r.zmu.Unlock()
	return !r.museEndAt.Empty() && image.Pt(x, y).In(r.museEndAt.Inset(-6))
}

// startMuseCall is a tap on the conversation face's Call button: the turn in progress gives
// up the face and the speaker — the call is the conversation now — and the call is started
// under the screen's own context. The call is then held here until it ends, so the face can
// follow it past the moment feature/muse clears it, which is where a failure's reason lives.
func (d *Display) startMuseCall() {
	voice.Get().Cancel()
	d.mu.Lock()
	ctx := d.runCtx
	d.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	call, err := gadget.Get().StartCall(ctx)
	if err != nil {
		// The button is only offered while Muse is online; a call refused here is a race
		// with the connection going down, and there is nothing to show for it.
		slog.Info("screen: a call with Muse could not start", "err", err)
		return
	}
	call.Changed.Listen(func(struct{}) { d.wake() })
	d.mu.Lock()
	d.museCall, d.museFail = call, nil
	d.mu.Unlock()
	safe.Go("muse call screen", func() {
		<-call.Done()
		st := call.Status()
		d.mu.Lock()
		if d.museCall == call {
			d.museCall = nil
			if st.Phase == gadget.CallFailed {
				d.museFail, d.museFailAt = st.Err, time.Now()
			}
		}
		d.mu.Unlock()
		d.wake()
	})
	d.wake()
}

// museCallGesture is a finger on the call face, and reports whether it was one. A tap on the
// End button ends the call; any other tap is the face's own and does nothing, and a hold must
// not open the ring menu under the call. Volume swipes are not the face's: they carry on as
// usual, as they do over a phone call.
func (d *Display) museCallGesture(g touch.Gesture) bool {
	d.mu.Lock()
	up := d.museCall != nil
	failed := d.museFail != nil && time.Since(d.museFailAt) < museFailShow
	call := d.museCall
	d.mu.Unlock()
	switch {
	case up:
		switch g.Kind {
		case touch.Tap:
			if d.r != nil && d.r.museEndTapped(g.X, g.Y) && call != nil {
				call.Hangup()
			}
			d.wake()
			return true
		case touch.Hold:
			d.wake()
			return true
		}
		return false
	case failed:
		// The reason is up to be read; a tap puts it away early.
		if g.Kind == touch.Tap {
			d.mu.Lock()
			d.museFail = nil
			d.mu.Unlock()
			d.wake()
			return true
		}
	}
	return false
}
