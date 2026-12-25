// Ported from stream_tts in linux/src/musegadget/link_client.py in Meta's Muse Gadget SDK,
// Copyright (c) Meta Platforms, Inc. and affiliates, licensed under the Apache License,
// Version 2.0 (LICENSE in this directory). Modified: rewritten in Go.

package muse

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
)

const (
	// ttsPath is where the sound of a voice answer lives, and ttsLegacyPath is its older
	// address, asked at when the first is not there (the SDK's stream_tts tries them in
	// this order).
	ttsPath       = "/api/voice/tts-stream"
	ttsLegacyPath = "/voice/tts-stream"
	// maxTTSBytes bounds one answer's sound, as the SDK's MAX_TTS_BUFFER_BYTES does: a
	// refusal to keep taking a stream that has run past what a reply can be.
	maxTTSBytes = 8 << 20
)

// StreamTTS fetches the sound of one reply Muse gave in its voice — an answer an Ask asked
// for with VoiceNoteSpoken — and hands the MP3 to onChunk as it arrives, so playing can start
// before the whole of it is here. messageID is one of the ids the reply named. onChunk's error
// stops the fetch and is returned as it is. A refusal of the newer address with a 404 is
// retried at the older one, as the reference client retries it, but only while nothing has
// been handed on yet: sound already playing is never fetched twice.
func (c *Client) StreamTTS(ctx context.Context, messageID string, onChunk func([]byte) error) error {
	if messageID == "" {
		return errors.New("muse: no reply message to fetch the sound of")
	}
	if onChunk == nil {
		return errors.New("muse: no one to hand the sound to")
	}
	c.mu.Lock()
	s := c.session
	c.mu.Unlock()
	if s == nil {
		return ErrOffline
	}
	return s.streamTTS(ctx, messageID, onChunk)
}

func (s *session) streamTTS(ctx context.Context, messageID string, onChunk func([]byte) error) error {
	s.mu.Lock()
	registered := !s.registeredAt.IsZero()
	s.mu.Unlock()
	if !registered {
		return ErrOffline
	}
	query := "?message_id=" + encodeURIComponent(messageID)
	for i, path := range []string{ttsPath, ttsLegacyPath} {
		delivered, status, err := s.streamTTSFrom(ctx, path+query, onChunk)
		if err == nil {
			return nil
		}
		// Only the first address's 404, with nothing handed on, is the older address's cue.
		if i > 0 || delivered || status != http.StatusNotFound {
			return err
		}
	}
	return nil // unreachable: the loop's last pass returns
}

// streamTTSFrom is one try at one address. delivered is whether onChunk was ever called, and
// status is the answer's HTTP status once it is known.
func (s *session) streamTTSFrom(ctx context.Context, path string, onChunk func([]byte) error) (delivered bool, status int, err error) {
	sink := &ttsSink{poke: make(chan struct{}, 1)}
	stream, err := s.open(frame{
		kind:    frameRequest,
		verb:    http.MethodGet,
		path:    path,
		headers: []header{{"x-request-id", uuid4()}, {"x-app-id", appID}, {"accept", "audio/mpeg"}},
		endBody: true,
	}, sink)
	if err != nil {
		return false, 0, err
	}
	defer s.forget(stream)
	// abandon stops the far side sending into a stream nobody is reading any more, the way
	// the reference client resets a stream its consumer closed.
	abandon := func() {
		_ = s.write(frame{stream: stream, kind: frameReset, code: resetCanceled, reason: "consumer closed"})
	}
	for {
		sink.mu.Lock()
		st, over, serr := sink.status, sink.over, sink.err
		var chunk []byte
		if st >= 200 && st < 300 && len(sink.queue) > 0 {
			chunk = sink.queue[0]
			sink.queue = sink.queue[1:]
		}
		sink.mu.Unlock()
		switch {
		case serr != nil:
			return delivered, st, serr
		case st >= 400:
			abandon()
			return delivered, st, fmt.Errorf("muse: Muse refused the sound of a reply: HTTP %d", st)
		case chunk != nil:
			if err := onChunk(chunk); err != nil {
				abandon()
				return delivered, st, err
			}
			delivered = true
		case over:
			if st == 0 {
				return delivered, st, errors.New("muse: the sound of a reply ended without an answer")
			}
			return delivered, st, nil
		default:
			select {
			case <-sink.poke:
			case <-ctx.Done():
				abandon()
				return delivered, st, ctx.Err()
			case <-s.ended:
				return delivered, st, fmt.Errorf("%w: the connection dropped while fetching a reply's sound", ErrOffline)
			}
		}
	}
}

// ttsSink takes the frames of one sound stream. It is called with session.mu held, so it only
// queues: the fetching goroutine hands the pieces on.
type ttsSink struct {
	mu     sync.Mutex
	poke   chan struct{}
	status int
	queue  [][]byte
	total  int
	err    error
	over   bool
}

func (t *ttsSink) onFrame(f frame) {
	t.mu.Lock()
	switch {
	case f.kind == frameReset:
		t.err, t.over = fmt.Errorf("muse: stream reset: %s", f.reason), true
	case f.kind == frameResponse:
		t.status = f.status
	}
	if len(f.data) > 0 && t.err == nil {
		// The bytes are the caller's from here: the frame's data is the reader's buffer.
		t.queue = append(t.queue, append([]byte(nil), f.data...))
		t.total += len(f.data)
		if t.total > maxTTSBytes {
			t.err = errors.New("muse: the sound of a reply is larger than a reply's sound can be")
		}
	}
	if f.endBody {
		t.over = true
	}
	t.mu.Unlock()
	select {
	case t.poke <- struct{}{}:
	default:
	}
}
