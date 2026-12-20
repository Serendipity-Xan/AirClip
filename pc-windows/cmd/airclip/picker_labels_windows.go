package main

import (
	"fmt"
	"strings"

	"airclip/pc-windows/internal/protocol"
)

// The send and pull callers supply different accessible labels. Strip only
// their exact generated suffix, never a middle dot that is part of the alias.
func (r pickerRow) displayName() string {
	label := r.Label
	if r.ID != "" {
		for _, tail := range []string{r.ID, protocol.IDHint(r.ID)} {
			if s, ok := strings.CutSuffix(label, " · "+tail); ok {
				label = s
				if !r.source && r.Platform != "" {
					label = strings.TrimSuffix(label, " "+r.Platform)
				}
				break
			}
		}
	}
	if name := strings.Join(strings.Fields(strings.ReplaceAll(label, "\x00", " ")), " "); name != "" {
		return name
	}
	return r.ID
}

// Keep a separate, fixed-width hint column for duplicate names. When the
// last six characters collide, shift the hint to a distinct part of the ID.
// None of the display strings participate in identity or shortcut lookup.
func (p *pickerSnapshot) prepareNames() {
	groups := make(map[string][]int)
	for i := range p.rows {
		r := &p.rows[i]
		r.name, r.hint = r.displayName(), ""
		key := strings.ToLower(r.name)
		groups[key] = append(groups[key], i)
	}
	for _, group := range groups {
		if len(group) < 2 {
			continue
		}
		// Compare aligned windows, starting at the tail. A common offset
		// makes each label meaningful even for IDs with identical suffixes.
		ids := make([][]rune, len(group))
		longest := 0
		for j, i := range group {
			ids[j] = []rune(p.rows[i].ID)
			longest = max(longest, len(ids[j]))
		}
		counts := make(map[string]int)
		for offset := 0; offset < longest; offset++ {
			clear(counts)
			for j, id := range ids {
				start := max(0, len(id)-6-offset)
				hint := string(id[start:min(len(id), start+6)])
				p.rows[group[j]].hint = hint
				counts[hint]++
			}
			if len(counts) == len(group) {
				break
			}
		}
		for _, i := range group {
			if counts[p.rows[i].hint] > 1 {
				p.rows[i].hint = p.rows[i].ID
			}
		}
	}
}

// Display only. Use the picker's offset when two like-named devices have
// identical suffixes. The confirmation still carries the original full ID.
func confirmationHint(peer protocol.DeviceInfo, peers []protocol.DeviceInfo, aliases map[string]string) string {
	name := channelName(peer.DisplayName())
	group := pickerSnapshot{rows: []pickerRow{{ID: peer.DeviceID, Label: name}}}
	for _, other := range peers {
		if other.DeviceID == peer.DeviceID || other.DeviceID == "" {
			continue
		}
		if alias := aliases[other.DeviceID]; alias != "" {
			other.Name = alias
		}
		if strings.EqualFold(channelName(other.DisplayName()), name) {
			group.rows = append(group.rows, pickerRow{ID: other.DeviceID, Label: name})
		}
	}
	if len(group.rows) > 1 {
		group.prepareNames()
		if hint := group.rows[0].hint; hint != "" && hint != peer.DeviceID {
			return "…" + hint
		}
	}
	return peer.Hint()
}

func (r pickerRow) status() string {
	switch {
	case r.disabled && r.reason != "":
		return r.reason
	case r.disabled:
		return "已失效"
	case r.checking:
		return "确认中"
	case r.Online:
		return "在线"
	case r.isDefault:
		return "默认离线"
	}
	return "离线"
}

func (p *pickerSnapshot) keyLabel(i int, plus string) string {
	r := p.rows[i]
	key := fmt.Sprint(r.Number)
	if n := r.Number; !r.disabled && n >= 1 && n <= 9 && p.shortcuts[n] == i+1 {
		return "Ctrl" + plus + key
	}
	return key
}
