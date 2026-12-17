package phoneclip

import (
	"bytes"
	"errors"
	"image/png"
	"io"
	"mime"
	"net/http"
	"strings"
	"unicode/utf8"

	"airclip/pc-windows/internal/protocol"
)

const maxBytes = 25 << 20

// Do not forward arbitrary peer messages, filenames or clipboard bytes to UI
// error logs. The native caller only needs the validated type and bytes.
func decode(h http.Header, reader io.Reader) (protocol.ClipboardSnapshot, error) {
	var empty protocol.ClipboardSnapshot
	invalid := errors.New("手机返回的剪贴板格式无效")
	kind := h.Get(protocol.HeaderKind)
	if len(h.Values(protocol.HeaderKind)) != 1 {
		return empty, invalid
	}
	switch kind {
	case "empty":
		return empty, errors.New("手机剪贴板为空，请复制文本或图片后再试")
	case "error":
		return empty, errors.New("手机无法共享此内容，请保持 AirClip 在前台并复制非敏感文本或图片")
	case protocol.KindText, protocol.KindImage:
	default:
		return empty, invalid
	}
	media, params, err := mime.ParseMediaType(h.Get(protocol.HeaderMime))
	if len(h.Values(protocol.HeaderMime)) != 1 || err != nil {
		return empty, invalid
	}
	if kind == protocol.KindText {
		if media != "text/plain" || (params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) {
			return empty, invalid
		}
	} else if media != "image/png" {
		return empty, invalid
	}
	data, err := io.ReadAll(reader)
	if err != nil || len(data) == 0 {
		return empty, errors.New("未能完整读取手机剪贴板")
	}
	if len(data) > maxBytes {
		return empty, errors.New("手机剪贴板超过 25 MiB 实时拉取上限")
	}
	if kind == protocol.KindText {
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 || bytes.Contains(bytes.ToLower(data), []byte("airclip://pair")) {
			return empty, errors.New("手机剪贴板包含配对信息或无效文本")
		}
	} else {
		size, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || int64(size.Width)*int64(size.Height) > 32<<20 {
			return empty, errors.New("手机图片无效或尺寸过大")
		}
		if _, err = png.Decode(bytes.NewReader(data)); err != nil {
			return empty, invalid
		}
	}
	return protocol.ClipboardSnapshot{Kind: kind, MimeType: media, Body: data}, nil
}
