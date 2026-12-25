//go:build spot

package display

import (
	"bytes"
	"context"
	"image"
	"image/color"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/feature/voice"
	"github.com/HuskerMinion/techo5/echod/internal/lib/safe"
)

// Pictures in an answer (feature/voice's images.go): an answer can carry pictures —
// a find's photograph, written into its words as a markdown image — and while such an
// answer is spoken, the conversation's face is the pictures': each stands filling the
// face inside the rim while its part of the answer is said, its words in a band at its
// foot. The pictures are fetched in the background from the moment the answer
// arrives; until they are in, and if none come, the face is the conversation's own,
// exactly as it was before answers could carry pictures.
//
// The pictures keep their own clock (replyImageProgress): it starts when the first
// of them could stand on the face — the fetching done — not when the speaking
// started, and the speaking time the estimate had left at that moment is what they
// share between them, picture i of n standing for the i-th nth of it. The wait for
// the pictures to arrive is not time any of them was seen for: on a slow fetching
// the speaking's own progress (text_flow_spot.go's speechProgress) had already run
// well on before the first picture stood, and it was gone again almost at once. And
// however far that clock has run, a picture once up keeps the face for a minimum
// standing time (replyImageMinStand) before a later one may take it; the last,
// once reached, stands until the speaking is over.

const (
	// replyImageBytes is the largest picture fetched, apiece: a product photograph,
	// not a poster.
	replyImageBytes = 2 << 20

	// replyImageDisc is a picture's disc across: the face inside the rim (rimIn
	// either way from the middle), so the ring that says listening or replying
	// stands round it untouched. replyImageTop is where its top stands.
	replyImageDisc = 444
	replyImageTop  = (side - replyImageDisc) / 2

	// replyCaptionBase is the last line's baseline of a picture's words, over the
	// picture's lower part and clear of the Call button at the face's foot.
	replyCaptionBase = 360

	// replyImageMinStand is a picture's shortest time on the face once it stands:
	// the pictures' clock may ask for a later one sooner — the estimate running
	// fast, the fetching slow — but a picture is not taken down before it has
	// been seen.
	replyImageMinStand = 3 * time.Second
)

// replyImageSet is one answer's pictures as discs, in their order, with the words
// that go with each. A picture that would not come is simply not in it.
type replyImageSet struct {
	reply string // the answer they belong to, as the screen holds it
	pics  []*image.RGBA
	caps  []string // parallel to pics; "" where the answer said nothing of its own for it
}

// replyImageIndex is which of n pictures a speaking stands on at progress p: the
// p-th share of them, and the last from p = 1 on.
func replyImageIndex(p float64, n int) int {
	if n <= 0 {
		return -1
	}
	if p <= 0 {
		return 0
	}
	if p >= 1 {
		return n - 1
	}
	return int(p * float64(n))
}

// replyImageProgress is how far the pictures' own clock has run, as a fraction:
// it starts at anchor — when the first picture could stand on the face — and the
// share it divides is the speaking time the estimate had left at that moment, so
// the pictures between them fill the speaking that remains rather than time
// already gone while they were fetched. An anchor before the speaking started
// counts from the speaking's start; one past the estimate's end leaves nothing,
// and the clock stands spent.
func replyImageProgress(reply string, replyAt, anchor, now time.Time) float64 {
	est := estSpeechDuration(reply)
	if est <= 0 {
		return 1
	}
	if anchor.Before(replyAt) {
		anchor = replyAt
	}
	left := est - anchor.Sub(replyAt)
	if left <= 0 {
		return 1
	}
	p := float64(now.Sub(anchor)) / float64(left)
	if p < 0 {
		return 0
	}
	return min(p, 1)
}

// replyImageStand is which of the current answer's pictures stands now: the one
// the pictures' clock asks for (want), held to each picture's minimum standing
// time — a picture that has only just taken the face keeps it for
// replyImageMinStand before a later one may take it, however far the clock has
// run in the meantime. It never goes back to an earlier picture. Called with the
// scene's making, not with the lock held; it takes the lock itself.
func (d *Display) replyImageStand(want int, now time.Time) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if want > d.replyPicIdx && now.Sub(d.replyPicSince) >= replyImageMinStand {
		d.replyPicIdx = want
		d.replyPicSince = now
	}
	return d.replyPicIdx
}

// replySpokenPrefix is the part of an answer the speaking has reached at progress p,
// by its runes: the caption for a picture whose own words are empty, so its band says
// what is being said under it rather than nothing.
func replySpokenPrefix(reply string, p float64) string {
	runes := []rune(reply)
	if p <= 0 || len(runes) == 0 {
		return ""
	}
	n := min(int(p*float64(len(runes))), len(runes))
	if n <= 0 {
		return ""
	}
	return string(runes[:n])
}

// noteReplyImages is the screen hearing of an answer's pictures: a new answer
// carrying some starts their fetching, and a state carrying none puts away whatever
// a last answer fetched. Called from changed, with the screen's lock held; the
// fetching itself runs on its own goroutine and installs what it got only if the
// answer it belongs to is still the one being awaited.
func (d *Display) noteReplyImages(s voice.State) {
	if len(s.Images) == 0 {
		d.replyPics, d.replyPicsKey, d.replyPicsURLs = nil, "", nil
		d.replyPicsAt, d.replyPicIdx, d.replyPicSince = time.Time{}, 0, time.Time{}
		return
	}
	if s.Reply == "" || (d.replyPicsKey == s.Reply && slices.Equal(d.replyPicsURLs, s.Images)) {
		return // this answer's fetching is already under way, or done
	}
	d.replyPics, d.replyPicsKey, d.replyPicsURLs = nil, s.Reply, s.Images
	urls, captions, key := s.Images, s.Captions, s.Reply
	safe.Go("reply pictures", func() {
		set := fetchReplyImages(context.Background(), urls, captions)
		if set == nil {
			return
		}
		set.reply = key
		d.mu.Lock()
		if d.replyPicsKey == key {
			// The pictures' clock starts now, with the first of them ready to
			// stand, and the first stands from now (replyImageProgress,
			// replyImageStand).
			d.replyPics = set
			d.replyPicsAt = time.Now()
			d.replyPicIdx, d.replyPicSince = 0, d.replyPicsAt
		}
		d.mu.Unlock()
		d.wake()
	})
}

// replyImageClient bounds a picture's fetching: one slow shop must not hold an
// answer's pictures past the answer.
var replyImageClient = &http.Client{Timeout: 10 * time.Second}

// fetchReplyImages gets an answer's pictures, all at once in parallel, and makes
// each that came into a disc of the face's size. One that will not come, or will not
// decode, is left out — its words go with it — and the rest stand in their order.
// None coming at all returns nil, and the answer is shown in words as it would have
// been anyway.
func fetchReplyImages(ctx context.Context, urls, captions []string) *replyImageSet {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	srcs := make([]image.Image, len(urls))
	var wg sync.WaitGroup
	for i, u := range urls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			srcs[i] = fetchOneReplyImage(ctx, u)
		}()
	}
	wg.Wait()
	set := &replyImageSet{}
	for i, src := range srcs {
		if src == nil {
			continue
		}
		caption := ""
		if i < len(captions) {
			caption = captions[i]
		}
		set.pics = append(set.pics, avatarDiscFrom(src, replyImageDisc))
		set.caps = append(set.caps, caption)
	}
	if len(set.pics) == 0 {
		return nil
	}
	return set
}

// fetchOneReplyImage is one picture, or nil: an answer's picture is a photograph from
// a shop, bounded in bytes and in size, and anything else — a refusal, a page of
// HTML, a picture too big to be worth the face's making — is no picture.
func fetchOneReplyImage(ctx context.Context, url string) image.Image {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil
	}
	resp, err := replyImageClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, replyImageBytes+1))
	if err != nil || len(b) > replyImageBytes {
		return nil
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil || cfg.Width > 2048 || cfg.Height > 2048 {
		return nil
	}
	img, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil
	}
	return img
}

// replyImageFace is a conversation whose answer carries pictures: the picture the
// speaking has reached fills the face, and its words stand in a band at its foot.
// The Call button is the conversation's own business and stands over it as usual
// (conversation, in render_spot.go).
func (r *roundRenderer) replyImageFace(s roundScene) {
	r.drawAvatarDisc(s.replyPic, replyImageDisc, replyImageTop)
	if s.replyCaption != "" {
		r.replyCaptionBand(s.replyCaption)
	}
}

// replyCaptionBand is a picture's words on a dark wash across its lower part, the
// newest at the foot: the call caption's shape (muse_call_spot.go), at a base that
// clears the Call button standing at the face's foot.
func (r *roundRenderer) replyCaptionBand(text string) {
	lines := r.wrapFlowFixed(r.body, text, museCaptionW)
	if len(lines) > museCaptionLines {
		lines = lines[len(lines)-museCaptionLines:]
	}
	lineH := flowLineH(r.body)
	base := replyCaptionBase - (len(lines)-1)*lineH
	band := image.Rect(center-196, base-32, center+196, replyCaptionBase+16)
	r.wash(band, 20, color.RGBA{0, 0, 0, 150})
	for i, line := range lines {
		r.centered(r.body, line, base+i*lineH, colText)
	}
}
