//go:build spot

package display

import (
	"errors"
	"image"
	"image/draw"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"time"

	xdraw "golang.org/x/image/draw"

	"github.com/HuskerMinion/techo5/echod/internal/layout"
)

// The paired Muse's still, synced by feature/muse (avatar.go there) to avatarStillFile: the
// picture the Muse app shows for this Muse. A conversation turn draws it as a disc in the
// upper middle of the face, with the words beneath, and the clock draws it larger, with the
// time shrunk beneath it. The two features share only the file: this package reads it, and
// reads it again when it changes.

var avatarStillFile = filepath.Join(layout.StateDir, "avatar", "still.jpg")

const (
	// The turn's disc: 144 across at the top of the face, inside the rim and clear of the
	// ring that says listening or thinking around it.
	turnAvatarDiscSize = 144
	turnAvatarDiscTop  = 32

	// The clock's disc: 266 across, its middle at (240, 153) — the Muse is the face, and
	// the time and date stand at its foot, shrunk to fit under it (classicClockFace in
	// render_spot.go). Its ink reaches at most center-clockAvatarDiscTop from the panel's
	// middle — 220 here, a pixel clear of the rim's own ink, whose inner fade reaches in
	// to rimIn-1 (221): at 272 across with its top at 14 the disc's crown reached 226 and
	// stood on the ring at the top, which the owner saw. Its foot is where it was (286),
	// so the Call badge rides on it as before.
	clockAvatarDiscSize = 266
	clockAvatarDiscTop  = 20

	// avatarWordsTop is the first baseline of a turn's words under its disc. Without a
	// picture, conversation starts them at 150.
	avatarWordsTop = 224
)

// avatarCache is the still made into a disc of the cache's size, kept between frames: the
// mtime of the file it came from, and the disc itself. A file that would not decode is
// remembered by its mtime too, so a bad still is not decoded again on every frame. The turn
// and the clock keep a cache each, at their own size.
type avatarCache struct {
	size int
	mod  time.Time
	bad  time.Time
	img  *image.RGBA
}

// disc returns the synced still as a circle-cropped disc of the cache's size, or nil when
// there is none: no file, or one that will not decode. A face without a disc renders exactly
// as it did before the still could be synced.
func (c *avatarCache) disc() *image.RGBA {
	st, err := os.Stat(avatarStillFile)
	if err != nil {
		c.mod, c.bad, c.img = time.Time{}, time.Time{}, nil
		return nil
	}
	mod := st.ModTime()
	if c.img != nil && c.mod.Equal(mod) {
		return c.img
	}
	if c.bad.Equal(mod) {
		return nil
	}
	disc, err := loadAvatarDisc(avatarStillFile, c.size)
	if err != nil {
		c.mod, c.img, c.bad = time.Time{}, nil, mod
		return nil
	}
	c.mod, c.bad, c.img = mod, time.Time{}, disc
	return disc
}

// avatarDisc is the turn's still, at the turn's size: the fallback when no animation pack is
// ready (avatar_anim_spot.go).
func (r *roundRenderer) avatarDisc() *image.RGBA { return r.avatar.disc() }

// clockAvatarStill is the clock's still, at the clock's size.
func (r *roundRenderer) clockAvatarStill() *image.RGBA { return r.avatarClock.disc() }

// callAvatarStill is the call face's still, at the call's size (muse_call_spot.go).
func (r *roundRenderer) callAvatarStill() *image.RGBA { return r.avatarCall.disc() }

// drawAvatarDisc draws a disc of size across in its place at the top of the face, centered,
// its top at top: the one place the Muse sits, on a turn and on the clock alike, each at
// its own size.
func (r *roundRenderer) drawAvatarDisc(disc *image.RGBA, size, top int) {
	at := image.Rect(center-size/2, top, center+size/2, top+size)
	draw.Draw(r.dst, at, disc, image.Point{}, draw.Over)
}

// loadAvatarDisc reads the still and makes it into a disc of size across.
func loadAvatarDisc(path string, size int) (*image.RGBA, error) {
	src, err := decodeAvatarJPEG(path)
	if err != nil {
		return nil, err
	}
	return avatarDiscFrom(src, size), nil
}

// decodeAvatarJPEG reads one of the Muse's pictures from disk: a JPEG, and not an enormous
// one — the still and an animation pack's frames alike come through here.
func decodeAvatarJPEG(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cfg, err := jpeg.DecodeConfig(f)
	if err != nil {
		return nil, err
	}
	if cfg.Width > 2048 || cfg.Height > 2048 {
		return nil, errors.New("display: an avatar picture is over 2048 pixels a side")
	}
	if _, err := f.Seek(0, 0); err != nil {
		return nil, err
	}
	return jpeg.Decode(f)
}

// avatarDiscFrom makes a picture into an avatar disc of size across: the picture's middle
// square, scaled to the disc, with everything outside the circle transparent and a pixel of
// soft edge, the way discAt draws a disc.
func avatarDiscFrom(src image.Image, size int) *image.RGBA {
	b := src.Bounds()
	sq := min(b.Dx(), b.Dy())
	mid := image.Rect(b.Min.X+(b.Dx()-sq)/2, b.Min.Y+(b.Dy()-sq)/2,
		b.Min.X+(b.Dx()+sq)/2, b.Min.Y+(b.Dy()+sq)/2)
	disc := image.NewRGBA(image.Rect(0, 0, size, size))
	xdraw.CatmullRom.Scale(disc, disc.Bounds(), src, mid, draw.Src, nil)
	c := float64(size) / 2
	rad := c - 1
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			d := math.Hypot(float64(x)+0.5-c, float64(y)+0.5-c)
			cover := min(rad+1-d, 1)
			if cover >= 1 {
				continue
			}
			i := disc.PixOffset(x, y)
			p := disc.Pix[i : i+4 : i+4]
			if cover <= 0 {
				p[0], p[1], p[2], p[3] = 0, 0, 0, 0
				continue
			}
			// RGBA is premultiplied, so the color fades with the alpha.
			p[0] = uint8(float64(p[0]) * cover)
			p[1] = uint8(float64(p[1]) * cover)
			p[2] = uint8(float64(p[2]) * cover)
			p[3] = uint8(float64(p[3]) * cover)
		}
	}
	return disc
}
