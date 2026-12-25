package gadget

import (
	"bytes"
	"context"
	"encoding/json"
	"image/jpeg"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Avatar sync keeps the paired Muse's current avatar on the device: the still the Muse app
// shows for this Muse, and the idle and working videos, fetched from the Gadget API whenever
// the identity's revision moves, and kept beside the pairing file for the display to draw
// (feature/display reads the files; the two features share nothing else). The copies are the
// dark ones, the avatar on black like the screen around it, the still at the largest rendition
// the identity offers up to 512.

const (
	// avatarStillName and avatarMetaName are the synced still and the revision it was fetched
	// under, in the avatar directory beside the pairing file.
	avatarStillName = "still.jpg"
	avatarMetaName  = "still.json"

	// avatarEvery is how often the identity is re-read while a client is up. The avatar changes
	// rarely — a new look, a scheduled refresh — and the read is one small document, so a quarter
	// hour is soon enough to follow it.
	avatarEvery = 15 * time.Minute

	// avatarFetchTimeout bounds one round of identity, still and videos, each of which the
	// client already times out on its own; this keeps a wedged round from outliving its place
	// in the loop.
	avatarFetchTimeout = 2 * time.Minute
)

// avatarVideoVariants are the video variants sync keeps: the idle loop the screen rests on and
// the working loop for while Muse is busy, each stored as <variant>.mp4 in the avatar
// directory.
var avatarVideoVariants = []string{"idle", "working"}

// avatarMeta is the meta file beside the still: the identity revision the still was fetched
// under, and the revision each stored video was fetched under, so a restart knows what is on
// disk is current without fetching it again.
type avatarMeta struct {
	UpdatedMs int64            `json:"updated_ms"`
	Videos    map[string]int64 `json:"videos,omitempty"`
}

// identityAvatar is the part of the identity document avatar sync reads: the revision, the
// still's dark and light paths, and the video variants' paths by name. The paths are relative
// to the Gadget API and name copies of the avatar; a size and format are asked for on the path
// when the still is fetched.
type identityAvatar struct {
	Result struct {
		UpdatedMs int64 `json:"updated_ms"`
		Avatar    struct {
			Image struct {
				Dark  string `json:"dark"`
				Light string `json:"light"`
			} `json:"image"`
			VideoVariants map[string]struct {
				Dark  string `json:"dark"`
				Light string `json:"light"`
			} `json:"video_variants"`
		} `json:"avatar"`
	} `json:"result"`
}

// avatarDir is where the synced still lives: an avatar directory beside the pairing file.
func (f *Feature) avatarDir() string {
	return filepath.Join(filepath.Dir(f.store.Path), "avatar")
}

// avatarSync keeps the avatar fresh for as long as this client is up: once as it comes online,
// then on the quarter hour. It runs on its own goroutine per client and ends with the client's
// context. A client between sessions simply fails its fetches and tries again next round, so
// the loop needs no view of the connection beyond the client itself.
func (f *Feature) avatarSync(ctx context.Context, r *running) {
	rev := f.avatarRevision()
	for {
		rev = f.avatarSyncOnce(ctx, r, rev)
		t := time.NewTimer(avatarEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// avatarSyncOnce reads the identity and, when its revision has moved past rev, fetches and
// stores the still. It returns the revision the stored still is now under; any failure leaves
// both the stored still and the revision untouched, so the last good picture stays up and the
// next round retries. The videos follow on the same revision: each is fetched when the copy on
// disk was not taken under it, the still's revision being current or not.
func (f *Feature) avatarSyncOnce(ctx context.Context, r *running, rev int64) int64 {
	ctx, cancel := context.WithTimeout(ctx, avatarFetchTimeout)
	defer cancel()
	status, body, err := r.c.Identity(ctx)
	if err != nil {
		slog.Debug("muse: avatar sync: identity failed", "err", err)
		return rev
	}
	if status != 200 {
		slog.Debug("muse: avatar sync: identity refused", "status", status)
		return rev
	}
	var doc identityAvatar
	if err := json.Unmarshal(body, &doc); err != nil {
		slog.Debug("muse: avatar sync: identity unreadable", "err", err)
		return rev
	}
	next := doc.Result.UpdatedMs
	if next == 0 {
		return rev
	}
	if next != rev {
		path := doc.Result.Avatar.Image.Dark
		if path == "" {
			path = doc.Result.Avatar.Image.Light
		}
		if path == "" {
			// A revision with no still yet (the asset is still being made) is not taken, so the
			// next round looks again.
			return rev
		}
		sep := "&"
		if !strings.Contains(path, "?") {
			sep = "?"
		}
		status, img, err := r.c.GadgetFetch(ctx, path+sep+"size=512&format=jpeg")
		if err != nil {
			slog.Debug("muse: avatar sync: still failed", "err", err)
			return rev
		}
		if status != 200 {
			slog.Debug("muse: avatar sync: still refused", "status", status)
			return rev
		}
		if _, err := jpeg.DecodeConfig(bytes.NewReader(img)); err != nil {
			slog.Debug("muse: avatar sync: still is not a JPEG", "err", err)
			return rev
		}
		if err := f.storeAvatar(img, next); err != nil {
			slog.Warn("muse: avatar sync: could not store the still", "err", err)
			return rev
		}
		slog.Info("muse: avatar still updated", "revision", next, "bytes", len(img))
		rev = next
	}
	f.avatarSyncVideos(ctx, r, doc, next)
	return rev
}

// avatarSyncVideos fetches each wanted variant the identity offers whose stored copy was not
// taken under the current revision. A variant that fails keeps its older copy and its older
// recorded revision, so the next round tries it again; one the identity does not offer is left
// alone.
func (f *Feature) avatarSyncVideos(ctx context.Context, r *running, doc identityAvatar, rev int64) {
	meta := readAvatarMeta(f.avatarDir())
	for _, name := range avatarVideoVariants {
		if meta.Videos[name] == rev {
			continue
		}
		path := doc.Result.Avatar.VideoVariants[name].Dark
		if path == "" {
			continue
		}
		status, body, err := r.c.GadgetFetch(ctx, path)
		if err != nil {
			slog.Debug("muse: avatar sync: video failed", "variant", name, "err", err)
			continue
		}
		if status != 200 {
			slog.Debug("muse: avatar sync: video refused", "variant", name, "status", status)
			continue
		}
		if !isMP4(body) {
			slog.Debug("muse: avatar sync: video is not an MP4", "variant", name, "bytes", len(body))
			continue
		}
		if err := f.storeAvatarVideo(name, body, rev); err != nil {
			slog.Warn("muse: avatar sync: could not store a video", "variant", name, "err", err)
			continue
		}
		slog.Info("muse: avatar video updated", "variant", name, "bytes", len(body))
	}
}

// isMP4 is the ISO BMFF check: a box size, then "ftyp", at bytes 4 to 8.
func isMP4(body []byte) bool {
	return len(body) >= 8 && string(body[4:8]) == "ftyp"
}

// avatarRevision is the revision the stored still was fetched under, or 0 when there is none.
func (f *Feature) avatarRevision() int64 {
	return readAvatarMeta(f.avatarDir()).UpdatedMs
}

// readAvatarMeta is the stored meta, or the zero value when there is none or it is unreadable.
func readAvatarMeta(dir string) avatarMeta {
	var meta avatarMeta
	body, err := os.ReadFile(filepath.Join(dir, avatarMetaName))
	if err == nil {
		_ = json.Unmarshal(body, &meta)
	}
	return meta
}

// writeAvatarMeta stores the meta atomically.
func writeAvatarMeta(dir string, meta avatarMeta) error {
	body, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return writeFileAtomic(dir, avatarMetaName, body)
}

// storeAvatar writes the still and then its revision, each atomically, so the display never
// reads a half-written picture and a crash between the two leaves the old revision under a
// newer picture — which the next round simply fetches and stores again. The revision is
// written into the meta as it stands, so the videos' recorded revisions survive it.
func (f *Feature) storeAvatar(img []byte, rev int64) error {
	dir := f.avatarDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := writeFileAtomic(dir, avatarStillName, img); err != nil {
		return err
	}
	meta := readAvatarMeta(dir)
	meta.UpdatedMs = rev
	return writeAvatarMeta(dir, meta)
}

// storeAvatarVideo writes one variant's video and then records the revision it was fetched
// under, each atomically and in that order like the still: a crash between the two leaves the
// old revision under a newer video, which the next round simply fetches and stores again.
func (f *Feature) storeAvatarVideo(name string, body []byte, rev int64) error {
	dir := f.avatarDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := writeFileAtomic(dir, name+".mp4", body); err != nil {
		return err
	}
	meta := readAvatarMeta(dir)
	if meta.Videos == nil {
		meta.Videos = map[string]int64{}
	}
	meta.Videos[name] = rev
	return writeAvatarMeta(dir, meta)
}

// writeFileAtomic writes data to a temp file in dir and renames it over name.
func writeFileAtomic(dir, name string, data []byte) error {
	tmp, err := os.CreateTemp(dir, name+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, filepath.Join(dir, name))
}
