package voice

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"

	"github.com/hajimehoshi/go-mp3"

	"github.com/HuskerMinion/techo5/echod/internal/hardware/mic"
)

// The sound of a reply in Muse's voice arrives as MP3, fetched from Muse as it is made
// (lib/muse's StreamTTS). This file turns it into the conversation's samples — 16 kHz, mono,
// 16-bit — as it arrives, so a long answer starts playing before the whole of it is here, the
// way the speech endpoint's PCM does. The decoder is go-mp3, the one the media player uses;
// it gives stereo at the stream's own rate, so the channels are mixed down and the rate is
// brought to the microphone's.

// voiceOf fetches the sound of one of Muse's reply messages and calls out with its samples
// as they are decoded. An error before the first sample is the fetch's or the stream's own
// (no sound at that address, a connection gone); out's error stops it and is returned as it
// is.
func voiceOf(ctx context.Context, link museLink, id string, out func(samples []int16) error) error {
	pr, pw := io.Pipe()
	go func() {
		err := link.StreamTTS(ctx, id, func(chunk []byte) error {
			_, err := pw.Write(chunk)
			return err
		})
		if err != nil {
			pw.CloseWithError(err)
		} else {
			pw.Close()
		}
	}()
	// If the decoding stops first, the pipe's closing is what stops the fetching goroutine's
	// writes; a fetch still waiting on Muse ends with ctx, as its own stream does.
	defer pr.Close()

	d, err := mp3.NewDecoder(pr)
	if err != nil {
		return err
	}
	rs := monoResampler{from: d.SampleRate(), to: mic.Rate}
	buf := make([]byte, 8192)
	for {
		n, rerr := d.Read(buf)
		if n > 0 {
			if err := out(rs.run(mono(buf[:n]))); err != nil {
				return err
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("muse: the reply's voice did not decode: %w", rerr)
		}
	}
}

// mono mixes go-mp3's interleaved stereo down to one channel.
func mono(stereo []byte) []int16 {
	n := len(stereo) / 4
	out := make([]int16, n)
	for i := range out {
		l := int32(int16(binary.LittleEndian.Uint16(stereo[i*4:])))
		r := int32(int16(binary.LittleEndian.Uint16(stereo[i*4+2:])))
		out[i] = int16((l + r) / 2)
	}
	return out
}

// monoResampler brings one channel from one rate to another as it streams past, by straight
// lines between neighboring samples, carrying the last sample of each piece into the next so
// the joins are as smooth as the middles. The media player's stereo one is the shape of it.
type monoResampler struct {
	from, to int
	pos      float64 // where the next output falls, in input frames from the start of the piece
	prev     int16
	primed   bool
}

func (r *monoResampler) run(in []int16) []int16 {
	if r.from == r.to || r.from <= 0 || r.to <= 0 {
		return in
	}
	if len(in) == 0 {
		return nil
	}
	if !r.primed {
		r.prev, r.primed = in[0], true
	}
	at := func(i int) float64 {
		if i < 0 {
			return float64(r.prev)
		}
		return float64(in[i])
	}
	step := float64(r.from) / float64(r.to)
	out := make([]int16, 0, int(float64(len(in))/step)+2)
	for r.pos < float64(len(in)-1) {
		i := int(r.pos+1) - 1 // floor, for pos down to -1
		f := r.pos - float64(i)
		a, b := at(i), at(i+1)
		out = append(out, int16(a+(b-a)*f))
		r.pos += step
	}
	r.pos -= float64(len(in))
	r.prev = in[len(in)-1]
	return out
}
