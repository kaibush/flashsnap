package tray

import (
	"image"
	"math"
)

// RenderIconRGBA programmatically renders the flashsnap brand icon at size x size
// pixels using 2x2 supersampling anti-aliasing:
//   - Rounded dark slate-indigo badge (#0f172a -> #1e293b gradient)
//   - Bright sky-blue (#38bdf8) camera viewfinder corner brackets
//   - Golden-amber (#facc15 -> #f59e0b) lightning bolt centered inside
//   - Optional red recording dot in the top-right corner when recording is true
func RenderIconRGBA(size int, recording bool) *image.RGBA {
	if size <= 0 {
		size = 24
	}
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	invSize := 1.0 / float64(size)

	// 2x2 supersampling subpixel offsets inside each pixel [0, 1).
	const ss = 2
	const invSamples = 1.0 / float64(ss*ss)
	subOffsets := [ss]float64{0.25, 0.75}

	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var sumR, sumG, sumB, sumA float64

			for sy := 0; sy < ss; sy++ {
				v := (float64(py) + subOffsets[sy]) * invSize
				for sx := 0; sx < ss; sx++ {
					u := (float64(px) + subOffsets[sx]) * invSize
					r, g, b, a := sampleIcon(u, v, recording)
					// Accumulate in premultiplied space for fringe-free AA.
					sumR += r * a
					sumG += g * a
					sumB += b * a
					sumA += a
				}
			}

			pr := clampByte(sumR * invSamples * 255.0)
			pg := clampByte(sumG * invSamples * 255.0)
			pb := clampByte(sumB * invSamples * 255.0)
			pa := clampByte(sumA * invSamples * 255.0)

			// Ensure premultiplied invariant (R,G,B <= A) after rounding.
			if pr > pa {
				pr = pa
			}
			if pg > pa {
				pg = pa
			}
			if pb > pa {
				pb = pa
			}

			off := img.PixOffset(px, py)
			img.Pix[off] = pr
			img.Pix[off+1] = pg
			img.Pix[off+2] = pb
			img.Pix[off+3] = pa
		}
	}

	return img
}

// RenderIconARGBNetwork renders the icon in big-endian ARGB32 byte order
// ([A, R, G, B] per pixel), as required by Freedesktop/KDE StatusNotifierItem IconPixmap.
func RenderIconARGBNetwork(size int, recording bool) []byte {
	img := RenderIconRGBA(size, recording)
	n := img.Bounds().Dx() * img.Bounds().Dy()
	out := make([]byte, n*4)
	src := img.Pix
	for i := 0; i < n; i++ {
		o := i * 4
		out[o] = src[o+3]   // A
		out[o+1] = src[o]   // R
		out[o+2] = src[o+1] // G
		out[o+3] = src[o+2] // B
	}
	return out
}

// RenderIconBGRX renders the icon composited over (bgR, bgG, bgB) in X11 native
// BGRX byte order ([B, G, R, 0xFF] per pixel).
func RenderIconBGRX(size int, recording bool, bgR, bgG, bgB uint8) []byte {
	img := RenderIconRGBA(size, recording)
	n := img.Bounds().Dx() * img.Bounds().Dy()
	out := make([]byte, n*4)
	src := img.Pix

	bgRf := uint32(bgR)
	bgGf := uint32(bgG)
	bgBf := uint32(bgB)

	for i := 0; i < n; i++ {
		o := i * 4
		pr := uint32(src[o])
		pg := uint32(src[o+1])
		pb := uint32(src[o+2])
		a := uint32(src[o+3])
		inv := 255 - a

		r := pr + (bgRf*inv+127)/255
		g := pg + (bgGf*inv+127)/255
		b := pb + (bgBf*inv+127)/255
		if r > 255 {
			r = 255
		}
		if g > 255 {
			g = 255
		}
		if b > 255 {
			b = 255
		}

		out[o] = uint8(b)
		out[o+1] = uint8(g)
		out[o+2] = uint8(r)
		out[o+3] = 0xFF
	}
	return out
}

// sampleIcon evaluates the icon color at normalized coordinates (u, v) in [0, 1]^2.
// Returns straight RGB and alpha in [0, 1].
func sampleIcon(u, v float64, recording bool) (r, g, b, a float64) {
	// 1. Rounded square dark slate-indigo badge (#0f172a -> #1e293b).
	const halfExtent = 0.46
	const cornerR = 0.20
	badgeDist := sdRoundedBox(u-0.5, v-0.5, halfExtent, halfExtent, cornerR)

	if badgeDist <= 0 {
		// Smooth diagonal gradient from #0f172a (15,23,42) to #1e293b (30,41,59).
		t := clamp01(0.45*u + 0.55*v)
		r = lerp(15.0/255.0, 30.0/255.0, t)
		g = lerp(23.0/255.0, 41.0/255.0, t)
		b = lerp(42.0/255.0, 59.0/255.0, t)
		a = 1.0

		// Subtle crisp rim highlight near the badge perimeter so it stands out on dark panels.
		if badgeDist > -0.042 {
			r = lerp(r, 71.0/255.0, 0.45)
			g = lerp(g, 85.0/255.0, 0.45)
			b = lerp(b, 105.0/255.0, 0.45)
		}

		// 2. Bright sky-blue (#38bdf8) camera viewfinder corner brackets.
		if inViewfinderBrackets(u, v) {
			r = 56.0 / 255.0
			g = 189.0 / 255.0
			b = 248.0 / 255.0
		}

		// 3. Vibrant golden-amber (#facc15 -> #f59e0b) lightning bolt centered inside.
		if inLightningBolt(u, v) {
			bt := clamp01((v - 0.17) / (0.84 - 0.17))
			r = lerp(250.0/255.0, 245.0/255.0, bt)
			g = lerp(204.0/255.0, 158.0/255.0, bt)
			b = lerp(21.0/255.0, 11.0/255.0, bt)
		}
	}

	// 4. Optional red recording dot in the top-right corner.
	if recording {
		const cx, cy = 0.78, 0.22
		const ringR = 0.195
		const dotR = 0.145
		dist := math.Hypot(u-cx, v-cy)
		if dist <= dotR {
			// Bright red (#ef4444) with subtle top-left sheen (#fca5a5).
			hl := clamp01(1.0 - math.Hypot(u-(cx-0.04), v-(cy-0.04))/0.12)
			r = lerp(239.0/255.0, 252.0/255.0, hl*0.35)
			g = lerp(68.0/255.0, 165.0/255.0, hl*0.35)
			b = lerp(68.0/255.0, 165.0/255.0, hl*0.35)
			a = 1.0
		} else if dist <= ringR {
			// Dark slate cutout ring so the red dot pops clearly against the corner bracket.
			r = 15.0 / 255.0
			g = 23.0 / 255.0
			b = 42.0 / 255.0
			a = 1.0
		}
	}

	return r, g, b, a
}

func inViewfinderBrackets(u, v float64) bool {
	// Mirror into first quadrant relative to center (0.5, 0.5).
	ax := math.Abs(u - 0.5)
	ay := math.Abs(v - 0.5)

	const outer = 0.345 // 0.5 +/- 0.345 => [0.155, 0.845]
	const thick = 0.075
	const arm = 0.215
	const innerEdge = outer - thick // 0.270
	const armStart = outer - arm    // 0.130

	if ax > outer || ay > outer {
		return false
	}
	// Horizontal arm of L-bracket (near top/bottom edge).
	if ay >= innerEdge && ax >= armStart {
		return true
	}
	// Vertical arm of L-bracket (near left/right edge).
	if ax >= innerEdge && ay >= armStart {
		return true
	}
	return false
}

// lightningPoly defines a bold 6-vertex zigzag lightning bolt centered in [0, 1]^2.
var lightningPoly = [6][2]float64{
	{0.56, 0.17}, // top tip
	{0.31, 0.53}, // middle-left outer
	{0.49, 0.53}, // middle-left inner
	{0.43, 0.84}, // bottom tip
	{0.70, 0.45}, // middle-right outer
	{0.52, 0.45}, // middle-right inner
}

func inLightningBolt(u, v float64) bool {
	inside := false
	n := len(lightningPoly)
	j := n - 1
	for i := 0; i < n; i++ {
		xi, yi := lightningPoly[i][0], lightningPoly[i][1]
		xj, yj := lightningPoly[j][0], lightningPoly[j][1]
		if (yi > v) != (yj > v) {
			xIntersect := (xj-xi)*(v-yi)/(yj-yi) + xi
			if u < xIntersect {
				inside = !inside
			}
		}
		j = i
	}
	return inside
}

func sdRoundedBox(px, py, bx, by, r float64) float64 {
	qx := math.Abs(px) - bx + r
	qy := math.Abs(py) - by + r
	out := math.Hypot(math.Max(qx, 0), math.Max(qy, 0))
	in := math.Min(math.Max(qx, qy), 0)
	return out + in - r
}

func lerp(a, b, t float64) float64 {
	return a + (b-a)*t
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

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(math.Round(v))
}
