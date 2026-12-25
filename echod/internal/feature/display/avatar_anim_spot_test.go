//go:build spot

package display

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/feature/home"
)

// writePack writes a pack folder: a pack.json and frames of one solid color each, in the
// layout the device holds.
func writePack(t *testing.T, dir string, fps int, colors []color.RGBA) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	info := fmt.Sprintf(`{"variant":%q,"fps":%d,"frames":%d,"size":64}`,
		filepath.Base(dir), fps, len(colors))
	if err := os.WriteFile(filepath.Join(dir, "pack.json"), []byte(info), 0o644); err != nil {
		t.Fatal(err)
	}
	for i, c := range colors {
		src := image.NewRGBA(image.Rect(0, 0, 64, 64))
		for y := 0; y < 64; y++ {
			for x := 0; x < 64; x++ {
				src.SetRGBA(x, y, c)
			}
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, src, nil); err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("frame-%03d.jpg", i+1)
		if err := os.WriteFile(filepath.Join(dir, name), buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func packMod(t *testing.T, dir string) time.Time {
	t.Helper()
	st, err := os.Stat(filepath.Join(dir, "pack.json"))
	if err != nil {
		t.Fatal(err)
	}
	return st.ModTime()
}

// The animation packs: none on the device is no animation, a good pack decodes whole and
// cycles by the clock, and a broken one is never half-used.
func TestAvatarPack(t *testing.T) {
	root := t.TempDir()
	old := avatarPacksDir
	avatarPacksDir = root
	t.Cleanup(func() { avatarPacksDir = old })

	now := time.UnixMilli(0)
	idle := avatarPlayer{variant: "idle", size: turnAvatarDiscSize}
	if f, pace := idle.frame(now); f != nil || pace != 0 {
		t.Fatalf("no pack folder: got a frame %v at pace %v", f, pace)
	}

	red := color.RGBA{200, 40, 40, 255}
	green := color.RGBA{40, 200, 40, 255}
	blue := color.RGBA{40, 40, 200, 255}
	white := color.RGBA{240, 240, 240, 255}
	dir := filepath.Join(root, "idle")
	writePack(t, dir, 10, []color.RGBA{red, green, blue, white})

	pack, err := loadAvatarPack(dir, turnAvatarDiscSize)
	if err != nil {
		t.Fatalf("a good pack: %v", err)
	}
	if len(pack.frames) != 4 {
		t.Fatalf("a good pack: got %d frames, want 4", len(pack.frames))
	}
	if got := pack.interval(); got != 100*time.Millisecond {
		t.Errorf("10fps pack: interval %v, want 100ms", got)
	}
	// The frame up is the clock's business: 0, 100, 250 and 399 ms in are frames 0, 1, 2
	// and 3, and 400 ms in the pack has looped to the first again.
	center := func(f *image.RGBA) color.RGBA {
		return f.RGBAAt(turnAvatarDiscSize/2, turnAvatarDiscSize/2)
	}
	for ms, want := range map[int64]color.RGBA{0: red, 100: green, 250: blue, 399: white, 400: red} {
		got := center(pack.frameAt(time.UnixMilli(ms)))
		if absDiffInt(int(got.R), int(want.R)) > 30 || absDiffInt(int(got.G), int(want.G)) > 30 ||
			absDiffInt(int(got.B), int(want.B)) > 30 || got.A != 255 {
			t.Errorf("frame at %dms: got %v, want near %v", ms, got, want)
		}
	}
	if got := pack.frameAt(now).RGBAAt(0, 0); got.A != 0 {
		t.Errorf("frame corner: got alpha %d, want transparent (the disc's mask)", got.A)
	}

	// Loaded through the player, the pack plays; a changed pack takes the old one's place.
	idle.load(dir, packMod(t, dir))
	if f, pace := idle.frame(now); f == nil || pace != 100*time.Millisecond {
		t.Fatalf("loaded pack: got frame %v at pace %v", f, pace)
	}
	writePack(t, dir, 10, []color.RGBA{blue, blue, blue, blue})
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(filepath.Join(dir, "pack.json"), later, later); err != nil {
		t.Fatal(err)
	}
	idle.load(dir, packMod(t, dir))
	if got := center(idle.pack.frameAt(now)); absDiffInt(int(got.B), 200) > 30 || got.R > 100 {
		t.Errorf("changed pack: center got %v, want the new pack's blue", got)
	}
}

// A pack that will not load — pack.json unreadable as such, or naming frames that are not
// there — leaves the player with nothing, and a good pack already playing survives a bad
// replacement.
func TestAvatarPackCorrupt(t *testing.T) {
	root := t.TempDir()
	old := avatarPacksDir
	avatarPacksDir = root
	t.Cleanup(func() { avatarPacksDir = old })

	dir := filepath.Join(root, "working")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pack.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAvatarPack(dir, turnAvatarDiscSize); err == nil {
		t.Error("corrupt pack.json: loaded without an error")
	}
	working := avatarPlayer{variant: "working", size: turnAvatarDiscSize}
	working.load(dir, packMod(t, dir))
	if f, _ := working.frame(time.UnixMilli(0)); f != nil {
		t.Error("corrupt pack.json: the player has a frame")
	}

	// pack.json naming a frame that is not there.
	writePack(t, dir, 12, []color.RGBA{{200, 40, 40, 255}, {40, 200, 40, 255}})
	info := `{"variant":"working","fps":12,"frames":3,"size":64}`
	if err := os.WriteFile(filepath.Join(dir, "pack.json"), []byte(info), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAvatarPack(dir, turnAvatarDiscSize); err == nil {
		t.Error("a missing frame: loaded without an error")
	}

	// A good pack, then a bad replacement: the good one keeps playing.
	writePack(t, dir, 12, []color.RGBA{{200, 40, 40, 255}})
	working.load(dir, packMod(t, dir))
	good := working.pack
	if good == nil {
		t.Fatal("a good pack: the player has nothing")
	}
	if err := os.WriteFile(filepath.Join(dir, "pack.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(filepath.Join(dir, "pack.json"), later, later); err != nil {
		t.Fatal(err)
	}
	working.load(dir, packMod(t, dir))
	if working.pack != good {
		t.Error("bad replacement: the good pack was dropped")
	}
}

func absDiffInt(a, b int) int {
	if a < b {
		return b - a
	}
	return a - b
}

// The packs on the faces: a turn thinks with the working animation and rests with the idle
// one, the clock idles and asks for the pack's pace, and an alert pill takes the clock's
// band back.
func TestAvatarAnimFaces(t *testing.T) {
	root := t.TempDir()
	old := avatarPacksDir
	avatarPacksDir = root
	t.Cleanup(func() { avatarPacksDir = old })

	cyan := color.RGBA{40, 200, 220, 255}
	purple := color.RGBA{150, 60, 200, 255}
	idleDir := filepath.Join(root, "idle")
	workDir := filepath.Join(root, "working")
	writePack(t, idleDir, 10, []color.RGBA{cyan, cyan})
	writePack(t, workDir, 10, []color.RGBA{purple, purple})

	dst := image.NewRGBA(image.Rect(0, 0, side, side))
	r := newRoundRenderer(dst)
	r.animIdle.load(idleDir, packMod(t, idleDir))
	r.animWorking.load(workDir, packMod(t, workDir))
	r.animIdleClock.load(idleDir, packMod(t, idleDir))
	now := time.UnixMilli(0)
	turnCenter := func() color.RGBA {
		return dst.RGBAAt(center, turnAvatarDiscTop+turnAvatarDiscSize/2)
	}
	clockCenter := func() color.RGBA {
		return dst.RGBAAt(center, clockAvatarDiscTop+clockAvatarDiscSize/2)
	}
	near := func(got, want color.RGBA) bool {
		return absDiffInt(int(got.R), int(want.R)) <= 30 && absDiffInt(int(got.G), int(want.G)) <= 30 &&
			absDiffInt(int(got.B), int(want.B)) <= 30
	}

	r.draw(roundScene{now: now, phase: "thinking"})
	if got := turnCenter(); !near(got, purple) {
		t.Errorf("thinking turn: disc center got %v, want the working pack's purple", got)
	}
	r.draw(roundScene{now: now, phase: "listening"})
	if got := turnCenter(); !near(got, cyan) {
		t.Errorf("listening turn: disc center got %v, want the idle pack's cyan", got)
	}

	r.draw(roundScene{now: now, phase: "idle"})
	if got := clockCenter(); !near(got, cyan) {
		t.Errorf("clock: disc center got %v, want the idle pack's cyan", got)
	}
	if r.clockAnimWait != 100*time.Millisecond {
		t.Errorf("clock: redraw pace got %v, want the pack's 100ms", r.clockAnimWait)
	}

	alertScene := roundScene{now: now, phase: "idle"}
	alertScene.alerts.Here = []home.Alert{{Event: "Wind Advisory", Color: color.RGBA{200, 160, 40, 255}}}
	r.draw(alertScene)
	if got := clockCenter(); near(got, cyan) {
		t.Errorf("clock with an alert: disc center got %v, the avatar kept the pill's band", got)
	}
	if r.clockAnimWait != 0 {
		t.Errorf("clock with an alert: redraw pace got %v, want the clock's own", r.clockAnimWait)
	}
}
