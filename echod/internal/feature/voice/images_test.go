package voice

import (
	"slices"
	"strings"
	"testing"

	"github.com/HuskerMinion/techo5/echod/internal/lib/muse"
)

// A reply with no pictures in it comes through word for word, and with none to show.
func TestSplitReplyImagesNone(t *testing.T) {
	text := "答えは42です。\n次の行もあります。[リンク](https://example.com) は画像ではありません。"
	clean, images, captions, _ := splitReplyImages(text)
	if clean != text {
		t.Errorf("cleaned %q, want the text untouched", clean)
	}
	if images != nil || captions != nil {
		t.Errorf("images %v, captions %v, want none", images, captions)
	}
}

// Pictures come out in the order they were written, their alt words go with them, the
// opening words fold into the first picture's, and the marks are gone from the words
// that remain — nothing of them is left to be spoken or shown.
func TestSplitReplyImagesInOrder(t *testing.T) {
	text := "候補を2つ見つけました。![](https://shop.example/a.jpg) まずこちら。革のペンケースです。" +
		"![2つ目](https://shop.example/b.png) 次にこちら。ペンギンのハンカチです。"
	clean, images, captions, _ := splitReplyImages(text)
	if !slices.Equal(images, []string{"https://shop.example/a.jpg", "https://shop.example/b.png"}) {
		t.Fatalf("images %v", images)
	}
	if strings.Contains(clean, "![") || strings.Contains(clean, "shop.example") {
		t.Errorf("the marks are still in the words: %q", clean)
	}
	if !strings.Contains(clean, "候補を2つ見つけました。") || !strings.Contains(clean, "ペンギンのハンカチです。") {
		t.Errorf("words are missing from the clean text: %q", clean)
	}
	if len(captions) != 2 {
		t.Fatalf("captions %v", captions)
	}
	if !strings.Contains(captions[0], "候補を2つ見つけました。") || !strings.Contains(captions[0], "革のペンケースです。") {
		t.Errorf("the first caption is %q, want the opening and its own words", captions[0])
	}
	if captions[1] != "次にこちら。ペンギンのハンカチです。" {
		t.Errorf("the second caption is %q", captions[1])
	}
}

// Past the cap, a mark's picture is not kept, but the mark still comes out of the
// words: nothing unwritten is ever spoken.
func TestSplitReplyImagesPastTheCap(t *testing.T) {
	var b strings.Builder
	for i := 0; i < maxReplyImages+3; i++ {
		b.WriteString("![](https://shop.example/x.jpg) 説明です。")
	}
	clean, images, captions, _ := splitReplyImages(b.String())
	if len(images) != maxReplyImages || len(captions) != maxReplyImages {
		t.Errorf("kept %d images and %d captions, want %d of each", len(images), len(captions), maxReplyImages)
	}
	if strings.Contains(clean, "![") {
		t.Errorf("marks past the cap are still in the words: %q", clean)
	}
}

// An address in another scheme is no picture: the mark stays, as the answer's own
// business.
func TestSplitReplyImagesOtherSchemes(t *testing.T) {
	text := "![](ftp://example.com/a.jpg) と ![](data:image/png;base64,AAAA) です。"
	clean, images, _, _ := splitReplyImages(text)
	if images != nil {
		t.Errorf("images %v, want none", images)
	}
	if clean != text {
		t.Errorf("cleaned %q, want the text untouched", clean)
	}
}

// The pictures' alt words come back as written, in order: a directive message's
// captions are made of them.
func TestSplitReplyImagesAlts(t *testing.T) {
	_, images, _, alts := splitReplyImages("![本のタイトル](https://shop.example/a.jpg)![](https://shop.example/b.jpg)")
	if !slices.Equal(images, []string{"https://shop.example/a.jpg", "https://shop.example/b.jpg"}) {
		t.Fatalf("images %v", images)
	}
	if !slices.Equal(alts, []string{"本のタイトル", ""}) {
		t.Errorf("alts %v", alts)
	}
}

// The protocol's shape: the words in one message, the pictures in another that
// carries nothing else. The plan says the words under the first message's id alone,
// and the pictures are the turn's, captioned by their alt words — whichever of the
// two messages came first.
func TestPlanAnswerSpokenAndDirective(t *testing.T) {
	spoken := muse.ReplyMessage{ID: "s1", Text: "候補を2つ見つけました。どちらも本好きの下剋上の関連本です。"}
	directive := muse.ReplyMessage{ID: "d1", Text: "![本好きの下剋上 第一部](https://shop.example/a.jpg)\n![本好きの下剋上 第二部](https://shop.example/b.jpg)"}
	for name, messages := range map[string][]muse.ReplyMessage{
		"directive after":  {spoken, directive},
		"directive before": {directive, spoken},
	} {
		plan := planAnswer("", nil, messages)
		if plan.text != spoken.Text {
			t.Errorf("%s: text %q, want the spoken words alone", name, plan.text)
		}
		if !slices.Equal(plan.ids, []string{"s1"}) {
			t.Errorf("%s: ids %v, want only the spoken message's", name, plan.ids)
		}
		if !slices.Equal(plan.images, []string{"https://shop.example/a.jpg", "https://shop.example/b.jpg"}) {
			t.Errorf("%s: images %v", name, plan.images)
		}
		if !slices.Equal(plan.captions, []string{"本好きの下剋上 第一部", "本好きの下剋上 第二部"}) {
			t.Errorf("%s: captions %v, want the alt words", name, plan.captions)
		}
	}
}

// A directive with no alt words captions its pictures with nothing: the screen falls
// back to the words being said for the band, as it does for any empty caption.
func TestPlanAnswerDirectiveWithoutAlts(t *testing.T) {
	plan := planAnswer("", nil, []muse.ReplyMessage{
		{ID: "s1", Text: "こちらです。"},
		{ID: "d1", Text: "![](https://shop.example/a.jpg)"},
	})
	if !slices.Equal(plan.images, []string{"https://shop.example/a.jpg"}) || !slices.Equal(plan.captions, []string{""}) {
		t.Errorf("images %v, captions %v", plan.images, plan.captions)
	}
}

// A turn of pictures alone has nothing to say in it — and a message of whitespace
// alone is skipped the same way, its sound never fetched.
func TestPlanAnswerDirectiveOnly(t *testing.T) {
	plan := planAnswer("", nil, []muse.ReplyMessage{
		{ID: "d1", Text: "![タイトル](https://shop.example/a.jpg)"},
		{ID: "e1", Text: " "},
	})
	if plan.text != "" || len(plan.ids) != 0 {
		t.Errorf("text %q, ids %v, want nothing to say", plan.text, plan.ids)
	}
	if !slices.Equal(plan.images, []string{"https://shop.example/a.jpg"}) {
		t.Errorf("images %v", plan.images)
	}
}

// A mark mixed into the spoken message — the writer not keeping the protocol — is
// still taken out of the words with its segment for a caption, as it was before the
// protocol: the shown words are clean, even if the service's sound is not.
func TestPlanAnswerMarkInSpokenMessage(t *testing.T) {
	plan := planAnswer("", nil, []muse.ReplyMessage{
		{ID: "s1", Text: "まずこちら。![](https://shop.example/a.jpg) 革のペンケースです。"},
	})
	if strings.Contains(plan.text, "![") || strings.Contains(plan.text, "shop.example") {
		t.Errorf("the mark is still in the words: %q", plan.text)
	}
	if !slices.Equal(plan.ids, []string{"s1"}) || !slices.Equal(plan.images, []string{"https://shop.example/a.jpg"}) {
		t.Errorf("ids %v, images %v", plan.ids, plan.images)
	}
	if len(plan.captions) != 1 || !strings.Contains(plan.captions[0], "革のペンケースです。") {
		t.Errorf("captions %v, want the mark's segment", plan.captions)
	}
}

// No messages named — an older shape of answer, a test's link — is the answer as it
// always was: its words under all its ids, its pictures taken out where they stand.
func TestPlanAnswerWithoutMessages(t *testing.T) {
	plan := planAnswer("答えです。![](https://shop.example/a.jpg) 以上です。", []string{"m1"}, nil)
	if !slices.Equal(plan.ids, []string{"m1"}) {
		t.Errorf("ids %v", plan.ids)
	}
	if strings.Contains(plan.text, "![") || !slices.Equal(plan.images, []string{"https://shop.example/a.jpg"}) {
		t.Errorf("text %q, images %v", plan.text, plan.images)
	}
}
