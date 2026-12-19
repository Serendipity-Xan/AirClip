package config

import "runtime"

// DropPosition stores only the last edge. Percent spans the free travel of
// the panel, from left to right or from top to bottom (including both ends).
type DropPosition struct {
	Edge    string `json:"edge"`
	Percent int    `json:"percent"`
}

func (p DropPosition) Valid() bool {
	switch p.Edge {
	case "top", "bottom", "left", "right":
		return p.Percent >= 0 && p.Percent <= 100
	}
	return false
}

func (c *Config) normalizeDropPosition() {
	if runtime.GOOS == "windows" && !c.DropPosition.Valid() {
		c.DropPosition = DropPosition{Edge: "top", Percent: 50}
	}
}
