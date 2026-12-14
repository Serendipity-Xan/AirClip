package clipboard

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"image"
	"image/color"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultEchoTTL suppresses our own clipboard writes for 6 seconds to prevent echo loops.
	DefaultEchoTTL = 6 * time.Second
	maxEchoEntries = 64
)

// EchoGuard tracks hashes of content written by AirClip's receiver so WM_CLIPBOARDUPDATE
// ignores self-originated writes and never bounces content back to remote peers.
type EchoGuard struct {
	mu      sync.Mutex
	ttl     time.Duration
	now     func() time.Time
	entries map[string]time.Time
}

// NewEchoGuard creates a thread-safe EchoGuard with the given TTL (defaults to 6 seconds).
func NewEchoGuard(ttl time.Duration) *EchoGuard {
	if ttl <= 0 {
		ttl = DefaultEchoTTL
	}
	return &EchoGuard{
		ttl:     ttl,
		now:     time.Now,
		entries: make(map[string]time.Time),
	}
}

// Suppress records a content hash so IsSuppressed returns true until TTL expires.
func (g *EchoGuard) Suppress(hash string) {
	if g == nil || hash == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()

	now := g.now()
	g.pruneLocked(now)
	if len(g.entries) >= maxEchoEntries {
		// Evict the oldest entry to keep memory bounded.
		var oldestKey string
		var oldestTime time.Time
		for k, exp := range g.entries {
			if oldestKey == "" || exp.Before(oldestTime) {
				oldestKey = k
				oldestTime = exp
			}
		}
		if oldestKey != "" {
			delete(g.entries, oldestKey)
		}
	}
	g.entries[hash] = now.Add(g.ttl)
}

// IsSuppressed reports whether hash was recently written by AirClip within the TTL window.
func (g *EchoGuard) IsSuppressed(hash string) bool {
	if g == nil || hash == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()

	now := g.now()
	g.pruneLocked(now)
	exp, ok := g.entries[hash]
	return ok && now.Before(exp)
}

func (g *EchoGuard) pruneLocked(now time.Time) {
	for k, exp := range g.entries {
		if !now.Before(exp) {
			delete(g.entries, k)
		}
	}
}

// HashText computes the canonical SHA-256 hash for clipboard text (normalizing CRLF -> LF).
func HashText(text string) string {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	h := sha256.New()
	h.Write([]byte("text:"))
	h.Write([]byte(normalized))
	return hex.EncodeToString(h.Sum(nil))
}

// HashImage computes a canonical SHA-256 hash over dimensions and top-down RGB pixels
// (treating alpha==0 as white, matching EncodeDIB) so received images and DIB-decoded
// clipboard readbacks produce identical hashes regardless of source format (PNG/JPEG/WebP/DIB).
func HashImage(img image.Image) string {
	if img == nil {
		return ""
	}
	bounds := img.Bounds()
	w := bounds.Dx()
	h := bounds.Dy()

	hasher := sha256.New()
	var hdr [12]byte
	copy(hdr[0:4], "img:")
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(w))
	binary.LittleEndian.PutUint32(hdr[8:12], uint32(h))
	hasher.Write(hdr[:])

	row := make([]byte, w*3)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		off := 0
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			if c.A == 0 {
				row[off] = 0xFF
				row[off+1] = 0xFF
				row[off+2] = 0xFF
			} else {
				row[off] = c.R
				row[off+1] = c.G
				row[off+2] = c.B
			}
			off += 3
		}
		hasher.Write(row)
	}
	return hex.EncodeToString(hasher.Sum(nil))
}

// HashImageBytes decodes image bytes and returns HashImage, falling back to raw SHA-256 if undecodable.
func HashImageBytes(imgBytes []byte) string {
	if len(imgBytes) == 0 {
		return ""
	}
	if img, _, err := image.Decode(bytes.NewReader(imgBytes)); err == nil {
		return HashImage(img)
	}
	h := sha256.New()
	h.Write([]byte("imgraw:"))
	h.Write(imgBytes)
	return hex.EncodeToString(h.Sum(nil))
}

// HashFiles computes a canonical SHA-256 hash for a CF_HDROP file path list.
func HashFiles(paths []string) string {
	h := sha256.New()
	h.Write([]byte("files:"))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = filepath.Clean(p)
		}
		h.Write([]byte(strings.ToLower(abs)))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}
