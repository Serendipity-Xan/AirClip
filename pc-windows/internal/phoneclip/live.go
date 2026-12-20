package phoneclip

import (
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"airclip/pc-windows/internal/protocol"
)

// Stage consumes exactly one validated file into unpublished storage. The
// caller owns cleanup, including when a later part or authorization fails.
type LiveOptions struct {
	Trace         *Trace
	Progress      func(pending bool) // Dev21 callback, sent then at most one pending event
	ProgressState func(state string) // sent, pending or a verified locked/open/confirm hint
	RelayOnly     bool               // explicit one-time online consent after a failed LAN ping
	ProbeDeadline time.Time          // optional shared budget for discovery and the pinned ping only
	BeforeRead    func() error
	Waiting       func() error // lightweight local check only while a verified Android prompt is pending
	Stage         func(name string, size int64, r io.Reader) error
}

type liveReader struct {
	io.Reader
	idle *time.Timer
}

func (r *liveReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		r.idle.Reset(45 * time.Second)
	}
	return n, err
}

var errFiles = errors.New("来源文件格式无效或传输不完整，未保存")

func stageFile(h http.Header, body io.Reader, opt *LiveOptions, single bool) error {
	if len(h.Values(protocol.HeaderFilename)) != 1 || len(h.Values("Content-Length")) != 1 || len(h.Values("Content-Transfer-Encoding")) != 0 || len(h.Values("Content-Encoding")) != 0 {
		return errFiles
	}
	name, err := url.PathUnescape(h.Get(protocol.HeaderFilename))
	if err != nil || !utf8.ValidString(name) || !filepath.IsLocal(name) || name == "." || strings.ContainsAny(name, "/\\:\x00\r\n") || strings.TrimSpace(name) == "" {
		return errFiles
	}
	switch strings.ToLower(filepath.Ext(strings.TrimRight(name, " ."))) {
	case ".lnk", ".url", ".website", ".webloc", ".alias", ".desktop", ".scf", ".library-ms", ".search-ms":
		return errFiles
	}
	size, err := strconv.ParseInt(h.Get("Content-Length"), 10, 64)
	if err != nil || size < 0 || single && size > maxBytes {
		return errFiles
	}
	limited := &io.LimitedReader{R: body, N: size}
	if err := opt.Stage(name, size, limited); err != nil {
		return err
	}
	if limited.N != 0 {
		return errFiles
	}
	if n, err := io.CopyN(io.Discard, body, 1); n != 0 || err != io.EOF {
		return errFiles
	}
	return nil
}

func decodeLive(resp *http.Response, body io.Reader, opt *LiveOptions, desktop bool) (protocol.ClipboardSnapshot, error) {
	h := resp.Header
	var empty protocol.ClipboardSnapshot
	if len(h.Values(protocol.HeaderKind)) != 1 || len(h.Values("Content-Encoding")) > 1 || (h.Get("Content-Encoding") != "" && h.Get("Content-Encoding") != "identity") {
		return empty, errFiles
	}
	kind := h.Get(protocol.HeaderKind)
	switch kind {
	case "queued":
		// Old desktops send files independently. This is not proof of delivery.
		if !desktop || resp.ContentLength != 0 {
			return empty, errFiles
		}
		return protocol.ClipboardSnapshot{Kind: kind}, nil
	case protocol.KindFile, "files":
		if opt.Stage == nil || len(h.Values(protocol.HeaderToID)) != 1 || len(h.Values(protocol.HeaderMime)) != 1 || resp.Uncompressed {
			return empty, errFiles
		}
		media, params, err := mime.ParseMediaType(h.Get(protocol.HeaderMime))
		if err != nil {
			return empty, errFiles
		}
		if kind == protocol.KindFile {
			if media != "application/octet-stream" || resp.ContentLength < 0 || resp.ContentLength > maxBytes {
				return empty, errFiles
			}
			if err := stageFile(h, body, opt, true); err != nil {
				return empty, err
			}
		} else {
			count, err := strconv.Atoi(h.Get("X-AirClip-File-Count"))
			if !desktop || err != nil || count < 1 || count > 1000 || len(h.Values("X-AirClip-File-Count")) != 1 || media != "multipart/mixed" || params["boundary"] == "" || len(params["boundary"]) > 70 || h.Get("Content-Type") != h.Get(protocol.HeaderMime) {
				return empty, errFiles
			}
			parts := multipart.NewReader(body, params["boundary"])
			for i := 0; i < count; i++ {
				part, err := parts.NextRawPart()
				if err != nil {
					return empty, errFiles
				}
				if err := stageFile(http.Header(part.Header), part, opt, false); err != nil {
					return empty, err
				}
			}
			if _, err := parts.NextRawPart(); err != io.EOF {
				return empty, errFiles
			}
		}
		return protocol.ClipboardSnapshot{Kind: "files"}, nil
	}
	return decode(h, io.LimitReader(body, maxBytes+1))
}
