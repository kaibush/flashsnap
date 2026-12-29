package stitch

import (
	"image"
	"image/color"
	"testing"
)

// makeSyntheticPage creates a rich scrolling document of size w x h with unique numbered
// row patterns, text-like horizontal bars, colored cards, and subtle gradients so every
// vertical offset is visually distinct and realistic.
func makeSyntheticPage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))

	// Base light background with subtle vertical tint gradient.
	for y := 0; y < h; y++ {
		bgR := uint8(245 - (y*12)/maxInt(1, h))
		bgG := uint8(247 - (y*8)/maxInt(1, h))
		bgB := uint8(250 - (y*4)/maxInt(1, h))
		row := y * img.Stride
		for x := 0; x < w; x++ {
			o := row + x*4
			img.Pix[o] = bgR
			img.Pix[o+1] = bgG
			img.Pix[o+2] = bgB
			img.Pix[o+3] = 255
		}
	}

	// Draw repeating but uniquely varied "content sections" every 48px.
	for sec := 0; sec*48 < h; sec++ {
		y0 := sec * 48
		// Unique color accent box on the left (hash of section index).
		hval := uint32(sec*2654435761 + 17)
		boxCol := color.RGBA{
			R: uint8(40 + (hval & 0xAF)),
			G: uint8(40 + ((hval >> 8) & 0xAF)),
			B: uint8(40 + ((hval >> 16) & 0xAF)),
			A: 255,
		}
		fillRect(img, 16, y0+6, 56, y0+38, boxCol)

		// Unique binary barcode pattern inside the box encoding the section number.
		for bit := 0; bit < 8; bit++ {
			if (sec>>bit)&1 == 1 {
				bx := 20 + (bit%4)*8
				by := y0 + 10 + (bit/4)*12
				fillRect(img, bx, by, bx+6, by+8, color.RGBA{255, 255, 255, 255})
			}
		}

		// Two "text lines" with deterministic pseudo-random word lengths & gaps.
		for line := 0; line < 2; line++ {
			ly := y0 + 10 + line*15
			x := 72
			seed := uint32(sec*131 + line*37 + 7)
			for x < w-40 {
				seed = seed*1664525 + 1013904223
				wordW := 18 + int((seed>>16)%44)
				if x+wordW > w-36 {
					wordW = w - 36 - x
				}
				if wordW < 6 {
					break
				}
				shade := uint8(30 + (seed>>24)%70)
				fillRect(img, x, ly, x+wordW, ly+7, color.RGBA{shade, shade + 5, shade + 12, 255})
				// Simulate varied character strokes inside each word.
				for cx := x + 2; cx < x+wordW-2; cx += 5 {
					if ((seed >> uint(cx%16)) & 1) == 1 {
						fillRect(img, cx, ly+1, cx+2, ly+6, color.RGBA{235, 238, 244, 255})
					}
				}
				x += wordW + 8 + int((seed>>8)%10)
			}
		}

		// Subtle horizontal rule between sections.
		if y0+46 < h {
			fillRect(img, 16, y0+46, w-32, y0+47, color.RGBA{215, 220, 228, 255})
		}
	}

	return img
}

func fillRect(img *image.RGBA, x0, y0, x1, y1 int, c color.RGBA) {
	b := img.Bounds()
	if x0 < b.Min.X {
		x0 = b.Min.X
	}
	if y0 < b.Min.Y {
		y0 = b.Min.Y
	}
	if x1 > b.Max.X {
		x1 = b.Max.X
	}
	if y1 > b.Max.Y {
		y1 = b.Max.Y
	}
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			img.SetRGBA(x, y, c)
		}
	}
}

func cropViewport(page *image.RGBA, offsetY, viewH int) *image.RGBA {
	w := page.Bounds().Dx()
	dst := image.NewRGBA(image.Rect(0, 0, w, viewH))
	copyRows(dst, 0, page, offsetY, viewH)
	return dst
}

func drawStickyHeader(img *image.RGBA, headerH int) {
	w := img.Bounds().Dx()
	fillRect(img, 0, 0, w, headerH, color.RGBA{30, 41, 59, 255})
	// Navigation tabs / title elements in header.
	fillRect(img, 20, 16, 130, headerH-16, color.RGBA{56, 189, 248, 255})
	fillRect(img, 150, 20, 260, headerH-20, color.RGBA{148, 163, 184, 255})
	fillRect(img, 280, 20, 390, headerH-20, color.RGBA{148, 163, 184, 255})
	// Bottom border.
	fillRect(img, 0, headerH-2, w, headerH, color.RGBA{15, 23, 42, 255})
}

func drawStickyFooter(img *image.RGBA, footerH int) {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	y0 := h - footerH
	fillRect(img, 0, y0, w, h, color.RGBA{39, 39, 42, 255})
	fillRect(img, 0, y0, w, y0+2, color.RGBA{82, 82, 91, 255})
	fillRect(img, 20, y0+12, 160, h-12, color.RGBA{228, 228, 231, 255})
	fillRect(img, w-150, y0+12, w-30, h-12, color.RGBA{34, 197, 94, 255})
}

func drawScrollbar(img *image.RGBA, trackW int, progress float64) {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	x0 := w - trackW
	fillRect(img, x0, 0, w, h, color.RGBA{230, 230, 235, 255})
	thumbH := maxInt(36, h/6)
	thumbY := int(progress * float64(h-thumbH))
	fillRect(img, x0+3, thumbY, w-3, thumbY+thumbH, color.RGBA{110, 115, 130, 255})
}

func meanImageDiff(a, b *image.RGBA, ignoreRight int) float64 {
	w := a.Bounds().Dx() - ignoreRight
	h := a.Bounds().Dy()
	var sum int64
	var count int64
	for y := 0; y < h; y++ {
		aRow := y * a.Stride
		bRow := y * b.Stride
		for x := 0; x < w; x++ {
			ao := aRow + x*4
			bo := bRow + x*4
			sum += int64(absDiffU8(a.Pix[ao], b.Pix[bo]) +
				absDiffU8(a.Pix[ao+1], b.Pix[bo+1]) +
				absDiffU8(a.Pix[ao+2], b.Pix[bo+2]))
			count++
		}
	}
	return float64(sum) / float64(count*3)
}

func TestStitchBasicScroll(t *testing.T) {
	const (
		w     = 640
		viewH = 420
	)
	shifts := []int{120, 210, 180, 95, 160}
	totalScroll := 0
	for _, s := range shifts {
		totalScroll += s
	}
	expectedH := viewH + totalScroll
	page := makeSyntheticPage(w, expectedH)

	st := New(Options{})
	offset := 0

	// Frame 0.
	res, err := st.AddFrame(cropViewport(page, offset, viewH))
	if err != nil {
		t.Fatalf("frame 0 error: %v", err)
	}
	if !res.Appended || res.TotalHeight != viewH || res.AtEnd {
		t.Fatalf("unexpected frame 0 result: %+v", res)
	}

	// Frames 1..5.
	for i, dy := range shifts {
		offset += dy
		res, err := st.AddFrame(cropViewport(page, offset, viewH))
		if err != nil {
			t.Fatalf("frame %d error: %v", i+1, err)
		}
		if !res.Appended {
			t.Fatalf("frame %d expected Appended=true, got %+v", i+1, res)
		}
		if res.ShiftY != dy {
			t.Fatalf("frame %d expected ShiftY=%d, got %d (conf=%.3f)", i+1, dy, res.ShiftY, res.Confidence)
		}
		if res.Confidence < 0.95 {
			t.Fatalf("frame %d expected high confidence, got %.3f", i+1, res.Confidence)
		}
	}

	if st.FrameCount() != len(shifts)+1 {
		t.Fatalf("expected FrameCount=%d, got %d", len(shifts)+1, st.FrameCount())
	}

	got := st.Result()
	if got.Bounds().Dy() != expectedH {
		t.Fatalf("expected stitched height=%d, got %d", expectedH, got.Bounds().Dy())
	}
	diff := meanImageDiff(got, page, 0)
	if diff > 0.01 {
		t.Fatalf("expected near-zero diff vs ground truth, got %.4f", diff)
	}
}

func TestStitchStickyHeaderFooter(t *testing.T) {
	const (
		w       = 640
		viewH   = 460
		headerH = 60
		footerH = 40
	)
	contentH := viewH - headerH - footerH
	shifts := []int{110, 145, 90, 175}
	totalScroll := 0
	for _, s := range shifts {
		totalScroll += s
	}

	bodyH := contentH + totalScroll
	bodyPage := makeSyntheticPage(w, bodyH)

	// Build ground-truth tall image: header once at top + full body + footer once at bottom.
	expectedH := headerH + bodyH + footerH
	truth := image.NewRGBA(image.Rect(0, 0, w, expectedH))
	copyRows(truth, headerH, bodyPage, 0, bodyH)
	drawStickyHeader(truth, headerH)
	drawStickyFooter(truth, footerH)

	makeFrame := func(bodyOffset int) *image.RGBA {
		f := image.NewRGBA(image.Rect(0, 0, w, viewH))
		copyRows(f, headerH, bodyPage, bodyOffset, contentH)
		drawStickyHeader(f, headerH)
		drawStickyFooter(f, footerH)
		return f
	}

	st := New(Options{})
	offset := 0
	if _, err := st.AddFrame(makeFrame(offset)); err != nil {
		t.Fatalf("frame 0 error: %v", err)
	}

	for i, dy := range shifts {
		offset += dy
		res, err := st.AddFrame(makeFrame(offset))
		if err != nil {
			t.Fatalf("frame %d error: %v", i+1, err)
		}
		if !res.Appended {
			t.Fatalf("frame %d expected Appended=true", i+1)
		}
		if res.StickyTop != headerH {
			t.Fatalf("frame %d expected StickyTop=%d, got %d", i+1, headerH, res.StickyTop)
		}
		if res.StickyBottom != footerH {
			t.Fatalf("frame %d expected StickyBottom=%d, got %d", i+1, footerH, res.StickyBottom)
		}
		if res.ShiftY != dy {
			t.Fatalf("frame %d expected ShiftY=%d, got %d", i+1, dy, res.ShiftY)
		}
	}

	got := st.Result()
	if got.Bounds().Dy() != expectedH {
		t.Fatalf("expected height=%d, got %d", expectedH, got.Bounds().Dy())
	}
	diff := meanImageDiff(got, truth, 0)
	if diff > 0.01 {
		t.Fatalf("expected near-zero diff vs ground truth, got %.4f", diff)
	}
}

func TestStitchWithMovingScrollbar(t *testing.T) {
	const (
		w       = 640
		viewH   = 400
		scrollW = 16
	)
	shifts := []int{105, 140, 130, 115}
	totalScroll := 0
	for _, s := range shifts {
		totalScroll += s
	}
	expectedH := viewH + totalScroll
	page := makeSyntheticPage(w, expectedH)

	st := New(Options{ScrollbarMargin: 24})
	offset := 0

	f0 := cropViewport(page, offset, viewH)
	drawScrollbar(f0, scrollW, 0.0)
	if _, err := st.AddFrame(f0); err != nil {
		t.Fatalf("frame 0 error: %v", err)
	}

	for i, dy := range shifts {
		offset += dy
		f := cropViewport(page, offset, viewH)
		drawScrollbar(f, scrollW, float64(offset)/float64(totalScroll))
		res, err := st.AddFrame(f)
		if err != nil {
			t.Fatalf("frame %d error: %v", i+1, err)
		}
		if !res.Appended || res.ShiftY != dy {
			t.Fatalf("frame %d expected Appended=true ShiftY=%d, got %+v", i+1, dy, res)
		}
	}

	got := st.Result()
	if got.Bounds().Dy() != expectedH {
		t.Fatalf("expected height=%d, got %d", expectedH, got.Bounds().Dy())
	}
	// Verify interior pixels (excluding rightmost 16px scrollbar track) match ground truth exactly.
	diff := meanImageDiff(got, page, scrollW)
	if diff > 0.01 {
		t.Fatalf("expected near-zero interior diff vs ground truth, got %.4f", diff)
	}
}

func TestStitchWithBlinkingCursor(t *testing.T) {
	const (
		w     = 640
		viewH = 420
	)
	shifts := []int{125, 160, 110, 140}
	totalScroll := 0
	for _, s := range shifts {
		totalScroll += s
	}
	expectedH := viewH + totalScroll
	page := makeSyntheticPage(w, expectedH)

	st := New(Options{})
	offset := 0

	addWithCursor := func(idx, off int, cursorOn bool) AddResult {
		f := cropViewport(page, off, viewH)
		if cursorOn {
			// Draw a prominent 10x20 blinking block right in the middle of the overlap region.
			fillRect(f, w/2-5, viewH/2-10, w/2+5, viewH/2+10, color.RGBA{255, 0, 80, 255})
		}
		res, err := st.AddFrame(f)
		if err != nil {
			t.Fatalf("frame %d error: %v", idx, err)
		}
		return res
	}

	addWithCursor(0, offset, true)
	for i, dy := range shifts {
		offset += dy
		res := addWithCursor(i+1, offset, (i+1)%2 == 0)
		if !res.Appended || res.ShiftY != dy {
			t.Fatalf("frame %d expected exact ShiftY=%d despite blinking cursor, got %+v", i+1, dy, res)
		}
		if res.Confidence < 0.95 {
			t.Fatalf("frame %d expected high confidence with trimmed error, got %.3f", i+1, res.Confidence)
		}
	}

	got := st.Result()
	if got.Bounds().Dy() != expectedH {
		t.Fatalf("expected exact height=%d, got %d", expectedH, got.Bounds().Dy())
	}
}

func TestStitchEndOfPage(t *testing.T) {
	const (
		w     = 500
		viewH = 360
	)
	page := makeSyntheticPage(w, viewH+150)
	st := New(Options{})

	if _, err := st.AddFrame(cropViewport(page, 0, viewH)); err != nil {
		t.Fatalf("frame 0 error: %v", err)
	}
	res1, err := st.AddFrame(cropViewport(page, 150, viewH))
	if err != nil {
		t.Fatalf("frame 1 error: %v", err)
	}
	if !res1.Appended || res1.TotalHeight != viewH+150 {
		t.Fatalf("unexpected frame 1 result: %+v", res1)
	}

	bottomFrame := cropViewport(page, 150, viewH)
	var lastRes AddResult
	for i := 0; i < 3; i++ {
		res, err := st.AddFrame(bottomFrame)
		if err != nil {
			t.Fatalf("duplicate %d error: %v", i+1, err)
		}
		if res.Appended {
			t.Fatalf("duplicate %d should not append, got %+v", i+1, res)
		}
		if res.TotalHeight != viewH+150 {
			t.Fatalf("duplicate %d changed height to %d", i+1, res.TotalHeight)
		}
		lastRes = res
	}

	if !lastRes.AtEnd {
		t.Fatalf("expected AtEnd=true after 3 identical frames at bottom, got %+v", lastRes)
	}
	if st.CurrentHeight() != viewH+150 {
		t.Fatalf("expected final height=%d, got %d", viewH+150, st.CurrentHeight())
	}
	if st.FrameCount() != 2 {
		t.Fatalf("expected FrameCount=2 (duplicates excluded), got %d", st.FrameCount())
	}
}

func TestStitchMaxHeight(t *testing.T) {
	const (
		w         = 500
		viewH     = 300
		maxHeight = 520
	)
	page := makeSyntheticPage(w, 1200)
	st := New(Options{MaxHeight: maxHeight})

	if _, err := st.AddFrame(cropViewport(page, 0, viewH)); err != nil {
		t.Fatalf("frame 0 error: %v", err)
	}

	// Scroll +150 -> total 450 (under cap).
	res1, err := st.AddFrame(cropViewport(page, 150, viewH))
	if err != nil {
		t.Fatalf("frame 1 error: %v", err)
	}
	if !res1.Appended || res1.TotalHeight != 450 || res1.AtEnd {
		t.Fatalf("unexpected frame 1 result: %+v", res1)
	}

	// Scroll +150 -> would be 600, must clamp cleanly to 520 and set AtEnd=true.
	res2, err := st.AddFrame(cropViewport(page, 300, viewH))
	if err != nil {
		t.Fatalf("frame 2 error: %v", err)
	}
	if !res2.Appended || res2.TotalHeight != maxHeight || !res2.AtEnd {
		t.Fatalf("expected clamped append at MaxHeight=%d with AtEnd=true, got %+v", maxHeight, res2)
	}

	// Further frames after hitting MaxHeight must not append.
	res3, err := st.AddFrame(cropViewport(page, 450, viewH))
	if err != nil {
		t.Fatalf("frame 3 error: %v", err)
	}
	if res3.Appended || res3.TotalHeight != maxHeight || !res3.AtEnd {
		t.Fatalf("expected no append after MaxHeight reached, got %+v", res3)
	}

	got := st.Result()
	if got.Bounds().Dy() != maxHeight {
		t.Fatalf("expected Result height=%d, got %d", maxHeight, got.Bounds().Dy())
	}
	expected := cropViewport(page, 0, maxHeight)
	if diff := meanImageDiff(got, expected, 0); diff > 0.01 {
		t.Fatalf("expected clamped Result to match top %dpx of page, got diff=%.4f", maxHeight, diff)
	}
}

func TestStitchZeroOverlapJumpAndSubImage(t *testing.T) {
	const (
		w     = 520
		viewH = 340
	)
	page := makeSyntheticPage(w, 1200)
	st := New(Options{})

	// Feed SubImage frames with non-zero Rect.Min to verify bounds handling.
	f0 := page.SubImage(image.Rect(0, 0, w, viewH)).(*image.RGBA)
	if _, err := st.AddFrame(f0); err != nil {
		t.Fatalf("frame 0 error: %v", err)
	}

	// Jump by 500px (> viewH=340, zero overlap!).
	f1 := page.SubImage(image.Rect(0, 500, w, 500+viewH)).(*image.RGBA)
	res, err := st.AddFrame(f1)
	if err != nil {
		t.Fatalf("frame 1 error: %v", err)
	}
	if !res.Appended || res.TotalHeight != 2*viewH {
		t.Fatalf("expected graceful full-band append on zero-overlap jump, got %+v", res)
	}
	if res.Confidence > 0.5 {
		t.Fatalf("expected low confidence on zero-overlap jump, got %.3f", res.Confidence)
	}
}

func TestStitchBlankMarginNotConfusedWithSticky(t *testing.T) {
	const (
		w     = 560
		viewH = 380
	)
	// Create a page with solid white background and large white gaps that align at top/bottom.
	page := makeSyntheticPage(w, 900)
	white := color.RGBA{255, 255, 255, 255}
	// Make rows 0..35 and 140..175 solid white so Frame 0 (y=0) and Frame 1 (y=140) both have 35px solid white at top.
	fillRect(page, 0, 0, w, 35, white)
	fillRect(page, 0, 140, w, 175, white)
	// Make row 35 and row 175 share white background around text blocks.
	fillRect(page, 0, 35, w, 45, white)
	fillRect(page, 120, 36, 300, 44, color.RGBA{30, 30, 30, 255})
	fillRect(page, 0, 175, w, 185, white)
	fillRect(page, 200, 176, 400, 184, color.RGBA{30, 30, 30, 255})

	st := New(Options{})
	if _, err := st.AddFrame(cropViewport(page, 0, viewH)); err != nil {
		t.Fatalf("frame 0 error: %v", err)
	}
	res, err := st.AddFrame(cropViewport(page, 140, viewH))
	if err != nil {
		t.Fatalf("frame 1 error: %v", err)
	}
	if res.StickyTop != 0 {
		t.Fatalf("expected uniform blank top margin not treated as sticky header, got StickyTop=%d", res.StickyTop)
	}
	if !res.Appended || res.ShiftY != 140 {
		t.Fatalf("expected exact ShiftY=140, got %+v", res)
	}
}

func TestStitchSubThresholdAndReverseBounce(t *testing.T) {
	const (
		w     = 540
		viewH = 380
	)
	page := makeSyntheticPage(w, 900)
	st := New(Options{MinShift: 12})

	if _, err := st.AddFrame(cropViewport(page, 100, viewH)); err != nil {
		t.Fatalf("frame 0 error: %v", err)
	}

	// Tiny 4px forward nudge (< MinShift) should NOT falsely trigger a full-viewport append.
	resTiny, err := st.AddFrame(cropViewport(page, 104, viewH))
	if err != nil {
		t.Fatalf("tiny nudge error: %v", err)
	}
	if resTiny.Appended || resTiny.TotalHeight != viewH {
		t.Fatalf("expected tiny sub-MinShift nudge to be skipped without duplicating screen, got %+v", resTiny)
	}

	// Accidental upward bounce (-30px) should NOT append.
	resBounce, err := st.AddFrame(cropViewport(page, 70, viewH))
	if err != nil {
		t.Fatalf("bounce error: %v", err)
	}
	if resBounce.Appended || resBounce.TotalHeight != viewH {
		t.Fatalf("expected upward bounce to be skipped, got %+v", resBounce)
	}

	// Real downward scroll (+150px from original anchor 100 -> 250) should stitch cleanly!
	resReal, err := st.AddFrame(cropViewport(page, 250, viewH))
	if err != nil {
		t.Fatalf("real scroll error: %v", err)
	}
	if !resReal.Appended || resReal.ShiftY != 150 || resReal.TotalHeight != viewH+150 {
		t.Fatalf("expected ShiftY=150 TotalHeight=%d, got %+v", viewH+150, resReal)
	}
}

func BenchmarkAddFrame1080p(b *testing.B) {
	const (
		w     = 1280
		viewH = 800
	)
	page := makeSyntheticPage(w, viewH+200)
	f0 := cropViewport(page, 0, viewH)
	f1 := cropViewport(page, 180, viewH)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		st := New(Options{})
		_, _ = st.AddFrame(f0)
		_, _ = st.AddFrame(f1)
	}
}
