package encode

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// GIFOptions configures animated GIF recording and quantization.
type GIFOptions struct {
	FPS       int
	Scale     float64
	MaxColors int
	Dither    bool
}

// GIFRecorder records RGBA frames into a compact, delta-compressed animated GIF.
// Only compact 1-byte-per-pixel paletted sub-frames (plus one previous RGBA frame for diffing)
// are retained in memory.
type GIFRecorder struct {
	mu sync.Mutex

	opts       GIFOptions
	defaultDur time.Duration

	width    int
	height   int
	prevRGBA *image.RGBA
	lastTS   time.Time

	globalPalette color.Palette
	globalLUT     *paletteLUT

	frames   []*image.Paletted
	frameDur []time.Duration
}

// NewGIFRecorder creates a new GIFRecorder with normalized options.
func NewGIFRecorder(opts GIFOptions) *GIFRecorder {
	if opts.FPS <= 0 {
		opts.FPS = 15
	}
	if opts.Scale <= 0 {
		opts.Scale = 1.0
	}
	if opts.MaxColors <= 0 {
		opts.MaxColors = 256
	} else if opts.MaxColors < 2 {
		opts.MaxColors = 2
	} else if opts.MaxColors > 256 {
		opts.MaxColors = 256
	}
	return &GIFRecorder{
		opts:       opts,
		defaultDur: time.Second / time.Duration(opts.FPS),
	}
}

// AddFrame ingests a captured RGBA frame at timestamp.
// Duplicate frames merge their duration into the previous frame instead of storing a new frame.
func (g *GIFRecorder) AddFrame(frame *image.RGBA, timestamp time.Time) {
	if frame == nil || frame.Bounds().Empty() {
		return
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	var cur *image.RGBA
	if math.Abs(g.opts.Scale-1.0) >= 1e-6 {
		cur = ScaleRGBA(frame, g.opts.Scale)
	} else {
		cur = CropRGBA(frame, frame.Bounds())
	}
	if cur == nil || cur.Bounds().Empty() {
		return
	}

	// First frame initializes canvas dimensions and the shared global palette.
	if len(g.frames) == 0 {
		g.width = cur.Rect.Dx()
		g.height = cur.Rect.Dy()

		pal := buildMedianCutPalette(cur, nil, cur.Rect, g.opts.MaxColors)
		lut := newPaletteLUT(pal)

		g.globalPalette = pal
		g.globalLUT = lut

		palImg := image.NewPaletted(image.Rect(0, 0, g.width, g.height), pal)
		quantizeFullFrame(palImg, cur, lut, g.opts.Dither)

		g.frames = append(g.frames, palImg)
		g.frameDur = append(g.frameDur, 0)
		g.prevRGBA = cur
		g.lastTS = timestamp
		return
	}

	// Ensure consistent canvas dimensions if caller sends a resized frame.
	if cur.Rect.Dx() != g.width || cur.Rect.Dy() != g.height {
		cur = fitRGBA(cur, g.width, g.height)
	}

	// Compute elapsed time since the previous incoming frame and attribute it to the currently visible frame.
	dt := g.defaultDur
	if !timestamp.IsZero() && !g.lastTS.IsZero() {
		if delta := timestamp.Sub(g.lastTS); delta > 0 {
			dt = delta
		}
	}
	g.lastTS = timestamp
	g.frameDur[len(g.frameDur)-1] += dt

	// Compute dirty bounding box against the previous frame.
	dirty := dirtyRectRGB(cur, g.prevRGBA)
	if dirty.Empty() {
		// Identical frame: duration was already accumulated into the previous frame.
		return
	}

	// Check whether the global palette represents the newly changed pixels well enough.
	// If mean Manhattan RGB error exceeds the threshold, build a fresh local Median-Cut palette.
	pal := g.globalPalette
	lut := g.globalLUT
	const localPaletteErrThreshold = 26.0
	if meanChangedRGBError(cur, g.prevRGBA, dirty, lut) > localPaletteErrThreshold {
		pal = buildMedianCutPalette(cur, g.prevRGBA, dirty, g.opts.MaxColors)
		lut = newPaletteLUT(pal)
	}

	subImg := image.NewPaletted(dirty, pal)
	quantizeDeltaFrame(subImg, cur, g.prevRGBA, dirty, lut, g.opts.Dither)

	g.frames = append(g.frames, subImg)
	g.frameDur = append(g.frameDur, 0)
	g.prevRGBA = cur
}

// FrameCount returns the number of distinct encoded frames currently buffered.
func (g *GIFRecorder) FrameCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.frames)
}

// Save encodes the recorded animation as a GIF file at path.
func (g *GIFRecorder) Save(path string) error {
	if path == "" {
		return errors.New("save gif: empty path")
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("save gif: create directory %s: %w", dir, err)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("save gif: create %s: %w", path, err)
	}
	if err := g.Encode(f); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return err
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("save gif: close %s: %w", path, err)
	}
	return nil
}

// Encode writes the recorded animation as a valid looping animated GIF to w.
func (g *GIFRecorder) Encode(w io.Writer) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if len(g.frames) == 0 {
		return errors.New("encode gif: no frames recorded")
	}

	n := len(g.frames)
	delays := make([]int, n)
	disposals := make([]byte, n)

	// Convert durations to GIF centiseconds (10ms units) with cumulative rounding error compensation.
	var errNs int64
	for i := 0; i < n; i++ {
		dur := g.frameDur[i]
		if i == n-1 {
			dur += g.defaultDur
		}
		targetNs := dur.Nanoseconds() + errNs
		cs := int((targetNs + 5_000_000) / 10_000_000)
		if cs < 2 {
			cs = 2 // browsers throttle 0-1cs GIF delays to 10cs
			errNs = 0
		} else if cs > 65535 {
			cs = 65535
			errNs = 0
		} else {
			errNs = targetNs - int64(cs)*10_000_000
		}
		delays[i] = cs
		disposals[i] = gif.DisposalNone
	}

	anim := &gif.GIF{
		Image:     g.frames,
		Delay:     delays,
		Disposal:  disposals,
		LoopCount: 0,
		Config: image.Config{
			ColorModel: g.globalPalette,
			Width:      g.width,
			Height:     g.height,
		},
	}

	if err := gif.EncodeAll(w, anim); err != nil {
		return fmt.Errorf("encode gif: %w", err)
	}
	return nil
}

// --- Fast 3D RGB Lookup Table (32x32x32 = 32 KB) ---

// paletteLUT maps 8-bit RGB colors to opaque palette indices (1..len(palette)-1) in O(1) time.
// Index 0 in palette is reserved for transparency, so 0 in table cleanly denotes an unpopulated cache slot.
type paletteLUT struct {
	palette color.Palette
	colors  [][3]int
	spread  int
	table   [32][32][32]uint8
}

func newPaletteLUT(pal color.Palette) *paletteLUT {
	lut := &paletteLUT{
		palette: pal,
		colors:  make([][3]int, len(pal)),
	}
	for i, c := range pal {
		r, g, b, _ := c.RGBA()
		lut.colors[i] = [3]int{int(r >> 8), int(g >> 8), int(b >> 8)}
	}
	// Adaptive Bayer dither spread: gentle on rich palettes so flat UI stays crisp,
	// wider on small palettes to avoid banding.
	opaqueCount := len(pal) - 1
	switch {
	case opaqueCount >= 192:
		lut.spread = 16
	case opaqueCount >= 96:
		lut.spread = 24
	case opaqueCount >= 32:
		lut.spread = 32
	default:
		lut.spread = 48
	}
	return lut
}

func (l *paletteLUT) lookup(r, g, b uint8) uint8 {
	r5 := r >> 3
	g5 := g >> 3
	b5 := b >> 3
	if idx := l.table[r5][g5][b5]; idx != 0 {
		return idx
	}

	// Representative center of the 5-bit color cube cell.
	cr := int(r5)<<3 | 4
	cg := int(g5)<<3 | 4
	cb := int(b5)<<3 | 4

	bestIdx := uint8(1)
	bestDist := math.MaxInt
	for i := 1; i < len(l.colors); i++ {
		c := l.colors[i]
		dr := cr - c[0]
		dg := cg - c[1]
		db := cb - c[2]
		dist := 2*dr*dr + 4*dg*dg + 3*db*db
		if dist < bestDist {
			bestDist = dist
			bestIdx = uint8(i)
			if dist == 0 {
				break
			}
		}
	}

	l.table[r5][g5][b5] = bestIdx
	return bestIdx
}

// 4x4 Bayer ordered dithering matrix (flicker-free across frames when indexed by global x, y).
var bayer4x4 = [4][4]int{
	{0, 8, 2, 10},
	{12, 4, 14, 6},
	{3, 11, 1, 9},
	{15, 7, 13, 5},
}

func clampU8(v int) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func quantizeFullFrame(dst *image.Paletted, src *image.RGBA, lut *paletteLUT, dither bool) {
	w := src.Rect.Dx()
	h := src.Rect.Dy()
	spread := lut.spread

	for y := 0; y < h; y++ {
		sRow := src.Pix[y*src.Stride:]
		dRow := dst.Pix[y*dst.Stride:]
		if !dither {
			for x := 0; x < w; x++ {
				o := x * 4
				dRow[x] = lut.lookup(sRow[o], sRow[o+1], sRow[o+2])
			}
			continue
		}
		bRow := &bayer4x4[y&3]
		for x := 0; x < w; x++ {
			o := x * 4
			off := ((bRow[x&3]*2 - 15) * spread) >> 5
			dRow[x] = lut.lookup(
				clampU8(int(sRow[o])+off),
				clampU8(int(sRow[o+1])+off),
				clampU8(int(sRow[o+2])+off),
			)
		}
	}
}

func quantizeDeltaFrame(dst *image.Paletted, cur, prev *image.RGBA, dirty image.Rectangle, lut *paletteLUT, dither bool) {
	minX, minY := dirty.Min.X, dirty.Min.Y
	dw, dh := dirty.Dx(), dirty.Dy()
	spread := lut.spread

	for ly := 0; ly < dh; ly++ {
		gy := minY + ly
		cRow := cur.Pix[gy*cur.Stride:]
		pRow := prev.Pix[gy*prev.Stride:]
		dRow := dst.Pix[ly*dst.Stride:]
		if !dither {
			for lx := 0; lx < dw; lx++ {
				gx := minX + lx
				o := gx * 4
				r, g, b := cRow[o], cRow[o+1], cRow[o+2]
				if r == pRow[o] && g == pRow[o+1] && b == pRow[o+2] {
					dRow[lx] = 0 // transparent: preserve previous canvas pixel
				} else {
					dRow[lx] = lut.lookup(r, g, b)
				}
			}
			continue
		}
		bRow := &bayer4x4[gy&3]
		for lx := 0; lx < dw; lx++ {
			gx := minX + lx
			o := gx * 4
			r, g, b := cRow[o], cRow[o+1], cRow[o+2]
			if r == pRow[o] && g == pRow[o+1] && b == pRow[o+2] {
				dRow[lx] = 0
			} else {
				off := ((bRow[gx&3]*2 - 15) * spread) >> 5
				dRow[lx] = lut.lookup(
					clampU8(int(r)+off),
					clampU8(int(g)+off),
					clampU8(int(b)+off),
				)
			}
		}
	}
}

// meanChangedRGBError estimates the average L1 RGB quantization error of changed pixels inside dirty.
func meanChangedRGBError(cur, prev *image.RGBA, dirty image.Rectangle, lut *paletteLUT) float64 {
	area := dirty.Dx() * dirty.Dy()
	stride := 1
	if area > 16384 {
		stride = int(math.Sqrt(float64(area) / 16384.0))
		if stride < 1 {
			stride = 1
		}
	}

	var errSum int64
	var samples int64
	for y := dirty.Min.Y; y < dirty.Max.Y; y += stride {
		cRow := cur.Pix[y*cur.Stride:]
		pRow := prev.Pix[y*prev.Stride:]
		for x := dirty.Min.X; x < dirty.Max.X; x += stride {
			o := x * 4
			r, g, b := cRow[o], cRow[o+1], cRow[o+2]
			if r == pRow[o] && g == pRow[o+1] && b == pRow[o+2] {
				continue
			}
			idx := lut.lookup(r, g, b)
			pc := lut.colors[idx]
			dr := int(r) - pc[0]
			if dr < 0 {
				dr = -dr
			}
			dg := int(g) - pc[1]
			if dg < 0 {
				dg = -dg
			}
			db := int(b) - pc[2]
			if db < 0 {
				db = -db
			}
			errSum += int64(dr + dg + db)
			samples++
		}
	}
	if samples == 0 {
		return 0
	}
	return float64(errSum) / float64(samples)
}

// --- Fast Histogram-Accelerated Median-Cut Palette Quantizer ---

type colorBin struct {
	rSum, gSum, bSum uint64
	count            uint32
	r, g, b          uint8
}

type colorBox struct {
	bins       []colorBin
	totalCount uint64
	rMin, rMax uint8
	gMin, gMax uint8
	bMin, bMax uint8
}

func (cb *colorBox) recalcBounds() {
	cb.rMin, cb.gMin, cb.bMin = 255, 255, 255
	cb.rMax, cb.gMax, cb.bMax = 0, 0, 0
	var total uint64
	for i := range cb.bins {
		bn := &cb.bins[i]
		total += uint64(bn.count)
		if bn.r < cb.rMin {
			cb.rMin = bn.r
		}
		if bn.r > cb.rMax {
			cb.rMax = bn.r
		}
		if bn.g < cb.gMin {
			cb.gMin = bn.g
		}
		if bn.g > cb.gMax {
			cb.gMax = bn.g
		}
		if bn.b < cb.bMin {
			cb.bMin = bn.b
		}
		if bn.b > cb.bMax {
			cb.bMax = bn.b
		}
	}
	cb.totalCount = total
}

func (cb *colorBox) splitScore() float64 {
	if len(cb.bins) <= 1 {
		return 0
	}
	rr := int(cb.rMax-cb.rMin) * 2
	gr := int(cb.gMax-cb.gMin) * 3
	br := int(cb.bMax-cb.bMin) * 1
	maxR := rr
	if gr > maxR {
		maxR = gr
	}
	if br > maxR {
		maxR = br
	}
	if maxR == 0 {
		return 0
	}
	return float64(maxR) * math.Sqrt(float64(cb.totalCount))
}

func (cb *colorBox) averageColor() color.RGBA {
	if cb.totalCount == 0 {
		return color.RGBA{0, 0, 0, 255}
	}
	var rSum, gSum, bSum uint64
	for i := range cb.bins {
		rSum += cb.bins[i].rSum
		gSum += cb.bins[i].gSum
		bSum += cb.bins[i].bSum
	}
	half := cb.totalCount / 2
	return color.RGBA{
		R: uint8((rSum + half) / cb.totalCount),
		G: uint8((gSum + half) / cb.totalCount),
		B: uint8((bSum + half) / cb.totalCount),
		A: 255,
	}
}

// buildMedianCutPalette constructs a palette of up to maxColors entries:
// index 0 is reserved as transparent (RGBA{0,0,0,0}) for delta frames, and indices 1..maxColors-1
// hold up to maxColors-1 opaque quantized colors sampled from cur within region.
// If prev != nil, only pixels changed vs prev are sampled.
func buildMedianCutPalette(cur, prev *image.RGBA, region image.Rectangle, maxColors int) color.Palette {
	opaqueLimit := maxColors - 1
	if opaqueLimit < 1 {
		opaqueLimit = 1
	}

	// Sample with adaptive stride so large images (e.g. 4K) quantize in milliseconds.
	area := region.Dx() * region.Dy()
	stride := 1
	if area > 65536 {
		stride = int(math.Sqrt(float64(area) / 65536.0))
		if stride < 1 {
			stride = 1
		}
	}

	type histSlot struct {
		rSum, gSum, bSum uint64
		count            uint32
	}
	var hist [32768]histSlot
	used := make([]int, 0, 1024)

	addPixel := func(r, g, b uint8) {
		key := (int(r>>3) << 10) | (int(g>>3) << 5) | int(b>>3)
		s := &hist[key]
		if s.count == 0 {
			used = append(used, key)
		}
		s.rSum += uint64(r)
		s.gSum += uint64(g)
		s.bSum += uint64(b)
		s.count++
	}

	for y := region.Min.Y; y < region.Max.Y; y += stride {
		cRow := cur.Pix[y*cur.Stride:]
		if prev == nil {
			for x := region.Min.X; x < region.Max.X; x += stride {
				o := x * 4
				addPixel(cRow[o], cRow[o+1], cRow[o+2])
			}
		} else {
			pRow := prev.Pix[y*prev.Stride:]
			for x := region.Min.X; x < region.Max.X; x += stride {
				o := x * 4
				r, g, b := cRow[o], cRow[o+1], cRow[o+2]
				if r != pRow[o] || g != pRow[o+1] || b != pRow[o+2] {
					addPixel(r, g, b)
				}
			}
		}
	}

	// If strided sampling skipped all changed pixels in a sparse dirty rect, scan at stride=1.
	if len(used) == 0 && stride > 1 {
		for y := region.Min.Y; y < region.Max.Y; y++ {
			cRow := cur.Pix[y*cur.Stride:]
			if prev == nil {
				for x := region.Min.X; x < region.Max.X; x++ {
					o := x * 4
					addPixel(cRow[o], cRow[o+1], cRow[o+2])
				}
			} else {
				pRow := prev.Pix[y*prev.Stride:]
				for x := region.Min.X; x < region.Max.X; x++ {
					o := x * 4
					r, g, b := cRow[o], cRow[o+1], cRow[o+2]
					if r != pRow[o] || g != pRow[o+1] || b != pRow[o+2] {
						addPixel(r, g, b)
					}
				}
			}
		}
	}

	if len(used) == 0 {
		return color.Palette{
			color.RGBA{0, 0, 0, 0},
			color.RGBA{0, 0, 0, 255},
		}
	}

	bins := make([]colorBin, len(used))
	for i, key := range used {
		s := &hist[key]
		c := uint64(s.count)
		bins[i] = colorBin{
			rSum:  s.rSum,
			gSum:  s.gSum,
			bSum:  s.bSum,
			count: s.count,
			r:     uint8((s.rSum + c/2) / c),
			g:     uint8((s.gSum + c/2) / c),
			b:     uint8((s.bSum + c/2) / c),
		}
	}

	boxes := make([]colorBox, 1, opaqueLimit)
	boxes[0].bins = bins
	boxes[0].recalcBounds()

	for len(boxes) < opaqueLimit {
		// Pick the box with the highest split score.
		bestIdx := -1
		bestScore := 0.0
		for i := range boxes {
			if sc := boxes[i].splitScore(); sc > bestScore {
				bestScore = sc
				bestIdx = i
			}
		}
		if bestIdx < 0 {
			break
		}

		box := &boxes[bestIdx]
		rr := int(box.rMax-box.rMin) * 2
		gr := int(box.gMax-box.gMin) * 3
		br := int(box.bMax-box.bMin) * 1

		switch {
		case gr >= rr && gr >= br:
			sort.Slice(box.bins, func(i, j int) bool { return box.bins[i].g < box.bins[j].g })
		case rr >= gr && rr >= br:
			sort.Slice(box.bins, func(i, j int) bool { return box.bins[i].r < box.bins[j].r })
		default:
			sort.Slice(box.bins, func(i, j int) bool { return box.bins[i].b < box.bins[j].b })
		}

		// Split at the pixel-count weighted median.
		half := box.totalCount / 2
		var acc uint64
		splitAt := 1
		for i := 0; i < len(box.bins)-1; i++ {
			acc += uint64(box.bins[i].count)
			if acc >= half {
				splitAt = i + 1
				break
			}
		}

		leftBins := box.bins[:splitAt]
		rightBins := box.bins[splitAt:]

		box.bins = leftBins
		box.recalcBounds()

		rightBox := colorBox{bins: rightBins}
		rightBox.recalcBounds()
		boxes = append(boxes, rightBox)
	}

	pal := make(color.Palette, 1, len(boxes)+1)
	pal[0] = color.RGBA{0, 0, 0, 0} // index 0 reserved for transparency
	seen := make(map[uint32]struct{}, len(boxes))
	for i := range boxes {
		c := boxes[i].averageColor()
		k := uint32(c.R)<<16 | uint32(c.G)<<8 | uint32(c.B)
		if _, exists := seen[k]; exists {
			continue
		}
		seen[k] = struct{}{}
		pal = append(pal, c)
	}
	if len(pal) == 1 {
		pal = append(pal, color.RGBA{0, 0, 0, 255})
	}
	return pal
}
