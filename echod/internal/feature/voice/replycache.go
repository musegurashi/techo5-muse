package voice

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/HuskerMinion/techo5/echod/internal/layout"
)

// The sound of Muse's answers, kept. An answer said in Muse's own voice (muse.go's
// StreamTTS path, and no other: a fallback voice is a different voice, and its sound is
// never kept) is stored under its words, so an answer whose words come round again —
// the short ones do: greetings, the date, the filler's phrases — is played from the keeping at
// once instead of being fetched again. The keeping lives in the state directory, so it
// survives the daemon, and is capped: past the cap the oldest-kept go first, and an
// answer asked for again is touched, so asking is what keeps a sound.

// replyCacheMaxBytes is the whole keeping's size: about four minutes of voice at
// 16 kHz, which is a shelf of short answers, not an archive.
const replyCacheMaxBytes = 8 << 20

// fillerTexts are the built-in short answers the device says while a longer one
// is being made (filler.go), in the order they are wanted: "ちょっと待ってね" —
// "just a moment" — before "お調べします", "I will look into that". The first of
// them the keeping has is the one said. They stand only when the settings name
// no phrases of the owner's own (config's brain.muse filler_phrases, resolved in
// filler.go): the wording is the owner's to choose, and these are what a device
// nobody has chosen for says. They are primed the ordinary way: the owner asks
// Muse to say the words, the turn that answers with just them is kept like any
// other, and from then on the keeping has them. A list, not one fixed phrase,
// because a phrase is usable the moment it has been recorded, and a better one
// recorded later simply stands earlier in the list.
var fillerTexts = []string{"ちょっと待ってね", "お調べします"}

// normalizeReplyKey is an answer's words as its sound is kept under: every space gone
// (a line break in one telling and none in the next is the same answer), and the
// punctuation an answer trails off with gone with it (a chat that ends "お調べします。"
// and one that ends "お調べします" have said the same thing).
func normalizeReplyKey(text string) string {
	var b strings.Builder
	for _, r := range text {
		if !unicode.IsSpace(r) {
			b.WriteRune(r)
		}
	}
	return strings.TrimRight(b.String(), "。.!！?？、，・…")
}

// replyCache is the keeping: a directory of raw 16 kHz mono sounds, one file per
// answer, named by the hash of its key so no answer's words are ever a file name.
type replyCache struct {
	dir string
	max int64

	mu sync.Mutex
}

func newReplyCache(dir string) *replyCache {
	return &replyCache{dir: dir, max: replyCacheMaxBytes}
}

// defaultReplyCache is the conversation's keeping, in the state directory
// (/data/misc/techo5 on the Spot), so it is still there after a restart.
var defaultReplyCache = newReplyCache(filepath.Join(layout.StateDir, "replycache"))

func (c *replyCache) file(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(c.dir, hex.EncodeToString(sum[:])+".pcm")
}

// get is an answer's kept sound, and whether it is kept. A kept sound read again is
// touched, so the eviction below takes the ones nobody has asked for lately first.
func (c *replyCache) get(key string) ([]int16, bool) {
	if c == nil || key == "" {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	path := c.file(key)
	b, err := os.ReadFile(path)
	if err != nil || len(b) < 2 {
		return nil, false
	}
	now := time.Now()
	_ = os.Chtimes(path, now, now)
	samples := make([]int16, len(b)/2)
	for i := range samples {
		samples[i] = int16(binary.LittleEndian.Uint16(b[2*i:]))
	}
	return samples, true
}

// put keeps an answer's sound. One longer than the whole keeping is not kept — it
// could only be kept by emptying the shelf for it — and a keeping that cannot be
// written to keeps nothing, silently: the cache is a shortening, never a requirement.
func (c *replyCache) put(key string, samples []int16) {
	if c == nil || key == "" || len(samples) == 0 {
		return
	}
	if int64(2*len(samples)) > c.max {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := os.MkdirAll(c.dir, 0o755); err != nil {
		return
	}
	b := make([]byte, 2*len(samples))
	for i, s := range samples {
		binary.LittleEndian.PutUint16(b[2*i:], uint16(s))
	}
	path := c.file(key)
	if err := os.WriteFile(path+".tmp", b, 0o644); err != nil {
		return
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		_ = os.Remove(path + ".tmp")
		return
	}
	c.evict()
}

// evict drops the oldest-kept sounds until the keeping is back within its size.
// Called with mu held.
func (c *replyCache) evict() {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	type kept struct {
		path string
		size int64
		mod  time.Time
	}
	var files []kept
	var total int64
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".pcm") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, kept{filepath.Join(c.dir, e.Name()), info.Size(), info.ModTime()})
		total += info.Size()
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for total > c.max && len(files) > 0 {
		_ = os.Remove(files[0].path)
		total -= files[0].size
		files = files[1:]
	}
}
