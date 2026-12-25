//go:build spot

package display

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The picture a speaking stands on is its share of them: the first at the start, the
// last from the end on, and none when there are none.
func TestReplyImageIndex(t *testing.T) {
	for _, c := range []struct {
		p    float64
		n    int
		want int
	}{
		{0, 3, 0}, {0.33, 3, 0}, {0.34, 3, 1}, {0.5, 3, 1}, {0.99, 3, 2},
		{1, 3, 2}, {0.5, 1, 0}, {0.5, 0, -1}, {-1, 3, 0}, {2, 3, 2},
	} {
		if got := replyImageIndex(c.p, c.n); got != c.want {
			t.Errorf("replyImageIndex(%v, %d) = %d, want %d", c.p, c.n, got, c.want)
		}
	}
}

// The spoken prefix grows with the speaking, by runes, and is whole at the end.
func TestReplySpokenPrefix(t *testing.T) {
	reply := "あいうえおかきくけこ"
	if got := replySpokenPrefix(reply, 0); got != "" {
		t.Errorf("at the start, %q", got)
	}
	if got := replySpokenPrefix(reply, 0.5); got != "あいうえお" {
		t.Errorf("halfway, %q", got)
	}
	if got := replySpokenPrefix(reply, 1); got != reply {
		t.Errorf("at the end, %q", got)
	}
	if got := replySpokenPrefix("", 0.5); got != "" {
		t.Errorf("of nothing, %q", got)
	}
}

// The pictures' clock starts when the first of them could stand, and divides the
// speaking time the estimate had left then — not the speaking from its start. A
// reply of 55 Japanese runes is estimated at ten seconds (55 at 5.5 a second).
func TestReplyImageProgressAnchored(t *testing.T) {
	reply := strings.Repeat("あ", 55)
	t0 := time.Date(2026, 12, 25, 17, 0, 0, 0, time.Local)
	for _, c := range []struct {
		name   string
		anchor time.Time
		now    time.Time
		want   float64
	}{
		{"ready at once, halfway", t0, t0.Add(5 * time.Second), 0.5},
		{"ready at once, at the start", t0, t0, 0},
		{"six seconds fetching, just ready", t0.Add(6 * time.Second), t0.Add(6 * time.Second), 0},
		{"six seconds fetching, a quarter on", t0.Add(6 * time.Second), t0.Add(7 * time.Second), 0.25},
		{"six seconds fetching, the rest gone", t0.Add(6 * time.Second), t0.Add(10 * time.Second), 1},
		{"ready before the speaking", t0.Add(-5 * time.Second), t0.Add(5 * time.Second), 0.5},
		{"fetching outlasted the estimate", t0.Add(12 * time.Second), t0.Add(12 * time.Second), 1},
		{"not yet ready", t0.Add(6 * time.Second), t0.Add(3 * time.Second), 0},
	} {
		if got := replyImageProgress(reply, t0, c.anchor, c.now); got != c.want {
			t.Errorf("%s: replyImageProgress = %v, want %v", c.name, got, c.want)
		}
	}
}

// A picture once up keeps the face for its minimum standing time, however far the
// pictures' clock has run, and the standing never goes back to an earlier one.
func TestReplyImageStandKeepsMinimum(t *testing.T) {
	t0 := time.Date(2026, 12, 25, 17, 0, 0, 0, time.Local)
	d := &Display{replyPicIdx: 0, replyPicSince: t0}
	if got := d.replyImageStand(1, t0.Add(time.Second)); got != 0 {
		t.Errorf("a second in, the first was taken down: %d", got)
	}
	if got := d.replyImageStand(1, t0.Add(replyImageMinStand-time.Millisecond)); got != 0 {
		t.Errorf("just short of the minimum, the first was taken down: %d", got)
	}
	if got := d.replyImageStand(1, t0.Add(replyImageMinStand)); got != 1 {
		t.Errorf("at the minimum, the second did not stand: %d", got)
	}
	if got := d.replyImageStand(0, t0.Add(time.Minute)); got != 1 {
		t.Errorf("the standing went back: %d", got)
	}
	if got := d.replyImageStand(1, t0.Add(2*time.Minute)); got != 1 {
		t.Errorf("the last did not stay: %d", got)
	}
}

// The slow fetching the owner met — the pictures arriving after the estimate had
// run out, two of them for a short answer — worked through the way the scene works
// it: the first picture still stands its minimum once it stands at all, and the
// last is reached while the speaking goes on.
func TestReplyImageSlowFetchStillShowsFirst(t *testing.T) {
	reply := strings.Repeat("あ", 55) // ten seconds by the estimate
	t0 := time.Date(2026, 12, 25, 17, 0, 0, 0, time.Local)
	anchor := t0.Add(11 * time.Second) // the fetching outlasted the estimate
	d := &Display{replyPicIdx: 0, replyPicSince: anchor}
	stand := func(now time.Time) int {
		p := replyImageProgress(reply, t0, anchor, now)
		return d.replyImageStand(replyImageIndex(p, 2), now)
	}
	if got := stand(anchor.Add(time.Second)); got != 0 {
		t.Errorf("a second after the pictures stood ready, showing %d, want the first", got)
	}
	if got := stand(anchor.Add(replyImageMinStand)); got != 1 {
		t.Errorf("after the first's minimum, showing %d, want the last", got)
	}
}

// serveImage is a test server answering path with what serve makes of it.
func serveImage(t *testing.T, serve func(w http.ResponseWriter)) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serve(w) }))
	t.Cleanup(srv.Close)
	return srv.URL
}

func solidPNGReply(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 120, 90))
	for y := 0; y < 90; y++ {
		for x := 0; x < 120; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func solidJPEG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 120, 90))
	for y := 0; y < 90; y++ {
		for x := 0; x < 120; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// The fetching takes what comes — a PNG and a JPEG — in their order with their words,
// and leaves out what does not: a refusal, and a page that is no picture. The words
// of a picture left out go with it.
func TestFetchReplyImages(t *testing.T) {
	red := serveImage(t, func(w http.ResponseWriter) { _, _ = w.Write(solidPNGReply(t, color.RGBA{200, 30, 30, 255})) })
	blue := serveImage(t, func(w http.ResponseWriter) { _, _ = w.Write(solidJPEG(t, color.RGBA{30, 30, 200, 255})) })
	refused := serveImage(t, func(w http.ResponseWriter) { w.WriteHeader(http.StatusNotFound) })
	page := serveImage(t, func(w http.ResponseWriter) { _, _ = w.Write([]byte("<html>not a picture</html>")) })

	set := fetchReplyImages(context.Background(),
		[]string{red, refused, blue, page},
		[]string{"赤いもの", "ないもの", "青いもの", "ページ"})
	if set == nil {
		t.Fatal("no pictures were fetched")
	}
	if len(set.pics) != 2 {
		t.Fatalf("%d pictures, want 2", len(set.pics))
	}
	if len(set.caps) != 2 || set.caps[0] != "赤いもの" || set.caps[1] != "青いもの" {
		t.Errorf("captions %v, want the two that came, in order", set.caps)
	}
	if got := set.pics[0].RGBAAt(center, replyImageDisc/2); got.R < 150 || got.B > 100 {
		t.Errorf("the first picture's middle is %v, want the red one", got)
	}
	if got := set.pics[1].RGBAAt(center, replyImageDisc/2); got.B < 150 || got.R > 100 {
		t.Errorf("the second picture's middle is %v, want the blue one", got)
	}
}

// Nothing coming at all is no set: the answer is shown in words, as it would have
// been anyway.
func TestFetchReplyImagesAllFail(t *testing.T) {
	refused := serveImage(t, func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) })
	if set := fetchReplyImages(context.Background(), []string{refused}, []string{"ないもの"}); set != nil {
		t.Errorf("a set of %d pictures from a refusal", len(set.pics))
	}
}

// A conversation with a picture standing draws it over the face, its words in the
// band at its foot.
func TestReplyImageFaceDraws(t *testing.T) {
	disc := avatarDiscFrom(previewAvatar(), replyImageDisc)
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	r := newRoundRenderer(img)
	r.draw(roundScene{now: time.Now(), phase: "replying", reply: "まずはこちら。本好きの下剋上ふぁんぶっくです。",
		replyPic: disc, replyCaption: "まずはこちら。本好きの下剋上ふぁんぶっくです。", museOnline: true})
	// What stands on the face is the picture itself: the face's pixel at a place is
	// the disc's pixel at the same place, set down at the disc's offset.
	if got, want := img.RGBAAt(center, 120), disc.RGBAAt(center-replyImageTop, 120-replyImageTop); got != want {
		t.Errorf("the face at the picture's height is %v, want the picture's %v there", got, want)
	}
}
