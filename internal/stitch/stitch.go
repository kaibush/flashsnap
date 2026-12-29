package stitch

import (
	"errors"
	"fmt"
	"image"
	"math"
	"sort"
	"sync"
)

const (
	defaultMaxHeight       = 30000
	defaultMinShift        = 12
	defaultMinOverlap      = 40
	defaultScrollbarMargin = 24

	sigBins              = 64
	staleMeanDiffThresh  = 1.2
	stickyRowDiffThresh  = 2.5
	noOverlapMADThresh   = 24.0
	noOverlapNCCThresh   = 0.72
	suspectMADThresh     = 6.0
	suspectNCCThresh     = 0.85
	smallShiftMADThresh  = 8.0
	smallShiftNCCThresh  = 0.85
	clampPixelDiff       = 40
	clampCoarseBinDiff   = 48
	flatEnergyThreshold  = 1.0
	flatPenaltyMax       = 8.0
	confidenceNormScale  = 40.0
	staleEndCount        = 2
	trimOutlierDivisor   = 25 // 4% outlier trimming
	coarseCandidateCount = 8
	coarseMinSpacing     = 3
)

// Options configures the scrolling screenshot stitcher.
type Options struct {
	MaxHeight       int
	MinShift        int
	MinOverlap      int
	ScrollbarMargin int
}

// AddResult describes the outcome of feeding a frame to Stitcher.AddFrame.
type AddResult struct {
	Appended     bool
	ShiftY       int
	TotalHeight  int
	AtEnd        bool
	Confidence   float64
	StickyTop    int
	StickyBottom int
}

// rowSig stores a compact 64-bin RGB + luma horizontal signature and texture energy for one row.
type rowSig struct {
	r      [sigBins]uint8
	g      [sigBins]uint8
	b      [sigBins]uint8
	y      [sigBins]uint8
	energy float64
}

// Stitcher incrementally stitches overlapping vertical viewport frames into a single tall image.
type Stitcher struct {
	mu   sync.Mutex
	opts Options

	width  int
	height int

	firstFrame *image.RGBA
	headerImg  *image.RGBA
	footerImg  *image.RGBA
	prev       *image.RGBA
	prevSig    []rowSig

	strips       []*image.RGBA
	baseHeight   int // Portion of firstFrame included (header + initial body, excluding initial footer)
	stripsHeight int
	prevCutoffY  int // Exclusive Y in prev already emitted to the stitched body

	stickyTop    int
	stickyBottom int
	hasMoved     bool
	staleCount   int
	reachedMax   bool
	frameCount   int
}

// New creates a new Stitcher with sensible defaults for any unset (<= 0) option fields.
func New(opts Options) *Stitcher {
	if opts.MaxHeight <= 0 {
		opts.MaxHeight = defaultMaxHeight
	}
	if opts.MinShift <= 0 {
		opts.MinShift = defaultMinShift
	}
	if opts.MinOverlap <= 0 {
		opts.MinOverlap = defaultMinOverlap
	}
	if opts.ScrollbarMargin <= 0 {
		opts.ScrollbarMargin = defaultScrollbarMargin
	}
	return &Stitcher{
		opts: opts,
	}
}

// FrameCount returns the number of frames incorporated into the stitched output.
func (s *Stitcher) FrameCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.frameCount
}

// CurrentHeight returns the current total height in pixels of the assembled image.
func (s *Stitcher) CurrentHeight() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.currentHeightLocked()
}

func (s *Stitcher) currentHeightLocked() int {
	if s.frameCount == 0 {
		return 0
	}
	return s.baseHeight + s.stripsHeight + s.stickyBottom
}

// AddFrame processes the next viewport capture frame and appends any newly revealed scroll strip.
func (s *Stitcher) AddFrame(img *image.RGBA) (AddResult, error) {
	if img == nil {
		return AddResult{}, errors.New("stitch: nil frame")
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return AddResult{}, fmt.Errorf("stitch: invalid frame dimensions %dx%d", w, h)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// Frame 0 initialization.
	if s.frameCount == 0 {
		s.width = w
		s.height = h
		s.firstFrame = cloneRGBA(img)
		s.prev = s.firstFrame
		x0, x1 := s.horizontalBand(w)
		s.prevSig = computeRowSignatures(s.prev, x0, x1)
		s.baseHeight = h
		s.prevCutoffY = h
		s.frameCount = 1

		atEnd := false
		if h >= s.opts.MaxHeight {
			s.baseHeight = s.opts.MaxHeight
			s.reachedMax = true
			atEnd = true
		}
		return AddResult{
			Appended:    true,
			ShiftY:      0,
			TotalHeight: s.currentHeightLocked(),
			AtEnd:       atEnd,
			Confidence:  1.0,
		}, nil
	}

	if w != s.width || h != s.height {
		return AddResult{}, fmt.Errorf("stitch: frame size %dx%d does not match initial %dx%d", w, h, s.width, s.height)
	}

	if s.reachedMax {
		return AddResult{
			Appended:     false,
			ShiftY:       0,
			TotalHeight:  s.currentHeightLocked(),
			AtEnd:        true,
			Confidence:   1.0,
			StickyTop:    s.stickyTop,
			StickyBottom: s.stickyBottom,
		}, nil
	}

	x0, x1 := s.horizontalBand(w)

	// Step 1: Check whether curr is practically identical to prev across the interior content band.
	checkTop := s.stickyTop
	checkBot := h - s.stickyBottom
	if checkBot <= checkTop {
		checkTop = 0
		checkBot = h
	}
	if meanInteriorDiff(s.prev, img, x0, x1, checkTop, checkBot) < staleMeanDiffThresh {
		s.staleCount++
		return AddResult{
			Appended:     false,
			ShiftY:       0,
			TotalHeight:  s.currentHeightLocked(),
			AtEnd:        s.staleCount >= staleEndCount,
			Confidence:   1.0,
			StickyTop:    s.stickyTop,
			StickyBottom: s.stickyBottom,
		}, nil
	}

	// Normalize curr to 0-origin RGBA copy so caller can safely reuse capture buffers.
	curr := cloneRGBA(img)

	// Step 2: Detect sticky header and sticky footer bands.
	rawTop, rawBottom := detectStickyBands(s.prev, curr, x0, x1)

	var newStickyTop, newStickyBottom int
	if !s.hasMoved {
		newStickyTop = rawTop
		newStickyBottom = rawBottom
	} else {
		newStickyTop = minInt(s.stickyTop, rawTop)
		newStickyBottom = minInt(s.stickyBottom, rawBottom)
	}
	matchTop := rawTop
	matchBottom := rawBottom
	contentH := h - matchTop - matchBottom

	// Step 3: Two-phase coarse-to-fine vertical overlap search in [matchTop : h - matchBottom].
	currSig := computeRowSignatures(curr, x0, x1)

	minOverlap := s.opts.MinOverlap
	if minOverlap > contentH/2 {
		minOverlap = contentH / 2
	}
	if minOverlap < 1 {
		minOverlap = 1
	}
	minDy := s.opts.MinShift
	maxDy := contentH - minOverlap

	bestDy := contentH
	bestTrimmedMAD := 255.0
	bestNCC := 0.0
	jumped := false

	if maxDy >= minDy {
		candidates := coarseSearch(s.prevSig, currSig, matchTop, contentH, minDy, maxDy)
		bestDy, bestTrimmedMAD = fineSearch(s.prev, curr, s.prevSig, currSig, x0, x1, matchTop, contentH, minDy, maxDy, candidates)
		bestNCC = overlapNCC(s.prev, curr, x0, x1, matchTop, bestDy, contentH-bestDy, bestTrimmedMAD)

		// If the best downward match in [MinShift, maxDy] is weak or suspicious, first check
		// whether this frame is actually a tiny sub-MinShift nudge or upward bounce.
		if bestTrimmedMAD > suspectMADThresh || bestNCC < suspectNCCThresh {
			if smallMAD, smallNCC, ok := checkSmallOrReverseShift(s.prev, curr, s.prevSig, currSig, x0, x1, matchTop, contentH, minDy); ok {
				if smallMAD < bestTrimmedMAD && smallNCC > bestNCC {
					return AddResult{
						Appended:     false,
						ShiftY:       0,
						TotalHeight:  s.currentHeightLocked(),
						AtEnd:        false,
						Confidence:   confidenceFromMatch(smallMAD, smallNCC),
						StickyTop:    s.stickyTop,
						StickyBottom: s.stickyBottom,
					}, nil
				}
			}
		}

		if bestTrimmedMAD > noOverlapMADThresh || bestNCC < noOverlapNCCThresh {
			jumped = true
			bestDy = contentH
		}
	} else {
		jumped = true
		bestDy = contentH
	}

	conf := confidenceFromMatch(bestTrimmedMAD, bestNCC)
	if jumped && conf > 0.45 {
		conf = 0.45
	}
	s.staleCount = 0

	// Step 4: Commit sticky header/footer tracking and compute newly revealed strip.
	if !s.hasMoved {
		s.hasMoved = true
		s.stickyTop = newStickyTop
		s.stickyBottom = newStickyBottom
		s.baseHeight = h - s.stickyBottom
		s.prevCutoffY = h - s.stickyBottom
	} else {
		s.stickyTop = newStickyTop
		s.stickyBottom = newStickyBottom
	}

	if s.stickyTop > 0 {
		s.headerImg = cloneSubRGBA(s.firstFrame, 0, s.stickyTop)
	} else {
		s.headerImg = nil
	}

	var stripStart, stripEnd int
	if jumped {
		stripStart = matchTop
		stripEnd = h - s.stickyBottom
	} else {
		stripStart = s.prevCutoffY - bestDy
		stripEnd = h - s.stickyBottom
		if stripStart < 0 {
			stripStart = 0
		}
		if stripStart > stripEnd {
			stripStart = stripEnd
		}
	}

	stripH := stripEnd - stripStart
	maxAllowedStrip := s.opts.MaxHeight - (s.baseHeight + s.stripsHeight + s.stickyBottom)
	atEnd := false

	if maxAllowedStrip <= 0 {
		s.reachedMax = true
		return AddResult{
			Appended:     false,
			ShiftY:       0,
			TotalHeight:  s.currentHeightLocked(),
			AtEnd:        true,
			Confidence:   conf,
			StickyTop:    s.stickyTop,
			StickyBottom: s.stickyBottom,
		}, nil
	}

	if stripH >= maxAllowedStrip {
		stripH = maxAllowedStrip
		stripEnd = stripStart + stripH
		atEnd = true
		s.reachedMax = true
	}

	if stripH > 0 {
		s.strips = append(s.strips, cloneSubRGBA(curr, stripStart, stripEnd))
		s.stripsHeight += stripH
	}

	if s.stickyBottom > 0 {
		s.footerImg = cloneSubRGBA(curr, h-s.stickyBottom, h)
	} else {
		s.footerImg = nil
	}

	s.prev = curr
	s.prevSig = currSig
	s.prevCutoffY = h - s.stickyBottom
	s.frameCount++

	return AddResult{
		Appended:     stripH > 0,
		ShiftY:       bestDy,
		TotalHeight:  s.currentHeightLocked(),
		AtEnd:        atEnd,
		Confidence:   conf,
		StickyTop:    s.stickyTop,
		StickyBottom: s.stickyBottom,
	}, nil
}

// Result assembles the sticky header (from frame 0), all stitched body strips,
// and the sticky footer (from the latest frame) into a single clean RGBA image.
func (s *Stitcher) Result() *image.RGBA {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.frameCount == 0 || s.firstFrame == nil {
		return nil
	}

	totalH := s.currentHeightLocked()
	if totalH <= 0 {
		return nil
	}

	out := image.NewRGBA(image.Rect(0, 0, s.width, totalH))
	y := 0

	// 1. Sticky top header from first frame (frozen).
	if s.stickyTop > 0 && s.headerImg != nil {
		h := minInt(s.stickyTop, totalH-y)
		copyRows(out, y, s.headerImg, 0, h)
		y += h
	}

	// 2. Initial scrolling body from first frame.
	bodyStart := s.stickyTop
	if bodyStart > s.baseHeight {
		bodyStart = s.baseHeight
	}
	initBodyH := s.baseHeight - bodyStart
	if initBodyH > 0 && y < totalH {
		h := minInt(initBodyH, totalH-y)
		copyRows(out, y, s.firstFrame, bodyStart, h)
		y += h
	}

	// 3. Appended body strips.
	for _, strip := range s.strips {
		if y >= totalH {
			break
		}
		sh := strip.Bounds().Dy()
		h := minInt(sh, totalH-y)
		copyRows(out, y, strip, 0, h)
		y += h
	}

	// 4. Sticky bottom footer from latest frame.
	if s.stickyBottom > 0 && s.footerImg != nil && y < totalH {
		fh := s.footerImg.Bounds().Dy()
		h := minInt(fh, totalH-y)
		copyRows(out, y, s.footerImg, 0, h)
	}

	return out
}

func (s *Stitcher) horizontalBand(w int) (int, int) {
	marginLeft := 0
	if w > 64 {
		marginLeft = 2
	}
	rightMargin := s.opts.ScrollbarMargin
	if rightMargin > w/3 {
		rightMargin = w / 3
	}
	x0 := marginLeft
	x1 := w - rightMargin
	if x1 <= x0 {
		return 0, w
	}
	return x0, x1
}

// meanInteriorDiff computes the mean per-channel RGB absolute difference between prev (0-origin)
// and curr (arbitrary bounds origin; Pix[0] always corresponds to curr.Rect.Min) over [x0, x1) x [y0, y1).
func meanInteriorDiff(prev, curr *image.RGBA, x0, x1, y0, y1 int) float64 {
	stepX := 2
	if x1-x0 <= 128 {
		stepX = 1
	}

	var sum int64
	var count int64
	pPix := prev.Pix
	cPix := curr.Pix
	pStride := prev.Stride
	cStride := curr.Stride

	for y := y0; y < y1; y++ {
		pRow := y * pStride
		cRow := y * cStride
		for x := x0; x < x1; x += stepX {
			po := pRow + x*4
			co := cRow + x*4
			dr := absDiffU8(pPix[po], cPix[co])
			dg := absDiffU8(pPix[po+1], cPix[co+1])
			db := absDiffU8(pPix[po+2], cPix[co+2])
			sum += int64(dr + dg + db)
			count++
		}
	}
	if count == 0 {
		return 0
	}
	return float64(sum) / float64(count*3)
}

func rowMeanDiff(a, b *image.RGBA, y, x0, x1 int) float64 {
	stepX := 2
	if x1-x0 <= 128 {
		stepX = 1
	}
	aRow := y * a.Stride
	bRow := y * b.Stride
	aPix := a.Pix
	bPix := b.Pix

	var sum int
	var count int
	for x := x0; x < x1; x += stepX {
		ao := aRow + x*4
		bo := bRow + x*4
		sum += absDiffU8(aPix[ao], bPix[bo]) + absDiffU8(aPix[ao+1], bPix[bo+1]) + absDiffU8(aPix[ao+2], bPix[bo+2])
		count++
	}
	if count == 0 {
		return 0
	}
	return float64(sum) / float64(count*3)
}

func detectStickyBands(prev, curr *image.RGBA, x0, x1 int) (int, int) {
	h := curr.Bounds().Dy()
	maxTop := h * 45 / 100
	maxBot := h * 35 / 100

	rawTop := 0
	for y := 0; y < maxTop; y++ {
		if rowMeanDiff(prev, curr, y, x0, x1) <= stickyRowDiffThresh {
			rawTop++
		} else {
			break
		}
	}

	rawBot := 0
	for i := 0; i < maxBot; i++ {
		y := h - 1 - i
		if rowMeanDiff(prev, curr, y, x0, x1) <= stickyRowDiffThresh {
			rawBot++
		} else {
			break
		}
	}

	// Smart blank/uniform margin handling for top band.
	if rawTop > 0 && rawTop < h {
		adjY := rawTop
		if uniform, bandColor := isUniformBand(curr, 0, rawTop, x0, x1); uniform {
			if rowSharesBackgroundColor(curr, adjY, x0, x1, bandColor) {
				rawTop = 0
			}
		} else if adjBg, ok := estimateRowBg(curr, adjY, x0, x1); ok {
			edgeColor := sampleEdgeColor(curr, 0, minInt(2, rawTop-1), x0, x1)
			if rgbDist(edgeColor, adjBg) > 12 {
				for rawTop > 0 && rowIsUniformColor(curr, rawTop-1, x0, x1, adjBg) {
					rawTop--
				}
			}
		}
	}

	// Smart blank/uniform margin handling for bottom band.
	if rawBot > 0 && rawBot < h {
		adjY := h - rawBot - 1
		if uniform, bandColor := isUniformBand(curr, h-rawBot, h, x0, x1); uniform {
			if rowSharesBackgroundColor(curr, adjY, x0, x1, bandColor) {
				rawBot = 0
			}
		} else if adjBg, ok := estimateRowBg(curr, adjY, x0, x1); ok {
			edgeColor := sampleEdgeColor(curr, maxInt(h-rawBot, h-3), h-1, x0, x1)
			if rgbDist(edgeColor, adjBg) > 12 {
				for rawBot > 0 && rowIsUniformColor(curr, h-rawBot, x0, x1, adjBg) {
					rawBot--
				}
			}
		}
	}

	// Cap stickyTop + stickyBottom so contentH >= max(64, h/3).
	minContentH := maxInt(64, h/3)
	if minContentH > h {
		minContentH = h
	}
	if h-rawTop-rawBot < minContentH {
		maxSticky := h - minContentH
		total := rawTop + rawBot
		if maxSticky <= 0 || total == 0 {
			rawTop, rawBot = 0, 0
		} else {
			newTop := rawTop * maxSticky / total
			newBot := maxSticky - newTop
			if newBot > rawBot {
				newBot = rawBot
				newTop = maxSticky - newBot
			}
			rawTop, rawBot = newTop, newBot
		}
	}

	return rawTop, rawBot
}

func isUniformBand(img *image.RGBA, y0, y1, x0, x1 int) (bool, [3]uint8) {
	if y1 <= y0 || x1 <= x0 {
		return true, [3]uint8{}
	}
	o0 := y0*img.Stride + x0*4
	ref := [3]uint8{img.Pix[o0], img.Pix[o0+1], img.Pix[o0+2]}
	stepX := maxInt(1, (x1-x0)/64)
	stepY := maxInt(1, (y1-y0)/32)
	for y := y0; y < y1; y += stepY {
		row := y * img.Stride
		for x := x0; x < x1; x += stepX {
			o := row + x*4
			if absDiffU8(img.Pix[o], ref[0]) > 4 ||
				absDiffU8(img.Pix[o+1], ref[1]) > 4 ||
				absDiffU8(img.Pix[o+2], ref[2]) > 4 {
				return false, ref
			}
		}
	}
	return true, ref
}

func rowIsUniformColor(img *image.RGBA, y, x0, x1 int, ref [3]uint8) bool {
	row := y * img.Stride
	stepX := maxInt(1, (x1-x0)/64)
	for x := x0; x < x1; x += stepX {
		o := row + x*4
		if absDiffU8(img.Pix[o], ref[0]) > 5 ||
			absDiffU8(img.Pix[o+1], ref[1]) > 5 ||
			absDiffU8(img.Pix[o+2], ref[2]) > 5 {
			return false
		}
	}
	return true
}

func rowSharesBackgroundColor(img *image.RGBA, y, x0, x1 int, ref [3]uint8) bool {
	row := y * img.Stride
	stepX := maxInt(1, (x1-x0)/64)
	matches := 0
	total := 0
	for x := x0; x < x1; x += stepX {
		o := row + x*4
		if absDiffU8(img.Pix[o], ref[0]) <= 6 &&
			absDiffU8(img.Pix[o+1], ref[1]) <= 6 &&
			absDiffU8(img.Pix[o+2], ref[2]) <= 6 {
			matches++
		}
		total++
	}
	if total == 0 {
		return false
	}
	return matches*4 >= total // >= 25% of pixels on the adjacent row share this background color
}

func estimateRowBg(img *image.RGBA, y, x0, x1 int) ([3]uint8, bool) {
	// Sample 32 points across the row and find the most frequent quantized color bucket.
	type bucket struct {
		r, g, b int
		count   int
	}
	var buckets [32]bucket
	nBuckets := 0
	total := 0
	row := y * img.Stride
	stepX := maxInt(1, (x1-x0)/32)
	for x := x0; x < x1; x += stepX {
		o := row + x*4
		r, g, b := int(img.Pix[o]), int(img.Pix[o+1]), int(img.Pix[o+2])
		total++
		matched := false
		for i := 0; i < nBuckets; i++ {
			avgR := buckets[i].r / buckets[i].count
			avgG := buckets[i].g / buckets[i].count
			avgB := buckets[i].b / buckets[i].count
			if absInt(r-avgR) <= 8 && absInt(g-avgG) <= 8 && absInt(b-avgB) <= 8 {
				buckets[i].r += r
				buckets[i].g += g
				buckets[i].b += b
				buckets[i].count++
				matched = true
				break
			}
		}
		if !matched && nBuckets < len(buckets) {
			buckets[nBuckets] = bucket{r: r, g: g, b: b, count: 1}
			nBuckets++
		}
	}
	bestIdx := -1
	bestCount := 0
	for i := 0; i < nBuckets; i++ {
		if buckets[i].count > bestCount {
			bestCount = buckets[i].count
			bestIdx = i
		}
	}
	if bestIdx < 0 || total == 0 || bestCount*3 < total {
		return [3]uint8{}, false
	}
	bk := buckets[bestIdx]
	return [3]uint8{uint8(bk.r / bk.count), uint8(bk.g / bk.count), uint8(bk.b / bk.count)}, true
}

func sampleEdgeColor(img *image.RGBA, y0, y1, x0, x1 int) [3]uint8 {
	if c, ok := estimateRowBg(img, y0, x0, x1); ok {
		return c
	}
	o := y1*img.Stride + x0*4
	return [3]uint8{img.Pix[o], img.Pix[o+1], img.Pix[o+2]}
}

func rgbDist(a, b [3]uint8) int {
	return (absDiffU8(a[0], b[0]) + absDiffU8(a[1], b[1]) + absDiffU8(a[2], b[2])) / 3
}

// computeRowSignatures builds a 64-bin RGB + luma horizontal signature and texture energy for every row.
func computeRowSignatures(img *image.RGBA, x0, x1 int) []rowSig {
	h := img.Bounds().Dy()
	sigs := make([]rowSig, h)
	span := x1 - x0
	if span <= 0 {
		return sigs
	}

	pix := img.Pix
	stride := img.Stride

	// Precompute bin start/end X coordinates.
	var binStart, binEnd [sigBins]int
	for b := 0; b < sigBins; b++ {
		bs := x0 + b*span/sigBins
		be := x0 + (b+1)*span/sigBins
		if be <= bs {
			be = bs + 1
			if be > x1 {
				be = x1
				bs = x1 - 1
			}
		}
		binStart[b] = bs
		binEnd[b] = be
	}

	for y := 0; y < h; y++ {
		row := y * stride
		sig := &sigs[y]
		for b := 0; b < sigBins; b++ {
			bs := binStart[b]
			be := binEnd[b]
			step := 1
			if be-bs > 8 {
				step = (be - bs) / 4
			}
			var sr, sg, sb, cnt int
			for x := bs; x < be; x += step {
				o := row + x*4
				sr += int(pix[o])
				sg += int(pix[o+1])
				sb += int(pix[o+2])
				cnt++
			}
			if cnt > 0 {
				r := sr / cnt
				g := sg / cnt
				bl := sb / cnt
				luma := (77*r + 150*g + 29*bl) >> 8
				sig.r[b] = uint8(r)
				sig.g[b] = uint8(g)
				sig.b[b] = uint8(bl)
				sig.y[b] = uint8(luma)
			}
		}

		// Horizontal texture energy: mean adjacent-bin difference.
		var hEnergy int
		for b := 1; b < sigBins; b++ {
			hEnergy += absDiffU8(sig.r[b], sig.r[b-1]) +
				absDiffU8(sig.g[b], sig.g[b-1]) +
				absDiffU8(sig.b[b], sig.b[b-1]) +
				absDiffU8(sig.y[b], sig.y[b-1])
		}
		sig.energy = float64(hEnergy) / float64((sigBins-1)*4)
	}

	// Add vertical texture energy (detects horizontal bars and gentle vertical gradients).
	for y := 0; y < h; y++ {
		refY := y - 4
		if refY < 0 {
			refY = y + 4
		}
		if refY < 0 || refY >= h {
			continue
		}
		cur := &sigs[y]
		ref := &sigs[refY]
		var vEnergy int
		for b := 0; b < sigBins; b += 2 {
			vEnergy += absDiffU8(cur.r[b], ref.r[b]) +
				absDiffU8(cur.g[b], ref.g[b]) +
				absDiffU8(cur.b[b], ref.b[b]) +
				absDiffU8(cur.y[b], ref.y[b])
		}
		cur.energy += float64(vEnergy) / float64((sigBins/2)*4)
	}

	return sigs
}

type coarseCandidate struct {
	dy    int
	score float64
	mad   float64
}

func coarseSearch(prevSig, currSig []rowSig, topY, contentH, minDy, maxDy int) []int {
	rowStep := 2
	if contentH < 120 {
		rowStep = 1
	}

	// Build prefix sums of row energy for O(1) overlap energy lookup.
	prevEnergyPref := make([]float64, contentH+1)
	currEnergyPref := make([]float64, contentH+1)
	for k := 0; k < contentH; k++ {
		prevEnergyPref[k+1] = prevEnergyPref[k] + prevSig[topY+k].energy
		currEnergyPref[k+1] = currEnergyPref[k] + currSig[topY+k].energy
	}

	all := make([]coarseCandidate, 0, maxDy-minDy+1)

	for dy := minDy; dy <= maxDy; dy++ {
		ov := contentH - dy
		var totalDiff int
		var rowsChecked int

		for k := 0; k < ov; k += rowStep {
			ps := &prevSig[topY+dy+k]
			cs := &currSig[topY+k]
			rowDiff := 0
			for b := 0; b < sigBins; b++ {
				d := (absDiffU8(ps.r[b], cs.r[b]) +
					absDiffU8(ps.g[b], cs.g[b]) +
					absDiffU8(ps.b[b], cs.b[b]) +
					absDiffU8(ps.y[b], cs.y[b])) >> 2
				if d > clampCoarseBinDiff {
					d = clampCoarseBinDiff
				}
				rowDiff += d
			}
			totalDiff += rowDiff
			rowsChecked++
		}

		mad := float64(totalDiff) / float64(rowsChecked*sigBins)
		pE := prevEnergyPref[dy+ov] - prevEnergyPref[dy]
		cE := currEnergyPref[ov]
		meanEnergy := (pE + cE) / float64(2*ov)

		score := mad + flatRegionPenalty(meanEnergy)
		all = append(all, coarseCandidate{dy: dy, score: score, mad: mad})
	}

	sort.Slice(all, func(i, j int) bool {
		if all[i].score != all[j].score {
			return all[i].score < all[j].score
		}
		return all[i].dy < all[j].dy
	})

	selected := make([]int, 0, coarseCandidateCount)
	for _, c := range all {
		tooClose := false
		for _, prevDy := range selected {
			if absInt(c.dy-prevDy) < coarseMinSpacing {
				tooClose = true
				break
			}
		}
		if !tooClose {
			selected = append(selected, c.dy)
			if len(selected) >= coarseCandidateCount {
				break
			}
		}
	}

	// Ensure we always have at least the top raw candidate even if spacing filtered.
	if len(selected) == 0 && len(all) > 0 {
		selected = append(selected, all[0].dy)
	}
	return selected
}

func fineSearch(
	prev, curr *image.RGBA,
	prevSig, currSig []rowSig,
	x0, x1, topY, contentH, minDy, maxDy int,
	candidates []int,
) (int, float64) {
	// Precompute energy prefix sums for flat-region disambiguation.
	prevEnergyPref := make([]float64, contentH+1)
	currEnergyPref := make([]float64, contentH+1)
	for k := 0; k < contentH; k++ {
		prevEnergyPref[k+1] = prevEnergyPref[k] + prevSig[topY+k].energy
		currEnergyPref[k+1] = currEnergyPref[k] + currSig[topY+k].energy
	}

	type fineEval struct {
		dy         int
		rank       float64
		trimmedMAD float64
	}
	evals := make([]fineEval, 0, len(candidates))

	seen := make(map[int]struct{}, len(candidates)*3)
	bestDy := minDy
	bestTrimmedMAD := 255.0
	bestRank := math.MaxFloat64

	evalCandidate := func(dy, rowStep int) (fineEval, bool) {
		if dy < minDy || dy > maxDy {
			return fineEval{}, false
		}
		ov := contentH - dy
		trimmedMAD, clampedMAD := fineOverlapErrorStep(prev, curr, x0, x1, topY, dy, ov, rowStep)
		meanEnergy := ((prevEnergyPref[dy+ov] - prevEnergyPref[dy]) + currEnergyPref[ov]) / float64(2*ov)
		rank := trimmedMAD + 0.25*clampedMAD + flatRegionPenalty(meanEnergy)
		return fineEval{dy: dy, rank: rank, trimmedMAD: trimmedMAD}, true
	}

	// Stage 1: Screen the top coarse candidates (step 2 rows when overlap is tall).
	screenStep := 1
	if contentH > 320 {
		screenStep = 2
	}
	for _, c := range candidates {
		if ev, ok := evalCandidate(c, screenStep); ok {
			evals = append(evals, ev)
		}
	}
	sort.Slice(evals, func(i, j int) bool {
		return evals[i].rank < evals[j].rank
	})

	// Stage 2: Full-row precision pass on the top 3 centers and their ±1 neighbors.
	refineLimit := minInt(3, len(evals))
	for i := 0; i < refineLimit; i++ {
		center := evals[i].dy
		for delta := -1; delta <= 1; delta++ {
			cand := center + delta
			if _, ok := seen[cand]; ok {
				continue
			}
			seen[cand] = struct{}{}
			if ev, ok := evalCandidate(cand, 1); ok {
				if ev.rank < bestRank {
					bestRank = ev.rank
					bestDy = ev.dy
					bestTrimmedMAD = ev.trimmedMAD
				}
			}
		}
	}

	return bestDy, bestTrimmedMAD
}

func checkSmallOrReverseShift(
	prev, curr *image.RGBA,
	prevSig, currSig []rowSig,
	x0, x1, topY, contentH, minDy int,
) (float64, float64, bool) {
	if contentH <= 16 {
		return 255.0, 0, false
	}
	bestMAD := 255.0
	bestDy := 0
	bestRev := false

	// Check tiny forward nudges: dy in [1, minDy-1].
	for dy := 1; dy < minDy && contentH-dy >= 16; dy++ {
		trimmedMAD, _ := fineOverlapError(prev, curr, x0, x1, topY, dy, contentH-dy)
		if trimmedMAD < bestMAD {
			bestMAD = trimmedMAD
			bestDy = dy
			bestRev = false
		}
	}

	// Check upward bounce / accidental reverse scroll (dy < 0) via coarse reverse scan + fine check.
	maxRev := contentH / 2
	if maxRev > 1 && bestMAD >= smallShiftMADThresh {
		revCandidates := coarseSearch(currSig, prevSig, topY, contentH, 1, maxRev)
		for _, rdy := range revCandidates {
			for delta := -1; delta <= 1; delta++ {
				cand := rdy + delta
				if cand < 1 || cand > maxRev || contentH-cand < 16 {
					continue
				}
				trimmedMAD, _ := fineOverlapError(curr, prev, x0, x1, topY, cand, contentH-cand)
				if trimmedMAD < bestMAD {
					bestMAD = trimmedMAD
					bestDy = cand
					bestRev = true
				}
			}
		}
	}

	if bestDy > 0 && bestMAD < smallShiftMADThresh {
		var ncc float64
		if bestRev {
			ncc = overlapNCC(curr, prev, x0, x1, topY, bestDy, contentH-bestDy, bestMAD)
		} else {
			ncc = overlapNCC(prev, curr, x0, x1, topY, bestDy, contentH-bestDy, bestMAD)
		}
		if ncc >= smallShiftNCCThresh {
			return bestMAD, ncc, true
		}
	}
	return bestMAD, 0, false
}

// overlapNCC computes the RGB normalized cross-correlation ([-1, 1]) over the overlap band
// at shift dy, robustly verifying that foreground/textured structure truly aligns rather than
// matching sparse backgrounds at a periodic line spacing.
func overlapNCC(prev, curr *image.RGBA, x0, x1, topY, dy, ov int, trimmedMAD float64) float64 {
	if ov <= 0 || x1 <= x0 {
		return 0
	}
	stepX := 2
	if x1-x0 <= 128 {
		stepX = 1
	}

	pPix := prev.Pix
	cPix := curr.Pix
	pStride := prev.Stride
	cStride := curr.Stride

	// Single-pass RGB variance & covariance using float64 sums (exact enough for 0..255 inputs).
	// Ignore extreme localized outlier pixels (e.g. blinking cursor) only when trimmedMAD is very low.
	skipOutlierThresh := 256
	if trimmedMAD < 4.0 {
		skipOutlierThresh = 64
	}

	var sumP, sumC, sumPP, sumCC, sumPC float64
	var n float64

	for k := 0; k < ov; k++ {
		pRow := (topY + dy + k) * pStride
		cRow := (topY + k) * cStride
		for x := x0; x < x1; x += stepX {
			po := pRow + x*4
			co := cRow + x*4
			pr, pg, pb := int(pPix[po]), int(pPix[po+1]), int(pPix[po+2])
			cr, cg, cb := int(cPix[co]), int(cPix[co+1]), int(cPix[co+2])
			if skipOutlierThresh < 256 {
				d := (absInt(pr-cr) + absInt(pg-cg) + absInt(pb-cb)) / 3
				if d > skipOutlierThresh {
					continue
				}
			}
			// Accumulate across all 3 channels so color mismatches (same luma, different hue) lower NCC.
			fpr, fpg, fpb := float64(pr), float64(pg), float64(pb)
			fcr, fcg, fcb := float64(cr), float64(cg), float64(cb)
			sumP += fpr + fpg + fpb
			sumC += fcr + fcg + fcb
			sumPP += fpr*fpr + fpg*fpg + fpb*fpb
			sumCC += fcr*fcr + fcg*fcg + fcb*fcb
			sumPC += fpr*fcr + fpg*fcg + fpb*fcb
			n += 3
		}
	}

	if n < 3 {
		return 0
	}
	meanP := sumP / n
	meanC := sumC / n
	varP := sumPP/n - meanP*meanP
	varC := sumCC/n - meanC*meanC
	if varP < 4.0 && varC < 4.0 {
		// Flat low-contrast band: rely on trimmedMAD.
		if trimmedMAD <= 4.0 {
			return 1.0
		}
		return 0.5
	}
	if varP <= 0 || varC <= 0 {
		return 0
	}
	cov := sumPC/n - meanP*meanC
	ncc := cov / math.Sqrt(varP*varC)
	if ncc > 1.0 {
		ncc = 1.0
	}
	if ncc < -1.0 {
		ncc = -1.0
	}
	return ncc
}

func fineOverlapError(prev, curr *image.RGBA, x0, x1, topY, dy, ov int) (trimmedMAD, clampedMAD float64) {
	return fineOverlapErrorStep(prev, curr, x0, x1, topY, dy, ov, 1)
}

// fineOverlapErrorStep evaluates full-resolution RGB pixels across sampled columns (every 2px)
// over the overlap band using a 256-bin histogram to compute both 4%-trimmed MAD (ignoring
// blinking cursors / tiny animated regions) and clamped-at-40 MAD in O(N) time.
func fineOverlapErrorStep(prev, curr *image.RGBA, x0, x1, topY, dy, ov, rowStep int) (trimmedMAD, clampedMAD float64) {
	if rowStep < 1 {
		rowStep = 1
	}
	stepX := 2
	if x1-x0 <= 128 {
		stepX = 1
	}
	stepBytes := stepX * 4
	startByte := x0 * 4
	endByte := x1 * 4

	var hist [256]int
	pPix := prev.Pix
	cPix := curr.Pix
	pStride := prev.Stride
	cStride := curr.Stride

	totalPixels := 0
	for k := 0; k < ov; k += rowStep {
		pRow := (topY + dy + k) * pStride
		cRow := (topY + k) * cStride
		pLine := pPix[pRow : pRow+endByte]
		cLine := cPix[cRow : cRow+endByte]
		for off := startByte; off+2 < endByte; off += stepBytes {
			d := (absDiffU8(pLine[off], cLine[off]) +
				absDiffU8(pLine[off+1], cLine[off+1]) +
				absDiffU8(pLine[off+2], cLine[off+2])) / 3
			hist[d]++
			totalPixels++
		}
	}

	if totalPixels == 0 {
		return 255.0, 255.0
	}

	// Clamped-at-40 MAD.
	clampedSum := 0
	for v := 0; v < 256; v++ {
		c := hist[v]
		if c == 0 {
			continue
		}
		cv := v
		if cv > clampPixelDiff {
			cv = clampPixelDiff
		}
		clampedSum += c * cv
	}
	clampedMAD = float64(clampedSum) / float64(totalPixels)

	// 4%-trimmed unclamped MAD (discard worst 4% outlier pixels).
	drop := totalPixels / trimOutlierDivisor
	keptPixels := totalPixels - drop
	if keptPixels <= 0 {
		return clampedMAD, clampedMAD
	}
	trimmedSum := 0
	for v := 255; v >= 0; v-- {
		c := hist[v]
		if c == 0 {
			continue
		}
		if drop > 0 {
			if c <= drop {
				drop -= c
				continue
			}
			c -= drop
			drop = 0
		}
		trimmedSum += c * v
	}
	trimmedMAD = float64(trimmedSum) / float64(keptPixels)
	return trimmedMAD, clampedMAD
}

func flatRegionPenalty(meanEnergy float64) float64 {
	if meanEnergy >= flatEnergyThreshold {
		return 0
	}
	if meanEnergy < 0 {
		meanEnergy = 0
	}
	return (1.0 - meanEnergy/flatEnergyThreshold) * flatPenaltyMax
}

func confidenceFromMatch(mad, ncc float64) float64 {
	c := 1.0 - mad/confidenceNormScale
	if c < 0 {
		c = 0
	}
	if c > 1 {
		c = 1
	}
	if ncc < 0 {
		ncc = 0
	}
	if ncc < 1 {
		c *= ncc
	}
	return c
}

func cloneRGBA(src *image.RGBA) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	rowBytes := w * 4
	for y := 0; y < h; y++ {
		srcOff := src.PixOffset(b.Min.X, b.Min.Y+y)
		dstOff := y * dst.Stride
		copy(dst.Pix[dstOff:dstOff+rowBytes], src.Pix[srcOff:srcOff+rowBytes])
	}
	return dst
}

// cloneSubRGBA copies rows [y0, y1) from a 0-origin RGBA image into a compact new RGBA image.
func cloneSubRGBA(src *image.RGBA, y0, y1 int) *image.RGBA {
	w := src.Bounds().Dx()
	h := y1 - y0
	if h <= 0 {
		return image.NewRGBA(image.Rect(0, 0, w, 0))
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	rowBytes := w * 4
	for y := 0; y < h; y++ {
		srcOff := (y0 + y) * src.Stride
		dstOff := y * dst.Stride
		copy(dst.Pix[dstOff:dstOff+rowBytes], src.Pix[srcOff:srcOff+rowBytes])
	}
	return dst
}

func copyRows(dst *image.RGBA, dstY int, src *image.RGBA, srcY, count int) {
	if count <= 0 {
		return
	}
	rowBytes := dst.Bounds().Dx() * 4
	for i := 0; i < count; i++ {
		sOff := (srcY + i) * src.Stride
		dOff := (dstY + i) * dst.Stride
		copy(dst.Pix[dOff:dOff+rowBytes], src.Pix[sOff:sOff+rowBytes])
	}
}

func absDiffU8(a, b uint8) int {
	d := int32(a) - int32(b)
	m := d >> 31
	return int((d ^ m) - m)
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
