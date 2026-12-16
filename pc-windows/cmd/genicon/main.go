package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"sort"
)

// Icon sizes bundled into airclip.ico and the Windows PE .syso resource.
var icoSizes = []int{16, 24, 32, 48, 64, 128, 256}

func main() {
	outDir := flag.String("out", ".", "pc-windows module root directory")
	androidResDir := flag.String("android-res", "", "optional android/app/src/main/res directory to sync launcher icons")
	previewPath := flag.String("preview", "", "optional path to write a multi-size visual preview PNG")
	flag.Parse()

	root, err := filepath.Abs(*outDir)
	if err != nil {
		fatalf("resolve output dir: %v", err)
	}

	assetsDir := filepath.Join(root, "assets")
	cmdDir := filepath.Join(root, "cmd", "airclip")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		fatalf("mkdir assets: %v", err)
	}
	if err := os.MkdirAll(cmdDir, 0o755); err != nil {
		fatalf("mkdir cmd/airclip: %v", err)
	}

	frames := make([]iconFrame, 0, len(icoSizes))
	var png256 []byte
	rendered := make(map[int]*image.NRGBA, len(icoSizes))

	for _, sz := range icoSizes {
		img := renderAirClipIcon(sz)
		rendered[sz] = img
		var pngBuf bytes.Buffer
		enc := png.Encoder{CompressionLevel: png.BestCompression}
		if err := enc.Encode(&pngBuf, img); err != nil {
			fatalf("encode %dx%d PNG: %v", sz, sz, err)
		}
		pngBytes := pngBuf.Bytes()
		if sz == 256 {
			png256 = pngBytes
		}
		frames = append(frames, iconFrame{
			Width:  sz,
			Height: sz,
			PNG:    pngBytes,
		})
	}

	icoBytes := buildPNGICO(frames)
	icoPath := filepath.Join(assetsDir, "airclip.ico")
	if err := os.WriteFile(icoPath, icoBytes, 0o644); err != nil {
		fatalf("write %s: %v", icoPath, err)
	}

	pngPath := filepath.Join(assetsDir, "airclip-256.png")
	if err := os.WriteFile(pngPath, png256, 0o644); err != nil {
		fatalf("write %s: %v", pngPath, err)
	}

	sysoBytes := buildAMD64RsrcSYSO(frames, buildManifestXML())
	sysoPath := filepath.Join(cmdDir, "rsrc_windows_amd64.syso")
	if err := os.WriteFile(sysoPath, sysoBytes, 0o644); err != nil {
		fatalf("write %s: %v", sysoPath, err)
	}

	if *androidResDir != "" {
		resRoot, err := filepath.Abs(*androidResDir)
		if err != nil {
			fatalf("resolve android-res dir: %v", err)
		}
		if err := writeAndroidIcons(resRoot); err != nil {
			fatalf("write android icons: %v", err)
		}
		fmt.Printf("  Synced Android launcher icons in %s\n", resRoot)
	}

	if *previewPath != "" {
		if err := writePreviewSheet(*previewPath, rendered); err != nil {
			fatalf("write preview %s: %v", *previewPath, err)
		}
	}

	fmt.Printf("Generated:\n  %s (%d bytes, %d sizes)\n  %s (%d bytes)\n  %s (%d bytes)\n",
		icoPath, len(icoBytes), len(frames),
		pngPath, len(png256),
		sysoPath, len(sysoBytes),
	)
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "genicon: "+format+"\n", args...)
	os.Exit(1)
}

// ---------------------------------------------------------------------------
// Analytical SDF Icon Renderer (8x8 supersampling, optical small-size tuning)
// ---------------------------------------------------------------------------

type rgbaF struct {
	r, g, b, a float64
}

func over(dst, src rgbaF) rgbaF {
	outA := src.a + dst.a*(1-src.a)
	if outA <= 1e-6 {
		return rgbaF{}
	}
	return rgbaF{
		r: (src.r*src.a + dst.r*dst.a*(1-src.a)) / outA,
		g: (src.g*src.a + dst.g*dst.a*(1-src.a)) / outA,
		b: (src.b*src.a + dst.b*dst.a*(1-src.a)) / outA,
		a: outA,
	}
}

func lerp(a, b, t float64) float64 {
	return a + (b-a)*t
}

func lerpColor(a, b rgbaF, t float64) rgbaF {
	t = clamp01(t)
	return rgbaF{
		r: lerp(a.r, b.r, t),
		g: lerp(a.g, b.g, t),
		b: lerp(a.b, b.b, t),
		a: lerp(a.a, b.a, t),
	}
}

func rgb(r, g, b uint8) rgbaF {
	return rgbaF{float64(r) / 255.0, float64(g) / 255.0, float64(b) / 255.0, 1.0}
}

func rgba(r, g, b uint8, a float64) rgbaF {
	return rgbaF{float64(r) / 255.0, float64(g) / 255.0, float64(b) / 255.0, a}
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func smoothstep(edge0, edge1, x float64) float64 {
	t := clamp01((x - edge0) / (edge1 - edge0))
	return t * t * (3 - 2*t)
}

func sdRoundedBox(px, py, bx, by, r float64) float64 {
	qx := math.Abs(px) - bx + r
	qy := math.Abs(py) - by + r
	outside := math.Hypot(math.Max(qx, 0), math.Max(qy, 0))
	inside := math.Min(math.Max(qx, qy), 0)
	return outside + inside - r
}

type vec2 struct {
	x, y float64
}

// sdPolygon computes exact signed distance to a simple closed polygon (negative inside, positive outside).
func sdPolygon(px, py float64, pts []vec2) float64 {
	n := len(pts)
	minDist2 := math.Inf(1)
	inside := false
	for i, j := 0, n-1; i < n; j, i = i, i+1 {
		ax, ay := pts[j].x, pts[j].y
		bx, by := pts[i].x, pts[i].y
		ex, ey := bx-ax, by-ay
		wx, wy := px-ax, py-ay
		den := ex*ex + ey*ey
		h := 0.0
		if den > 1e-12 {
			h = clamp01((wx*ex + wy*ey) / den)
		}
		dx, dy := wx-ex*h, wy-ey*h
		d2 := dx*dx + dy*dy
		if d2 < minDist2 {
			minDist2 = d2
		}
		if (ay > py) != (by > py) {
			xInt := ax + (py-ay)*(bx-ax)/(by-ay)
			if px < xInt {
				inside = !inside
			}
		}
	}
	d := math.Sqrt(minDist2)
	if inside {
		return -d
	}
	return d
}

// Unified AirClip Lightning Bolt vertices (180-degree symmetric, matching mobile Icons.bolt_rounded).
var airClipBoltPoly = []vec2{
	{0.555, 0.215}, // top tip
	{0.310, 0.535}, // left outer wing
	{0.472, 0.535}, // left inner notch
	{0.445, 0.785}, // bottom tip
	{0.690, 0.465}, // right outer wing
	{0.528, 0.465}, // right inner notch
}

func renderAirClipIcon(size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))

	// Supersampling grid: 8x8 for <=64px, 4x4 for larger sizes (still razor sharp & fast).
	ss := 8
	if size >= 128 {
		ss = 4
	}
	invSS := 1.0 / float64(ss)
	invSize := 1.0 / float64(size)
	aa := 0.85 * invSize // subpixel AA feather width

	// Optical compensation for very small sizes (16px / 24px): slightly bolder bolt silhouette.
	smallBoost := 0.0
	if size <= 24 {
		smallBoost = 0.010
	}

	// Palette: Unified FlClash / Material 3 Indigo Blue (#4F6BED brand seed).
	cTopLeft := rgb(104, 130, 255) // #6882FF luminous indigo highlight
	cMid := rgb(79, 107, 237)      // #4F6BED AirClip signature indigo blue
	cBotRight := rgb(52, 72, 204)  // #3448CC deep rich indigo
	cGlow := rgb(140, 162, 255)    // #8CA2FF soft top-left glow

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var accR, accG, accB, accA float64

			for sy := 0; sy < ss; sy++ {
				v := (float64(y) + (float64(sy)+0.5)*invSS) * invSize
				for sx := 0; sx < ss; sx++ {
					u := (float64(x) + (float64(sx)+0.5)*invSS) * invSize
					c := sampleAirClipPixel(u, v, aa, smallBoost, cTopLeft, cMid, cBotRight, cGlow)
					// Premultiply for proper filtering
					accR += c.r * c.a
					accG += c.g * c.a
					accB += c.b * c.a
					accA += c.a
				}
			}

			n := float64(ss * ss)
			a := accA / n
			if a <= 1e-5 {
				continue
			}
			r := clamp01((accR / n) / a)
			g := clamp01((accG / n) / a)
			b := clamp01((accB / n) / a)

			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8(math.Round(r * 255)),
				G: uint8(math.Round(g * 255)),
				B: uint8(math.Round(b * 255)),
				A: uint8(math.Round(clamp01(a) * 255)),
			})
		}
	}

	return img
}

func sampleAirClipPixel(
	u, v, aa, smallBoost float64,
	cTopLeft, cMid, cBotRight, cGlow rgbaF,
) rgbaF {
	// 1. Rounded-square background plate (squircle-like feel matching mobile brand badge)
	dPlate := sdRoundedBox(u-0.5, v-0.5, 0.455, 0.455, 0.225)
	plateCov := smoothstep(aa, -aa, dPlate)
	if plateCov <= 0 {
		return rgbaF{}
	}

	// Base 3-stop diagonal indigo gradient centered on #4F6BED
	diag := clamp01(0.45*u + 0.55*v)
	var bg rgbaF
	if diag < 0.50 {
		bg = lerpColor(cTopLeft, cMid, diag/0.50)
	} else {
		bg = lerpColor(cMid, cBotRight, (diag-0.50)/0.50)
	}

	// Subtle soft top-left studio glow for depth
	glowTL := math.Exp(-((u-0.28)*(u-0.28)+(v-0.22)*(v-0.22)) / 0.18)
	bg = lerpColor(bg, cGlow, 0.22*glowTL)

	// Crisp subtle glass inner border so icon separates cleanly on both light and dark taskbars
	rimWidth := 0.022 + smallBoost*0.4
	if dPlate > -rimWidth-aa && dPlate < aa {
		rimMask := smoothstep(-rimWidth-aa, -rimWidth+aa, dPlate) * smoothstep(aa, -aa, dPlate)
		rimCol := lerpColor(rgba(255, 255, 255, 0.30), rgba(196, 210, 255, 0.18), diag)
		rimCol.a *= rimMask
		bg = over(bg, rimCol)
	}

	col := rgbaF{bg.r, bg.g, bg.b, plateCov}

	// 2. Rounded Lightning Bolt SDF (matching Material Icons.bolt_rounded)
	boltRound := 0.022 + smallBoost
	dBolt := sdPolygon(u, v, airClipBoltPoly) - boltRound

	// Soft subtle drop shadow beneath bolt for elevation
	dShadow := sdPolygon(u-0.008, v-0.024, airClipBoltPoly) - boltRound
	if dShadow < 0.075 {
		sh := (1.0 - smoothstep(-0.01, 0.072, dShadow)) * 0.24 * plateCov
		col = over(col, rgba(18, 26, 86, sh))
	}

	// 3. Composite crisp luminous white lightning bolt with subtle vertical satin sheen
	boltCov := smoothstep(aa, -aa, dBolt) * plateCov
	if boltCov > 0 {
		boltCol := lerpColor(rgb(255, 255, 255), rgb(232, 240, 255), clamp01((v-0.20)/0.62))
		boltCol.a = boltCov
		col = over(col, boltCol)
	}

	col.a = plateCov
	return col
}

// writeAndroidIcons writes matching legacy mipmap PNGs and API 26+ Adaptive Icon XMLs
// so the Android desktop icon stays 100% unified with the Windows executable & tray icon.
func writeAndroidIcons(resRoot string) error {
	mipmapSizes := map[string]int{
		"mipmap-mdpi":    48,
		"mipmap-hdpi":    72,
		"mipmap-xhdpi":   96,
		"mipmap-xxhdpi":  144,
		"mipmap-xxxhdpi": 192,
	}
	for dir, sz := range mipmapSizes {
		outDir := filepath.Join(resRoot, dir)
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return err
		}
		img := renderAirClipIcon(sz)
		var buf bytes.Buffer
		enc := png.Encoder{CompressionLevel: png.BestCompression}
		if err := enc.Encode(&buf, img); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(outDir, "ic_launcher.png"), buf.Bytes(), 0o644); err != nil {
			return err
		}
	}

	// Adaptive icon files (Android 8.0+ / API 26+, including Android 13+ monochrome themed icon)
	anydpiDir := filepath.Join(resRoot, "mipmap-anydpi-v26")
	drawableDir := filepath.Join(resRoot, "drawable")
	if err := os.MkdirAll(anydpiDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(drawableDir, 0o755); err != nil {
		return err
	}

	const adaptiveXML = `<?xml version="1.0" encoding="utf-8"?>
<adaptive-icon xmlns:android="http://schemas.android.com/apk/res/android">
    <background android:drawable="@drawable/ic_launcher_background" />
    <foreground android:drawable="@drawable/ic_launcher_foreground" />
    <monochrome android:drawable="@drawable/ic_launcher_monochrome" />
</adaptive-icon>
`
	const bgXML = `<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    xmlns:aapt="http://schemas.android.com/aapt"
    android:width="108dp"
    android:height="108dp"
    android:viewportWidth="108"
    android:viewportHeight="108">
    <path android:pathData="M0,0h108v108h-108z">
        <aapt:attr name="android:fillColor">
            <gradient
                android:startX="12"
                android:startY="8"
                android:endX="98"
                android:endY="102"
                android:type="linear">
                <item android:offset="0.0" android:color="#FF6882FF" />
                <item android:offset="0.5" android:color="#FF4F6BED" />
                <item android:offset="1.0" android:color="#FF3448CC" />
            </gradient>
        </aapt:attr>
    </path>
</vector>
`
	// 108dp adaptive icon viewport: safe zone is central 66dp (coords 21..87).
	// Material rounded bolt geometry centered optically at (54, 54).
	const fgXML = `<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    android:width="108dp"
    android:height="108dp"
    android:viewportWidth="108"
    android:viewportHeight="108">
    <group
        android:translateX="22.5"
        android:translateY="24.2"
        android:scaleX="2.54"
        android:scaleY="2.54">
        <path
            android:fillColor="#28121A56"
            android:pathData="M11.1,21.4c-0.78,0 -1.25,-0.83 -0.91,-1.54l1.55,-5.06H7.9c-0.93,0 -1.48,-1.04 -0.96,-1.82l5.82,-9.35c0.43,-0.68 1.48,-0.47 1.62,0.32l-1.36,5.25h3.88c0.93,0 1.48,1.04 0.96,1.82l-5.82,9.35c-0.24,0.52 -0.60,1.03 -0.94,1.03z" />
    </group>
    <group
        android:translateX="22.5"
        android:translateY="22.8"
        android:scaleX="2.54"
        android:scaleY="2.54">
        <path
            android:fillColor="#FFFFFFFF"
            android:pathData="M11.1,21.4c-0.78,0 -1.25,-0.83 -0.91,-1.54l1.55,-5.06H7.9c-0.93,0 -1.48,-1.04 -0.96,-1.82l5.82,-9.35c0.43,-0.68 1.48,-0.47 1.62,0.32l-1.36,5.25h3.88c0.93,0 1.48,1.04 0.96,1.82l-5.82,9.35c-0.24,0.52 -0.60,1.03 -0.94,1.03z" />
    </group>
</vector>
`
	const monoXML = `<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    android:width="108dp"
    android:height="108dp"
    android:viewportWidth="108"
    android:viewportHeight="108">
    <group
        android:translateX="22.5"
        android:translateY="22.8"
        android:scaleX="2.54"
        android:scaleY="2.54">
        <path
            android:fillColor="#FF000000"
            android:pathData="M11.1,21.4c-0.78,0 -1.25,-0.83 -0.91,-1.54l1.55,-5.06H7.9c-0.93,0 -1.48,-1.04 -0.96,-1.82l5.82,-9.35c0.43,-0.68 1.48,-0.47 1.62,0.32l-1.36,5.25h3.88c0.93,0 1.48,1.04 0.96,1.82l-5.82,9.35c-0.24,0.52 -0.60,1.03 -0.94,1.03z" />
    </group>
</vector>
`

	files := map[string]string{
		filepath.Join(anydpiDir, "ic_launcher.xml"):              adaptiveXML,
		filepath.Join(drawableDir, "ic_launcher_background.xml"): bgXML,
		filepath.Join(drawableDir, "ic_launcher_foreground.xml"): fgXML,
		filepath.Join(drawableDir, "ic_launcher_monochrome.xml"): monoXML,
	}
	for p, content := range files {
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Multi-size PNG-encoded ICO Writer (Vista+ / Win10 / Win11)
// ---------------------------------------------------------------------------

type iconFrame struct {
	Width  int
	Height int
	PNG    []byte
}

func buildPNGICO(frames []iconFrame) []byte {
	var buf bytes.Buffer

	// ICONDIR header (6 bytes)
	var hdr [6]byte
	binary.LittleEndian.PutUint16(hdr[0:2], 0)
	binary.LittleEndian.PutUint16(hdr[2:4], 1) // 1 = ICO
	binary.LittleEndian.PutUint16(hdr[4:6], uint16(len(frames)))
	buf.Write(hdr[:])

	offset := uint32(6 + 16*len(frames))
	for _, f := range frames {
		var ent [16]byte
		w, h := byte(f.Width), byte(f.Height)
		if f.Width >= 256 {
			w = 0
		}
		if f.Height >= 256 {
			h = 0
		}
		ent[0] = w
		ent[1] = h
		ent[2] = 0 // color count (0 for 32bpp/PNG)
		ent[3] = 0 // reserved
		binary.LittleEndian.PutUint16(ent[4:6], 1)  // planes
		binary.LittleEndian.PutUint16(ent[6:8], 32) // bit count
		binary.LittleEndian.PutUint32(ent[8:12], uint32(len(f.PNG)))
		binary.LittleEndian.PutUint32(ent[12:16], offset)
		buf.Write(ent[:])
		offset += uint32(len(f.PNG))
	}

	for _, f := range frames {
		buf.Write(f.PNG)
	}
	return buf.Bytes()
}

// ---------------------------------------------------------------------------
// Pure-Go Windows x64 COFF (.syso) Resource Object Writer
// Embeds RT_ICON (3), RT_GROUP_ICON (14), RT_VERSION (16) and RT_MANIFEST (24).
// ---------------------------------------------------------------------------

const (
	rtIcon      = 3
	rtGroupIcon = 14
	rtVersion   = 16
	rtManifest  = 24
	langEnUS    = 0x0409

	imageFileMachineAMD64   = 0x8664
	imageScnCntInitData     = 0x00000040
	imageScnMemRead         = 0x40000000
	imageRelAMD64Addr32NB   = 0x0003
	imageSymClassStatic     = 3
)

type rsrcLeaf struct {
	resType uint32
	resID   uint32
	langID  uint32
	data    []byte
}

func buildManifestXML() []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <assemblyIdentity version="1.0.0.0" processorArchitecture="amd64" name="AirClip.Windows" type="win32"/>
  <description>AirClip Cross-Device Clipboard and File Transfer</description>
  <dependency>
    <dependentAssembly>
      <assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="amd64" publicKeyToken="6595b64144ccf1df" language="*"/>
    </dependentAssembly>
  </dependency>
  <trustInfo xmlns="urn:schemas-microsoft-com:asm.v3">
    <security>
      <requestedPrivileges>
        <requestedExecutionLevel level="asInvoker" uiAccess="false"/>
      </requestedPrivileges>
    </security>
  </trustInfo>
  <compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1">
    <application>
      <supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>
      <supportedOS Id="{1f676c76-80e1-4239-95bb-83d0f6d0da78}"/>
    </application>
  </compatibility>
  <application xmlns="urn:schemas-microsoft-com:asm.v3">
    <windowsSettings>
      <dpiAware xmlns="http://schemas.microsoft.com/SMI/2005/WindowsSettings">true/pm</dpiAware>
      <dpiAwareness xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">PerMonitorV2, PerMonitor</dpiAwareness>
    </windowsSettings>
  </application>
</assembly>
`)
}

func buildGroupIconData(frames []iconFrame) []byte {
	var buf bytes.Buffer
	var hdr [6]byte
	binary.LittleEndian.PutUint16(hdr[0:2], 0)
	binary.LittleEndian.PutUint16(hdr[2:4], 1) // ICO
	binary.LittleEndian.PutUint16(hdr[4:6], uint16(len(frames)))
	buf.Write(hdr[:])

	for i, f := range frames {
		var ent [14]byte
		w, h := byte(f.Width), byte(f.Height)
		if f.Width >= 256 {
			w = 0
		}
		if f.Height >= 256 {
			h = 0
		}
		ent[0] = w
		ent[1] = h
		ent[2] = 0
		ent[3] = 0
		binary.LittleEndian.PutUint16(ent[4:6], 1)
		binary.LittleEndian.PutUint16(ent[6:8], 32)
		binary.LittleEndian.PutUint32(ent[8:12], uint32(len(f.PNG)))
		binary.LittleEndian.PutUint16(ent[12:14], uint16(i+1))
		buf.Write(ent[:])
	}
	return buf.Bytes()
}

func buildAMD64RsrcSYSO(frames []iconFrame, manifest []byte) []byte {
	var leaves []rsrcLeaf
	for i, f := range frames {
		leaves = append(leaves, rsrcLeaf{
			resType: rtIcon,
			resID:   uint32(i + 1),
			langID:  langEnUS,
			data:    f.PNG,
		})
	}
	leaves = append(leaves, rsrcLeaf{
		resType: rtGroupIcon,
		resID:   1,
		langID:  langEnUS,
		data:    buildGroupIconData(frames),
	})
	leaves = append(leaves, rsrcLeaf{resType: rtVersion, resID: 1, langID: langEnUS, data: buildVersionInfo()})
	if len(manifest) > 0 {
		leaves = append(leaves, rsrcLeaf{
			resType: rtManifest,
			resID:   1,
			langID:  langEnUS,
			data:    manifest,
		})
	}

	rsrcData, relocOffsets := encodeRsrcSection(leaves)

	// COFF layout:
	//   [0..20)    COFF File Header
	//   [20..60)   Section Header (.rsrc)
	//   [60..60+N) .rsrc raw data
	//   relocations (10 bytes each)
	//   symbol table (1 symbol = 18 bytes)
	//   string table (4 bytes: size=4)
	const (
		coffHdrSize = 20
		secHdrSize  = 40
		rawDataOff  = coffHdrSize + secHdrSize
	)

	relocOff := uint32(rawDataOff + len(rsrcData))
	symTabOff := relocOff + uint32(len(relocOffsets)*10)

	var out bytes.Buffer

	// COFF File Header (20 bytes)
	var fh [20]byte
	binary.LittleEndian.PutUint16(fh[0:2], imageFileMachineAMD64)
	binary.LittleEndian.PutUint16(fh[2:4], 1) // NumberOfSections
	binary.LittleEndian.PutUint32(fh[4:8], 0) // TimeDateStamp (deterministic)
	binary.LittleEndian.PutUint32(fh[8:12], symTabOff)
	binary.LittleEndian.PutUint32(fh[12:16], 1) // NumberOfSymbols
	binary.LittleEndian.PutUint16(fh[16:18], 0) // SizeOfOptionalHeader
	binary.LittleEndian.PutUint16(fh[18:20], 0) // Characteristics
	out.Write(fh[:])

	// Section Header ".rsrc" (40 bytes)
	var sh [40]byte
	copy(sh[0:8], ".rsrc")
	binary.LittleEndian.PutUint32(sh[16:20], uint32(len(rsrcData)))
	binary.LittleEndian.PutUint32(sh[20:24], rawDataOff)
	binary.LittleEndian.PutUint32(sh[24:28], relocOff)
	binary.LittleEndian.PutUint16(sh[32:34], uint16(len(relocOffsets)))
	binary.LittleEndian.PutUint32(sh[36:40], imageScnCntInitData|imageScnMemRead)
	out.Write(sh[:])

	// .rsrc Section Raw Data
	out.Write(rsrcData)

	// Relocations (10 bytes each)
	for _, rvaFieldOff := range relocOffsets {
		var rel [10]byte
		binary.LittleEndian.PutUint32(rel[0:4], rvaFieldOff)
		binary.LittleEndian.PutUint32(rel[4:8], 0) // symbol 0 (.rsrc)
		binary.LittleEndian.PutUint16(rel[8:10], imageRelAMD64Addr32NB)
		out.Write(rel[:])
	}

	// Symbol Table: 1 section symbol ".rsrc" (18 bytes)
	var sym [18]byte
	copy(sym[0:8], ".rsrc")
	binary.LittleEndian.PutUint32(sym[8:12], 0)  // Value
	binary.LittleEndian.PutUint16(sym[12:14], 1) // SectionNumber (1-based)
	binary.LittleEndian.PutUint16(sym[14:16], 0) // Type
	sym[16] = imageSymClassStatic
	sym[17] = 0 // NumberOfAuxSymbols
	out.Write(sym[:])

	// String Table (minimum 4 bytes encoding its own size)
	var strTab [4]byte
	binary.LittleEndian.PutUint32(strTab[0:4], 4)
	out.Write(strTab[:])

	return out.Bytes()
}

func encodeRsrcSection(leaves []rsrcLeaf) ([]byte, []uint32) {
	// Organize into sorted 3-level tree: Type -> ID -> Lang -> leaf
	type langMap map[uint32]rsrcLeaf
	type idMap map[uint32]langMap
	tree := make(map[uint32]idMap)
	for _, lf := range leaves {
		if tree[lf.resType] == nil {
			tree[lf.resType] = make(idMap)
		}
		if tree[lf.resType][lf.resID] == nil {
			tree[lf.resType][lf.resID] = make(langMap)
		}
		tree[lf.resType][lf.resID][lf.langID] = lf
	}

	sortedKeys := func(m any) []uint32 {
		var ks []uint32
		switch v := m.(type) {
		case map[uint32]idMap:
			for k := range v {
				ks = append(ks, k)
			}
		case idMap:
			for k := range v {
				ks = append(ks, k)
			}
		case langMap:
			for k := range v {
				ks = append(ks, k)
			}
		}
		sort.Slice(ks, func(i, j int) bool { return ks[i] < ks[j] })
		return ks
	}

	types := sortedKeys(tree)

	// Calculate directory layout sizes:
	//   Each IMAGE_RESOURCE_DIRECTORY = 16 bytes
	//   Each IMAGE_RESOURCE_DIRECTORY_ENTRY = 8 bytes
	//   Each IMAGE_RESOURCE_DATA_ENTRY = 16 bytes
	type idEntryMeta struct {
		resID     uint32
		langs     []uint32
		dirOffset uint32
	}
	type typeEntryMeta struct {
		resType   uint32
		ids       []idEntryMeta
		dirOffset uint32
	}

	curOff := uint32(16 + 8*len(types)) // Level 1 (root) directory
	typeMetas := make([]typeEntryMeta, len(types))
	for i, t := range types {
		ids := sortedKeys(tree[t])
		tm := typeEntryMeta{
			resType:   t,
			dirOffset: curOff,
			ids:       make([]idEntryMeta, len(ids)),
		}
		curOff += uint32(16 + 8*len(ids))
		for j, id := range ids {
			tm.ids[j] = idEntryMeta{
				resID: id,
				langs: sortedKeys(tree[t][id]),
			}
		}
		typeMetas[i] = tm
	}

	// Level 3 (language) directories
	totalLeaves := 0
	for i := range typeMetas {
		for j := range typeMetas[i].ids {
			typeMetas[i].ids[j].dirOffset = curOff
			nLang := len(typeMetas[i].ids[j].langs)
			curOff += uint32(16 + 8*nLang)
			totalLeaves += nLang
		}
	}

	dataEntryBase := curOff
	payloadBase := alignUp(dataEntryBase+uint32(totalLeaves*16), 8)

	var buf bytes.Buffer
	writeDirHeader := func(numIDEntries int) {
		var h [16]byte
		binary.LittleEndian.PutUint16(h[14:16], uint16(numIDEntries))
		buf.Write(h[:])
	}
	writeDirEntry := func(id, offset uint32, isDir bool) {
		var e [8]byte
		binary.LittleEndian.PutUint32(e[0:4], id)
		if isDir {
			offset |= 0x80000000
		}
		binary.LittleEndian.PutUint32(e[4:8], offset)
		buf.Write(e[:])
	}

	// Write Level 1 directory
	writeDirHeader(len(typeMetas))
	for _, tm := range typeMetas {
		writeDirEntry(tm.resType, tm.dirOffset, true)
	}

	// Write Level 2 directories
	for _, tm := range typeMetas {
		writeDirHeader(len(tm.ids))
		for _, im := range tm.ids {
			writeDirEntry(im.resID, im.dirOffset, true)
		}
	}

	// Write Level 3 directories and record ordered leaves
	orderedLeaves := make([]rsrcLeaf, 0, totalLeaves)
	leafIdx := 0
	for _, tm := range typeMetas {
		for _, im := range tm.ids {
			writeDirHeader(len(im.langs))
			for _, lang := range im.langs {
				entryOff := dataEntryBase + uint32(leafIdx*16)
				writeDirEntry(lang, entryOff, false)
				orderedLeaves = append(orderedLeaves, tree[tm.resType][im.resID][lang])
				leafIdx++
			}
		}
	}

	// Write IMAGE_RESOURCE_DATA_ENTRY records and compute payload offsets
	relocOffsets := make([]uint32, 0, len(orderedLeaves))
	payloadOffsets := make([]uint32, len(orderedLeaves))
	curPayload := payloadBase
	for i, lf := range orderedLeaves {
		relocOffsets = append(relocOffsets, uint32(buf.Len()))
		payloadOffsets[i] = curPayload
		var de [16]byte
		binary.LittleEndian.PutUint32(de[0:4], curPayload)
		binary.LittleEndian.PutUint32(de[4:8], uint32(len(lf.data)))
		binary.LittleEndian.PutUint32(de[8:12], 0) // CodePage
		binary.LittleEndian.PutUint32(de[12:16], 0)
		buf.Write(de[:])
		curPayload = alignUp(curPayload+uint32(len(lf.data)), 8)
	}

	// Pad to payloadBase and write payloads
	for uint32(buf.Len()) < payloadBase {
		buf.WriteByte(0)
	}
	for i, lf := range orderedLeaves {
		for uint32(buf.Len()) < payloadOffsets[i] {
			buf.WriteByte(0)
		}
		buf.Write(lf.data)
	}
	for buf.Len()%4 != 0 {
		buf.WriteByte(0)
	}

	return buf.Bytes(), relocOffsets
}

func alignUp(v, align uint32) uint32 {
	if align == 0 {
		return v
	}
	return (v + align - 1) &^ (align - 1)
}

// ---------------------------------------------------------------------------
// Optional multi-size preview sheet generator (for visual inspection)
// ---------------------------------------------------------------------------

func writePreviewSheet(path string, imgs map[int]*image.NRGBA) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// Render two rows: top row on Windows 11 dark taskbar (#1C1C1C), bottom row on light (#F3F3F3).
	const w, h = 720, 600
	sheet := image.NewNRGBA(image.Rect(0, 0, w, h))
	darkBg := color.NRGBA{28, 28, 34, 255}
	lightBg := color.NRGBA{243, 244, 246, 255}
	for y := 0; y < h; y++ {
		c := darkBg
		if y >= h/2 {
			c = lightBg
		}
		for x := 0; x < w; x++ {
			sheet.SetNRGBA(x, y, c)
		}
	}

	drawOver := func(dst *image.NRGBA, src *image.NRGBA, ox, oy int) {
		b := src.Bounds()
		for y := 0; y < b.Dy(); y++ {
			for x := 0; x < b.Dx(); x++ {
				sc := src.NRGBAAt(x, y)
				if sc.A == 0 {
					continue
				}
				dc := dst.NRGBAAt(ox+x, oy+y)
				sa := float64(sc.A) / 255.0
				r := uint8(math.Round(float64(sc.R)*sa + float64(dc.R)*(1-sa)))
				g := uint8(math.Round(float64(sc.G)*sa + float64(dc.G)*(1-sa)))
				bl := uint8(math.Round(float64(sc.B)*sa + float64(dc.B)*(1-sa)))
				dst.SetNRGBA(ox+x, oy+y, color.NRGBA{r, g, bl, 255})
			}
		}
	}

	displaySizes := []int{256, 128, 64, 48, 32, 24, 16}
	for row := 0; row < 2; row++ {
		baseY := row*(h/2) + 22
		x := 20
		for _, sz := range displaySizes {
			im := imgs[sz]
			if im == nil {
				continue
			}
			oy := baseY + (256-sz)/2
			drawOver(sheet, im, x, oy)
			x += sz + 16
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, sheet); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}
