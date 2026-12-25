//go:build spot

package display

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/feature/home"
	gadget "github.com/HuskerMinion/techo5/echod/internal/feature/muse"
	"github.com/HuskerMinion/techo5/echod/internal/feature/timer"
)

// The three faces of the layout work — the clock with the Muse large on it, a call up,
// and a long answer — drawn with a stand-in avatar, so the layout can be looked at off
// the device. The scenes always draw (a panic is a failure); with SPOT_PREVIEW_DIR set
// to a directory, each is also written there as a PNG. Kept because laying out a round
// face from numbers alone has been wrong before, in both directions.
func TestLayoutPreviews(t *testing.T) {
	dir := t.TempDir()
	still := filepath.Join(dir, "still.jpg")
	oldStill, oldPacks := avatarStillFile, avatarPacksDir
	avatarStillFile = still
	avatarPacksDir = filepath.Join(dir, "packs") // no packs: the still stands in for them
	t.Cleanup(func() { avatarStillFile, avatarPacksDir = oldStill, oldPacks })

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, previewAvatar(), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(still, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	at := time.Date(2026, 12, 25, 13, 45, 0, 0, time.Local)
	sky := home.Weather{Condition: "sunny", Temp: "22°"}
	reply := "アポロ計画はアメリカの有人宇宙飛行計画で、1969年から1972年にかけて人類初の月面着陸を果たしました。その後も多くの探査が行われています。計画全体では12人の宇宙飛行士が月面に降り立ち、数百キログラムの月の石を持ち帰りました。"
	giftReply := "候補を2つ見つけました。まずはこちら。本好きの下剋上ふぁんぶっくです。次にこちら。ペンギンのミニタオルです。"
	giftPic := avatarDiscFrom(previewAvatar(), replyImageDisc)
	scenes := map[string]roundScene{
		"clock-avatar": {now: at, phase: "idle", museOnline: true, weather: sky},
		"clock-avatar-timer": {now: at, phase: "idle", museOnline: true, weather: sky,
			timers: []timer.Countdown{{Name: "pasta", Left: 4*time.Minute + 32*time.Second, Total: 10 * time.Minute, Active: true}}},
		"call-speaking": {now: at, museCall: museCallView{up: true, phase: gadget.CallSpeaking,
			reply: "はい、わかりました。明日の天気は午前中は晴れますが、午後からは雲が広がる見込みです。出かけるなら午前中のほうがよさそうです。"}},
		"call-dialing": {now: at, museCall: museCallView{up: true, phase: gadget.CallDialing}},
		"answer-long-start": {now: at, phase: "lingering", heard: "アポロ計画について教えて", reply: reply,
			wordsAt: at, museOnline: true},
		"answer-long-scrolled": {now: at.Add(3 * flowStep), phase: "lingering",
			heard: "アポロ計画について教えて", reply: reply, wordsAt: at, museOnline: true},
		// Half a step into the scroll: the window stands part of a line up, the
		// glide caught mid-line rather than on a line boundary.
		"answer-long-midscroll": {now: at.Add(5 * flowStep / 2), phase: "lingering",
			heard: "アポロ計画について教えて", reply: reply, wordsAt: at, museOnline: true},
		// Halfway through the answer's estimated speech: the window follows the
		// voice, standing midway through the document while it is spoken.
		"answer-replying-mid": {now: at.Add(estSpeechDuration(reply) / 2), phase: "replying",
			heard: "アポロ計画について教えて", reply: reply, wordsAt: at, replyAt: at, museOnline: true},
		// The speech ended halfway through the answer (its wordsAt is the
		// handover) and a step of lingering has passed: the window stands a
		// line on from where the voice left it, not back at the top.
		"answer-lingering-continued": {now: at.Add(estSpeechDuration(reply)/2 + flowStep), phase: "lingering",
			heard: "アポロ計画について教えて", reply: reply, wordsAt: at.Add(estSpeechDuration(reply) / 2),
			replyAt: at, museOnline: true},
		// The speech showed the answer whole and the lingering is well on:
		// the tail stands, the scroll long settled.
		"answer-lingering-tail": {now: at.Add(estSpeechDuration(reply) + 3*time.Second), phase: "lingering",
			heard: "アポロ計画について教えて", reply: reply, wordsAt: at.Add(estSpeechDuration(reply)),
			replyAt: at, museOnline: true},
		// An answer carrying pictures, a third of the way through it: the first
		// find's picture fills the face, its words in the band at its foot, and
		// the Call button stands over it.
		"answer-images": {now: at.Add(estSpeechDuration(giftReply) / 3), phase: "replying",
			heard: "みかっちょへのプレゼント何がいいかな", reply: giftReply, wordsAt: at, replyAt: at,
			museOnline: true, replyPic: giftPic,
			replyCaption: "候補を2つ見つけました。まずはこちら。本好きの下剋上ふぁんぶっくです。"},
	}

	out := os.Getenv("SPOT_PREVIEW_DIR")
	if out != "" {
		if err := os.MkdirAll(out, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, s := range scenes {
		img := image.NewRGBA(image.Rect(0, 0, side, side))
		newRoundRenderer(img).draw(s)
		if out == "" {
			continue
		}
		f, err := os.Create(filepath.Join(out, name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, img); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
}

// previewAvatar is a stand-in for the Muse's picture: a penguin-ish figure on a plain
// ground, drawn with filled ellipses — enough shape and contrast to judge a disc's crop
// and size by, and to read words over.
func previewAvatar() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 512, 512))
	ellipse := func(cx, cy, rx, ry float64, c color.RGBA) {
		for y := 0; y < 512; y++ {
			for x := 0; x < 512; x++ {
				dx, dy := (float64(x)-cx)/rx, (float64(y)-cy)/ry
				if dx*dx+dy*dy <= 1 {
					img.SetRGBA(x, y, c)
				}
			}
		}
	}
	for y := 0; y < 512; y++ {
		for x := 0; x < 512; x++ {
			img.SetRGBA(x, y, color.RGBA{168, 196, 220, 255})
		}
	}
	dark := color.RGBA{38, 44, 58, 255}
	white := color.RGBA{245, 247, 250, 255}
	ellipse(256, 270, 150, 190, dark) // the body
	ellipse(256, 320, 95, 130, white) // the belly
	ellipse(218, 190, 26, 32, white)  // the eyes
	ellipse(294, 190, 26, 32, white)
	ellipse(218, 196, 12, 16, dark)
	ellipse(294, 196, 12, 16, dark)
	// The beak: a small orange triangle under the eyes.
	for y := 0; y < 512; y++ {
		for x := 0; x < 512; x++ {
			if y >= 224 && y <= 252 && math.Abs(float64(x)-256) <= float64(252-y)*0.9 {
				img.SetRGBA(x, y, color.RGBA{240, 140, 40, 255})
			}
		}
	}
	return img
}
