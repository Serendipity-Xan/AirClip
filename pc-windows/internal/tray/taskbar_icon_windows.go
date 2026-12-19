package tray

import (
	"image"
	"image/color"
	"math"
	"strconv"
	"sync"
)

// Use the embedded 24px frame without the tray's connectivity dot or tint.
var taskbarBase = sync.OnceValue(func() *image.NRGBA { return loadBaseTrayIcon(24) })

// TaskbarIconDIB returns a 32x32 BGRA icon resource for CreateIconFromResourceEx.
// Percent is clamped to 0..100; colorHex is #RRGGBB (default #FF8A1F).
// Paused and reconnecting keep the arc, waiting clears it. Other states run normally.
func TaskbarIconDIB(percent int, state, colorHex string) []byte {
	if state == "waiting" {
		percent = 0
	}
	sweep := float64(max(0, min(100, percent))) * (2 * math.Pi / 100)
	fill := color.NRGBA{255, 138, 31, 255}
	if len(colorHex) == 7 && colorHex[0] == '#' {
		if rgb, err := strconv.ParseUint(colorHex[1:], 16, 24); err == nil {
			fill = color.NRGBA{uint8(rgb >> 16), uint8(rgb >> 8), uint8(rgb), 255}
		}
	}

	base := taskbarBase()
	img := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	for y := range 32 {
		for x := range 32 {
			center := base.NRGBAAt(x-4, y-4)
			// Box-filter 4x4 samples in premultiplied space, then return to
			// straight alpha for the DIB. This also smooths the moving arc end.
			const grid = 4
			var r, g, b, a int
			for j := range grid {
				for i := range grid {
					sx := float64(x) + (float64(i)+0.5)/grid
					sy := float64(y) + (float64(j)+0.5)/grid
					c := taskbarSample(sx, sy, sweep, state, center, fill)
					r += int(c.R) * int(c.A)
					g += int(c.G) * int(c.A)
					b += int(c.B) * int(c.A)
					a += int(c.A)
				}
			}
			if a != 0 {
				img.SetNRGBA(x, y, color.NRGBA{
					R: uint8((r + a/2) / a), G: uint8((g + a/2) / a), B: uint8((b + a/2) / a),
					A: uint8((a + grid*grid/2) / (grid * grid)),
				})
			}
		}
	}
	return encodeIconDIB(img)
}

func taskbarSample(x, y, sweep float64, state string, center, fill color.NRGBA) color.NRGBA {
	if x >= 18 && y >= 18 {
		if badge := taskbarBadge(x-25, y-25, state); badge.A != 0 {
			return badge
		}
	}
	dx, dy := x-16, y-16
	r2 := dx*dx + dy*dy
	switch {
	case r2 <= 11*11:
		return center
	case r2 < 12*12 || r2 > 16*16:
		return color.NRGBA{}
	}
	// Screen Y increases downwards: measure clockwise from twelve o'clock.
	angle := math.Atan2(dx, -dy)
	if angle < 0 {
		angle += 2 * math.Pi
	}
	if angle < sweep {
		return fill
	}
	return color.NRGBA{A: 255}
}

func taskbarBadge(x, y float64, state string) color.NRGBA {
	r2 := x*x + y*y
	if r2 > 7*7 {
		return color.NRGBA{}
	}
	black, white := color.NRGBA{A: 255}, color.NRGBA{255, 255, 255, 255}
	ink := false
	switch state {
	case "waiting": // Clock face with hands pointing up and right.
		ink = (r2 <= 6*6 && r2 > 4.5*4.5) ||
			(math.Abs(x) < 1 && y >= -3.5 && y < 1) ||
			(math.Abs(y) < 1 && x >= 0 && x < 3)
	case "paused":
		ink = r2 <= 5.75*5.75 && !(math.Abs(y) < 3 && math.Abs(x) >= 1 && math.Abs(x) < 3)
	case "reconnecting": // Separated cable ends and a diagonal break.
		plug := (math.Abs(x) >= 2.5 && math.Abs(x) <= 4.5 && math.Abs(y) <= 2) ||
			(math.Abs(x) >= 4.5 && math.Abs(y) <= 0.875)
		slash := math.Abs(x+0.55*y) < 0.95 && math.Abs(y) < 4
		ink = r2 <= 5.75*5.75 && !plug && !slash
	default:
		return color.NRGBA{}
	}
	if ink {
		return black
	}
	return white
}
