//go:build windows

package tray

import (
	"encoding/xml"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestSendNotificationProtocol(t *testing.T) {
	const title = `设备 </text><audio silent="true"/> & 甲`
	const body = `文件 2 件 <已送达> 🎉`
	for i, token := range []string{strings.Repeat("0", 32), strings.Repeat("af", 16)} {
		sound := i == 0
		var payload string
		if !sendToastHandled(title, body, sound, token, func() bool { return true }, func(s string) bool { payload = s; return true }) {
			t.Fatal("registered toast fell back")
		}
		var toast struct {
			XMLName    xml.Name `xml:"toast"`
			Activation string   `xml:"activationType,attr"`
			Launch     string   `xml:"launch,attr"`
			Text       []string `xml:"visual>binding>text"`
			Audio      *struct {
				Silent bool `xml:"silent,attr"`
			} `xml:"audio"`
		}
		if xml.Unmarshal([]byte(payload), &toast) != nil || toast.Activation != "protocol" || toast.Launch != "airclip-notice://open/"+token || strings.Count(payload, token) != 1 {
			t.Fatal("incorrect or ambiguous protocol payload")
		}
		if len(toast.Text) != 2 || toast.Text[0] != title || toast.Text[1] != body || (toast.Audio == nil) != sound || (!sound && !toast.Audio.Silent) {
			t.Fatal("text or sound policy changed")
		}
	}
}

func TestSendNotificationFallback(t *testing.T) {
	token := strings.Repeat("a", 32)
	unexpected := func(string) bool { t.Fatal("unexpected toast dispatch"); return true }
	for _, invalid := range []string{"", token[:31], token + "0", strings.ToUpper(token), token[:31] + "/", token[:31] + "\x00"} {
		if sendToastHandled("a", "b", false, invalid, func() bool { t.Fatal("queried registration for invalid token"); return true }, unexpected) {
			t.Fatal("invalid token accepted")
		}
	}
	if sendToastHandled("a", "b", true, token, func() bool { return false }, unexpected) || sendToastHandled("a", "b", true, token, func() bool { return true }, func(string) bool { return false }) {
		t.Fatal("missing balloon fallback")
	}
}

func TestSendNotificationRegistration(t *testing.T) {
	const exe = `C:\Synthetic App\AirClip.exe`
	const command = `"C:\Synthetic App\AirClip.exe" --airclip-notice "%1"`
	values := map[[2]string]string{
		{`Software\Classes\AppUserModelId\AirClip.Desktop.Send`, "DisplayName"}:       "AirClip",
		{`Software\Classes\AppUserModelId\AirClip.Desktop.Send`, "AirClipExecutable"}: exe,
		{`Software\Classes\airclip-notice`, "URL Protocol"}:                           "",
		{`Software\Classes\airclip-notice\shell\open\command`, ""}:                    command,
	}
	assoc := map[uintptr]string{1: command, 2: exe}
	matches := func(path string) bool {
		return sendRegistrationMatches(path, func(k, n, want string) bool { got, ok := values[[2]string{k, n}]; return ok && got == want }, func(kind uintptr) string { return assoc[kind] })
	}
	if !matches(exe) || matches(exe+".other") || matches("AirClip.exe") {
		t.Fatal("incorrect ownership check")
	}
	for key, value := range values {
		values[key] = value + " extra"
		if matches(exe) {
			t.Fatal("conflicting registration accepted")
		}
		values[key] = value
	}
	for key, value := range assoc {
		assoc[key] = value + ".other"
		if matches(exe) {
			t.Fatal("overridden association accepted")
		}
		assoc[key] = value
	}
}

func TestSendNotificationBalloon(t *testing.T) {
	a := NewApp(Callbacks{})
	for _, sound := range []bool{true, false} {
		title, body := strings.Repeat("甲", 62), strings.Repeat("乙", 254)
		nid := a.sendBalloon(title+"🎉", body+"🎉", sound)
		want := uint32(0x81)
		if !sound {
			want |= 0x10
		}
		if nid.uFlags != 0x10 || nid.dwInfoFlags != want || nid.uID != 1 || nid.szTip != [128]uint16{} {
			t.Fatal("unexpected tray flags or data")
		}
		if string(utf16.Decode(nid.szInfoTitle[:])) != title+"\x00\x00" || string(utf16.Decode(nid.szInfo[:])) != body+"\x00\x00" {
			t.Fatal("split UTF-16 surrogate")
		}
	}
}
