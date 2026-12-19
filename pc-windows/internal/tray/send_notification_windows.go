//go:build windows

package tray

import (
	"encoding/xml"
	"strings"
	"unsafe"
)

const (
	sendAUMID            = "AirClip.Desktop.Send"
	sendScheme           = "airclip-notice"
	niifNoSound          = 0x10
	niifRespectQuietTime = 0x80
)

// ShowSendNotification accepts display-safe text, never paths or transfer data.
// Only protocol toasts have a per-notification identity. NIN_BALLOONUSERCLICK
// identifies the shared tray icon, not a batch: never store a last-click token.
func (a *App) ShowSendNotification(title, body string, sound bool, token string) {
	if body == "" || strings.ContainsRune(body, 0) || strings.ContainsRune(title, 0) {
		return // An empty NIF_INFO body dismisses a previous notification.
	}
	a.postUI(func() {
		if sendToastHandled(title, body, sound, token, sendRegistered, showWinRTToast) {
			return
		}
		nid := a.sendBalloon(title, body, sound)
		procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
	})
}

func (a *App) sendBalloon(title, body string, sound bool) notifyIconDataW {
	nid := a.baseNID()
	nid.uFlags = nifInfo
	nid.dwInfoFlags = niifInfo | niifRespectQuietTime
	if !sound {
		nid.dwInfoFlags |= niifNoSound
	}
	copyField := func(dst []uint16, s string) {
		copyUTF16(dst, s)
		// Do not leave half an astral character at the truncation boundary.
		if last := len(dst) - 2; dst[last] >= 0xd800 && dst[last] <= 0xdbff {
			dst[last] = 0
		}
	}
	copyField(nid.szInfoTitle[:], title)
	copyField(nid.szInfo[:], body)
	return nid
}

// True includes suppression by Windows. Never bypass that with a balloon.
func sendToastHandled(title, body string, sound bool, token string, registered func() bool, show func(string) bool) bool {
	if len(token) != 32 || strings.Trim(token, "0123456789abcdef") != "" || !registered() {
		return false
	}
	var b strings.Builder
	b.WriteString(`<toast activationType="protocol" launch="` + sendScheme + `://open/` + token + `"><visual><binding template="ToastGeneric"><text>`)
	xml.EscapeText(&b, []byte(title))
	b.WriteString(`</text><text>`)
	xml.EscapeText(&b, []byte(body))
	b.WriteString(`</text></binding></visual>`)
	if !sound {
		b.WriteString(`<audio silent="true"/>`)
	}
	b.WriteString(`</toast>`)
	return show(b.String())
}
