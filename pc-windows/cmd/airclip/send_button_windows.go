package main

import (
	"math"
	"unsafe"
)

func (d *channelDialog) inputMode(message uint32, key uintptr) {
	keyboard := false
	switch message {
	case 0x100: // WM_KEYDOWN: Tab, arrow navigation, Space or Enter
		navigate := key == 9 || (key >= 37 && key <= 40)
		if !navigate && key != 32 && key != 13 {
			return
		}
		if navigate {
			d.pressedID = ""
		}
		keyboard = true
	case 0x201, 0x203, 0x204, 0x207: // Mouse down, including double-click
		d.pressedID = ""
	default:
		return
	}
	if keyboard != d.keyboardFocus {
		d.keyboardFocus = keyboard
		// The focused HWND need not change when the input device changes.
		for _, button := range []uintptr{d.cancel, d.confirm} {
			channelUser.NewProc("InvalidateRect").Call(button, 0, 0)
		}
	}
}

// Composite a 12 DIP rounded rectangle in a top-down 32-bit DIB. Distance
// from the outer edge gives one pixel of antialiasing at each contour. The
// keyboard ring and gap stay within the button so clipping never cuts it off.
func (d *channelDialog) drawButton(dc uintptr, r channelRect, fill uintptr, focus bool) {
	w, h := r.right-r.left, r.bottom-r.top
	if w <= 0 || h <= 0 || d.dpi == 0 {
		return
	}
	scale := float64(d.dpi) / 96
	radius := 12 * scale
	ring, gap := math.Round(2*scale), math.Round(scale)
	// COLORREF is 0xBBGGRR, DIB words are 0xRRGGBB.
	rgb := func(c uintptr) uint32 { return uint32((c&255)<<16 | c&0xff00 | (c>>16)&255) }
	base, edge, face := rgb(d.background), rgb(d.accent), rgb(fill)
	pixels := make([]uint32, int(w)*int(h))
	for y := range h {
		dy := max(0, radius-float64(min(y, h-1-y))-0.5)
		for x := range w {
			dx := max(0, radius-float64(min(x, w-1-x))-0.5)
			depth := radius - math.Sqrt(dx*dx+dy*dy)
			c := face
			switch {
			case !focus:
				c = buttonBlend(base, face, depth)
			case depth < ring-0.5:
				c = buttonBlend(base, edge, depth)
			case depth < ring+0.5:
				c = buttonBlend(edge, base, depth-ring)
			default:
				c = buttonBlend(base, face, depth-ring-gap)
			}
			pixels[y*w+x] = c
		}
	}
	header := [11]uint32{40, uint32(w), uint32(-h), 1 | 32<<16}
	lines, _, _ := channelGDI.NewProc("SetDIBitsToDevice").Call(dc, uintptr(r.left), uintptr(r.top), uintptr(w), uintptr(h), 0, 0, 0, uintptr(h), uintptr(unsafe.Pointer(&pixels[0])), uintptr(unsafe.Pointer(&header)), 0)
	if lines == 0 { // Preserve contrast on DCs that cannot accept a DIB.
		if focus {
			channelRound(dc, r, d.accent, int32(2*radius))
			r = channelRect{r.left + int32(ring), r.top + int32(ring), r.right - int32(ring), r.bottom - int32(ring)}
			channelRound(dc, r, d.background, int32(2*(radius-ring)))
			r = channelRect{r.left + int32(gap), r.top + int32(gap), r.right - int32(gap), r.bottom - int32(gap)}
			radius -= ring + gap
		}
		channelRound(dc, r, fill, int32(2*radius))
	}
}

func buttonBlend(a, b uint32, depth float64) uint32 {
	if depth <= -0.5 {
		return a
	}
	if depth >= 0.5 {
		return b
	}
	weight := uint32(256 * (depth + 0.5))
	var c uint32
	for shift := 0; shift < 24; shift += 8 {
		c |= (((a>>shift&255)*(256-weight) + (b>>shift&255)*weight + 128) >> 8) << shift
	}
	return c
}
