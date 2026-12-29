package encode

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// EncodePNG encodes img as a PNG byte slice.
// When fast is true, png.BestSpeed is used; otherwise png.DefaultCompression is used.
func EncodePNG(img image.Image, fast bool) ([]byte, error) {
	if img == nil {
		return nil, errors.New("encode png: nil image")
	}
	level := png.DefaultCompression
	if fast {
		level = png.BestSpeed
	}
	enc := png.Encoder{CompressionLevel: level}
	var buf bytes.Buffer
	if err := enc.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("encode png: %w", err)
	}
	return buf.Bytes(), nil
}

// EncodeJPEG encodes img as a JPEG byte slice with the given quality (1..100).
// Non-positive quality values default to 90; values above 100 are clamped to 100.
func EncodeJPEG(img image.Image, quality int) ([]byte, error) {
	if img == nil {
		return nil, errors.New("encode jpeg: nil image")
	}
	if quality <= 0 {
		quality = 90
	} else if quality > 100 {
		quality = 100
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, fmt.Errorf("encode jpeg: %w", err)
	}
	return buf.Bytes(), nil
}

// EncodeBMP encodes img as an uncompressed 24-bit BI_RGB Windows BMP (DIB) image.
// Suitable for Windows clipboard, legacy X11 image/bmp clipboard targets, and standalone BMP files.
func EncodeBMP(img image.Image) ([]byte, error) {
	if img == nil {
		return nil, errors.New("encode bmp: nil image")
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("encode bmp: empty image bounds %v", b)
	}

	const (
		fileHeaderSize = 14
		infoHeaderSize = 40
		pixelOffset    = fileHeaderSize + infoHeaderSize
	)

	rowBytes := w * 3
	rowStride := (rowBytes + 3) &^ 3 // 4-byte aligned scanlines
	pixelDataSize := rowStride * h
	fileSize := pixelOffset + pixelDataSize

	out := make([]byte, fileSize)

	// BITMAPFILEHEADER (14 bytes)
	out[0] = 'B'
	out[1] = 'M'
	binary.LittleEndian.PutUint32(out[2:6], uint32(fileSize))
	// out[6:10] reserved = 0
	binary.LittleEndian.PutUint32(out[10:14], pixelOffset)

	// BITMAPINFOHEADER (40 bytes)
	hdr := out[fileHeaderSize:pixelOffset]
	binary.LittleEndian.PutUint32(hdr[0:4], infoHeaderSize)
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(int32(w)))
	binary.LittleEndian.PutUint32(hdr[8:12], uint32(int32(h))) // positive = bottom-up DIB
	binary.LittleEndian.PutUint16(hdr[12:14], 1)               // planes
	binary.LittleEndian.PutUint16(hdr[14:16], 24)              // bits per pixel (24-bit BGR)
	binary.LittleEndian.PutUint32(hdr[16:20], 0)               // BI_RGB (uncompressed)
	binary.LittleEndian.PutUint32(hdr[20:24], uint32(pixelDataSize))
	binary.LittleEndian.PutUint32(hdr[24:28], 2835) // ~72 DPI X
	binary.LittleEndian.PutUint32(hdr[28:32], 2835) // ~72 DPI Y
	// clrUsed & clrImportant remain 0

	// Pixel data: bottom-up rows, BGR byte order.
	pixels := out[pixelOffset:]
	switch src := img.(type) {
	case *image.RGBA:
		for dy := 0; dy < h; dy++ {
			sy := b.Max.Y - 1 - dy
			srcRow := src.Pix[src.PixOffset(b.Min.X, sy):]
			dstRow := pixels[dy*rowStride:]
			for x := 0; x < w; x++ {
				so := x * 4
				do := x * 3
				dstRow[do] = srcRow[so+2]   // B
				dstRow[do+1] = srcRow[so+1] // G
				dstRow[do+2] = srcRow[so]   // R
			}
		}
	case *image.NRGBA:
		for dy := 0; dy < h; dy++ {
			sy := b.Max.Y - 1 - dy
			srcRow := src.Pix[src.PixOffset(b.Min.X, sy):]
			dstRow := pixels[dy*rowStride:]
			for x := 0; x < w; x++ {
				so := x * 4
				do := x * 3
				dstRow[do] = srcRow[so+2]   // B
				dstRow[do+1] = srcRow[so+1] // G
				dstRow[do+2] = srcRow[so]   // R
			}
		}
	default:
		for dy := 0; dy < h; dy++ {
			sy := b.Max.Y - 1 - dy
			dstRow := pixels[dy*rowStride:]
			for x := 0; x < w; x++ {
				r, g, bl, _ := img.At(b.Min.X+x, sy).RGBA()
				do := x * 3
				dstRow[do] = byte(bl >> 8)
				dstRow[do+1] = byte(g >> 8)
				dstRow[do+2] = byte(r >> 8)
			}
		}
	}

	return out, nil
}

// SaveImage encodes img in the requested format ("png", "jpg"/"jpeg", or "bmp")
// and writes it to path, creating parent directories if needed.
// If format is empty, it is inferred from path's extension (defaulting to "png").
func SaveImage(path string, img image.Image, format string, jpegQuality int) error {
	if path == "" {
		return errors.New("save image: empty path")
	}
	if img == nil {
		return errors.New("save image: nil image")
	}

	fmtName := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(format)), ".")
	if fmtName == "" {
		fmtName = strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
	}
	if fmtName == "" {
		fmtName = "png"
	}

	var (
		data []byte
		err  error
	)
	switch fmtName {
	case "png":
		data, err = EncodePNG(img, false)
	case "jpg", "jpeg":
		data, err = EncodeJPEG(img, jpegQuality)
	case "bmp":
		data, err = EncodeBMP(img)
	default:
		return fmt.Errorf("save image: unsupported format %q", format)
	}
	if err != nil {
		return err
	}

	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("save image: create directory %s: %w", dir, err)
		}
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("save image: write %s: %w", path, err)
	}
	return nil
}

// CropRGBA returns a new *image.RGBA containing the intersection of src and r,
// normalized to bounds (0, 0, dx, dy).
func CropRGBA(src *image.RGBA, r image.Rectangle) *image.RGBA {
	if src == nil {
		return image.NewRGBA(image.Rectangle{})
	}
	r = r.Intersect(src.Bounds())
	if r.Empty() {
		return image.NewRGBA(image.Rectangle{})
	}
	w, h := r.Dx(), r.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	rowBytes := w * 4
	for y := 0; y < h; y++ {
		sOff := src.PixOffset(r.Min.X, r.Min.Y+y)
		dOff := y * dst.Stride
		copy(dst.Pix[dOff:dOff+rowBytes], src.Pix[sOff:sOff+rowBytes])
	}
	return dst
}

// ScaleRGBA scales src by scale using fast fixed-point bilinear interpolation.
// The returned image always has normalized bounds (0, 0, dstW, dstH).
// When scale == 1.0 (or non-positive), a copy of src is returned.
func ScaleRGBA(src *image.RGBA, scale float64) *image.RGBA {
	if src == nil {
		return nil
	}
	b := src.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	if srcW <= 0 || srcH <= 0 {
		return image.NewRGBA(image.Rectangle{})
	}
	if scale <= 0 || math.Abs(scale-1.0) < 1e-6 {
		return CropRGBA(src, b)
	}

	dstW := int(math.Round(float64(srcW) * scale))
	dstH := int(math.Round(float64(srcH) * scale))
	if dstW < 1 {
		dstW = 1
	}
	if dstH < 1 {
		dstH = 1
	}

	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))

	// Precompute X lookup offsets (in bytes from row start) and 8-bit fixed-point weights.
	x0Off := make([]int, dstW)
	x1Off := make([]int, dstW)
	fxArr := make([]uint32, dstW)
	xRatio := float64(srcW) / float64(dstW)
	maxSrcX := float64(srcW - 1)
	for dx := 0; dx < dstW; dx++ {
		sx := (float64(dx)+0.5)*xRatio - 0.5
		if sx < 0 {
			sx = 0
		} else if sx > maxSrcX {
			sx = maxSrcX
		}
		x0 := int(sx)
		x1 := x0 + 1
		if x1 >= srcW {
			x1 = srcW - 1
		}
		x0Off[dx] = x0 * 4
		x1Off[dx] = x1 * 4
		fxArr[dx] = uint32(math.Round((sx - float64(x0)) * 256.0))
	}

	yRatio := float64(srcH) / float64(dstH)
	maxSrcY := float64(srcH - 1)
	srcPix := src.Pix
	dstPix := dst.Pix

	for dy := 0; dy < dstH; dy++ {
		sy := (float64(dy)+0.5)*yRatio - 0.5
		if sy < 0 {
			sy = 0
		} else if sy > maxSrcY {
			sy = maxSrcY
		}
		y0 := int(sy)
		y1 := y0 + 1
		if y1 >= srcH {
			y1 = srcH - 1
		}
		fy := uint32(math.Round((sy - float64(y0)) * 256.0))
		invFy := 256 - fy

		row0 := srcPix[src.PixOffset(b.Min.X, b.Min.Y+y0):]
		row1 := srcPix[src.PixOffset(b.Min.X, b.Min.Y+y1):]
		dstRow := dstPix[dy*dst.Stride:]

		for dx := 0; dx < dstW; dx++ {
			fx := fxArr[dx]
			invFx := 256 - fx
			w00 := invFx * invFy
			w10 := fx * invFy
			w01 := invFx * fy
			w11 := fx * fy

			o0 := x0Off[dx]
			o1 := x1Off[dx]
			do := dx * 4

			dstRow[do] = uint8((w00*uint32(row0[o0]) + w10*uint32(row0[o1]) + w01*uint32(row1[o0]) + w11*uint32(row1[o1]) + 32768) >> 16)
			dstRow[do+1] = uint8((w00*uint32(row0[o0+1]) + w10*uint32(row0[o1+1]) + w01*uint32(row1[o0+1]) + w11*uint32(row1[o1+1]) + 32768) >> 16)
			dstRow[do+2] = uint8((w00*uint32(row0[o0+2]) + w10*uint32(row0[o1+2]) + w01*uint32(row1[o0+2]) + w11*uint32(row1[o1+2]) + 32768) >> 16)
			dstRow[do+3] = uint8((w00*uint32(row0[o0+3]) + w10*uint32(row0[o1+3]) + w01*uint32(row1[o0+3]) + w11*uint32(row1[o1+3]) + 32768) >> 16)
		}
	}

	return dst
}

// fitRGBA normalizes src to an owned *image.RGBA of size (w, h) at origin (0, 0).
// If src has different dimensions, it is cropped or top-left placed onto a zero-initialized canvas.
func fitRGBA(src *image.RGBA, w, h int) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	copyW := b.Dx()
	if copyW > w {
		copyW = w
	}
	copyH := b.Dy()
	if copyH > h {
		copyH = h
	}
	rowBytes := copyW * 4
	for y := 0; y < copyH; y++ {
		sOff := src.PixOffset(b.Min.X, b.Min.Y+y)
		dOff := y * dst.Stride
		copy(dst.Pix[dOff:dOff+rowBytes], src.Pix[sOff:sOff+rowBytes])
	}
	return dst
}

// dirtyRectRGB computes the minimal bounding box of pixels whose R, G, or B values
// differ between cur and prev. Both images must have identical (0, 0, w, h) bounds.
// Returns an empty rectangle if all RGB pixels are identical.
func dirtyRectRGB(cur, prev *image.RGBA) image.Rectangle {
	w := cur.Rect.Dx()
	h := cur.Rect.Dy()
	minX, minY := w, h
	maxX, maxY := -1, -1

	rowBytes := w * 4
	for y := 0; y < h; y++ {
		cRow := cur.Pix[y*cur.Stride : y*cur.Stride+rowBytes]
		pRow := prev.Pix[y*prev.Stride : y*prev.Stride+rowBytes]
		if bytes.Equal(cRow, pRow) {
			continue
		}

		// Find leftmost RGB difference in this row.
		left := -1
		for x := 0; x < w; x++ {
			o := x * 4
			if cRow[o] != pRow[o] || cRow[o+1] != pRow[o+1] || cRow[o+2] != pRow[o+2] {
				left = x
				break
			}
		}
		if left < 0 {
			continue
		}

		// Find rightmost RGB difference in this row.
		right := left
		for x := w - 1; x > left; x-- {
			o := x * 4
			if cRow[o] != pRow[o] || cRow[o+1] != pRow[o+1] || cRow[o+2] != pRow[o+2] {
				right = x
				break
			}
		}

		if left < minX {
			minX = left
		}
		if right > maxX {
			maxX = right
		}
		if y < minY {
			minY = y
		}
		maxY = y
	}

	if maxX < 0 {
		return image.Rectangle{}
	}
	return image.Rect(minX, minY, maxX+1, maxY+1)
}
