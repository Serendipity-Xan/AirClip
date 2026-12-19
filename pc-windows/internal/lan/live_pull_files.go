package lan

import (
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

// Check the original requester, route and group on each block, including writes
// made by multipart.Writer. Never synthesize a successful end after an error.
type livePullWriter struct {
	w      http.ResponseWriter
	active func() bool
}

const livePullBlock = 256 << 10

func (b livePullWriter) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		if !b.active() {
			return total, context.Canceled
		}
		size := min(len(p), livePullBlock)
		n, err := b.w.Write(p[:size])
		total += n
		if err != nil {
			return total, err
		}
		if n != size {
			return total, io.ErrShortWrite
		}
		p = p[n:]
	}
	return total, nil
}

func (f LiveClipboardFile) matches(file *os.File) bool {
	info, err := file.Stat()
	return err == nil && info.Mode().IsRegular() && os.SameFile(info, f.Info) && info.Size() == f.Info.Size() && info.ModTime().Equal(f.Info.ModTime())
}

func writeLiveFiles(body livePullWriter, cfg config.Config, result LiveClipboardResult, opts LivePullOptions, admit func() bool) {
	w, files := body.w, result.Files
	if len(files) == 0 || len(files) > MaxLivePullFiles {
		w.WriteHeader(http.StatusConflict)
		return
	}
	for _, f := range files {
		if f.Open == nil || f.Info == nil || !f.Info.Mode().IsRegular() || f.Info.Size() < 0 ||
			f.Name == "" || f.Name == "." || f.Name == ".." || !utf8.ValidString(f.Name) || strings.ContainsAny(f.Name, "\\/:\x00\r\n") {
			w.WriteHeader(http.StatusConflict)
			return
		}
	}
	kind := opts.FileKind(len(files), files[0].Info.Size())
	if kind == "" || result.Kind != kind {
		w.WriteHeader(http.StatusConflict)
		return
	}
	var parts *multipart.Writer
	mimeType := "application/octet-stream"
	if kind == "files" {
		parts = multipart.NewWriter(body)
		mimeType = "multipart/mixed; boundary=" + parts.Boundary()
	}
	buf := make([]byte, livePullBlock)
	for i, f := range files {
		if !body.active() {
			if i == 0 {
				w.WriteHeader(http.StatusForbidden)
			}
			return
		}
		file, err := f.Open()
		if err != nil || file == nil || !f.matches(file) {
			if file != nil {
				file.Close()
			}
			if i == 0 {
				w.WriteHeader(http.StatusConflict)
			}
			return
		}
		name, size := protocol.EncodeHeaderValue(f.Name), strconv.FormatInt(f.Info.Size(), 10)
		if i == 0 {
			if !admit() {
				file.Close()
				return
			}
			clipboardHeaders(w.Header(), cfg, kind, mimeType)
			if parts == nil {
				w.Header().Set(protocol.HeaderFilename, name)
				w.Header().Set("Content-Length", size)
			} else {
				w.Header().Set("X-AirClip-File-Count", strconv.Itoa(len(files)))
			}
			w.WriteHeader(http.StatusOK)
			if err := http.NewResponseController(w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
				file.Close()
				return
			}
		}
		var dest io.Writer = body
		if parts != nil {
			dest, err = parts.CreatePart(textproto.MIMEHeader{
				protocol.HeaderFilename: {name},
				"Content-Length":        {size},
				"Content-Type":          {"application/octet-stream"},
			})
		}
		var n int64
		if err == nil {
			n, err = io.CopyBuffer(dest, io.LimitReader(file, f.Info.Size()), buf)
		}
		complete := err == nil && n == f.Info.Size() && f.matches(file)
		if file.Close() != nil || !complete {
			return
		}
	}
	if parts != nil {
		_ = parts.Close()
	}
}
