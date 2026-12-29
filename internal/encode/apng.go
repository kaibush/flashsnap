package encode

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"
)

var pngSignature = [8]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}

const (
	apngDisposeOpNone byte = 0
	apngBlendOpSource byte = 0
)

type apngFrame struct {
	rect image.Rectangle
	idat []byte // concatenated zlib stream extracted from this frame's PNG IDAT chunk(s)
	dur  time.Duration
}

// APNGRecorder encodes lossless 24-bit Animated PNG (APNG) recordings purely in Go.
// Each added frame is immediately delta-cropped and compressed to its IDAT payload so memory usage stays low.
type APNGRecorder struct {
	mu sync.Mutex

	fps        int
	scale      float64
	defaultDur time.Duration

	width    int
	height   int
	ihdr     []byte // 13-byte IHDR payload from frame 0
	prevRGBA *image.RGBA
	lastTS   time.Time

	frames []apngFrame
}

// NewAPNGRecorder creates a new lossless 24-bit APNG recorder.
func NewAPNGRecorder(fps int, scale float64) *APNGRecorder {
	if fps <= 0 {
		fps = 15
	}
	if scale <= 0 {
		scale = 1.0
	}
	return &APNGRecorder{
		fps:        fps,
		scale:      scale,
		defaultDur: time.Second / time.Duration(fps),
	}
}

// AddFrame ingests a captured RGBA frame at timestamp.
// Duplicate frames merge their duration into the previous frame; changed frames are cropped to
// their dirty bounding box and immediately PNG-compressed.
func (a *APNGRecorder) AddFrame(frame *image.RGBA, timestamp time.Time) {
	if frame == nil || frame.Bounds().Empty() {
		return
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	var cur *image.RGBA
	if math.Abs(a.scale-1.0) >= 1e-6 {
		cur = ScaleRGBA(frame, a.scale)
	} else {
		cur = CropRGBA(frame, frame.Bounds())
	}
	if cur == nil || cur.Bounds().Empty() {
		return
	}

	// Force alpha = 255 across the frame so Go's png.Encoder always produces 24-bit RGB (ColorType 2)
	// consistently across IHDR, IDAT, and all subsequent fdAT frames.
	forceOpaqueRGBA(cur)

	if len(a.frames) == 0 {
		ihdr, idat, err := encodePNGParts(cur)
		if err != nil {
			return
		}
		a.width = cur.Rect.Dx()
		a.height = cur.Rect.Dy()
		a.ihdr = ihdr
		a.prevRGBA = cur
		a.lastTS = timestamp
		a.frames = append(a.frames, apngFrame{
			rect: image.Rect(0, 0, a.width, a.height),
			idat: idat,
		})
		return
	}

	if cur.Rect.Dx() != a.width || cur.Rect.Dy() != a.height {
		cur = fitRGBA(cur, a.width, a.height)
		forceOpaqueRGBA(cur)
	}

	dt := a.defaultDur
	if !timestamp.IsZero() && !a.lastTS.IsZero() {
		if delta := timestamp.Sub(a.lastTS); delta > 0 {
			dt = delta
		}
	}
	a.lastTS = timestamp
	a.frames[len(a.frames)-1].dur += dt

	dirty := dirtyRectRGB(cur, a.prevRGBA)
	if dirty.Empty() {
		return
	}

	crop := CropRGBA(cur, dirty)
	// crop inherits alpha=255 from cur, guaranteeing matching ColorType 2 / BitDepth 8.
	ihdr, idat, err := encodePNGParts(crop)
	if err != nil {
		return
	}
	// Sanity-check that color type / bit depth match frame 0's IHDR (bytes 8..12).
	if len(ihdr) != 13 || !bytes.Equal(ihdr[8:13], a.ihdr[8:13]) {
		return
	}

	a.frames = append(a.frames, apngFrame{
		rect: dirty,
		idat: idat,
	})
	a.prevRGBA = cur
}

// FrameCount returns the number of distinct compressed frames currently buffered.
func (a *APNGRecorder) FrameCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.frames)
}

// Save writes the recorded APNG animation to path.
func (a *APNGRecorder) Save(path string) error {
	if path == "" {
		return errors.New("save apng: empty path")
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("save apng: create directory %s: %w", dir, err)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("save apng: create %s: %w", path, err)
	}
	if err := a.Encode(f); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return err
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("save apng: close %s: %w", path, err)
	}
	return nil
}

// Encode writes a valid APNG stream (PNG signature, IHDR, acTL, fcTL/IDAT, fcTL/fdAT..., IEND) to w.
func (a *APNGRecorder) Encode(w io.Writer) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if len(a.frames) == 0 || len(a.ihdr) != 13 {
		return errors.New("encode apng: no frames recorded")
	}

	if _, err := w.Write(pngSignature[:]); err != nil {
		return fmt.Errorf("encode apng: write signature: %w", err)
	}

	// 1. IHDR chunk
	if err := writePNGChunk(w, "IHDR", a.ihdr); err != nil {
		return fmt.Errorf("encode apng: write IHDR: %w", err)
	}

	// 2. acTL chunk (Animation Control): num_frames, num_plays (0 = infinite loop)
	var actl [8]byte
	binary.BigEndian.PutUint32(actl[0:4], uint32(len(a.frames)))
	binary.BigEndian.PutUint32(actl[4:8], 0)
	if err := writePNGChunk(w, "acTL", actl[:]); err != nil {
		return fmt.Errorf("encode apng: write acTL: %w", err)
	}

	// 3. Emit frames with strictly incrementing sequence numbers across fcTL and fdAT chunks.
	var seq uint32
	for i := range a.frames {
		fr := &a.frames[i]
		dur := fr.dur
		if i == len(a.frames)-1 {
			dur += a.defaultDur
		}
		delayNum, delayDen := durationToAPNGDelay(dur)

		// fcTL chunk (26 bytes)
		var fctl [26]byte
		binary.BigEndian.PutUint32(fctl[0:4], seq)
		seq++
		binary.BigEndian.PutUint32(fctl[4:8], uint32(fr.rect.Dx()))
		binary.BigEndian.PutUint32(fctl[8:12], uint32(fr.rect.Dy()))
		binary.BigEndian.PutUint32(fctl[12:16], uint32(fr.rect.Min.X))
		binary.BigEndian.PutUint32(fctl[16:20], uint32(fr.rect.Min.Y))
		binary.BigEndian.PutUint16(fctl[20:22], delayNum)
		binary.BigEndian.PutUint16(fctl[22:24], delayDen)
		fctl[24] = apngDisposeOpNone
		fctl[25] = apngBlendOpSource
		if err := writePNGChunk(w, "fcTL", fctl[:]); err != nil {
			return fmt.Errorf("encode apng: write fcTL[%d]: %w", i, err)
		}

		if i == 0 {
			// Frame 0 uses standard IDAT (no sequence number).
			if err := writePNGChunk(w, "IDAT", fr.idat); err != nil {
				return fmt.Errorf("encode apng: write IDAT: %w", err)
			}
		} else {
			// Subsequent frames use fdAT: 4-byte BE sequence number + compressed IDAT payload.
			if err := writeFDATChunk(w, seq, fr.idat); err != nil {
				return fmt.Errorf("encode apng: write fdAT[%d]: %w", i, err)
			}
			seq++
		}
	}

	// 4. IEND chunk
	if err := writePNGChunk(w, "IEND", nil); err != nil {
		return fmt.Errorf("encode apng: write IEND: %w", err)
	}

	return nil
}

func forceOpaqueRGBA(img *image.RGBA) {
	pix := img.Pix
	for i := 3; i < len(pix); i += 4 {
		pix[i] = 255
	}
}

func durationToAPNGDelay(d time.Duration) (num, den uint16) {
	ms := d.Milliseconds()
	if ms < 10 {
		ms = 10
	}
	if ms <= 65535 {
		return uint16(ms), 1000
	}
	cs := ms / 10
	if cs <= 65535 {
		return uint16(cs), 100
	}
	ds := ms / 100
	if ds > 65535 {
		ds = 65535
	}
	return uint16(ds), 10
}

// encodePNGParts encodes img using png.BestSpeed and extracts the 13-byte IHDR payload
// and the concatenated IDAT compressed payload.
func encodePNGParts(img image.Image) (ihdr []byte, idat []byte, err error) {
	raw, err := EncodePNG(img, true)
	if err != nil {
		return nil, nil, err
	}
	if len(raw) < 8 || !bytes.Equal(raw[:8], pngSignature[:]) {
		return nil, nil, errors.New("invalid PNG output signature")
	}

	pos := 8
	var idatBuf bytes.Buffer
	for pos+12 <= len(raw) {
		chunkLen := int(binary.BigEndian.Uint32(raw[pos : pos+4]))
		chunkType := string(raw[pos+4 : pos+8])
		dataStart := pos + 8
		dataEnd := dataStart + chunkLen
		if chunkLen < 0 || dataEnd+4 > len(raw) {
			return nil, nil, errors.New("truncated PNG chunk")
		}
		switch chunkType {
		case "IHDR":
			ihdr = append([]byte(nil), raw[dataStart:dataEnd]...)
		case "IDAT":
			idatBuf.Write(raw[dataStart:dataEnd])
		case "IEND":
			pos = len(raw)
			continue
		}
		pos = dataEnd + 4
	}

	if len(ihdr) != 13 || idatBuf.Len() == 0 {
		return nil, nil, errors.New("missing IHDR or IDAT in encoded PNG")
	}
	return ihdr, idatBuf.Bytes(), nil
}

func writePNGChunk(w io.Writer, chunkType string, data []byte) error {
	var hdr [8]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(len(data)))
	copy(hdr[4:8], chunkType)
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(data) > 0 {
		if _, err := w.Write(data); err != nil {
			return err
		}
	}
	crc := crc32.NewIEEE()
	_, _ = crc.Write(hdr[4:8])
	if len(data) > 0 {
		_, _ = crc.Write(data)
	}
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], crc.Sum32())
	_, err := w.Write(crcBuf[:])
	return err
}

func writeFDATChunk(w io.Writer, seq uint32, idat []byte) error {
	var hdr [12]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(4+len(idat)))
	copy(hdr[4:8], "fdAT")
	binary.BigEndian.PutUint32(hdr[8:12], seq)

	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(idat) > 0 {
		if _, err := w.Write(idat); err != nil {
			return err
		}
	}

	crc := crc32.NewIEEE()
	_, _ = crc.Write(hdr[4:12]) // chunk type "fdAT" + 4-byte sequence number
	if len(idat) > 0 {
		_, _ = crc.Write(idat)
	}
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], crc.Sum32())
	_, err := w.Write(crcBuf[:])
	return err
}

// Compile-time guarantee png package is referenced if needed for documentation/consistency.
var _ = png.BestSpeed
