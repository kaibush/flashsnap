package encode

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// helper: create a deterministic test RGBA image with gradient + crisp shapes.
func makeTestImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x * 255) / max(1, w-1)),
				G: uint8((y * 255) / max(1, h-1)),
				B: uint8(((x + y) * 127) / max(1, w+h-2)),
				A: 255,
			})
		}
	}
	return img
}

func fillRect(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	r = r.Intersect(img.Bounds())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			img.SetRGBA(x, y, c)
		}
	}
}

func cloneRGBA(src *image.RGBA) *image.RGBA {
	return CropRGBA(src, src.Bounds())
}

// decodeBMP24 is a minimal pure-Go 24-bit BI_RGB BMP decoder for test verification.
func decodeBMP24(t *testing.T, data []byte) *image.RGBA {
	t.Helper()
	if len(data) < 54 {
		t.Fatalf("BMP too short: %d bytes", len(data))
	}
	if data[0] != 'B' || data[1] != 'M' {
		t.Fatalf("invalid BMP signature: %q", data[:2])
	}
	fileSize := binary.LittleEndian.Uint32(data[2:6])
	if int(fileSize) != len(data) {
		t.Fatalf("BMP fileSize header %d != actual length %d", fileSize, len(data))
	}
	pixelOffset := binary.LittleEndian.Uint32(data[10:14])
	if pixelOffset != 54 {
		t.Fatalf("unexpected BMP pixel offset %d", pixelOffset)
	}
	infoSize := binary.LittleEndian.Uint32(data[14:18])
	if infoSize != 40 {
		t.Fatalf("unexpected BITMAPINFOHEADER size %d", infoSize)
	}
	w := int(int32(binary.LittleEndian.Uint32(data[18:22])))
	h := int(int32(binary.LittleEndian.Uint32(data[22:26])))
	planes := binary.LittleEndian.Uint16(data[26:28])
	bpp := binary.LittleEndian.Uint16(data[28:30])
	comp := binary.LittleEndian.Uint32(data[30:34])
	if planes != 1 || bpp != 24 || comp != 0 {
		t.Fatalf("unexpected BMP format: planes=%d bpp=%d comp=%d", planes, bpp, comp)
	}
	if w <= 0 || h <= 0 {
		t.Fatalf("invalid BMP dims: %dx%d", w, h)
	}

	rowStride := (w*3 + 3) &^ 3
	expected := int(pixelOffset) + rowStride*h
	if len(data) != expected {
		t.Fatalf("BMP size mismatch: got %d, want %d", len(data), expected)
	}

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	pixels := data[pixelOffset:]
	for dy := 0; dy < h; dy++ {
		sy := h - 1 - dy
		row := pixels[dy*rowStride:]
		for x := 0; x < w; x++ {
			b := row[x*3]
			g := row[x*3+1]
			r := row[x*3+2]
			img.SetRGBA(x, sy, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	return img
}

func TestEncodePNGJPEGAndBMP(t *testing.T) {
	// Odd width (37x23) ensures BMP 4-byte row padding is exercised thoroughly.
	src := makeTestImage(37, 23)

	// PNG (fast and default)
	for _, fast := range []bool{false, true} {
		data, err := EncodePNG(src, fast)
		if err != nil {
			t.Fatalf("EncodePNG(fast=%v) error: %v", fast, err)
		}
		dec, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("png.Decode(fast=%v) error: %v", fast, err)
		}
		if dec.Bounds() != src.Bounds() {
			t.Fatalf("PNG bounds mismatch: got %v, want %v", dec.Bounds(), src.Bounds())
		}
		for y := 0; y < 23; y++ {
			for x := 0; x < 37; x++ {
				if dec.At(x, y) != src.At(x, y) {
					r1, g1, b1, a1 := dec.At(x, y).RGBA()
					r2, g2, b2, a2 := src.At(x, y).RGBA()
					if r1 != r2 || g1 != g2 || b1 != b2 || a1 != a2 {
						t.Fatalf("PNG pixel (%d,%d) mismatch: got (%d,%d,%d,%d), want (%d,%d,%d,%d)",
							x, y, r1>>8, g1>>8, b1>>8, a1>>8, r2>>8, g2>>8, b2>>8, a2>>8)
					}
				}
			}
		}
	}

	// JPEG
	jpgData, err := EncodeJPEG(src, 95)
	if err != nil {
		t.Fatalf("EncodeJPEG error: %v", err)
	}
	jpgDec, err := jpeg.Decode(bytes.NewReader(jpgData))
	if err != nil {
		t.Fatalf("jpeg.Decode error: %v", err)
	}
	if jpgDec.Bounds() != src.Bounds() {
		t.Fatalf("JPEG bounds mismatch: got %v, want %v", jpgDec.Bounds(), src.Bounds())
	}

	// BMP (24-bit lossless RGB check, including odd-width padding)
	bmpData, err := EncodeBMP(src)
	if err != nil {
		t.Fatalf("EncodeBMP error: %v", err)
	}
	bmpDec := decodeBMP24(t, bmpData)
	if !bytes.Equal(bmpDec.Pix, src.Pix) {
		t.Fatalf("BMP decoded pixels do not match source RGBA")
	}

	// Test BMP with generic non-RGBA image (*image.NRGBA and *image.Paletted)
	nrgba := image.NewNRGBA(image.Rect(5, 7, 16, 19))
	for y := 7; y < 19; y++ {
		for x := 5; x < 16; x++ {
			nrgba.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 13), G: uint8(y * 11), B: 99, A: 255})
		}
	}
	bmpNRGBA, err := EncodeBMP(nrgba)
	if err != nil {
		t.Fatalf("EncodeBMP(NRGBA) error: %v", err)
	}
	bmpNRGBADec := decodeBMP24(t, bmpNRGBA)
	if bmpNRGBADec.Bounds() != image.Rect(0, 0, 11, 12) {
		t.Fatalf("BMP NRGBA bounds mismatch: %v", bmpNRGBADec.Bounds())
	}
	for y := 0; y < 12; y++ {
		for x := 0; x < 11; x++ {
			got := bmpNRGBADec.RGBAAt(x, y)
			want := nrgba.NRGBAAt(x+5, y+7)
			if got.R != want.R || got.G != want.G || got.B != want.B {
				t.Fatalf("BMP NRGBA pixel (%d,%d) mismatch: got %v, want %v", x, y, got, want)
			}
		}
	}

	// Test BMP with generic image.Image fallback (*image.Paletted)
	palImg := image.NewPaletted(image.Rect(0, 0, 5, 4), color.Palette{
		color.RGBA{10, 20, 30, 255},
		color.RGBA{200, 150, 50, 255},
	})
	palImg.SetColorIndex(2, 1, 1)
	bmpPal, err := EncodeBMP(palImg)
	if err != nil {
		t.Fatalf("EncodeBMP(Paletted) error: %v", err)
	}
	bmpPalDec := decodeBMP24(t, bmpPal)
	if got := bmpPalDec.RGBAAt(2, 1); got != (color.RGBA{200, 150, 50, 255}) {
		t.Fatalf("BMP Paletted pixel (2,1) = %v, want {200 150 50 255}", got)
	}

	// SaveImage across formats
	tmpDir := t.TempDir()
	for _, tc := range []struct {
		name   string
		format string
	}{
		{"shot.png", "png"},
		{"shot.jpg", "jpg"},
		{"shot_auto.jpeg", ""},
		{"shot.bmp", "bmp"},
	} {
		p := filepath.Join(tmpDir, "nested", tc.name)
		if err := SaveImage(p, src, tc.format, 88); err != nil {
			t.Fatalf("SaveImage(%s, %q) failed: %v", tc.name, tc.format, err)
		}
		info, err := os.Stat(p)
		if err != nil || info.Size() == 0 {
			t.Fatalf("SaveImage(%s) missing or empty: err=%v", tc.name, err)
		}
	}

	// Nil / invalid error paths
	if _, err := EncodePNG(nil, false); err == nil {
		t.Fatal("expected error for EncodePNG(nil)")
	}
	if _, err := EncodeJPEG(nil, 90); err == nil {
		t.Fatal("expected error for EncodeJPEG(nil)")
	}
	if _, err := EncodeBMP(nil); err == nil {
		t.Fatal("expected error for EncodeBMP(nil)")
	}
	if err := SaveImage(filepath.Join(tmpDir, "bad.xyz"), src, "xyz", 90); err == nil {
		t.Fatal("expected error for unsupported SaveImage format")
	}
}

func TestCropAndScaleRGBA(t *testing.T) {
	src := makeTestImage(100, 80)

	// Crop with clipping outside bounds
	cropped := CropRGBA(src, image.Rect(20, 10, 120, 50))
	if cropped.Bounds() != image.Rect(0, 0, 80, 40) {
		t.Fatalf("unexpected crop bounds: %v", cropped.Bounds())
	}
	for y := 0; y < 40; y++ {
		for x := 0; x < 80; x++ {
			if cropped.RGBAAt(x, y) != src.RGBAAt(x+20, y+10) {
				t.Fatalf("crop pixel mismatch at (%d,%d)", x, y)
			}
		}
	}

	// Scale 1.0 returns an independent copy with identical pixels
	same := ScaleRGBA(src, 1.0)
	if same.Bounds() != src.Bounds() || !bytes.Equal(same.Pix, src.Pix) {
		t.Fatal("ScaleRGBA(1.0) mismatch")
	}
	same.SetRGBA(0, 0, color.RGBA{1, 2, 3, 255})
	if src.RGBAAt(0, 0) == (color.RGBA{1, 2, 3, 255}) {
		t.Fatal("ScaleRGBA(1.0) aliased source buffer")
	}

	// Downscale 0.5x
	half := ScaleRGBA(src, 0.5)
	if half.Bounds() != image.Rect(0, 0, 50, 40) {
		t.Fatalf("unexpected 0.5x bounds: %v", half.Bounds())
	}

	// Upscale 1.5x on uniform color must stay exact
	solid := image.NewRGBA(image.Rect(0, 0, 16, 12))
	wantColor := color.RGBA{R: 42, G: 137, B: 211, A: 255}
	fillRect(solid, solid.Bounds(), wantColor)
	up := ScaleRGBA(solid, 1.5)
	if up.Bounds() != image.Rect(0, 0, 24, 18) {
		t.Fatalf("unexpected 1.5x bounds: %v", up.Bounds())
	}
	for y := 0; y < 18; y++ {
		for x := 0; x < 24; x++ {
			if got := up.RGBAAt(x, y); got != wantColor {
				t.Fatalf("solid upscale pixel (%d,%d) got %v, want %v", x, y, got, wantColor)
			}
		}
	}

	// 1x1 edge case scaling
	one := image.NewRGBA(image.Rect(0, 0, 1, 1))
	one.SetRGBA(0, 0, color.RGBA{77, 88, 99, 255})
	oneUp := ScaleRGBA(one, 4.0)
	if oneUp.Bounds() != image.Rect(0, 0, 4, 4) || oneUp.RGBAAt(3, 3) != (color.RGBA{77, 88, 99, 255}) {
		t.Fatalf("1x1 upscale mismatch: bounds=%v pixel=%v", oneUp.Bounds(), oneUp.RGBAAt(3, 3))
	}
}

func TestGIFRecorderAnimationDeltaAndDuplicates(t *testing.T) {
	const W, H = 160, 120
	rec := NewGIFRecorder(GIFOptions{
		FPS:       10,
		Scale:     1.0,
		MaxColors: 128,
		Dither:    true,
	})

	base := image.NewRGBA(image.Rect(0, 0, W, H))
	fillRect(base, base.Bounds(), color.RGBA{30, 35, 45, 255})
	// Add a static colorful header bar
	fillRect(base, image.Rect(0, 0, W, 20), color.RGBA{55, 110, 190, 255})

	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	// Frame 0: initial scene with green square at (20, 40, 45, 65)
	f0 := cloneRGBA(base)
	fillRect(f0, image.Rect(20, 40, 45, 65), color.RGBA{40, 210, 80, 255})
	rec.AddFrame(f0, t0)

	// Duplicate of Frame 0 at +100ms and +200ms -> should NOT increase FrameCount,
	// should accumulate +200ms (+20cs) into Frame 0 delay.
	rec.AddFrame(cloneRGBA(f0), t0.Add(100*time.Millisecond))
	rec.AddFrame(cloneRGBA(f0), t0.Add(200*time.Millisecond))

	if got := rec.FrameCount(); got != 1 {
		t.Fatalf("expected FrameCount=1 after duplicates, got %d", got)
	}

	// Frame 1 at +300ms: move green square slightly right to (35, 40, 60, 65)
	// Dirty rect should be exactly (20, 40, 60, 65) — much smaller than 160x120!
	f1 := cloneRGBA(base)
	fillRect(f1, image.Rect(35, 40, 60, 65), color.RGBA{40, 210, 80, 255})
	rec.AddFrame(f1, t0.Add(300*time.Millisecond))

	// Frame 2 at +400ms: introduce brand-new bright crimson/yellow colors not in Frame 0's palette
	// to exercise adaptive local Median-Cut palette generation!
	f2 := cloneRGBA(f1)
	fillRect(f2, image.Rect(90, 50, 130, 90), color.RGBA{250, 30, 60, 255})
	fillRect(f2, image.Rect(100, 60, 120, 80), color.RGBA{255, 235, 20, 255})
	rec.AddFrame(f2, t0.Add(400*time.Millisecond))

	// Duplicate of Frame 2 at +500ms -> merges into Frame 2
	rec.AddFrame(cloneRGBA(f2), t0.Add(500*time.Millisecond))

	if got := rec.FrameCount(); got != 3 {
		t.Fatalf("expected FrameCount=3 (6 inputs with 3 duplicates), got %d", got)
	}

	var buf bytes.Buffer
	if err := rec.Encode(&buf); err != nil {
		t.Fatalf("GIFRecorder.Encode error: %v", err)
	}

	decoded, err := gif.DecodeAll(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("gif.DecodeAll error: %v", err)
	}

	if len(decoded.Image) != 3 {
		t.Fatalf("decoded frame count = %d, want 3", len(decoded.Image))
	}
	if decoded.LoopCount != 0 {
		t.Fatalf("decoded LoopCount = %d, want 0", decoded.LoopCount)
	}
	if decoded.Config.Width != W || decoded.Config.Height != H {
		t.Fatalf("decoded canvas = %dx%d, want %dx%d", decoded.Config.Width, decoded.Config.Height, W, H)
	}

	// Verify merged delays:
	// Frame 0: visible from 0ms..300ms => 30cs
	// Frame 1: visible from 300ms..400ms => 10cs
	// Frame 2: visible from 400ms..500ms + default 100ms => 20cs
	wantDelays := []int{30, 10, 20}
	for i, want := range wantDelays {
		if decoded.Delay[i] != want {
			t.Errorf("frame %d delay = %d cs, want %d cs", i, decoded.Delay[i], want)
		}
	}

	// Verify delta cropping: Frame 1 dirty rect must be (20,40)-(60,65)
	wantDirty1 := image.Rect(20, 40, 60, 65)
	if decoded.Image[1].Bounds() != wantDirty1 {
		t.Errorf("frame 1 delta rect = %v, want %v", decoded.Image[1].Bounds(), wantDirty1)
	}
	// Frame 2 dirty rect must be (90,50)-(130,90)
	wantDirty2 := image.Rect(90, 50, 130, 90)
	if decoded.Image[2].Bounds() != wantDirty2 {
		t.Errorf("frame 2 delta rect = %v, want %v", decoded.Image[2].Bounds(), wantDirty2)
	}

	// Composite all decoded GIF frames onto a canvas and verify final colors including
	// the newly introduced red & yellow regions!
	canvas := image.NewRGBA(image.Rect(0, 0, W, H))
	for _, fr := range decoded.Image {
		draw.Draw(canvas, fr.Bounds(), fr, fr.Bounds().Min, draw.Over)
	}
	checkNear := func(x, y int, want color.RGBA, tol int) {
		t.Helper()
		got := canvas.RGBAAt(x, y)
		absDiff := func(a, b uint8) int {
			if a > b {
				return int(a - b)
			}
			return int(b - a)
		}
		if absDiff(got.R, want.R) > tol || absDiff(got.G, want.G) > tol || absDiff(got.B, want.B) > tol {
			t.Errorf("composited GIF pixel (%d,%d) = %v, want ~%v (tol %d)", x, y, got, want, tol)
		}
	}
	checkNear(10, 10, color.RGBA{55, 110, 190, 255}, 12)  // static blue header
	checkNear(25, 50, color.RGBA{30, 35, 45, 255}, 12)    // old green square cleared to bg
	checkNear(45, 50, color.RGBA{40, 210, 80, 255}, 12)   // moved green square
	checkNear(95, 55, color.RGBA{250, 30, 60, 255}, 16)   // local-palette crimson
	checkNear(110, 70, color.RGBA{255, 235, 20, 255}, 16) // local-palette yellow

	// Also verify Save to file works.
	outPath := filepath.Join(t.TempDir(), "anim.gif")
	if err := rec.Save(outPath); err != nil {
		t.Fatalf("GIFRecorder.Save error: %v", err)
	}
	savedBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read saved GIF: %v", err)
	}
	if !bytes.Equal(savedBytes, buf.Bytes()) {
		t.Fatal("GIFRecorder.Save output differs from Encode output")
	}
}

func TestGIFRecorderScaled(t *testing.T) {
	rec := NewGIFRecorder(GIFOptions{FPS: 15, Scale: 0.5, MaxColors: 64, Dither: false})
	f0 := makeTestImage(100, 80)
	rec.AddFrame(f0, time.Now())
	var buf bytes.Buffer
	if err := rec.Encode(&buf); err != nil {
		t.Fatalf("Encode error: %v", err)
	}
	dec, err := gif.DecodeAll(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("gif.DecodeAll error: %v", err)
	}
	if dec.Config.Width != 50 || dec.Config.Height != 40 {
		t.Fatalf("scaled GIF dims = %dx%d, want 50x40", dec.Config.Width, dec.Config.Height)
	}
}

func TestAPNGRecorderChunksCRCsAndLosslessReconstruction(t *testing.T) {
	const W, H = 96, 64
	rec := NewAPNGRecorder(20, 1.0)
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	f0 := makeTestImage(W, H)
	f1 := cloneRGBA(f0)
	fillRect(f1, image.Rect(10, 12, 42, 36), color.RGBA{255, 80, 15, 255})
	f2 := cloneRGBA(f1)
	fillRect(f2, image.Rect(50, 20, 84, 52), color.RGBA{15, 220, 190, 255})

	rec.AddFrame(f0, t0)
	rec.AddFrame(cloneRGBA(f0), t0.Add(50*time.Millisecond)) // duplicate -> merged into frame 0
	rec.AddFrame(f1, t0.Add(100*time.Millisecond))
	rec.AddFrame(f2, t0.Add(175*time.Millisecond))

	if rec.FrameCount() != 3 {
		t.Fatalf("APNG FrameCount = %d, want 3", rec.FrameCount())
	}

	outPath := filepath.Join(t.TempDir(), "anim.png")
	if err := rec.Save(outPath); err != nil {
		t.Fatalf("APNGRecorder.Save error: %v", err)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read APNG file: %v", err)
	}

	// 1. Verify PNG signature.
	if len(raw) < 8 || !bytes.Equal(raw[:8], pngSignature[:]) {
		t.Fatalf("invalid PNG signature in APNG: %x", raw[:min(8, len(raw))])
	}

	// 2. Standard png.Decode must decode frame 0 losslessly!
	dec0, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("standard png.Decode on APNG failed: %v", err)
	}
	if dec0.Bounds() != f0.Bounds() {
		t.Fatalf("APNG frame 0 bounds = %v, want %v", dec0.Bounds(), f0.Bounds())
	}

	// 3. Parse every chunk, verify CRCs, chunk order, sequence numbers, and reconstruct all frames.
	type parsedChunk struct {
		typ  string
		data []byte
	}
	var chunks []parsedChunk
	pos := 8
	for pos < len(raw) {
		if pos+12 > len(raw) {
			t.Fatalf("truncated chunk at offset %d", pos)
		}
		cLen := int(binary.BigEndian.Uint32(raw[pos : pos+4]))
		cType := string(raw[pos+4 : pos+8])
		dataStart := pos + 8
		dataEnd := dataStart + cLen
		if dataEnd+4 > len(raw) {
			t.Fatalf("truncated chunk %q payload at offset %d", cType, pos)
		}
		cData := raw[dataStart:dataEnd]
		gotCRC := binary.BigEndian.Uint32(raw[dataEnd : dataEnd+4])
		wantCRC := crc32.ChecksumIEEE(raw[pos+4 : dataEnd])
		if gotCRC != wantCRC {
			t.Fatalf("chunk %q CRC mismatch: got 0x%08x, want 0x%08x", cType, gotCRC, wantCRC)
		}
		chunks = append(chunks, parsedChunk{typ: cType, data: cData})
		pos = dataEnd + 4
	}

	// Expected exact chunk sequence: IHDR, acTL, fcTL, IDAT, fcTL, fdAT, fcTL, fdAT, IEND
	wantOrder := []string{"IHDR", "acTL", "fcTL", "IDAT", "fcTL", "fdAT", "fcTL", "fdAT", "IEND"}
	if len(chunks) != len(wantOrder) {
		var gotTypes []string
		for _, c := range chunks {
			gotTypes = append(gotTypes, c.typ)
		}
		t.Fatalf("APNG chunk list = %v, want %v", gotTypes, wantOrder)
	}
	for i, wt := range wantOrder {
		if chunks[i].typ != wt {
			t.Fatalf("chunk[%d] = %q, want %q", i, chunks[i].typ, wt)
		}
	}

	// Verify IHDR (24-bit RGB: BitDepth=8, ColorType=2)
	ihdr := chunks[0].data
	if len(ihdr) != 13 {
		t.Fatalf("IHDR len = %d, want 13", len(ihdr))
	}
	if binary.BigEndian.Uint32(ihdr[0:4]) != W || binary.BigEndian.Uint32(ihdr[4:8]) != H {
		t.Fatalf("IHDR dims mismatch")
	}
	if ihdr[8] != 8 || ihdr[9] != 2 {
		t.Fatalf("expected 24-bit RGB IHDR (bitDepth=8, colorType=2), got (%d, %d)", ihdr[8], ihdr[9])
	}

	// Verify acTL
	actl := chunks[1].data
	if len(actl) != 8 {
		t.Fatalf("acTL len = %d, want 8", len(actl))
	}
	if nf := binary.BigEndian.Uint32(actl[0:4]); nf != 3 {
		t.Fatalf("acTL num_frames = %d, want 3", nf)
	}
	if np := binary.BigEndian.Uint32(actl[4:8]); np != 0 {
		t.Fatalf("acTL num_plays = %d, want 0", np)
	}

	// Helper to decode a standalone synthetic PNG from an fcTL + zlib stream
	decodeSubFrame := func(w, h uint32, idatPayload []byte) image.Image {
		t.Helper()
		var subBuf bytes.Buffer
		subBuf.Write(pngSignature[:])
		subIHDR := make([]byte, 13)
		copy(subIHDR, ihdr)
		binary.BigEndian.PutUint32(subIHDR[0:4], w)
		binary.BigEndian.PutUint32(subIHDR[4:8], h)
		_ = writePNGChunk(&subBuf, "IHDR", subIHDR)
		_ = writePNGChunk(&subBuf, "IDAT", idatPayload)
		_ = writePNGChunk(&subBuf, "IEND", nil)
		img, err := png.Decode(&subBuf)
		if err != nil {
			t.Fatalf("decode reconstructed APNG subframe %dx%d: %v", w, h, err)
		}
		return img
	}

	// Walk fcTL + IDAT/fdAT pairs, verifying sequence numbers, timing, dirty rects, and exact pixels.
	expectedFrames := []*image.RGBA{f0, f1, f2}
	expectedDelaysMs := []uint16{100, 75, 50}
	expectedRects := []image.Rectangle{
		image.Rect(0, 0, W, H),
		image.Rect(10, 12, 42, 36),
		image.Rect(50, 20, 84, 52),
	}

	canvas := image.NewRGBA(image.Rect(0, 0, W, H))
	var expectSeq uint32
	for fi := 0; fi < 3; fi++ {
		fctl := chunks[2+fi*2].data
		dataChunk := chunks[3+fi*2]

		if len(fctl) != 26 {
			t.Fatalf("fcTL[%d] len = %d, want 26", fi, len(fctl))
		}
		seq := binary.BigEndian.Uint32(fctl[0:4])
		if seq != expectSeq {
			t.Fatalf("fcTL[%d] seq = %d, want %d", fi, seq, expectSeq)
		}
		expectSeq++

		fw := binary.BigEndian.Uint32(fctl[4:8])
		fh := binary.BigEndian.Uint32(fctl[8:12])
		fx := binary.BigEndian.Uint32(fctl[12:16])
		fy := binary.BigEndian.Uint32(fctl[16:20])
		dNum := binary.BigEndian.Uint16(fctl[20:22])
		dDen := binary.BigEndian.Uint16(fctl[22:24])
		disposeOp := fctl[24]
		blendOp := fctl[25]

		gotRect := image.Rect(int(fx), int(fy), int(fx+fw), int(fy+fh))
		if gotRect != expectedRects[fi] {
			t.Errorf("APNG frame %d rect = %v, want %v", fi, gotRect, expectedRects[fi])
		}
		if dNum != expectedDelaysMs[fi] || dDen != 1000 {
			t.Errorf("APNG frame %d delay = %d/%d, want %d/1000", fi, dNum, dDen, expectedDelaysMs[fi])
		}
		if disposeOp != apngDisposeOpNone || blendOp != apngBlendOpSource {
			t.Errorf("APNG frame %d ops = (%d,%d), want (0,0)", fi, disposeOp, blendOp)
		}

		var zlibData []byte
		if fi == 0 {
			zlibData = dataChunk.data
		} else {
			if len(dataChunk.data) < 5 {
				t.Fatalf("fdAT[%d] too short", fi)
			}
			fdatSeq := binary.BigEndian.Uint32(dataChunk.data[0:4])
			if fdatSeq != expectSeq {
				t.Fatalf("fdAT[%d] seq = %d, want %d", fi, fdatSeq, expectSeq)
			}
			expectSeq++
			zlibData = dataChunk.data[4:]
		}

		subImg := decodeSubFrame(fw, fh, zlibData)
		draw.Draw(canvas, gotRect, subImg, image.Point{}, draw.Src)

		if !bytes.Equal(canvas.Pix, expectedFrames[fi].Pix) {
			t.Fatalf("APNG reconstructed frame %d is NOT byte-for-byte lossless!", fi)
		}
	}
}

func TestPureGoAVIVideoRecorder(t *testing.T) {
	const (
		W         = 123 // intentionally odd dimensions to verify AVI handles any geometry
		H         = 77
		FPS       = 25
		NumFrames = 10
	)

	tmpDir := t.TempDir()
	// Request .mp4 with explicit Format: "avi" to verify extension adjustment and AVI backend.
	reqPath := filepath.Join(tmpDir, "capture.mp4")
	rec, err := NewVideoRecorder(reqPath, W, H, VideoOptions{
		FPS:         FPS,
		Format:      "avi",
		JPEGQuality: 85,
	})
	if err != nil {
		t.Fatalf("NewVideoRecorder error: %v", err)
	}

	if rec.Backend() != "avi" {
		t.Fatalf("Backend() = %q, want \"avi\"", rec.Backend())
	}
	outPath := rec.OutputPath()
	if !strings.HasSuffix(outPath, ".avi") {
		t.Fatalf("OutputPath() = %q, expected .avi extension", outPath)
	}

	for i := 0; i < NumFrames; i++ {
		frame := makeTestImage(W, H)
		// Draw a distinct moving colored marker per frame
		x0 := (i * 10) % (W - 20)
		fillRect(frame, image.Rect(x0, 20, x0+20, 45), color.RGBA{
			R: uint8(20 + i*22),
			G: uint8(240 - i*20),
			B: 100,
			A: 255,
		})
		if err := rec.WriteFrame(frame); err != nil {
			t.Fatalf("WriteFrame(%d) error: %v", i, err)
		}
	}

	if rec.FrameCount() != NumFrames {
		t.Fatalf("FrameCount() = %d, want %d", rec.FrameCount(), NumFrames)
	}
	if err := rec.Close(); err != nil {
		t.Fatalf("Close() error: %v", err)
	}
	// Closing twice must be idempotent.
	if err := rec.Close(); err != nil {
		t.Fatalf("second Close() error: %v", err)
	}

	// Binary verification of the RIFF AVI 1.0 structure and every 00dc JPEG payload!
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read AVI file: %v", err)
	}
	if len(raw) < aviHeaderTotalSize+8 {
		t.Fatalf("AVI file too small: %d bytes", len(raw))
	}

	// 1. RIFF / AVI header
	if string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "AVI " {
		t.Fatalf("invalid RIFF/AVI signature: %q / %q", raw[0:4], raw[8:12])
	}
	riffSize := binary.LittleEndian.Uint32(raw[4:8])
	if int(riffSize)+8 != len(raw) {
		t.Fatalf("RIFF size mismatch: header=%d (+8=%d), actual=%d", riffSize, riffSize+8, len(raw))
	}

	// 2. LIST hdrl / avih
	if string(raw[12:16]) != "LIST" || string(raw[20:24]) != "hdrl" || string(raw[24:28]) != "avih" {
		t.Fatal("missing LIST hdrl / avih header")
	}
	usPerFrame := binary.LittleEndian.Uint32(raw[32:36])
	if usPerFrame != 40000 { // 1_000_000 / 25
		t.Fatalf("avih dwMicroSecPerFrame = %d, want 40000", usPerFrame)
	}
	avihFlags := binary.LittleEndian.Uint32(raw[44:48])
	if avihFlags&avifHasIndex == 0 {
		t.Fatalf("avih dwFlags 0x%x missing AVIF_HASINDEX", avihFlags)
	}
	totalFrames := binary.LittleEndian.Uint32(raw[48:52])
	if totalFrames != NumFrames {
		t.Fatalf("avih dwTotalFrames = %d, want %d", totalFrames, NumFrames)
	}
	if gotW := binary.LittleEndian.Uint32(raw[64:68]); gotW != W {
		t.Fatalf("avih dwWidth = %d, want %d", gotW, W)
	}
	if gotH := binary.LittleEndian.Uint32(raw[68:72]); gotH != H {
		t.Fatalf("avih dwHeight = %d, want %d", gotH, H)
	}

	// 3. LIST strl / strh / strf
	if string(raw[88:92]) != "LIST" || string(raw[96:100]) != "strl" {
		t.Fatal("missing LIST strl")
	}
	if string(raw[100:104]) != "strh" || string(raw[108:112]) != "vids" || string(raw[112:116]) != "MJPG" {
		t.Fatal("invalid strh vids/MJPG header")
	}
	if dwRate := binary.LittleEndian.Uint32(raw[132:136]); dwRate != FPS {
		t.Fatalf("strh dwRate = %d, want %d", dwRate, FPS)
	}
	if dwLength := binary.LittleEndian.Uint32(raw[140:144]); dwLength != NumFrames {
		t.Fatalf("strh dwLength = %d, want %d", dwLength, NumFrames)
	}
	if string(raw[164:168]) != "strf" || string(raw[188:192]) != "MJPG" {
		t.Fatal("invalid strf BITMAPINFOHEADER / MJPG")
	}

	// 4. LIST movi & walk every 00dc chunk
	if string(raw[212:216]) != "LIST" || string(raw[220:224]) != "movi" {
		t.Fatal("missing LIST movi header")
	}
	moviSize := int(binary.LittleEndian.Uint32(raw[216:220]))
	moviEnd := 220 + moviSize
	if moviEnd+8 > len(raw) {
		t.Fatalf("movi extends past EOF: moviEnd=%d len=%d", moviEnd, len(raw))
	}

	type seenChunk struct {
		relOffset uint32
		size      uint32
	}
	var seen []seenChunk
	pos := 224
	for pos < moviEnd {
		if pos+8 > moviEnd {
			t.Fatalf("truncated chunk inside movi at %d", pos)
		}
		if pos%2 != 0 {
			t.Fatalf("unaligned RIFF chunk at odd offset %d", pos)
		}
		fourcc := string(raw[pos : pos+4])
		if fourcc != "00dc" {
			t.Fatalf("unexpected movi chunk %q at %d", fourcc, pos)
		}
		sz := binary.LittleEndian.Uint32(raw[pos+4 : pos+8])
		payloadStart := pos + 8
		payloadEnd := payloadStart + int(sz)
		if payloadEnd > moviEnd {
			t.Fatalf("00dc payload overflows movi")
		}

		// Decode JPEG payload to prove every frame is a valid image of size WxH!
		jpgImg, err := jpeg.Decode(bytes.NewReader(raw[payloadStart:payloadEnd]))
		if err != nil {
			t.Fatalf("frame %d JPEG decode error: %v", len(seen), err)
		}
		if jpgImg.Bounds().Dx() != W || jpgImg.Bounds().Dy() != H {
			t.Fatalf("frame %d decoded JPEG size %dx%d, want %dx%d",
				len(seen), jpgImg.Bounds().Dx(), jpgImg.Bounds().Dy(), W, H)
		}

		seen = append(seen, seenChunk{
			relOffset: uint32(pos - aviMoviFourCCPos),
			size:      sz,
		})
		padded := int(sz) + (int(sz) & 1)
		pos = payloadStart + padded
	}

	if len(seen) != NumFrames {
		t.Fatalf("decoded %d movi frames, want %d", len(seen), NumFrames)
	}

	// 5. idx1 index table verification
	idxPos := moviEnd
	if string(raw[idxPos:idxPos+4]) != "idx1" {
		t.Fatalf("expected idx1 chunk at %d, got %q", idxPos, raw[idxPos:idxPos+4])
	}
	idxSize := binary.LittleEndian.Uint32(raw[idxPos+4 : idxPos+8])
	if int(idxSize) != NumFrames*16 {
		t.Fatalf("idx1 size = %d, want %d", idxSize, NumFrames*16)
	}
	if idxPos+8+int(idxSize) != len(raw) {
		t.Fatalf("trailing bytes after idx1: end=%d, len=%d", idxPos+8+int(idxSize), len(raw))
	}

	for i := 0; i < NumFrames; i++ {
		eOff := idxPos + 8 + i*16
		ckID := string(raw[eOff : eOff+4])
		flags := binary.LittleEndian.Uint32(raw[eOff+4 : eOff+8])
		off := binary.LittleEndian.Uint32(raw[eOff+8 : eOff+12])
		sz := binary.LittleEndian.Uint32(raw[eOff+12 : eOff+16])
		if ckID != "00dc" || flags != aviifKeyFrame || off != seen[i].relOffset || sz != seen[i].size {
			t.Fatalf("idx1[%d] mismatch: id=%q flags=0x%x off=%d(want %d) sz=%d(want %d)",
				i, ckID, flags, off, seen[i].relOffset, sz, seen[i].size)
		}
		// Double-check offset points directly to "00dc" relative to "movi" FourCC.
		absPos := aviMoviFourCCPos + int(off)
		if string(raw[absPos:absPos+4]) != "00dc" {
			t.Fatalf("idx1[%d] offset %d does not point to 00dc", i, off)
		}
	}
}

func TestNewVideoRecorderFallbackWhenFFmpegMissing(t *testing.T) {
	if HasFFmpeg() {
		t.Skip("ffmpeg is installed; skipping missing-ffmpeg fallback check")
	}
	reqPath := filepath.Join(t.TempDir(), "recording.mp4")
	rec, err := NewVideoRecorder(reqPath, 64, 48, VideoOptions{
		FPS:    15,
		Format: "mp4",
	})
	if err != nil {
		t.Fatalf("NewVideoRecorder fallback failed: %v", err)
	}
	defer rec.Close()

	if rec.Backend() != "avi" {
		t.Fatalf("expected fallback backend \"avi\", got %q", rec.Backend())
	}
	if !strings.HasSuffix(rec.OutputPath(), ".avi") {
		t.Fatalf("expected fallback OutputPath ending in .avi, got %q", rec.OutputPath())
	}
}

func TestGIFRecorderBufferReuseMinDelayAndHD(t *testing.T) {
	// Empty recorder must error cleanly.
	empty := NewGIFRecorder(GIFOptions{})
	if err := empty.Encode(&bytes.Buffer{}); err == nil {
		t.Fatal("expected error encoding empty GIFRecorder")
	}

	// Reuse the SAME *image.RGBA buffer in-place across frames to verify no aliasing.
	rec := NewGIFRecorder(GIFOptions{FPS: 10, Scale: 1.0, MaxColors: 256, Dither: true})
	bufImg := image.NewRGBA(image.Rect(0, 0, 64, 48))
	t0 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)

	fillRect(bufImg, bufImg.Bounds(), color.RGBA{20, 20, 20, 255})
	rec.AddFrame(bufImg, t0)

	// Mutate bufImg in-place only 5ms later (clamped to min 2cs).
	fillRect(bufImg, image.Rect(10, 10, 20, 20), color.RGBA{200, 50, 50, 255})
	rec.AddFrame(bufImg, t0.Add(5*time.Millisecond))

	// Mutate again 250ms later; delay should be 25cs (not distorted by prior clamp).
	fillRect(bufImg, image.Rect(30, 10, 40, 20), color.RGBA{50, 200, 50, 255})
	rec.AddFrame(bufImg, t0.Add(255*time.Millisecond))

	if rec.FrameCount() != 3 {
		t.Fatalf("FrameCount with reused buffer = %d, want 3", rec.FrameCount())
	}

	var out bytes.Buffer
	if err := rec.Encode(&out); err != nil {
		t.Fatalf("Encode error: %v", err)
	}
	dec, err := gif.DecodeAll(bytes.NewReader(out.Bytes()))
	if err != nil {
		t.Fatalf("gif.DecodeAll error: %v", err)
	}
	if dec.Delay[0] != 2 || dec.Delay[1] != 25 || dec.Delay[2] != 10 {
		t.Fatalf("delays = %v, want [2 25 10]", dec.Delay)
	}

	// HD gradient test (exercises strided histogram sampling & 3D RGB LUT speed)
	hd := makeTestImage(1280, 720)
	hdRec := NewGIFRecorder(GIFOptions{FPS: 15, Scale: 1.0, MaxColors: 256, Dither: true})
	hdRec.AddFrame(hd, t0)
	var hdBuf bytes.Buffer
	if err := hdRec.Encode(&hdBuf); err != nil {
		t.Fatalf("HD GIF Encode error: %v", err)
	}
	hdDec, err := gif.DecodeAll(bytes.NewReader(hdBuf.Bytes()))
	if err != nil {
		t.Fatalf("HD gif.DecodeAll error: %v", err)
	}
	if hdDec.Config.Width != 1280 || hdDec.Config.Height != 720 {
		t.Fatalf("HD GIF dims = %dx%d, want 1280x720", hdDec.Config.Width, hdDec.Config.Height)
	}
}

func TestAPNGRecorderScaledSemiTransparentAndIdempotentEncode(t *testing.T) {
	empty := NewAPNGRecorder(15, 1.0)
	if err := empty.Encode(&bytes.Buffer{}); err == nil {
		t.Fatal("expected error encoding empty APNGRecorder")
	}

	rec := NewAPNGRecorder(15, 0.5)
	f0 := makeTestImage(80, 60)
	// Inject a semi-transparent pixel in frame 1 only — APNG must stay 24-bit RGB across all frames!
	f1 := cloneRGBA(f0)
	f1.SetRGBA(20, 20, color.RGBA{100, 150, 200, 128})
	t0 := time.Now()
	rec.AddFrame(f0, t0)
	rec.AddFrame(f1, t0.Add(100*time.Millisecond))

	var b1, b2 bytes.Buffer
	if err := rec.Encode(&b1); err != nil {
		t.Fatalf("first APNG Encode error: %v", err)
	}
	if err := rec.Encode(&b2); err != nil {
		t.Fatalf("second APNG Encode error: %v", err)
	}
	if !bytes.Equal(b1.Bytes(), b2.Bytes()) {
		t.Fatal("APNGRecorder.Encode is not deterministic across repeated calls")
	}
	dec, err := png.Decode(bytes.NewReader(b1.Bytes()))
	if err != nil {
		t.Fatalf("png.Decode on scaled APNG error: %v", err)
	}
	if dec.Bounds() != image.Rect(0, 0, 40, 30) {
		t.Fatalf("scaled APNG bounds = %v, want (0,0)-(40,30)", dec.Bounds())
	}
}

func TestBuildFFmpegArgs(t *testing.T) {
	hasPair := func(args []string, flag, val string) bool {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == flag && args[i+1] == val {
				return true
			}
		}
		return false
	}

	mp4Args := buildFFmpegArgs("/tmp/out.mp4", 333, 211, VideoOptions{
		FPS: 30, Format: "mp4", CRF: 23, Preset: "ultrafast", Audio: true, AudioSource: "",
	}, "linux")
	if !hasPair(mp4Args, "-vf", "pad=ceil(iw/2)*2:ceil(ih/2)*2") {
		t.Fatalf("mp4 args missing even-dimension pad filter: %v", mp4Args)
	}
	if !hasPair(mp4Args, "-c:v", "libx264") || !hasPair(mp4Args, "-movflags", "+faststart") {
		t.Fatalf("mp4 args missing libx264/faststart: %v", mp4Args)
	}
	if !hasPair(mp4Args, "-f", "pulse") || !hasPair(mp4Args, "-i", "default") {
		t.Fatalf("mp4 Linux audio args missing pulse/default: %v", mp4Args)
	}

	webmArgs := buildFFmpegArgs("/tmp/out.webm", 320, 240, VideoOptions{
		FPS: 24, Format: "webm", CRF: 30, Audio: true, AudioSource: "alsa_output.monitor",
	}, "linux")
	if !hasPair(webmArgs, "-c:v", "libvpx-vp9") || !hasPair(webmArgs, "-i", "alsa_output.monitor") {
		t.Fatalf("webm args invalid: %v", webmArgs)
	}

	mkvArgs := buildFFmpegArgs("/tmp/out.mkv", 640, 480, VideoOptions{
		FPS: 30, Format: "mkv", CRF: 20, Preset: "veryfast", Audio: false,
	}, "linux")
	if !hasPair(mkvArgs, "-c:v", "libx264") || hasPair(mkvArgs, "-f", "pulse") {
		t.Fatalf("mkv args invalid: %v", mkvArgs)
	}
}
