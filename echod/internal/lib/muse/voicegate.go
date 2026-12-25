package muse

import (
	"errors"
	"log/slog"
	"strings"
)

// Reply fencing, ported from linux/src/musegadget/voice_gate.py in Meta's Muse Gadget SDK
// (see the license note in voicecall.go). It decides what reply audio and words may still
// reach the hearer after an interruption — the caller's own speech, heard locally or by the
// server, or a suppression. The wire names no response on the plain audio delta, so the
// fencing cannot be done by the hearer from the events alone: it lives here, where the
// provider identities on continuous_audio_video.delta are still visible.
//
// The shape of it: an interruption marks every provider stream heard so far stale and
// fences the call. Stale audio is dropped, and so is unidentified audio while fenced. The
// reply to the caller's interrupting turn is admitted once the server takes that turn up:
// its audio is held until the turn is confirmed, then released. Words go with the audio of
// the providers first heard since their response began.
//
// Where this port departs from the reference, and why: the reference's tests model a tidy
// wire — the caller's speech named before the reply it answers, and the turn taken up
// before the reply begins. The real server, as the device's calls show it, is looser: a
// reply's sound can run ahead of its response's announcement, its caller's speech can be
// named only after the reply it answers has begun (the server endpoints the replayed words
// and answers them faster than it announces them), a turn can be taken up with no speech
// named before it at all, and a reply can begin with no turn taken up before it. Against
// that wire the tidy rules lost the first reply after every local barge-in whole — its
// streams condemned at first sight under a fence standing on no item, or held for a
// confirmation in a shape that never came — while its words went by on the screen. So a
// fence raised at this end (a local barge-in or a suppression, standing on no item) is
// satisfiable from what does arrive: a stream first heard under it waits rather than
// being condemned, a turn taken up under it is adopted when its item is one no speech has
// named, the caller's speech named late takes the fence's item up without condemning what
// ran ahead of the name, and a new response begun under it admits its reply. The cancelled
// response is fenced against throughout by the identity it was already heard under: its
// own streams stay stale, and its announcement again admits nothing. Under a fence the
// server's speech raised — standing on a caller's item — the reference's rules stand as
// they were.

const maxGateIDs = 128

type gateState int

const (
	gateStale gateState = iota
	gateWaiting
	gatePlaying
	gateContinuing
)

type gateVerdict int

const (
	verdictDrop gateVerdict = iota
	verdictHold
	verdictPlay
)

// gateIdentifier is the SDK's identifier(): a usable identity is a non-empty string of at
// most 128 bytes with no NUL in it. Anything else reads as no identity at all.
func gateIdentifier(s string) (string, bool) {
	if s == "" || len(s) > 128 || strings.ContainsRune(s, 0) {
		return "", false
	}
	return s, true
}

type replyGate struct {
	ids          map[string]gateState
	items        map[string]bool
	fenced       bool
	item         string // the caller item the fence stands on; "" is none
	confirmed    bool
	blocked      bool
	turnFresh    bool
	flushPlaying bool
	flushWaiting bool
	openResponse string // the response a cancel would name; "" is none
	cancelled    string // the response open when the fence fell; "" is none
	dead         bool   // streams first heard now belong to the cancelled response
	wordsFenced  bool
	wordsIDs     []string // providers first heard since the latest response began

	// log, when set, hears the gate's decisions as they are made: the next call
	// that loses a reply can be told from the log alone. plain is the last
	// verdict unidentified audio was given, so its line is written on a change
	// and not on every delta of it.
	log   *slog.Logger
	plain gateVerdict
}

// note records one of the gate's decisions, when it has a log to record in.
func (g *replyGate) note(msg string, args ...any) {
	if g.log != nil {
		g.log.Info(msg, args...)
	}
}

// verdictWord is a verdict as the log names it.
func verdictWord(v gateVerdict) string {
	switch v {
	case verdictHold:
		return "held"
	case verdictPlay:
		return "played"
	default:
		return "dropped"
	}
}

// stateWord is a stream's state as the log names it.
func stateWord(s gateState) string {
	switch s {
	case gateWaiting:
		return "waiting"
	case gatePlaying:
		return "playing"
	case gateContinuing:
		return "continuing"
	default:
		return "stale"
	}
}

func newReplyGate() *replyGate {
	return &replyGate{
		ids:   make(map[string]gateState),
		items: make(map[string]bool),
		plain: gateVerdict(-1),
	}
}

// interrupt fences the call on a caller item ("" for a local barge-in, which names none):
// everything heard so far is stale, and nothing unidentified plays until a new caller
// turn is confirmed. The response open as the fence falls is remembered as the cancelled
// one: its announcement again, under the fence, admits nothing.
func (g *replyGate) interrupt(item string) {
	g.fenced, g.wordsFenced = true, true
	for id := range g.ids {
		g.ids[id] = gateStale
	}
	g.item = item
	g.confirmed, g.blocked, g.turnFresh = false, false, false
	g.cancelled, g.openResponse = g.openResponse, ""
	g.dead = false
	g.flushPlaying, g.flushWaiting = true, true
	g.note("muse gate: fenced", "item", item, "cancelled", g.cancelled)
}

// holding is the fence standing on an unconfirmed caller turn: a reply to it may be on
// its way, but it has not been admitted.
func (g *replyGate) holding() bool {
	return g.fenced && g.item != "" && !g.blocked && !g.confirmed
}

func (g *replyGate) takeFlush() (playing, waiting bool) {
	playing, waiting = g.flushPlaying, g.flushWaiting
	g.flushPlaying, g.flushWaiting = false, false
	return playing, waiting
}

func (g *replyGate) has(states ...gateState) bool {
	for _, s := range g.ids {
		for _, want := range states {
			if s == want {
				return true
			}
		}
	}
	return false
}

func (g *replyGate) replace(from, to gateState) {
	for id, s := range g.ids {
		if s == from {
			g.ids[id] = to
		}
	}
}

// event feeds one wire event to the gate. Only the kinds that bear on fencing are read;
// the rest pass through. An error ends the call, as the reference client's raised errors
// do: an identity space run past its bound is a peer misbehaving, not a call to limp on.
func (g *replyGate) event(kind, itemID, submissionID, responseID string) error {
	switch kind {
	case "input_audio_buffer.speech_started":
		item, ok := gateIdentifier(itemID)
		if ok {
			if g.items[item] {
				return nil // a delayed or repeated start cannot select an older caller
			}
			if len(g.items) >= maxGateIDs {
				return errors.New("muse: too many caller input identities")
			}
			g.items[item] = true
		}
		if ok && g.fenced && g.item == "" && !g.blocked {
			// A fence raised at this end, named at last: the speech it was
			// waiting on is this one — on a half-duplex call the server cannot
			// have heard it over a reply, the microphone being gated while a
			// reply sounds and the words sent up only once the reply was
			// flushed from here. The fence takes the item up and leaves what
			// ran ahead of the name standing: the reply's streams keep the
			// state they earned, and no flush is asked for.
			g.item = item
			g.note("muse gate: fence took the caller's item", "item", item)
			return nil
		}
		g.interrupt(item)
	case "hatch.voice.turn_started":
		item, okItem := gateIdentifier(itemID)
		_, okSub := gateIdentifier(submissionID)
		if !okItem || !okSub {
			return nil
		}
		if g.item == "" {
			// No caller item stands on the fence — none named yet, on a fence
			// raised at this end, or no fence at all. A turn taken up now is
			// adopted when its item is one no speech has named: it cannot be
			// an older caller's, whose speech named theirs before their turn
			// was taken up. Adopting registers the item, so the speech that
			// names it, arriving after, is the repeat the rule above ignores.
			if g.blocked || g.items[item] {
				return nil
			}
			if len(g.items) >= maxGateIDs {
				return errors.New("muse: too many caller input identities")
			}
			g.items[item] = true
			g.item = item
			g.note("muse gate: turn adopted", "item", item)
		}
		if item != g.item {
			// The server took up a different caller turn than the one that fenced the
			// call: its reply is not the interrupting caller's, and nothing of it plays.
			g.flushWaiting = g.flushWaiting || g.has(gateWaiting)
			g.flushPlaying = g.flushPlaying || g.has(gateContinuing)
			g.replace(gateWaiting, gateStale)
			g.replace(gateContinuing, gateStale)
			g.blocked, g.turnFresh = true, false
			g.note("muse gate: turn blocked the fence", "item", item, "fence_item", g.item)
			return nil
		}
		hadReply := g.has(gateWaiting) || g.has(gatePlaying, gateContinuing)
		g.replace(gateWaiting, gatePlaying)
		g.replace(gateContinuing, gatePlaying)
		g.confirmed, g.blocked = true, false
		g.dead = false
		g.turnFresh = !hadReply
		g.note("muse gate: turn confirmed", "item", item)
	case "hatch.voice.input_suppressed":
		if g.item != "" {
			if id, ok := gateIdentifier(itemID); ok && id == g.item {
				g.interrupt("")
			}
		}
	case "response.created", "response.done", "response.completed":
		if kind == "response.created" {
			g.wordsFenced = false
			g.wordsIDs = nil
		}
		if id, ok := gateIdentifier(responseID); ok {
			if kind == "response.created" {
				g.openResponse = id
				if id != g.cancelled {
					g.dead = false
				}
				switch {
				case g.fenced && g.item == "" && !g.blocked && !g.confirmed && id == g.cancelled:
					// The cancelled response announced again under the fence:
					// what it sends now is the tail the fence stands against,
					// under a new stream as much as under its own.
					g.dead = true
					g.note("muse gate: cancelled response announced again", "response", id)
				case g.fenced && g.item == "" && !g.blocked && !g.confirmed:
					// A new response begun under a fence raised at this end: the
					// server has moved past the cancelled response, and this is
					// what it says instead — the interruption's answer, begun
					// with no turn taken up before it. It admits its reply:
					// streams already waiting are its prefix, and what follows
					// is its continuation.
					g.replace(gateWaiting, gatePlaying)
					g.confirmed = true
					g.turnFresh = !g.has(gatePlaying, gateContinuing)
					g.note("muse gate: reply admitted", "response", id)
				}
			} else if id == g.openResponse {
				g.openResponse = ""
			}
		}
	}
	return nil
}

// audio judges one piece of reply audio. A provider identity comes only from
// continuous_audio_video.delta; the plain delta shapes carry none. Unidentified
// audio plays while the call is unfenced, and once a fence has been satisfied —
// a turn confirmed or a reply admitted — it is the admitted reply's own shape
// of sound, indistinguishable from its continuation; while a fence stands
// unsatisfied it is dropped, being untellable from the cancelled reply's tail.
func (g *replyGate) audio(provider string, hasProvider bool) (gateVerdict, error) {
	if !hasProvider {
		var v gateVerdict
		switch {
		case !g.fenced:
			v = verdictPlay
		case g.blocked:
			v = verdictDrop
		case g.confirmed:
			v = verdictPlay
		default:
			v = verdictDrop
		}
		if v != g.plain {
			g.plain = v
			g.note("muse gate: unidentified audio", "action", verdictWord(v),
				"fenced", g.fenced, "item", g.item, "confirmed", g.confirmed, "blocked", g.blocked)
		}
		return v, nil
	}
	if state, known := g.ids[provider]; known {
		switch state {
		case gateWaiting:
			return verdictHold, nil
		case gateStale:
			return verdictDrop, nil
		default:
			return verdictPlay, nil
		}
	}
	if len(g.ids) >= maxGateIDs {
		return verdictDrop, errors.New("muse: too many provider response identities")
	}
	var state gateState
	switch {
	case !g.fenced:
		state = gatePlaying
	case g.blocked:
		state = gateStale
	case g.confirmed:
		// A confirmed turn's new provider stream replaces what is playing: what it
		// replaces is flushed, and the stream continues the reply unless the turn had
		// none of it yet.
		g.flushPlaying = g.flushPlaying || g.has(gatePlaying, gateContinuing)
		g.replace(gatePlaying, gateStale)
		g.replace(gateContinuing, gateStale)
		state = gateContinuing
		if g.turnFresh {
			state = gatePlaying
		}
		g.turnFresh = false
	case g.dead:
		// First heard under the cancelled response's own announcement again:
		// the tail the fence stands against, under a new stream.
		state = gateStale
	case g.item == "":
		// A fence raised at this end, standing on no item and not yet satisfied:
		// the stream waits for the fence's resolution, as one does under a
		// caller's named speech. Condemning it here is what lost the first
		// reply after a barge-in, whose sound ran ahead of every event that
		// could have confirmed it.
		state = gateWaiting
	default:
		g.flushWaiting = g.flushWaiting || g.has(gateWaiting)
		g.replace(gateWaiting, gateStale)
		state = gateWaiting
	}
	g.ids[provider] = state
	g.wordsIDs = append(g.wordsIDs, provider)
	v := verdictPlay
	switch state {
	case gateWaiting:
		v = verdictHold
	case gateStale:
		v = verdictDrop
	}
	g.note("muse gate: stream classified", "provider", provider, "state", stateWord(state),
		"action", verdictWord(v), "fenced", g.fenced, "item", g.item,
		"confirmed", g.confirmed, "blocked", g.blocked)
	return v, nil
}

// words judges a reply's words: they go with the audio of the providers first heard
// since the response began, are held while that audio waits, and never arrive at all
// for a response that was open at an interruption.
func (g *replyGate) words() gateVerdict {
	if g.wordsFenced {
		return verdictDrop
	}
	if len(g.wordsIDs) > 0 {
		states := make(map[gateState]bool, len(g.wordsIDs))
		for _, id := range g.wordsIDs {
			states[g.ids[id]] = true
		}
		if states[gatePlaying] || states[gateContinuing] {
			return verdictPlay
		}
		if states[gateWaiting] {
			return verdictHold
		}
		return verdictDrop
	}
	// No stream of the response has been heard yet, so the words take the
	// verdict its first stream would: dropped under a blocked fence and under
	// the cancelled response's own announcement, held while a fence stands
	// unsatisfied, and played once it is satisfied or was never raised.
	if g.fenced && (g.blocked || g.dead) {
		return verdictDrop
	}
	if g.fenced && !g.confirmed {
		return verdictHold
	}
	return verdictPlay
}
