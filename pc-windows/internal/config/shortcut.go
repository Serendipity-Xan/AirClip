package config

import (
	"fmt"
	"strings"
)

// ParseShortcut parses the independent keyboard shortcuts, without changing the
// historical drag shortcut grammar accepted by ParseHotkey.
func ParseShortcut(raw string) (HotkeySpec, error) {
	var spec HotkeySpec
	tokens := strings.Split(strings.TrimSpace(raw), "+")
	for _, token := range tokens {
		t := strings.ToUpper(strings.TrimSpace(token))
		switch t {
		case "CTRL", "CONTROL":
			if spec.Ctrl {
				return HotkeySpec{}, fmt.Errorf("重复的修饰键: %s", token)
			}
			spec.Ctrl = true
		case "SHIFT":
			if spec.Shift {
				return HotkeySpec{}, fmt.Errorf("重复的修饰键: %s", token)
			}
			spec.Shift = true
		case "ALT":
			if spec.Alt {
				return HotkeySpec{}, fmt.Errorf("重复的修饰键: %s", token)
			}
			spec.Alt = true
		default:
			if spec.KeyName != "" {
				return HotkeySpec{}, fmt.Errorf("重复的触发键: %s", token)
			}
			vk, name, ok := shortcutKey(t)
			if !ok {
				return HotkeySpec{}, fmt.Errorf("不支持的快捷键按键: %s", token)
			}
			spec.VKCode, spec.KeyName = vk, name
		}
	}
	if spec.KeyName == "" {
		return HotkeySpec{}, fmt.Errorf("请指定快捷键按键")
	}
	isFunction := spec.VKCode >= 0x70 && spec.VKCode <= 0x7b
	isNavigation := spec.VKCode >= 0x21 && spec.VKCode <= 0x28
	if !spec.Ctrl && !spec.Alt && !(isFunction || (spec.Shift && isNavigation)) {
		return HotkeySpec{}, fmt.Errorf("快捷键需要 Ctrl 或 Alt 修饰键")
	}
	if spec.Ctrl && !spec.Alt && !spec.Shift && strings.Contains("CVXAZ", spec.KeyName) && len(spec.KeyName) == 1 {
		return HotkeySpec{}, fmt.Errorf("不能占用常用编辑快捷键")
	}
	return spec, nil
}

// ValidateShortcuts returns canonical bindings, permitting empty unbound slots.
func ValidateShortcuts(files, clip, pull string) (string, string, string, error) {
	keys := []string{files, clip, pull}
	seen := make(map[string]bool)
	for i, raw := range keys {
		if strings.TrimSpace(raw) == "" {
			keys[i] = ""
			continue
		}
		spec, err := ParseShortcut(raw)
		if err != nil {
			return "", "", "", fmt.Errorf("快捷键 %d: %w", i+1, err)
		}
		keys[i] = spec.Canonical()
		if seen[keys[i]] {
			return "", "", "", fmt.Errorf("快捷键不能重复: %s", keys[i])
		}
		seen[keys[i]] = true
	}
	return keys[0], keys[1], keys[2], nil
}

type shortcutKeyInfo struct {
	vk   uint32
	name string
}

func shortcutKey(upper string) (uint32, string, bool) {
	if vk, name, ok := parseKeyToken(upper); ok {
		return vk, name, true
	}
	if len(upper) == 7 && strings.HasPrefix(upper, "NUMPAD") && upper[6] >= '0' && upper[6] <= '9' {
		return 0x60 + uint32(upper[6]-'0'), "Numpad" + upper[6:], true
	}
	keys := map[string]shortcutKeyInfo{
		"LEFT": {0x25, "Left"}, "ARROWLEFT": {0x25, "Left"}, "UP": {0x26, "Up"}, "ARROWUP": {0x26, "Up"},
		"RIGHT": {0x27, "Right"}, "ARROWRIGHT": {0x27, "Right"}, "DOWN": {0x28, "Down"}, "ARROWDOWN": {0x28, "Down"},
		"SPACE": {0x20, "Space"}, "HOME": {0x24, "Home"}, "END": {0x23, "End"}, "PAGEUP": {0x21, "PageUp"}, "PAGEDOWN": {0x22, "PageDown"},
		"NUMPADADD": {0x6b, "NumpadAdd"}, "NUMPADSUBTRACT": {0x6d, "NumpadSubtract"}, "NUMPADMULTIPLY": {0x6a, "NumpadMultiply"}, "NUMPADDIVIDE": {0x6f, "NumpadDivide"}, "NUMPADDECIMAL": {0x6e, "NumpadDecimal"},
		"BACKQUOTE": {0xc0, "Backquote"}, "`": {0xc0, "Backquote"}, "MINUS": {0xbd, "Minus"}, "-": {0xbd, "Minus"}, "EQUAL": {0xbb, "Equal"}, "=": {0xbb, "Equal"},
		"BRACKETLEFT": {0xdb, "BracketLeft"}, "[": {0xdb, "BracketLeft"}, "BRACKETRIGHT": {0xdd, "BracketRight"}, "]": {0xdd, "BracketRight"},
		"BACKSLASH": {0xdc, "Backslash"}, "\\": {0xdc, "Backslash"}, "SEMICOLON": {0xba, "Semicolon"}, ";": {0xba, "Semicolon"},
		"QUOTE": {0xde, "Quote"}, "'": {0xde, "Quote"}, "COMMA": {0xbc, "Comma"}, ",": {0xbc, "Comma"}, "PERIOD": {0xbe, "Period"}, ".": {0xbe, "Period"}, "SLASH": {0xbf, "Slash"}, "/": {0xbf, "Slash"},
	}
	key, ok := keys[upper]
	return key.vk, key.name, ok
}
