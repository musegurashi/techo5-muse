//go:build spot

package display

import (
	"image"
	"testing"
	"time"

	"golang.org/x/image/font"
)

// inkCenterX draws with draw into a fresh face and reports the middle of the ink
// that landed: the drawn truth of where a line stands, as against what its advance
// says. The panel's own middle is center (240).
func inkCenterX(t *testing.T, draw func(r *roundRenderer)) float64 {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	r := newRoundRenderer(img)
	draw(r)
	lo, hi := side, -1
	for y := 0; y < side; y++ {
		for x := 0; x < side; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a > 0 {
				lo = min(lo, x)
				hi = max(hi, x)
			}
		}
	}
	if hi < 0 {
		t.Fatal("nothing was drawn")
	}
	return float64(lo+hi) / 2
}

// The clock's date, centered by its ink: the Japanese date's closing bracket
// carries a cell of empty advance after its ink, and centered by advance the line
// stood some 7px left of the middle — the owner's report. Centered by ink it
// stands on the middle, and so does the English date, whose bearings are honest.
func TestClockDateStandsCentered(t *testing.T) {
	r := newRoundRenderer(image.NewRGBA(image.Rect(0, 0, side, side)))
	lo, hi := inkSpan(r.small, "12月25日（木）")
	adv := font.MeasureString(r.small, "12月25日（木）")
	if off := float64((lo+hi)/2-adv/2) / 64; off > -5 {
		t.Fatalf("the Japanese date's ink sits %.1fpx off its advance center, want the bracket's empty room (about -7)", off)
	}
	for _, date := range []string{"12月25日（木）", "Fri, Dec 25"} {
		got := inkCenterX(t, func(r *roundRenderer) {
			r.centeredInk(r.small, date, 300, colText)
		})
		if d := got - center; d < -1 || d > 1 {
			t.Errorf("date %q stands at %.1f, want the middle %d", date, got, center)
		}
	}
}

// The clock's time, centered by its ink: alone on a 24-hour clock, and as one
// group with its AM/PM on a 12-hour one — the pair used to stand right of the
// middle by half the suffix, the time alone having been centered and the suffix
// hung off its right.
func TestClockTimeStandsCentered(t *testing.T) {
	at := time.Date(2026, 12, 25, 13, 45, 0, 0, time.Local)
	old := clock24.Load()
	t.Cleanup(func() { clock24.Store(old) })
	for _, h24 := range []bool{true, false} {
		clock24.Store(h24)
		got := inkCenterX(t, func(r *roundRenderer) {
			r.timeLineSized(at, 300, r.clockSmall)
		})
		if d := got - center; d < -1.5 || d > 1.5 {
			t.Errorf("24h=%v: the time stands at %.1f, want the middle %d", h24, got, center)
		}
	}
}
