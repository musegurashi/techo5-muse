package voice

import (
	"context"
	"sync"
)

// utterance is one turn's audio, collected whole for a backend that answers it once the speaker has
// finished, under a context that Stop ends: a turn that is over posts nothing more. The Muse backend
// (muse.go) is built on it; the direct pipeline keeps its own collection (direct.go), which grew
// the noise doubt and the answer wait on top.
type utterance struct {
	mu     sync.Mutex
	pcm    []byte
	cancel context.CancelFunc
	ctx    context.Context
}

func (u *utterance) Start(string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cancel != nil {
		u.cancel()
	}
	u.ctx, u.cancel = context.WithCancel(context.Background())
	u.pcm = u.pcm[:0]
	return nil
}

func (u *utterance) Audio(frame []byte) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.ctx == nil || len(u.pcm)+len(frame) > maxUtterance {
		return nil
	}
	u.pcm = append(u.pcm, frame...)
	return nil
}

// take is the turn's context and everything heard, or a nil context when no turn is open.
func (u *utterance) take() (context.Context, []byte) {
	u.mu.Lock()
	defer u.mu.Unlock()
	pcm := append([]byte(nil), u.pcm...)
	u.pcm = u.pcm[:0]
	return u.ctx, pcm
}

func (u *utterance) Stop() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cancel != nil {
		u.cancel()
	}
	u.ctx, u.cancel = nil, nil
	u.pcm = u.pcm[:0]
	return nil
}

// samplesOf is PCM bytes as samples, little-endian.
func samplesOf(pcm []byte) []int16 {
	samples := make([]int16, len(pcm)/2)
	for i := range samples {
		samples[i] = int16(uint16(pcm[2*i]) | uint16(pcm[2*i+1])<<8)
	}
	return samples
}

// bytesOf is samples as PCM bytes, little-endian.
func bytesOf(samples []int16) []byte {
	out := make([]byte, 2*len(samples))
	for i, s := range samples {
		out[2*i], out[2*i+1] = byte(s), byte(s>>8)
	}
	return out
}
