package gadget

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/HuskerMinion/techo5/echod/internal/lib/muse"
)

// avatarStub is a client whose identity names one still, and which counts the still's fetches.
// A fetch for a video path is served from videos by variant name and counted apart.
type avatarStub struct {
	identity     []byte
	still        []byte
	videos       map[string][]byte
	status       int
	fetches      int
	videoFetches int
}

func (s *avatarStub) Run(context.Context) error { return nil }

func (s *avatarStub) Ask(context.Context, muse.AskInput, func(muse.ReplyEvent)) (muse.Reply, error) {
	return muse.Reply{}, nil
}

func (s *avatarStub) StreamTTS(context.Context, string, func([]byte) error) error {
	return muse.ErrOffline
}

func (s *avatarStub) StartVoiceCall(context.Context, func(muse.VoiceEvent)) (*muse.VoiceCall, error) {
	return nil, muse.ErrOffline
}

func (s *avatarStub) Identity(context.Context) (int, []byte, error) {
	return 200, s.identity, nil
}

func (s *avatarStub) GadgetFetch(_ context.Context, path string) (int, []byte, error) {
	if s.status != 0 {
		return s.status, nil, nil
	}
	if strings.Contains(path, "media=video") {
		s.videoFetches++
		for name, body := range s.videos {
			if strings.Contains(path, "variant="+name) {
				return 200, body, nil
			}
		}
		return 404, nil, nil
	}
	s.fetches++
	return 200, s.still, nil
}

func jpegBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.SetRGBA(x, y, color.RGBA{40, 40, 200, 255})
		}
	}
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Avatar sync: a moved revision fetches and stores the still, an unmoved one does not fetch it
// again, and a failed fetch keeps the stored still and the revision.
func TestAvatarSyncOnce(t *testing.T) {
	f := build(filepath.Join(t.TempDir(), "muse.json"))
	still := jpegBytes(t)
	stub := &avatarStub{
		identity: []byte(`{"result":{"updated_ms":42,"avatar":{"image":{"dark":"/api/gadget/identity/avatar?variant=base&media=image&appearance=dark"}}}}`),
		still:    still,
	}
	r := &running{c: stub}
	ctx := context.Background()

	if rev := f.avatarSyncOnce(ctx, r, 0); rev != 42 {
		t.Fatalf("first sync: revision %d, want 42", rev)
	}
	got, err := os.ReadFile(filepath.Join(f.avatarDir(), avatarStillName))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, still) {
		t.Error("stored still differs from the fetched one")
	}
	if rev := f.avatarRevision(); rev != 42 {
		t.Errorf("stored revision %d, want 42", rev)
	}

	if rev := f.avatarSyncOnce(ctx, r, 42); rev != 42 || stub.fetches != 1 {
		t.Errorf("unmoved revision: rev %d, fetches %d, want 42 and 1", rev, stub.fetches)
	}

	stub.identity = []byte(`{"result":{"updated_ms":43,"avatar":{"image":{"dark":"/api/gadget/identity/avatar?variant=base&media=image&appearance=dark"}}}}`)
	stub.status = 500
	if rev := f.avatarSyncOnce(ctx, r, 42); rev != 42 {
		t.Errorf("failed fetch: revision %d, want 42 kept", rev)
	}
	got, err = os.ReadFile(filepath.Join(f.avatarDir(), avatarStillName))
	if err != nil || !bytes.Equal(got, still) {
		t.Error("failed fetch: the stored still was lost")
	}
}

// mp4Bytes is the least body that passes the MP4 check: a box size, "ftyp", and a brand.
func mp4Bytes(brand string) []byte {
	body := []byte{0, 0, 0, 24, 'f', 't', 'y', 'p'}
	body = append(body, brand...)
	return append(body, 0, 0, 0, 0)
}

const avatarIdentityWithVideos = `{"result":{"updated_ms":%d,"avatar":{` +
	`"image":{"dark":"/api/gadget/identity/avatar?variant=base&media=image&appearance=dark"},` +
	`"video_variants":{` +
	`"idle":{"dark":"/api/gadget/identity/avatar?variant=idle&media=video&appearance=dark"},` +
	`"working":{"dark":"/api/gadget/identity/avatar?variant=working&media=video&appearance=dark"}` +
	`}}}}`

// Avatar sync videos: a moved revision fetches and stores the idle and working videos, an
// unmoved one does not fetch them again, and a body that is not an MP4 keeps the stored video
// and is retried on a later round.
func TestAvatarSyncVideos(t *testing.T) {
	f := build(filepath.Join(t.TempDir(), "muse.json"))
	idle := mp4Bytes("isom")
	working := mp4Bytes("iso2")
	stub := &avatarStub{
		identity: []byte(sprintfAvatarIdentity(42)),
		still:    jpegBytes(t),
		videos:   map[string][]byte{"idle": idle, "working": working},
	}
	r := &running{c: stub}
	ctx := context.Background()

	if rev := f.avatarSyncOnce(ctx, r, 0); rev != 42 {
		t.Fatalf("first sync: revision %d, want 42", rev)
	}
	for name, want := range map[string][]byte{"idle": idle, "working": working} {
		got, err := os.ReadFile(filepath.Join(f.avatarDir(), name+".mp4"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("stored %s video differs from the fetched one", name)
		}
	}
	if stub.videoFetches != 2 {
		t.Errorf("first sync: %d video fetches, want 2", stub.videoFetches)
	}

	if rev := f.avatarSyncOnce(ctx, r, 42); rev != 42 || stub.videoFetches != 2 {
		t.Errorf("unmoved revision: rev %d, video fetches %d, want 42 and 2", rev, stub.videoFetches)
	}

	// A new revision whose idle body is not an MP4: the still and the working video move on,
	// the stored idle video stays, and the next round fetches idle again.
	stub.identity = []byte(sprintfAvatarIdentity(43))
	working = mp4Bytes("iso3")
	stub.videos["working"] = working
	stub.videos["idle"] = []byte("not a video at all")
	if rev := f.avatarSyncOnce(ctx, r, 42); rev != 43 {
		t.Fatalf("moved revision: revision %d, want 43", rev)
	}
	got, err := os.ReadFile(filepath.Join(f.avatarDir(), "idle.mp4"))
	if err != nil || !bytes.Equal(got, idle) {
		t.Error("bad MP4: the stored idle video was lost")
	}
	got, err = os.ReadFile(filepath.Join(f.avatarDir(), "working.mp4"))
	if err != nil || !bytes.Equal(got, working) {
		t.Error("moved revision: the stored working video was not updated")
	}

	stillFetches := stub.fetches
	stub.videos["idle"] = mp4Bytes("iso4")
	if rev := f.avatarSyncOnce(ctx, r, 43); rev != 43 {
		t.Fatalf("retry round: revision %d, want 43", rev)
	}
	got, err = os.ReadFile(filepath.Join(f.avatarDir(), "idle.mp4"))
	if err != nil || !bytes.Equal(got, stub.videos["idle"]) {
		t.Error("retry round: the idle video was not fetched again")
	}
	if stub.fetches != stillFetches {
		t.Error("retry round: the still was fetched again under an unmoved revision")
	}
}

func sprintfAvatarIdentity(rev int64) string {
	return fmt.Sprintf(avatarIdentityWithVideos, rev)
}
