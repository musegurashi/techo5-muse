//go:build spot

package display

import (
	"image"
	"image/color"
	"image/draw"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/image/font"
)

// A turn's words — what was heard, and the answer — read as a document rather than as a few
// lines that stop: the paragraph above (render_spot.go) breaks on spaces and caps its lines,
// which leaves a Japanese sentence, having no spaces, as one line running off both edges of
// the circle, and a long answer cut off at an ellipsis. The words here are broken at
// characters when there is no space to break at, and a document longer than its window
// scrolls through it: held at the top, gliding a line at a reading pace, held at the
// end — and the time a finished turn's words stay up (answer_time.go) is stretched to
// let the scroll finish, by the same arithmetic (Display.answerLinger).

// flowLine is one line of a turn's words, with the face and color it is drawn in: a question
// and its answer flow as one document in two voices.
type flowLine struct {
	text string
	face font.Face
	col  color.Color
}

// flowLines tags wrapped text with a face and a color.
func flowLines(face font.Face, col color.Color, texts []string) []flowLine {
	out := make([]flowLine, len(texts))
	for i, t := range texts {
		out[i] = flowLine{text: t, face: face, col: col}
	}
	return out
}

// flowLineH is a line's height in its face, the paragraph's own measure.
func flowLineH(face font.Face) int { return face.Metrics().Height.Round() + 4 }

// takeFlowLine breaks the first line off s at width w: the longest prefix that fits, ended
// at a space when the line holds one past its middle — a space is where a reader would
// break — and otherwise at a character, which is the only break Japanese offers. The space
// a line breaks at is dropped, and so are any at the head of what is left.
func (r *roundRenderer) takeFlowLine(face font.Face, s string, w int) (string, string) {
	if s == "" || r.width(face, s) <= w {
		return s, ""
	}
	end := 0    // bytes of s that fit
	space := -1 // the byte index of the last space that fits, and its size in bytes
	spaceSize := 0
	for i, ch := range s {
		next := i + utf8.RuneLen(ch)
		if r.width(face, s[:next]) > w {
			if end == 0 {
				end = next // one character wider than the line still goes on it
			}
			break
		}
		end = next
		if ch == ' ' || ch == '　' {
			space, spaceSize = i, utf8.RuneLen(ch)
		}
	}
	// Break at the space when the line up to it is at least half the width: nearer the
	// start than that, the space is a worse break than the character at the edge.
	if space >= 0 && end < len(s) && r.width(face, s[:space]) >= w/2 {
		if line := strings.TrimRight(s[:space], " 　"); line != "" {
			return line, strings.TrimLeft(s[space+spaceSize:], " 　")
		}
	}
	return s[:end], strings.TrimLeft(s[end:], " 　")
}

// wrapFlowFixed breaks s into lines no wider than w, for a band of a fixed width (the call
// face's captions).
func (r *roundRenderer) wrapFlowFixed(face font.Face, s string, w int) []string {
	var lines []string
	for _, part := range strings.Split(s, "\n") {
		part = strings.TrimSpace(part)
		for part != "" {
			var line string
			line, part = r.takeFlowLine(face, part, w)
			if line == "" {
				break
			}
			lines = append(lines, line)
		}
	}
	return lines
}

// wrapFlow breaks s into lines standing one under another from firstBaseline: each line is
// no wider than the circle at its own height, and a line that would stand below bottom is
// given bottom's width, the narrowest it will ever be drawn at — lines only ever move up
// as the document scrolls, into a wider part of the circle, so a line wrapped for the
// bottom fits anywhere above it.
func (r *roundRenderer) wrapFlow(face font.Face, s string, firstBaseline, bottom int) []string {
	var lines []string
	lineH := flowLineH(face)
	baseline := firstBaseline
	for _, part := range strings.Split(s, "\n") {
		part = strings.TrimSpace(part)
		for part != "" {
			w := chord(min(baseline, bottom)-10) - 56
			var line string
			line, part = r.takeFlowLine(face, part, w)
			if line == "" {
				break
			}
			lines = append(lines, line)
			baseline += lineH
		}
	}
	return lines
}

// flowWindow is how many of lines stand between the baselines top and bottom.
func flowWindow(lines []flowLine, top, bottom int) int {
	y, n := top, 0
	for _, l := range lines {
		if y > bottom {
			break
		}
		n++
		y += flowLineH(l.face)
	}
	return n
}

// drawFlowPx draws lines shifted up by offsetPx pixels, centered, the first at baseline
// top and each under the one before: the shift runs under a line's own height as well as
// over whole lines, so a scrolling document glides rather than stepping a line at a
// time. The lines are drawn into a strip the height of the window — the first line's
// ascenders above its baseline to the last line's descenders below its — and the strip
// is laid over the face, so a line half scrolled off the top is cut at the window's
// edge instead of painting over what stands above it.
func (r *roundRenderer) drawFlowPx(lines []flowLine, offsetPx, top, bottom int) {
	if len(lines) == 0 {
		return
	}
	asc, desc := 0, 0
	for _, l := range lines {
		m := l.face.Metrics()
		asc = max(asc, m.Ascent.Round())
		desc = max(desc, m.Descent.Round())
	}
	bandTop := max(top-asc, 0)
	bandBot := min(bottom+desc, side)
	if bandBot <= bandTop {
		return
	}
	h := bandBot - bandTop
	if r.flowStrip == nil || r.flowStrip.Bounds().Dy() != h {
		r.flowStrip = image.NewRGBA(image.Rect(0, 0, side, h))
	} else {
		draw.Draw(r.flowStrip, r.flowStrip.Bounds(), image.Transparent, image.Point{}, draw.Src)
	}
	saved := r.paint.dst
	r.paint.dst = r.flowStrip
	y := top - offsetPx - bandTop
	for _, l := range lines {
		if y > h+desc {
			break
		}
		if y >= -desc {
			r.centered(l.face, l.text, y, l.col)
		}
		y += flowLineH(l.face)
	}
	r.paint.dst = saved
	draw.Draw(saved, image.Rect(0, bandTop, side, bandBot), r.flowStrip, image.Point{}, draw.Over)
}

// flowPx turns a scroll measured in lines — a fraction of a line counts — into the
// pixels of the lines it passes: lines are not all one height, a question's face being
// smaller than its answer's.
func flowPx(lines []flowLine, off float64) int {
	px := 0.0
	for i, l := range lines {
		rest := off - float64(i)
		if rest <= 0 {
			break
		}
		h := float64(flowLineH(l.face))
		if rest >= 1 {
			px += h
		} else {
			px += rest * h
		}
	}
	return int(px + 0.5)
}

// A document longer than its window scrolls: the first window stands to be read, then
// the lines glide up a line per step at a reading pace, and the last window stands as
// long again before the face lets the words go.
const (
	flowHoldStart = 1800 * time.Millisecond
	flowStep      = 1400 * time.Millisecond
	flowHoldEnd   = 1800 * time.Millisecond
)

// flowScrollLines is how far, in lines, a document of total lines in a window of window
// has scrolled after elapsed: nothing while the first window stands, then a steady
// glide of a line per step, and never past the last window. A fraction of a line is a
// document caught mid-glide.
func flowScrollLines(elapsed time.Duration, total, window int) float64 {
	maxOff := total - window
	if maxOff <= 0 || elapsed < flowHoldStart {
		return 0
	}
	return min(float64(elapsed-flowHoldStart)/float64(flowStep), float64(maxOff))
}

// flowScrollTime is how long a document of total lines in a window of window takes to
// scroll through, holds included: what a finished turn's words need on the face.
func flowScrollTime(total, window int) time.Duration {
	maxOff := total - window
	if maxOff <= 0 {
		return 0
	}
	return flowHoldStart + time.Duration(maxOff)*flowStep + flowHoldEnd
}

// estSpeechDuration guesses how long the voice takes to say a reply. The reply's words
// are all on the face before the voice is done with them — the text lands whole while
// the speech runs on — so the face follows the voice by this estimate, the true length
// of a streamed reply being the voice's own business and not published. Calibrated on
// the device: a 58-rune Japanese answer played for ten and a half seconds.
func estSpeechDuration(text string) time.Duration {
	runes := utf8.RuneCountInString(text)
	if runes == 0 {
		return 0
	}
	ascii := 0
	for _, ch := range text {
		if ch < 128 {
			ascii++
		}
	}
	rate := 5.5 // runes a second, Japanese as it is spoken
	if ascii*4 > runes*3 {
		rate = 13 // mostly Latin letters: they run faster
	}
	return time.Duration(max(float64(runes)/rate, 1.5) * float64(time.Second))
}

// speechProgress is how far through a reply's speaking a span of it stands, as
// a fraction of the speech's estimated length: the measure the replying words
// follow the voice by, and a lingering answer's scroll continues from.
func speechProgress(reply string, spokeFor time.Duration) float64 {
	est := estSpeechDuration(reply)
	if est <= 0 || spokeFor <= 0 {
		return 0
	}
	return min(float64(spokeFor)/float64(est), 1)
}

// flowRemainderTime is how long a lingering answer's scroll still needs from
// a base of base lines already followed while it was spoken: the lines left
// gliding at the reading pace, then the tail's hold. A document the speaking
// showed whole needs only the hold; one that fits its window needs nothing.
func flowRemainderTime(total, window int, base float64) time.Duration {
	maxOff := total - window
	if maxOff <= 0 {
		return 0
	}
	remain := float64(maxOff) - base
	if remain <= 0 {
		return flowHoldEnd
	}
	return time.Duration(remain*float64(flowStep)) + flowHoldEnd
}

// flowOffsetPx is how far, in pixels, a turn's words stand scrolled in their window,
// by the turn's phase. A question while Muse thinks scrolls through from the top
// on the words' own clock. One still being spoken follows the voice: the window
// advances with the speech's progress through its estimated length, so the words
// on the face are the words being said. A finished answer (lingering) does not
// start over: it continues from where the speaking left it — the tail standing
// when the voice showed it whole, the rest gliding on from there — because the
// words were already read as they were spoken, and a second scroll from the top
// says them twice to nobody. What is still arriving (listening) shows its last
// window, the newest words at the foot. While a scroll is still moving, the
// renderer says so, so the frame loop keeps the active pace for it.
func (r *roundRenderer) flowOffsetPx(s roundScene, lines []flowLine, window int) int {
	maxOff := len(lines) - window
	if maxOff <= 0 {
		return 0
	}
	switch s.phase {
	case "thinking":
		off := flowScrollLines(s.now.Sub(s.wordsAt), len(lines), window)
		if off < float64(maxOff) {
			r.wordsScrolling = true
		}
		return flowPx(lines, off)
	case "lingering":
		base := 0.0
		if !s.replyAt.IsZero() {
			base = speechProgress(s.reply, s.wordsAt.Sub(s.replyAt)) * float64(maxOff)
		}
		off := base + float64(s.now.Sub(s.wordsAt))/float64(flowStep)
		if off < float64(maxOff) {
			r.wordsScrolling = true
		}
		return flowPx(lines, min(off, float64(maxOff)))
	case "replying":
		start := s.replyAt
		if start.IsZero() {
			start = s.wordsAt
		}
		p := 1.0
		if est := estSpeechDuration(s.reply); est > 0 {
			p = min(max(float64(s.now.Sub(start))/float64(est), 0), 1)
		}
		if p < 1 {
			r.wordsScrolling = true
		}
		return flowPx(lines, p*float64(maxOff))
	default: // listening
		return flowPx(lines, float64(maxOff))
	}
}

// answerRemainTime is how long a finished turn's words still need on the face
// once their speaking is over, in the layout they will be drawn in — the
// conversation's, or the wave-and-bars turn's when the equalizer is on — with
// the Muse's picture up or not, and the conversation's Call button offered
// or not. spokeFor is how long the answer was spoken for: the scroll the
// speaking already covered is not owed again, so what is owed is the
// remainder from where it left the words (flowRemainderTime), which is what
// the lingering face will actually spend. Display.answerLinger stretches a
// finished turn's stay on the face to fit it, so the scroll is never cut
// short by the words going away.
func (r *roundRenderer) answerRemainTime(heard, reply string, avatar, callBtn, eq bool, spokeFor time.Duration) time.Duration {
	var lines []flowLine
	var top, bottom int
	if eq {
		lines, top, bottom = r.turnFlowLines(heard, reply, turnWordsTop)
	} else {
		top = conversationWordsTop(avatar)
		bottom = conversationWordsBottom(callBtn)
		lines = r.conversationFlowLines(heard, reply, top, bottom)
	}
	win := flowWindow(lines, top, bottom)
	base := speechProgress(reply, spokeFor) * float64(len(lines)-win)
	return flowRemainderTime(len(lines), win, base)
}
