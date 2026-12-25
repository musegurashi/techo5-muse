package muse

import "testing"

// The gate against the wire as the real server speaks it, which is looser than
// the tidy order the reference client's tests model: a turn can be taken up
// before its caller's speech is named — or the speech never named at all — and
// a reply can begin with no turn taken up before it. A local barge-in fences
// the call on no item, and the fence has to be satisfiable from what does
// arrive, or the first reply after an interruption is held or dropped whole
// while its words go by: the failure these tests stand against.

// gateEv is one wire event as the gate hears it: its kind and the identities
// it carries.
type gateEv struct{ kind, item, sub, resp string }

func gateSpeech(item string) gateEv {
	return gateEv{"input_audio_buffer.speech_started", item, "", ""}
}

func gateTurn(item, sub string) gateEv {
	return gateEv{"hatch.voice.turn_started", item, sub, ""}
}

func gateCreated(id string) gateEv {
	return gateEv{"response.created", "", "", id}
}

func mustGateEvent(t *testing.T, g *replyGate, ev gateEv) {
	t.Helper()
	if err := g.event(ev.kind, ev.item, ev.sub, ev.resp); err != nil {
		t.Fatalf("gate event %s: %v", ev.kind, err)
	}
}

// A local fence condemns no stream it has not heard: one first heard under it
// waits, as one does under a caller's named speech — the reply to the
// interruption may be on it, its sound running ahead of every event that
// could confirm it. Unidentified audio is the exception: it cannot be told
// from the cancelled reply's own tail, so it is dropped while the fence
// stands unresolved, and admitted from the reply's announcement on, which
// precedes the sound in that shape as in the other.
func TestGateLocalFenceHoldsWhatItHasNotHeard(t *testing.T) {
	g := newReplyGate()
	g.interrupt("")
	if v, err := g.audio("prov-2", true); err != nil || v != verdictHold {
		t.Errorf("a new stream under a local fence: verdict %v, err %v; want hold", v, err)
	}
	if v, err := g.audio("", false); err != nil || v != verdictDrop {
		t.Errorf("unidentified audio under a local fence: verdict %v, err %v; want drop", v, err)
	}
	// A response begun under the fence — announced without an identity, so
	// nothing admits it yet — holds its words with its waiting stream.
	mustGateEvent(t, g, gateCreated(""))
	if v, _ := g.audio("prov-3", true); v != verdictHold {
		t.Fatalf("a stream of the unannounced response: verdict %v, want hold", v)
	}
	if v := g.words(); v != verdictHold {
		t.Errorf("words under a local fence: verdict %v, want hold", v)
	}
}

// The turn arrives with no speech before it: the gate adopts the item — it is
// one no speech has named, so it cannot be an older caller's — and the held
// stream is confirmed with it.
func TestGateTurnAdoptedUnderLocalFence(t *testing.T) {
	g := newReplyGate()
	g.interrupt("")
	if _, err := g.audio("prov-2", true); err != nil {
		t.Fatal(err)
	}
	mustGateEvent(t, g, gateTurn("item-2", "sub-2"))
	if !g.confirmed || g.item != "item-2" {
		t.Fatalf("after the turn: confirmed %v, item %q; want the turn adopted", g.confirmed, g.item)
	}
	if v, _ := g.audio("prov-2", true); v != verdictPlay {
		t.Errorf("the held stream after adoption: verdict %v, want play", v)
	}
	if v, _ := g.audio("prov-3", true); v != verdictPlay {
		t.Errorf("a fresh stream after adoption: verdict %v, want play", v)
	}
	if v, _ := g.audio("", false); v != verdictPlay {
		t.Errorf("unidentified audio after adoption: verdict %v, want play", v)
	}
	// The speech that names the adopted item, arriving late, is a repeat: it
	// must not fence the call again and kill the reply it belongs to. (prov-2
	// itself stands retired by then — prov-3, a new stream under a confirmed
	// turn, replaced it, as a continuation does.)
	mustGateEvent(t, g, gateSpeech("item-2"))
	if v, _ := g.audio("prov-3", true); v != verdictPlay {
		t.Errorf("the stream after its late speech start: verdict %v, want play", v)
	}
}

// A reply begins under a local fence with nothing naming a turn at all: its
// response.created is the server moving past the cancelled response, and it
// admits what follows — the streams already waiting are its prefix.
func TestGateReplyAdmittedByCreatedUnderLocalFence(t *testing.T) {
	g := newReplyGate()
	mustGateEvent(t, g, gateCreated("resp-1"))
	if _, err := g.audio("prov-1", true); err != nil {
		t.Fatal(err)
	}
	g.interrupt("") // the barge-in: resp-1 was open and is cancelled
	if v, _ := g.audio("prov-1", true); v != verdictDrop {
		t.Fatalf("the cancelled stream under the fence: verdict %v, want drop", v)
	}
	if _, err := g.audio("prov-2", true); err != nil {
		t.Fatal(err)
	}
	mustGateEvent(t, g, gateCreated("resp-2"))
	if !g.confirmed {
		t.Fatal("the new response did not admit its reply")
	}
	if v, _ := g.audio("prov-2", true); v != verdictPlay {
		t.Errorf("the stream that waited for the admission: verdict %v, want play", v)
	}
	if v, _ := g.audio("", false); v != verdictPlay {
		t.Errorf("unidentified audio after admission: verdict %v, want play", v)
	}
	if v := g.words(); v != verdictPlay {
		t.Errorf("words after admission: verdict %v, want play", v)
	}
	if v, _ := g.audio("prov-1", true); v != verdictDrop {
		t.Errorf("the cancelled stream after admission: verdict %v, want drop", v)
	}
}

// The cancelled response announced again does not admit anything: what it
// sends is the tail the fence stands against, under a new stream as much as
// under its own.
func TestGateCancelledResponseCreatedAgainAdmitsNothing(t *testing.T) {
	g := newReplyGate()
	mustGateEvent(t, g, gateCreated("resp-1"))
	g.interrupt("")
	mustGateEvent(t, g, gateCreated("resp-1"))
	if g.confirmed {
		t.Fatal("the cancelled response's own created admitted the fence")
	}
	if v, _ := g.audio("prov-9", true); v != verdictDrop {
		t.Errorf("a stream of the cancelled response: verdict %v, want drop", v)
	}
}

// The caller's speech is named after the reply it answers has begun: taking
// the item up must not condemn the stream that ran ahead of the name, and the
// turn then confirms it as usual.
func TestGateSpeechNamedLateKeepsTheWaitingStream(t *testing.T) {
	g := newReplyGate()
	g.interrupt("")
	if v, _ := g.audio("prov-2", true); v != verdictHold {
		t.Fatalf("the stream before the speech is named: verdict %v, want hold", v)
	}
	mustGateEvent(t, g, gateSpeech("item-2"))
	if v, _ := g.audio("prov-2", true); v != verdictHold {
		t.Errorf("the stream once its speech is named: verdict %v, want hold (kept, not condemned)", v)
	}
	mustGateEvent(t, g, gateTurn("item-2", "sub-2"))
	if v, _ := g.audio("prov-2", true); v != verdictPlay {
		t.Errorf("the stream once its turn is confirmed: verdict %v, want play", v)
	}
}

// The speech that caused an admitted reply can be named after the reply has
// begun — the server endpoints the caller's words and answers them faster
// than it announces them. The naming takes the fence's item up and leaves the
// reply standing: on a half-duplex call the server cannot have heard this
// speech over the reply, because the microphone was gated while it played
// and the words went up only once the reply was flushed — which is the local
// interruption's own business, and it fences the reply as it always did.
func TestGateSpeechNamingAnAdmittedReplyKeepsIt(t *testing.T) {
	g := newReplyGate()
	g.interrupt("")
	mustGateEvent(t, g, gateCreated("resp-2"))
	if v, _ := g.audio("prov-2", true); v != verdictPlay {
		t.Fatalf("the admitted stream: verdict %v, want play", v)
	}
	mustGateEvent(t, g, gateSpeech("item-2"))
	if g.item != "item-2" {
		t.Fatalf("the fence did not take the item up: item %q", g.item)
	}
	if v, _ := g.audio("prov-2", true); v != verdictPlay {
		t.Errorf("the stream after its speech is named: verdict %v, want play", v)
	}
	g.interrupt("") // a local barge-in over the admitted reply
	if v, _ := g.audio("prov-2", true); v != verdictDrop {
		t.Errorf("the stream after a local barge-in: verdict %v, want drop", v)
	}
}

// What the reference gate does, kept: under a caller's named speech an
// unconfirmed reply waits, unidentified audio is dropped, and a turn taken up
// for a different caller blocks the fence outright.
func TestGateNamedSpeechStillFencesAsBefore(t *testing.T) {
	g := newReplyGate()
	mustGateEvent(t, g, gateSpeech("item-1"))
	if v, _ := g.audio("", false); v != verdictDrop {
		t.Errorf("unidentified audio under a named fence: verdict %v, want drop", v)
	}
	if v, _ := g.audio("prov-2", true); v != verdictHold {
		t.Errorf("a stream under a named fence: verdict %v, want hold", v)
	}
	mustGateEvent(t, g, gateTurn("item-foreign", "sub-9"))
	if !g.blocked {
		t.Fatal("a foreign turn did not block the fence")
	}
	if v, _ := g.audio("prov-2", true); v != verdictDrop {
		t.Errorf("the waiting stream under a blocked fence: verdict %v, want drop", v)
	}
	if v, _ := g.audio("prov-3", true); v != verdictDrop {
		t.Errorf("a fresh stream under a blocked fence: verdict %v, want drop", v)
	}
}
