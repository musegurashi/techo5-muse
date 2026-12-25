//go:build spot

package display

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The avatar disc: a synced still becomes a circle-cropped disc, a missing or unreadable one
// leaves the turn without a picture, and a changed file is read again.
func TestAvatarDisc(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "still.jpg")
	old := avatarStillFile
	avatarStillFile = path
	t.Cleanup(func() { avatarStillFile = old })

	r := newRoundRenderer(image.NewRGBA(image.Rect(0, 0, side, side)))
	if disc := r.avatarDisc(); disc != nil {
		t.Fatalf("no file: got a disc %v", disc.Bounds())
	}

	var buf bytes.Buffer
	src := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 200; x++ {
			src.SetRGBA(x, y, color.RGBA{200, 40, 40, 255})
		}
	}
	if err := jpeg.Encode(&buf, src, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	disc := r.avatarDisc()
	if disc == nil {
		t.Fatal("a still: got no disc")
	}
	if got := disc.Bounds().Dx(); got != turnAvatarDiscSize {
		t.Errorf("turn disc: got %d across, want %d", got, turnAvatarDiscSize)
	}
	if got := disc.RGBAAt(turnAvatarDiscSize/2, turnAvatarDiscSize/2); got.A != 255 || got.R < 150 {
		t.Errorf("disc center: got %v, want the picture opaque", got)
	}
	// The clock keeps the same still at its own, larger size.
	big := r.clockAvatarStill()
	if big == nil {
		t.Fatal("a still: the clock got no disc")
	}
	if got := big.Bounds().Dx(); got != clockAvatarDiscSize {
		t.Errorf("clock disc: got %d across, want %d", got, clockAvatarDiscSize)
	}
	if got := big.RGBAAt(clockAvatarDiscSize/2, clockAvatarDiscSize/2); got.A != 255 || got.R < 150 {
		t.Errorf("clock disc center: got %v, want the picture opaque", got)
	}
	if got := disc.RGBAAt(0, 0); got.A != 0 {
		t.Errorf("disc corner: got alpha %d, want transparent", got.A)
	}
	if again := r.avatarDisc(); again != disc {
		t.Error("unchanged file: the disc was remade")
	}

	// A file that will not decode leaves the turn without a picture, and is not retried until
	// it changes.
	if err := os.WriteFile(path, []byte("not a jpeg"), 0o644); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if disc := r.avatarDisc(); disc != nil {
		t.Error("unreadable still: got a disc")
	}
	if disc := r.avatarDisc(); disc != nil {
		t.Error("unreadable still, again: got a disc")
	}
}

// The clock's disc stands clear of the rim: the disc's ink reaches at most
// center-clockAvatarDiscTop from the panel's middle (its crown, straight up), and the
// rim's ink fades in to rimIn-1 — the crown must not reach it. At 272 across with its
// top at 14 the crown reached 226 and stood on the ring, which the owner saw. Its foot
// is where it was, so the Call badge's ride on the disc is unchanged.
func TestClockDiscClearsTheRim(t *testing.T) {
	if crown := center - clockAvatarDiscTop; crown > rimIn-2 {
		t.Errorf("the disc's crown reaches %d from the middle, the rim's ink %d: they touch", crown, rimIn-1)
	}
	if foot := clockAvatarDiscTop + clockAvatarDiscSize; foot != 286 {
		t.Errorf("the disc's foot stands at %d, want 286 as it was", foot)
	}
	if over := clockAvatarDiscTop + clockAvatarDiscSize - (museClockBadgeAt.y - museClockBadgeAt.r); over < 18 || over > 26 {
		t.Errorf("the badge rides %d over the disc, want within 18..26", over)
	}
}
