package config

import (
	"errors"
	"fmt"
	"strings"
)

const (
	DefaultQuickSendHotkey = "Ctrl+Shift+MouseLeft"

	MouseTriggerNone   = ""
	MouseTriggerLeft   = "MouseLeft"
	MouseTriggerMiddle = "MouseMiddle"
	MouseTriggerRight  = "MouseRight"
)

// HotkeySpec represents a parsed global quick-send / drag-drop hotkey.
// Either MouseButton is non-empty (MouseLeft / MouseMiddle / MouseRight) OR KeyName is non-empty (A-Z, 0-9, F1-F12).
type HotkeySpec struct {
	Ctrl        bool
	Shift       bool
	Alt         bool
	MouseButton string // "", "MouseLeft", "MouseMiddle", "MouseRight"
	KeyName     string // "", "A".."Z", "0".."9", "F1".."F12"
	VKCode      uint32 // Win32 virtual key code when KeyName != ""
}

// IsMouse reports whether the hotkey uses a mouse button trigger.
func (h HotkeySpec) IsMouse() bool {
	return h.MouseButton != ""
}

// IsDragTrigger reports whether the hotkey activates the floating file drag drop-zone
// (Windows Explorer supports dragging files with Left or Right mouse button).
func (h HotkeySpec) IsDragTrigger() bool {
	return h.MouseButton == MouseTriggerLeft || h.MouseButton == MouseTriggerRight
}

// Canonical formats HotkeySpec into a normalized config string (e.g. "Ctrl+Shift+MouseLeft").
func (h HotkeySpec) Canonical() string {
	var parts []string
	if h.Ctrl {
		parts = append(parts, "Ctrl")
	}
	if h.Shift {
		parts = append(parts, "Shift")
	}
	if h.Alt {
		parts = append(parts, "Alt")
	}
	if h.MouseButton != "" {
		parts = append(parts, h.MouseButton)
	} else if h.KeyName != "" {
		parts = append(parts, h.KeyName)
	}
	return strings.Join(parts, "+")
}

// DisplayLabel returns a Chinese-friendly shortcut label (e.g. "Ctrl+Shift+鼠标左键").
func (h HotkeySpec) DisplayLabel() string {
	var parts []string
	if h.Ctrl {
		parts = append(parts, "Ctrl")
	}
	if h.Shift {
		parts = append(parts, "Shift")
	}
	if h.Alt {
		parts = append(parts, "Alt")
	}
	switch h.MouseButton {
	case MouseTriggerLeft:
		parts = append(parts, "鼠标左键")
	case MouseTriggerMiddle:
		parts = append(parts, "鼠标中键")
	case MouseTriggerRight:
		parts = append(parts, "鼠标右键")
	default:
		if h.KeyName != "" {
			parts = append(parts, h.KeyName)
		}
	}
	return strings.Join(parts, "+")
}

// ParseHotkey parses a shortcut specification like "Ctrl+Shift+MouseLeft" or "Ctrl+Alt+S".
func ParseHotkey(raw string) (HotkeySpec, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return HotkeySpec{}, errors.New("热键不能为空")
	}
	tokens := strings.Split(trimmed, "+")
	var spec HotkeySpec
	for _, tok := range tokens {
		t := strings.TrimSpace(tok)
		if t == "" {
			continue
		}
		upper := strings.ToUpper(t)
		switch upper {
		case "CTRL", "CONTROL":
			spec.Ctrl = true
		case "SHIFT":
			spec.Shift = true
		case "ALT":
			spec.Alt = true
		case "MOUSELEFT", "LBUTTON", "LEFT", "鼠标左键", "左键":
			if spec.MouseButton != "" || spec.KeyName != "" {
				return HotkeySpec{}, fmt.Errorf("重复的触发键: %q", t)
			}
			spec.MouseButton = MouseTriggerLeft
		case "MOUSEMIDDLE", "MBUTTON", "MIDDLE", "鼠标中键", "中键":
			if spec.MouseButton != "" || spec.KeyName != "" {
				return HotkeySpec{}, fmt.Errorf("重复的触发键: %q", t)
			}
			spec.MouseButton = MouseTriggerMiddle
		case "MOUSERIGHT", "RBUTTON", "RIGHT", "鼠标右键", "右键":
			if spec.MouseButton != "" || spec.KeyName != "" {
				return HotkeySpec{}, fmt.Errorf("重复的触发键: %q", t)
			}
			spec.MouseButton = MouseTriggerRight
		default:
			if spec.MouseButton != "" || spec.KeyName != "" {
				return HotkeySpec{}, fmt.Errorf("重复的触发键: %q", t)
			}
			vk, canonKey, ok := parseKeyToken(upper)
			if !ok {
				return HotkeySpec{}, fmt.Errorf("不支持的热键按键: %q", t)
			}
			spec.KeyName = canonKey
			spec.VKCode = vk
		}
	}

	if spec.MouseButton == "" && spec.KeyName == "" {
		return HotkeySpec{}, errors.New("请指定鼠标键（左/中/右键）或键盘按键")
	}
	if !spec.Ctrl && !spec.Shift && !spec.Alt {
		// Require at least one modifier for mouse buttons or regular letter/digit keys to avoid hijacking normal input.
		isFunctionKey := strings.HasPrefix(spec.KeyName, "F") && len(spec.KeyName) >= 2
		if spec.MouseButton != "" || !isFunctionKey {
			return HotkeySpec{}, errors.New("热键至少需要包含 Ctrl、Shift 或 Alt 中的一个修饰键")
		}
	}
	return spec, nil
}

// NormalizeHotkey validates raw and returns its canonical string, falling back to DefaultQuickSendHotkey if invalid.
func NormalizeHotkey(raw string) string {
	spec, err := ParseHotkey(raw)
	if err != nil {
		return DefaultQuickSendHotkey
	}
	return spec.Canonical()
}

func parseKeyToken(upper string) (vk uint32, canon string, ok bool) {
	if len(upper) == 1 {
		c := upper[0]
		if c >= 'A' && c <= 'Z' {
			return uint32(c), upper, true
		}
		if c >= '0' && c <= '9' {
			return uint32(c), upper, true
		}
	}
	switch upper {
	case "F1":
		return 0x70, "F1", true
	case "F2":
		return 0x71, "F2", true
	case "F3":
		return 0x72, "F3", true
	case "F4":
		return 0x73, "F4", true
	case "F5":
		return 0x74, "F5", true
	case "F6":
		return 0x75, "F6", true
	case "F7":
		return 0x76, "F7", true
	case "F8":
		return 0x77, "F8", true
	case "F9":
		return 0x78, "F9", true
	case "F10":
		return 0x79, "F10", true
	case "F11":
		return 0x7A, "F11", true
	case "F12":
		return 0x7B, "F12", true
	}
	return 0, "", false
}
