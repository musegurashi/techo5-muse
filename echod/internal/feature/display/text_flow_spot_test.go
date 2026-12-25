//go:build spot

package display

import (
	"image"
	"strings"
	"testing"
	"time"
)

// A Japanese sentence has no spaces to break on: wrapped at a width, it breaks at
// characters, every line fits, and the lines between them hold the whole sentence —
// nothing dropped at the edges of the circle, as the word-wrapping paragraph dropped it.
func TestWrapFlowJapanese(t *testing.T) {
	r := newRoundRenderer(image.NewRGBA(image.Rect(0, 0, side, side)))
	s := "今日の天気は午前中は晴れますが、午後からは雲が広がって、夕方には雨が降り出す見込みです。傘を持って出かけたほうがよさそうです。"
	lines := r.wrapFlowFixed(r.body, s, 300)
	if len(lines) < 3 {
		t.Fatalf("a long sentence in %d lines, want it wrapped over several", len(lines))
	}
	for _, line := range lines {
		if w := r.width(r.body, line); w > 300 {
			t.Errorf("line %q is %d wide, over 300", line, w)
		}
	}
	if got := strings.Join(lines, ""); got != s {
		t.Errorf("the lines between them are not the sentence:\ngot  %q\nwant %q", got, s)
	}
}

// English breaks at its spaces where it can: no line ends mid-word while a space stood
// in its second half to break at.
func TestWrapFlowEnglishBreaksAtSpaces(t *testing.T) {
	r := newRoundRenderer(image.NewRGBA(image.Rect(0, 0, side, side)))
	s := "Tomorrow will be sunny with a high of seventy four and a low of fifty one, and the wind will pick up in the afternoon."
	lines := r.wrapFlowFixed(r.body, s, 300)
	if len(lines) < 3 {
		t.Fatalf("a long sentence in %d lines, want it wrapped over several", len(lines))
	}
	words := map[string]bool{}
	for _, w := range strings.Fields(s) {
		words[w] = true
	}
	for _, line := range lines {
		if w := r.width(r.body, line); w > 300 {
			t.Errorf("line %q is %d wide, over 300", line, w)
		}
		for _, w := range strings.Fields(line) {
			if !words[w] {
				t.Errorf("line %q holds %q, not a word of the sentence: it was split", line, w)
			}
		}
	}
}

// Wrapped for the circle, every line fits the chord at the height it will stand at:
// the check the paragraph could not make for a sentence with no spaces.
func TestWrapFlowFitsTheCircle(t *testing.T) {
	r := newRoundRenderer(image.NewRGBA(image.Rect(0, 0, side, side)))
	s := "アポロ計画はアメリカの有人宇宙飛行計画で、1969年から1972年にかけて人類初の月面着陸を果たしました。"
	top, bottom := conversationWordsTop(true), conversationWordsBottom(true)
	lines := r.conversationFlowLines("アポロ計画について教えて", s, top, bottom)
	if len(lines) < 4 {
		t.Fatalf("the exchange in %d lines, want the answer wrapped over several", len(lines))
	}
	y := top
	for _, l := range lines {
		if w := r.width(l.face, l.text); w > chord(min(y, bottom)-10)-56 {
			t.Errorf("line %q at %d is %d wide, over the circle there", l.text, y, w)
		}
		y += flowLineH(l.face)
	}
}

// The scroll: the first window stands for its hold, the lines glide up a line per
// step — half a step is half a line, the glide being in pixels, not in whole lines —
// the last window stands, and the time the whole takes is what a finished turn's
// words are given on the face.
func TestFlowScroll(t *testing.T) {
	const total, window = 10, 4 // six lines of scrolling
	if got := flowScrollLines(0, total, window); got != 0 {
		t.Errorf("at the start: offset %v, want 0", got)
	}
	if got := flowScrollLines(flowHoldStart-time.Millisecond, total, window); got != 0 {
		t.Errorf("in the first hold: offset %v, want 0", got)
	}
	if got := flowScrollLines(flowHoldStart, total, window); got != 0 {
		t.Errorf("as the hold ends: offset %v, want 0 (the glide starts from the top)", got)
	}
	if got := flowScrollLines(flowHoldStart+flowStep/2, total, window); got != 0.5 {
		t.Errorf("half a step on: offset %v, want 0.5 (a sub-line glide)", got)
	}
	if got := flowScrollLines(flowHoldStart+flowStep, total, window); got != 1 {
		t.Errorf("a step on: offset %v, want 1", got)
	}
	whole := flowScrollTime(total, window)
	if got := flowScrollLines(whole-flowHoldEnd, total, window); got != total-window {
		t.Errorf("as the scrolling ends: offset %v, want %d", got, total-window)
	}
	if got := flowScrollLines(whole+time.Minute, total, window); got != total-window {
		t.Errorf("long after: offset %v, want %d", got, total-window)
	}
	if got := flowScrollTime(window, window); got != 0 {
		t.Errorf("a document that fits takes %v to scroll, want 0", got)
	}
}

// flowPx measures a scroll in the pixels of the lines it passes, a fraction of a
// line counting for a fraction of that line's height: the tail of a document stands
// the sum of the lines before it up the face.
func TestFlowPx(t *testing.T) {
	r := newRoundRenderer(image.NewRGBA(image.Rect(0, 0, side, side)))
	lines := flowLines(r.body, colText, []string{"a", "b", "c", "d"})
	h := flowLineH(r.body)
	if got := flowPx(lines, 0); got != 0 {
		t.Errorf("no scroll: %d px, want 0", got)
	}
	if got := flowPx(lines, 2); got != 2*h {
		t.Errorf("two lines: %d px, want %d", got, 2*h)
	}
	if got := flowPx(lines, 2.5); got != 2*h+h/2 {
		t.Errorf("two and a half lines: %d px, want %d", got, 2*h+h/2)
	}
	if got := flowPx(lines, 4); got != 4*h {
		t.Errorf("the tail: %d px, want %d", got, 4*h)
	}
}

// While an answer is being spoken its words are all on the face already — the text
// lands whole, the speech runs on — so the window follows the voice's progress
// through the answer's estimated length, instead of standing at the tail until the
// speech ends and only then scrolling. (On the device the window did not move at
// all during playback, then scrolled in steps after it.)
func TestReplyingWordsFollowTheVoice(t *testing.T) {
	r := newRoundRenderer(image.NewRGBA(image.Rect(0, 0, side, side)))
	now := time.Now()
	reply := "アポロ計画はアメリカの有人宇宙飛行計画で、1969年から1972年にかけて人類初の月面着陸を果たしました。その後も多くの探査が行われています。計画全体では12人の宇宙飛行士が月面に降り立ち、数百キログラムの月の石を持ち帰りました。"
	top, bottom := conversationWordsTop(true), conversationWordsBottom(true)
	lines := r.conversationFlowLines("アポロ計画について教えて", reply, top, bottom)
	win := flowWindow(lines, top, bottom)
	maxOff := len(lines) - win
	if maxOff <= 0 {
		t.Fatalf("the answer fits its window: %d lines in %d", len(lines), win)
	}
	tail := flowPx(lines, float64(maxOff))
	est := estSpeechDuration(reply)
	if est <= 0 {
		t.Fatalf("no estimate for the answer's speech: %v", est)
	}
	scene := roundScene{now: now, phase: "replying", heard: "アポロ計画について教えて",
		reply: reply, wordsAt: now, replyAt: now}

	if got := r.flowOffsetPx(scene, lines, win); got != 0 {
		t.Errorf("as the speaking starts: %d px, want 0 (the first window)", got)
	}
	scene.now = now.Add(est / 2)
	mid := r.flowOffsetPx(scene, lines, win)
	if mid <= 0 || mid >= tail {
		t.Errorf("halfway through the speech: %d px, want between 0 and the tail %d", mid, tail)
	}
	if !r.wordsScrolling {
		t.Error("halfway through the speech the words are not following")
	}
	scene.now = now.Add(est + time.Second)
	if got := r.flowOffsetPx(scene, lines, win); got != tail {
		t.Errorf("as the speaking ends: %d px, want the tail %d", got, tail)
	}
}

// A lingering answer glides: midway through a step the window stands part of a line
// up, not on a whole line — the sub-line steps the strip drawing makes possible.
// (The answer here was never spoken — no replyAt — so its scroll starts from the
// top, and from the moment it lingers: there is no hold first, the words having
// already waited out the turn itself.)
func TestLingeringWordsGlide(t *testing.T) {
	r := newRoundRenderer(image.NewRGBA(image.Rect(0, 0, side, side)))
	now := time.Now()
	reply := "アポロ計画はアメリカの有人宇宙飛行計画で、1969年から1972年にかけて人類初の月面着陸を果たしました。その後も多くの探査が行われています。計画全体では12人の宇宙飛行士が月面に降り立ち、数百キログラムの月の石を持ち帰りました。"
	top, bottom := conversationWordsTop(true), conversationWordsBottom(true)
	lines := r.conversationFlowLines("アポロ計画について教えて", reply, top, bottom)
	win := flowWindow(lines, top, bottom)
	scene := roundScene{now: now.Add(flowStep / 2), phase: "lingering",
		heard: "アポロ計画について教えて", reply: reply, wordsAt: now}
	got := r.flowOffsetPx(scene, lines, win)
	half := flowPx(lines, 0.5)
	if got != half {
		t.Errorf("half a step into the scroll: %d px, want %d (half a line)", got, half)
	}
	if got <= 0 || got >= flowLineH(lines[0].face) {
		t.Errorf("half a step into the scroll: %d px, want a sub-line offset", got)
	}
}

// The replying-to-lingering handover: the finished answer's words do not start
// their scroll over. Where the speaking left them is where the lingering face
// picks them up — the same pixels across the change of phase — and from there
// the rest glides on at the reading pace. An answer the voice showed whole
// simply stands at its tail for its remaining time, saying nothing twice.
// (On the device, the words scrolled with the voice, then jumped back to the
// top as the speech ended and scrolled through again in silence.)
func TestLingeringContinuesFromTheSpeaking(t *testing.T) {
	r := newRoundRenderer(image.NewRGBA(image.Rect(0, 0, side, side)))
	now := time.Now()
	reply := "アポロ計画はアメリカの有人宇宙飛行計画で、1969年から1972年にかけて人類初の月面着陸を果たしました。その後も多くの探査が行われています。計画全体では12人の宇宙飛行士が月面に降り立ち、数百キログラムの月の石を持ち帰りました。最後のミッションは1972年のアポロ17号で、それ以来、人類は月より遠くへ行っていません。"
	top, bottom := conversationWordsTop(true), conversationWordsBottom(true)
	lines := r.conversationFlowLines("アポロ計画について教えて", reply, top, bottom)
	win := flowWindow(lines, top, bottom)
	maxOff := len(lines) - win
	if maxOff <= 1 {
		t.Fatalf("the answer barely scrolls: %d lines in a window of %d", len(lines), win)
	}
	est := estSpeechDuration(reply)
	tail := flowPx(lines, float64(maxOff))

	// Halfway through the speaking, the face stands halfway through the words.
	spoken := roundScene{now: now.Add(est / 2), phase: "replying",
		heard: "アポロ計画について教えて", reply: reply, wordsAt: now, replyAt: now}
	mid := r.flowOffsetPx(spoken, lines, win)
	if mid <= 0 || mid >= tail {
		t.Fatalf("halfway through the speech: %d px, want between 0 and the tail %d", mid, tail)
	}
	// The speech ends there. The lingering face opens on the same pixels.
	linger := roundScene{now: now.Add(est / 2), phase: "lingering",
		heard: "アポロ計画について教えて", reply: reply, wordsAt: now.Add(est / 2), replyAt: now}
	if got := r.flowOffsetPx(linger, lines, win); got != mid {
		t.Errorf("as the lingering opens: %d px, want the speaking's own %d (no jump back)", got, mid)
	}
	// And it glides on from there: a step later, a line further.
	linger.now = linger.wordsAt.Add(flowStep)
	want := flowPx(lines, speechProgress(reply, est/2)*float64(maxOff)+1)
	if got := r.flowOffsetPx(linger, lines, win); got != want {
		t.Errorf("a step into the lingering: %d px, want %d (a line on from the base)", got, want)
	}
	if !r.wordsScrolling {
		t.Error("the lingering scroll is not moving with lines still to go")
	}
	// In time it reaches the tail and stands there.
	linger.now = linger.wordsAt.Add(time.Duration(maxOff) * flowStep)
	if got := r.flowOffsetPx(linger, lines, win); got != tail {
		t.Errorf("read through: %d px, want the tail %d", got, tail)
	}

	// An answer spoken whole: the lingering face opens on the tail and never
	// moves again.
	done := roundScene{now: now.Add(est + 2*time.Second), phase: "replying",
		heard: "アポロ計画について教えて", reply: reply, wordsAt: now, replyAt: now}
	if got := r.flowOffsetPx(done, lines, win); got != tail {
		t.Fatalf("as the speaking ends: %d px, want the tail %d", got, tail)
	}
	rest := roundScene{now: now.Add(est + 5*time.Second), phase: "lingering",
		heard: "アポロ計画について教えて", reply: reply, wordsAt: now.Add(est + 2*time.Second), replyAt: now}
	r.wordsScrolling = false
	if got := r.flowOffsetPx(rest, lines, win); got != tail {
		t.Errorf("an answer shown whole, lingering: %d px, want the tail %d standing", got, tail)
	}
	if r.wordsScrolling {
		t.Error("an answer shown whole is scrolling again in its lingering")
	}
}

// The time a lingering answer is owed follows the same arithmetic: the whole
// remainder when nothing was spoken, only the tail's hold when the speaking
// showed it whole, and less than a from-the-top scroll by the first hold the
// words no longer wait out.
func TestAnswerRemainTime(t *testing.T) {
	r := newRoundRenderer(image.NewRGBA(image.Rect(0, 0, side, side)))
	reply := "アポロ計画はアメリカの有人宇宙飛行計画で、1969年から1972年にかけて人類初の月面着陸を果たしました。その後も多くの探査が行われています。計画全体では12人の宇宙飛行士が月面に降り立ち、数百キログラムの月の石を持ち帰りました。最後のミッションは1972年のアポロ17号で、それ以来、人類は月より遠くへ行っていません。"
	heard := "アポロ計画について教えて"
	top, bottom := conversationWordsTop(false), conversationWordsBottom(false)
	lines := r.conversationFlowLines(heard, reply, top, bottom)
	win := flowWindow(lines, top, bottom)
	maxOff := len(lines) - win
	if maxOff <= 0 {
		t.Fatalf("the answer fits its window: %d lines in %d", len(lines), win)
	}
	est := estSpeechDuration(reply)

	if got := r.answerRemainTime(heard, reply, false, false, false, 0); got != time.Duration(maxOff)*flowStep+flowHoldEnd {
		t.Errorf("nothing spoken: the remainder is %v, want %v (the glide and the tail's hold)", got, time.Duration(maxOff)*flowStep+flowHoldEnd)
	}
	if got := r.answerRemainTime(heard, reply, false, false, false, est+time.Second); got != flowHoldEnd {
		t.Errorf("spoken whole: the remainder is %v, want only the tail's hold %v", got, flowHoldEnd)
	}
	half := r.answerRemainTime(heard, reply, false, false, false, est/2)
	wantHalf := time.Duration((float64(maxOff)-speechProgress(reply, est/2)*float64(maxOff))*float64(flowStep)) + flowHoldEnd
	if half != wantHalf {
		t.Errorf("half spoken: the remainder is %v, want %v", half, wantHalf)
	}
}

// A long answer lingering scrolls, and the renderer says so while it is moving — and
// stops saying so once it has been read through, which is what answerLinger gives it.
func TestConversationScrollsAndSettles(t *testing.T) {
	r := newRoundRenderer(image.NewRGBA(image.Rect(0, 0, side, side)))
	now := time.Now()
	reply := "アポロ計画はアメリカの有人宇宙飛行計画で、1969年から1972年にかけて人類初の月面着陸を果たしました。その後も多くの探査が行われています。計画全体では12人の宇宙飛行士が月面に降り立ち、数百キログラムの月の石を持ち帰りました。最後のミッションは1972年のアポロ17号で、それ以来、人類は月より遠くへ行っていません。"
	scene := roundScene{now: now, phase: "lingering", heard: "アポロ計画について教えて", reply: reply, wordsAt: now}
	r.draw(scene)
	if !r.wordsScrolling {
		t.Error("a long answer just finished is not scrolling")
	}
	need := r.answerRemainTime(scene.heard, scene.reply, false, false, false, 0)
	if need <= 0 {
		t.Fatalf("the answer needs no time to scroll: %v", need)
	}
	scene.now = now.Add(need + time.Second)
	scene.wordsAt = scene.now.Add(-need - time.Second)
	r.draw(scene)
	if r.wordsScrolling {
		t.Error("an answer read through is still scrolling")
	}
}
