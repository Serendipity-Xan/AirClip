package main

import (
	"errors"

	"airclip/pc-windows/internal/config"
)

// Only the ordered branch of the desktop pipe handles preview commands.
// Commit at slider release, on each discrete step and on exit (including EOF).
// A snapshot received during a drag must never overwrite the live position.
type desktopDropPreview struct {
	show     func(config.DropPosition, bool)
	active   bool
	position config.DropPosition
}

func (p *desktopDropPreview) apply(store *config.Store, q command) (any, error) {
	invalid := errors.New("投递浮窗位置无效，请重新打开位置设置")
	if q.State == "begin" {
		if p.show == nil {
			return nil, errors.New("投递浮窗不可用")
		}
		if !p.active {
			p.position = store.Get().DropPosition
			p.active = true
			p.show(p.position, true)
		}
		return p.position, nil
	}
	if !p.active {
		if q.State == "end" {
			return nil, nil
		}
		return nil, invalid
	}
	switch q.State {
	case "move", "step":
		next := config.DropPosition{Edge: q.Value, Percent: q.Mask}
		if !next.Valid() {
			return nil, invalid
		}
		if next.Edge != p.position.Edge {
			next.Percent = 50
		}
		p.position = next
		p.show(next, true)
		if q.State == "move" {
			return nil, nil
		}
	case "end":
		p.active = false
		p.show(p.position, false)
	case "save":
	default:
		return nil, invalid
	}
	if store.Get().DropPosition != p.position {
		if _, err := store.Update(func(c *config.Config) { c.DropPosition = p.position }); err != nil {
			return nil, errors.New("投递浮窗位置保存失败，请检查配置文件写入权限")
		}
	}
	return p.position, nil
}
