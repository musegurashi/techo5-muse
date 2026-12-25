//go:build spot

package display

import (
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/layout"
)

// The paired Muse's animations, as frame packs under avatarPacksDir: one folder per variant
// (idle, working), holding frame-001.jpg onward and a pack.json that says the variant, the
// frames a second, how many frames and their size. The packs are made off the device — this
// panel has no video decoder — and put here the way the still is (avatar_spot.go). A pack is
// decoded whole, once, off the render path, into discs of the size the face showing it draws;
// which frame is up is a pure function of the wall clock, so the render path only ever picks
// one. The turn and the clock draw the Muse at different sizes, so each keeps its own
// player: the idle pack is decoded twice over, once at each size, rather than either face
// scaling the other's discs as it draws.

var avatarPacksDir = filepath.Join(layout.StateDir, "avatar", "packs")

// avatarPack is one variant's animation, decoded and made into discs.
type avatarPack struct {
	fps    int
	frames []*image.RGBA
}

// frameAt is the frame up at now: the pack loops, one frame every 1/fps seconds since the
// epoch, so any two devices showing the same pack show the same frame.
func (p *avatarPack) frameAt(now time.Time) *image.RGBA {
	i := int(now.UnixMilli()*int64(p.fps)/1000) % len(p.frames)
	return p.frames[i]
}

// interval is how long one frame stays up: the pace a face showing the pack redraws at.
func (p *avatarPack) interval() time.Duration {
	return time.Second / time.Duration(p.fps)
}

// avatarPackInfo is a pack's pack.json.
type avatarPackInfo struct {
	Variant string `json:"variant"`
	FPS     int    `json:"fps"`
	Frames  int    `json:"frames"`
	Size    int    `json:"size"`
}

// loadAvatarPack reads a pack folder whole: its pack.json, then every frame it names, each
// made into a disc of size across as it is decoded. Any failure — a missing or unreadable
// file, numbers out of range, a frame that will not decode — makes the whole pack
// unavailable, never a half-loaded one.
func loadAvatarPack(dir string, size int) (*avatarPack, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "pack.json"))
	if err != nil {
		return nil, err
	}
	var info avatarPackInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, err
	}
	if info.Variant != "" && info.Variant != filepath.Base(dir) {
		return nil, errors.New("display: avatar pack for " + info.Variant + " in the " +
			filepath.Base(dir) + " folder")
	}
	if info.FPS < 1 || info.FPS > 30 || info.Frames < 1 || info.Frames > 600 {
		return nil, errors.New("display: avatar pack's fps or frame count is out of range")
	}
	pack := &avatarPack{fps: info.FPS}
	for i := 1; i <= info.Frames; i++ {
		src, err := decodeAvatarJPEG(filepath.Join(dir, fmt.Sprintf("frame-%03d.jpg", i)))
		if err != nil {
			return nil, err
		}
		pack.frames = append(pack.frames, avatarDiscFrom(src, size))
	}
	return pack, nil
}

// avatarPlayer is one variant's pack, kept between frames the way avatarCache keeps the still:
// the pack ready to draw, the pack.json it came from, and one that would not load, remembered
// so it is not decoded again until it changes. Loading runs on its own goroutine — decoding
// sixty frames is far too much work for the render path — and until a pack is ready the player
// simply has no frame, and the face falls back to the still.
type avatarPlayer struct {
	variant string
	size    int // the discs' size across: the size of the face that plays this player

	mu      sync.Mutex
	pack    *avatarPack // ready to draw, nil while there is none
	mod     time.Time   // the pack.json the ready pack came from
	bad     time.Time   // a pack.json that would not load
	loading bool        // a load is running
}

// frame is the player's frame for now, and the pack's frame interval beside it. A pack.json
// that has changed since the ready pack was loaded starts a fresh load in the background; the
// old pack keeps playing until the new one is ready.
func (p *avatarPlayer) frame(now time.Time) (*image.RGBA, time.Duration) {
	dir := filepath.Join(avatarPacksDir, p.variant)
	st, err := os.Stat(filepath.Join(dir, "pack.json"))
	if err != nil {
		p.mu.Lock()
		p.pack, p.mod, p.bad = nil, time.Time{}, time.Time{}
		p.mu.Unlock()
		return nil, 0
	}
	mod := st.ModTime()
	p.mu.Lock()
	if !mod.Equal(p.mod) && !mod.Equal(p.bad) && !p.loading {
		p.loading = true
		go p.load(dir, mod)
	}
	pack := p.pack
	p.mu.Unlock()
	if pack == nil {
		return nil, 0
	}
	return pack.frameAt(now), pack.interval()
}

// load decodes the pack at dir and swaps it in. A pack that will not load is remembered by its
// pack.json's mtime; a pack already playing is kept, so a bad replacement never blanks a face
// that had a good one.
func (p *avatarPlayer) load(dir string, mod time.Time) {
	pack, err := loadAvatarPack(dir, p.size)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loading = false
	if err != nil {
		p.bad = mod
		return
	}
	p.pack, p.mod = pack, mod
}

// turnAvatarDisc is a turn's disc: the working animation while Muse thinks — the Muse at
// its laptop, which is the sight the whole avatar is for — the idle animation the rest of the
// turn, and the still when neither pack is ready.
func (r *roundRenderer) turnAvatarDisc(phase string, now time.Time) *image.RGBA {
	if phase == "thinking" {
		if f, _ := r.animWorking.frame(now); f != nil {
			return f
		}
	}
	if f, _ := r.animIdle.frame(now); f != nil {
		return f
	}
	return r.avatarDisc()
}

// clockAvatarDisc is the clock's disc, and the pace it wants beside it: the idle animation
// at the clock's size when its pack is ready, else the still at that size, which is content
// with the clock's own second.
func (r *roundRenderer) clockAvatarDisc(now time.Time) (*image.RGBA, time.Duration) {
	if f, pace := r.animIdleClock.frame(now); f != nil {
		return f, pace
	}
	return r.clockAvatarStill(), 0
}

// callAvatarDisc is a call's disc, on the turn's assignment at the call's larger size
// (muse_call_spot.go): the working animation while the call is placed, the idle one while
// it is up, and the still at that size when neither pack is ready.
func (r *roundRenderer) callAvatarDisc(phase string, now time.Time) *image.RGBA {
	if phase == "thinking" {
		if f, _ := r.animWorkingCall.frame(now); f != nil {
			return f
		}
	}
	if f, _ := r.animIdleCall.frame(now); f != nil {
		return f
	}
	return r.callAvatarStill()
}
