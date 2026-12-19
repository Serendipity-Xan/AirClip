package tray

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// Read the actual bottom-up BGRA bytes, not the renderer's intermediate image.
func taskbarPixels(t *testing.T, dib []byte) *image.NRGBA {
	t.Helper()
	le := binary.LittleEndian
	if len(dib) != 4264 || le.Uint32(dib) != 40 || le.Uint32(dib[4:]) != 32 || le.Uint32(dib[8:]) != 64 || le.Uint16(dib[14:]) != 32 {
		t.Fatalf("invalid taskbar DIB, size %d", len(dib))
	}
	img := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	for y := range 32 {
		for x := range 32 {
			i := 40 + ((31-y)*32+x)*4
			c := color.NRGBA{dib[i+2], dib[i+1], dib[i], dib[i+3]}
			masked := dib[40+4096+(31-y)*4+x/8]&(0x80>>(x%8)) != 0
			if masked != (c.A == 0) {
				t.Fatalf("AND mask disagrees with alpha at %d,%d", x, y)
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

func TestTaskbarIconArc(t *testing.T) {
	points := []image.Point{{25, 6}, {25, 25}, {6, 25}, {6, 6}}
	for q := 0; q <= 4; q++ {
		img := taskbarPixels(t, TaskbarIconDIB(q*25, "running", ""))
		for i, p := range points {
			want := color.NRGBA{A: 255}
			if i < q {
				want = color.NRGBA{255, 138, 31, 255}
			}
			if got := img.NRGBAAt(p.X, p.Y); got != want {
				t.Errorf("%d%% at %v: got %v want %v", q*25, p, got, want)
			}
		}
	}
	if !bytes.Equal(TaskbarIconDIB(-1, "running", ""), TaskbarIconDIB(0, "running", "")) ||
		!bytes.Equal(TaskbarIconDIB(101, "running", "#xyz123"), TaskbarIconDIB(100, "running", "#FF8A1F")) {
		t.Error("progress clamp or color fallback failed")
	}
}

func TestTaskbarIconCenterAndEdges(t *testing.T) {
	base := loadBaseTrayIcon(24)
	for _, state := range []string{"running", "waiting", "paused", "reconnecting"} {
		img := taskbarPixels(t, TaskbarIconDIB(63, state, ""))
		// Check the lightning bolt, excluding the lower-right badge area.
		for y := 9; y < 23; y++ {
			for x := 11; x < 21; x++ {
				if y >= 19 && x >= 18 {
					continue
				}
				if img.NRGBAAt(x, y) != base.NRGBAAt(x-4, y-4) {
					t.Fatalf("%s changed app icon at %d,%d", state, x, y)
				}
			}
		}
		if img.NRGBAAt(0, 0).A != 0 || img.NRGBAAt(15, 4).A != 0 {
			t.Errorf("%s filled outer corner or ring gap", state)
		}
		if a := img.NRGBAAt(12, 0).A; a == 0 || a == 255 {
			t.Errorf("%s outer edge is not antialiased: alpha %d", state, a)
		}
	}
}

func TestTaskbarIconStates(t *testing.T) {
	black, white := color.NRGBA{A: 255}, color.NRGBA{255, 255, 255, 255}
	custom := color.NRGBA{18, 171, 239, 255}
	const hex = "#12abEF"
	waiting := TaskbarIconDIB(95, "waiting", hex)
	if !bytes.Equal(waiting, TaskbarIconDIB(0, "waiting", "")) {
		t.Error("waiting must ignore both progress and color")
	}
	for _, tc := range []struct {
		state                    string
		arc, left, middle, right color.NRGBA
	}{
		{"waiting", black, white, black, black},       // clock hand to the right
		{"paused", custom, white, black, white},       // two white bars
		{"reconnecting", custom, black, white, black}, // slash between plugs
	} {
		img := taskbarPixels(t, TaskbarIconDIB(50, tc.state, hex))
		check := func(x, y int, want color.NRGBA) {
			t.Helper()
			if got := img.NRGBAAt(x, y); got != want {
				t.Errorf("%s at %d,%d: got %v want %v", tc.state, x, y, got, want)
			}
		}
		check(29, 15, tc.arc)
		check(2, 15, black)
		check(23, 24, tc.left)
		check(24, 25, tc.middle)
		check(26, 25, tc.right)
		switch tc.state {
		case "waiting":
			check(24, 22, black)
		case "reconnecting":
			check(21, 25, white)
			check(28, 25, white)
		}
	}
}

// Set AIRCLIP_TASKBAR_PREVIEW_DIR to keep the sheet. No desktop is involved.
func TestTaskbarIconPreview(t *testing.T) {
	dir := os.Getenv("AIRCLIP_TASKBAR_PREVIEW_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	cases := []struct {
		state      string
		percent    int
		hex, label string
	}{
		{"waiting", 0, "", "Waiting"},
		{"running", 0, "", "0%"},
		{"running", 25, "", "25%"},
		{"running", 63, "", "63%"},
		{"paused", 63, "", "Paused 63%"},
		{"reconnecting", 63, "", "Reconnect 63%"},
		{"running", 100, "", "100%"},
		{"running", 75, "#10B981", "75% #10B981"},
	}
	const w, h = 124, 204
	sheet := image.NewNRGBA(image.Rect(0, 0, w*len(cases), 2*h))
	for row, bg := range []color.NRGBA{{244, 246, 250, 255}, {42, 45, 51, 255}} {
		top := row * h
		draw.Draw(sheet, image.Rect(0, top, sheet.Bounds().Dx(), top+h), image.NewUniform(bg), image.Point{}, draw.Src)
		label := font.Drawer{Dst: sheet, Face: basicfont.Face7x13, Src: image.Black}
		if row == 1 {
			label.Src = image.White
		}
		for i, tc := range cases {
			cx := i*w + w/2
			icon := taskbarPixels(t, TaskbarIconDIB(tc.percent, tc.state, tc.hex))
			draw.NearestNeighbor.Scale(sheet, image.Rect(cx-48, top+14, cx+48, top+110), icon, icon.Bounds(), draw.Over, nil)
			draw.Draw(sheet, image.Rect(cx-36, top+128, cx-4, top+160), icon, image.Point{}, draw.Over)
			draw.BiLinear.Scale(sheet, image.Rect(cx+12, top+132, cx+36, top+156), icon, icon.Bounds(), draw.Over, nil)
			label.Dot = fixed.P(cx-label.MeasureString(tc.label).Round()/2, top+186)
			label.DrawString(tc.label)
		}
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, sheet); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "taskbar-preview.png"), buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
}
