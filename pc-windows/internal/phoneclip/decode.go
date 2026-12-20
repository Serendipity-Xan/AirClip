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
	invalid := errors.New("来源设备返回的剪贴板格式无效")
	kind := h.Get(protocol.HeaderKind)
	if len(h.Values(protocol.HeaderKind)) != 1 {
		return empty, invalid
	}
	switch kind {
	case "empty":
		return empty, errors.New("来源设备剪贴板为空，请复制文本或图片后再试")
	case "error":
		if len(h.Values(protocol.HeaderMessage)) == 1 {
			switch protocol.DecodeHeaderValue(h.Get(protocol.HeaderMessage)) {
			case "拉取通知不可用，请解锁手机并打开 AirClip 后重试":
				return empty, errors.New("拉取通知不可用，请解锁手机并打开 AirClip 后重试")
			case "无法核实请求设备，请在手机刷新设备列表并检查局域网连接":
				return empty, errors.New("无法核实请求设备，请在手机刷新设备列表并检查局域网连接")
			case "请在来源设备刷新设备列表，确认请求方可见并开启对应传输通道后重试":
				return empty, errors.New("请在来源设备刷新设备列表，确认请求方可见并开启对应传输通道后重试")
			case "手机已取消本次拉取":
				return empty, errors.New("手机已取消本次拉取")
			case "当前中转服务的短时授权已过期，请打开手机 AirClip 后重试":
				return empty, errors.New("当前中转服务的短时授权已过期，请打开手机 AirClip 后重试")
			case "本次未发送":
				return empty, errors.New("来源设备本次未发送")
			case "拉取请求已过期，请重新拉取":
				return empty, errors.New("拉取请求已过期，请重新拉取")
			}
		}
		return empty, errors.New("来源设备无法共享此内容，请确认来源已解锁且 AirClip 在前台，文件无权读取时请使用系统分享")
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
		return empty, errors.New("未能完整读取来源设备剪贴板")
	}
	if len(data) > maxBytes {
		return empty, errors.New("来源设备剪贴板超过 25 MiB 实时拉取上限")
	}
	if kind == protocol.KindText {
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 || bytes.Contains(bytes.ToLower(data), []byte("airclip://pair")) {
			return empty, errors.New("来源设备剪贴板包含配对信息或无效文本")
		}
	} else {
		size, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || int64(size.Width)*int64(size.Height) > 32<<20 {
			return empty, errors.New("来源设备图片无效或尺寸过大")
		}
		if _, err = png.Decode(bytes.NewReader(data)); err != nil {
			return empty, invalid
		}
	}
	return protocol.ClipboardSnapshot{Kind: kind, MimeType: media, Body: data}, nil
}
