package voice

import (
	"regexp"
	"strings"

	"github.com/HuskerMinion/techo5/echod/internal/lib/muse"
	"github.com/HuskerMinion/techo5/echod/internal/lib/speech"
)

// Pictures in an answer. A model answering a question like "what would make a good
// present for her" says what it found in words, and the pictures ride with the answer
// as markdown images — ![](url), with whatever alt it likes. The words are what is
// spoken and what the screen's words are; the pictures are for the screen alone
// (feature/display fetches them and stands each up while its part of the answer is
// being said). So the marks are taken out here, before the answer is either spoken or
// shown, and carried with it as data (State.Images). A reply with no pictures in it
// comes through untouched, word for word.
//
// Where the marks ride matters, because the voice is not the device's to edit: an
// answer asked for in Muse's voice is said by the service, from the message's own
// words, markdown and all — taking the marks out here cannot stop them being read
// aloud out of a message that also carries words. So the protocol (planAnswer) is
// that pictures ride in a message of their own, carrying nothing but marks: such a
// message is never spoken at all, and the spoken message carries none. A mark that
// does land in a spoken message is still taken out of what the screen shows and of
// what the device's own voices would say — but the service's reading of it is the
// writer's doing, and no device-side tidying can call it back.

// maxReplyImages is the most pictures one answer stands up: a shelf of finds, not a
// slideshow.
const maxReplyImages = 6

// replyImageMark is one picture written into an answer: a markdown image with an
// http(s) address. Anything else that merely looks similar — a link, an address in
// another scheme — is the answer's own business and stays in its words.
var replyImageMark = regexp.MustCompile(`!\[([^\]]*)\]\((https?://[^)\s]+)\)`)

// splitReplyImages takes the pictures out of a reply: the words that remain, the
// pictures' addresses in the order they were written, the words that go with each —
// what is said from one mark to the next, the opening words folded into the first
// picture's, since they are said while it stands — and each picture's alt words, as
// written. Marks past the cap are still taken out of the words; only their pictures
// are not kept.
func splitReplyImages(text string) (clean string, images []string, captions []string, alts []string) {
	marks := replyImageMark.FindAllStringSubmatchIndex(text, -1)
	if len(marks) == 0 {
		return text, nil, nil, nil
	}
	parts := make([]string, 0, len(marks)+1)
	prev := 0
	for _, m := range marks {
		parts = append(parts, text[prev:m[0]])
		prev = m[1]
		if len(images) < maxReplyImages {
			images = append(images, text[m[4]:m[5]])
			alts = append(alts, text[m[2]:m[3]])
		}
	}
	parts = append(parts, text[prev:])

	captions = make([]string, len(images))
	for i := range images {
		caption := tidyWords(parts[i+1])
		if i == 0 {
			caption = tidyWords(parts[0] + " " + caption)
		}
		captions[i] = caption
	}
	return tidyWords(strings.Join(parts, " ")), images, captions, alts
}

// answerPlan is a turn's answer sorted into what is said and what is only shown: the
// words to speak and show, the messages whose sound says them, and the pictures to
// stand up while they are said, each with its caption.
type answerPlan struct {
	text     string
	ids      []string
	images   []string
	captions []string
}

func (p *answerPlan) addImage(url, caption string) {
	if len(p.images) >= maxReplyImages {
		return
	}
	p.images = append(p.images, url)
	p.captions = append(p.captions, caption)
}

// planAnswer sorts a turn's messages into the plan. The protocol it serves: the
// spoken answer rides in messages of words alone, and the pictures ride in a message
// of their own whose whole body is image marks — such a message is a directive, and
// is never spoken: no sound is fetched for it, and its pictures join the turn's,
// captioned by their alt words, in the order they were written. The directive may
// come before the words or after them; the pictures are the turn's either way, and
// the speaking of the words drives their standing (feature/display, by the words'
// own length, which is all the service reads aloud now).
//
// A mark inside a spoken message — the writer mixing the two — is taken out of the
// shown words with its segment for a caption, as it always has been; the service
// will already have read it aloud, which is the writer's side of the protocol to
// keep. A link that names no messages (an older shape, a test's) is taken the way
// answers always were: one body of words, said under all its ids.
func planAnswer(text string, ids []string, messages []muse.ReplyMessage) answerPlan {
	if len(messages) == 0 {
		clean, images, captions, _ := splitReplyImages(speech.Spoken(text))
		plan := answerPlan{text: clean, ids: ids}
		for i, url := range images {
			plan.addImage(url, captions[i])
		}
		return plan
	}
	var plan answerPlan
	var spoken []string
	for _, msg := range messages {
		clean, images, captions, alts := splitReplyImages(speech.Spoken(msg.Text))
		switch {
		case len(images) > 0 && clean == "":
			// A message of pictures alone: a directive, not words. Its alt words
			// are its pictures' captions.
			for i, url := range images {
				plan.addImage(url, tidyWords(alts[i]))
			}
		case clean == "":
			// Nothing in it to say and nothing to show: no sound is fetched for it.
		default:
			spoken = append(spoken, clean)
			plan.ids = append(plan.ids, msg.ID)
			for i, url := range images {
				plan.addImage(url, captions[i])
			}
		}
	}
	plan.text = strings.Join(spoken, "\n\n")
	return plan
}

// tidyWords is words with their whitespace made plain: runs of it, newlines included,
// become one space, and the ends are trimmed. An answer with pictures in it is told as
// one flow once the marks are out, whatever paragraphs it was written in.
func tidyWords(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
