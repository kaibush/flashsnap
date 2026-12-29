package encode

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// VideoOptions configures screen video recording.
type VideoOptions struct {
	FPS         int
	Format      string // "mp4", "webm", "mkv", "avi"
	CRF         int
	Preset      string
	Audio       bool
	AudioSource string
	JPEGQuality int
}

// VideoRecorder streams RGBA frames to a video file on disk.
type VideoRecorder interface {
	WriteFrame(img *image.RGBA) error
	Close() error
	Backend() string
	OutputPath() string
	FrameCount() int
}

// HasFFmpeg reports whether the ffmpeg binary is available in PATH.
func HasFFmpeg() bool {
	_, err := exec.LookPath("ffmpeg")
	return err == nil
}

// NewVideoRecorder opens a video recorder writing frames of size (width, height) to path.
// When opts.Format != "avi" and ffmpeg is installed, a streaming ffmpeg encoder is used.
// Otherwise, the built-in zero-dependency pure-Go MJPEG-in-AVI writer is used, adjusting
// the output extension to .avi if needed (inspectable via OutputPath()).
func NewVideoRecorder(path string, width, height int, opts VideoOptions) (VideoRecorder, error) {
	if path == "" {
		return nil, errors.New("video recorder: empty output path")
	}
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("video recorder: invalid dimensions %dx%d", width, height)
	}

	if opts.FPS <= 0 {
		opts.FPS = 30
	}
	if opts.CRF <= 0 || opts.CRF > 51 {
		opts.CRF = 23
	}
	if strings.TrimSpace(opts.Preset) == "" {
		opts.Preset = "ultrafast"
	}
	if opts.JPEGQuality <= 0 {
		opts.JPEGQuality = 82
	} else if opts.JPEGQuality > 100 {
		opts.JPEGQuality = 100
	}

	format := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(opts.Format)), ".")
	if format == "" {
		format = strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
	}
	if format == "" {
		format = "mp4"
	}
	opts.Format = format

	if format != "avi" && HasFFmpeg() {
		return newFFmpegRecorder(path, width, height, opts)
	}

	aviPath := ensureAVIExtension(path)
	return newAVIRecorder(aviPath, width, height, opts)
}

func ensureAVIExtension(path string) string {
	ext := filepath.Ext(path)
	if strings.EqualFold(ext, ".avi") {
		return path
	}
	if ext != "" {
		return strings.TrimSuffix(path, ext) + ".avi"
	}
	return path + ".avi"
}

// --- Streaming FFmpeg Backend ---

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type ffmpegRecorder struct {
	mu sync.Mutex

	path       string
	width      int
	height     int
	frameBytes int
	frameCount int
	closed     bool

	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stderr *lockedBuffer
	rowBuf []byte
}

func buildFFmpegArgs(path string, width, height int, opts VideoOptions, goos string) []string {
	args := []string{
		"-y",
		"-hide_banner",
		"-loglevel", "error",
		"-f", "rawvideo",
		"-pix_fmt", "rgba",
		"-s", fmt.Sprintf("%dx%d", width, height),
		"-r", strconv.Itoa(opts.FPS),
		"-i", "pipe:0",
	}

	if opts.Audio && goos == "linux" {
		src := strings.TrimSpace(opts.AudioSource)
		if src == "" {
			src = "default"
		}
		args = append(args, "-f", "pulse", "-i", src)
	}

	// Pad odd dimensions to even so yuv420p encoders (libx264/libvpx) never fail.
	args = append(args, "-vf", "pad=ceil(iw/2)*2:ceil(ih/2)*2")

	switch opts.Format {
	case "webm":
		args = append(args,
			"-c:v", "libvpx-vp9",
			"-crf", strconv.Itoa(opts.CRF),
			"-b:v", "0",
			"-deadline", "realtime",
			"-cpu-used", "8",
			"-pix_fmt", "yuv420p",
		)
		if opts.Audio && goos == "linux" {
			args = append(args, "-c:a", "libopus", "-b:a", "128k", "-shortest")
		}
	case "mkv":
		args = append(args,
			"-c:v", "libx264",
			"-preset", opts.Preset,
			"-crf", strconv.Itoa(opts.CRF),
			"-pix_fmt", "yuv420p",
		)
		if opts.Audio && goos == "linux" {
			args = append(args, "-c:a", "aac", "-b:a", "128k", "-shortest")
		}
	default: // "mp4"
		args = append(args,
			"-c:v", "libx264",
			"-preset", opts.Preset,
			"-crf", strconv.Itoa(opts.CRF),
			"-pix_fmt", "yuv420p",
			"-movflags", "+faststart",
		)
		if opts.Audio && goos == "linux" {
			args = append(args, "-c:a", "aac", "-b:a", "128k", "-shortest")
		}
	}

	args = append(args, path)
	return args
}

func newFFmpegRecorder(path string, width, height int, opts VideoOptions) (*ffmpegRecorder, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("ffmpeg recorder: create directory %s: %w", dir, err)
		}
	}

	args := buildFFmpegArgs(path, width, height, opts, runtime.GOOS)
	cmd := exec.Command("ffmpeg", args...)
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("ffmpeg recorder: stdin pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("ffmpeg recorder: start ffmpeg: %w", err)
	}

	return &ffmpegRecorder{
		path:       path,
		width:      width,
		height:     height,
		frameBytes: width * height * 4,
		cmd:        cmd,
		stdin:      stdin,
		stderr:     stderr,
	}, nil
}

func (r *ffmpegRecorder) WriteFrame(img *image.RGBA) error {
	if img == nil {
		return errors.New("ffmpeg recorder: nil frame")
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.closed {
		return errors.New("ffmpeg recorder: already closed")
	}

	var payload []byte
	b := img.Bounds()
	if b.Min == image.ZP && b.Dx() == r.width && b.Dy() == r.height && img.Stride == r.width*4 && len(img.Pix) >= r.frameBytes {
		payload = img.Pix[:r.frameBytes]
	} else {
		if len(r.rowBuf) != r.frameBytes {
			r.rowBuf = make([]byte, r.frameBytes)
		} else {
			clear(r.rowBuf)
		}
		copyW := b.Dx()
		if copyW > r.width {
			copyW = r.width
		}
		copyH := b.Dy()
		if copyH > r.height {
			copyH = r.height
		}
		rowBytes := copyW * 4
		for y := 0; y < copyH; y++ {
			sOff := img.PixOffset(b.Min.X, b.Min.Y+y)
			dOff := y * r.width * 4
			copy(r.rowBuf[dOff:dOff+rowBytes], img.Pix[sOff:sOff+rowBytes])
		}
		payload = r.rowBuf
	}

	if _, err := r.stdin.Write(payload); err != nil {
		msg := strings.TrimSpace(r.stderr.String())
		if msg != "" {
			return fmt.Errorf("ffmpeg recorder: write frame: %w (ffmpeg: %s)", err, msg)
		}
		return fmt.Errorf("ffmpeg recorder: write frame: %w", err)
	}

	r.frameCount++
	return nil
}

func (r *ffmpegRecorder) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.closed {
		return nil
	}
	r.closed = true

	closeErr := r.stdin.Close()
	waitErr := r.cmd.Wait()
	if waitErr != nil {
		msg := strings.TrimSpace(r.stderr.String())
		if msg != "" {
			return fmt.Errorf("ffmpeg recorder: %w (ffmpeg: %s)", waitErr, msg)
		}
		return fmt.Errorf("ffmpeg recorder: %w", waitErr)
	}
	if closeErr != nil {
		return fmt.Errorf("ffmpeg recorder: close stdin: %w", closeErr)
	}
	return nil
}

func (r *ffmpegRecorder) Backend() string    { return "ffmpeg" }
func (r *ffmpegRecorder) OutputPath() string { return r.path }

func (r *ffmpegRecorder) FrameCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.frameCount
}

// --- Zero-Dependency Pure-Go MJPEG-in-AVI 1.0 Writer ---

const (
	aviHeaderTotalSize = 224 // RIFF(12) + LIST hdrl(200) + LIST movi header(12)
	aviMoviFourCCPos   = 220 // byte offset of "movi" FourCC; idx1 chunk offsets are relative to this

	avifHasIndex  uint32 = 0x00000010
	aviifKeyFrame uint32 = 0x00000010
)

type aviIndexEntry struct {
	offset uint32 // offset relative to "movi" FourCC (first frame starts at 4)
	size   uint32 // unpadded JPEG byte length
}

type aviRecorder struct {
	mu sync.Mutex

	path        string
	width       int
	height      int
	fps         int
	jpegQuality int

	file         *os.File
	bw           *bufio.Writer
	jpegBuf      bytes.Buffer
	index        []aviIndexEntry
	moviDataSize uint64 // bytes written after "movi" FourCC (so movi LIST size = 4 + moviDataSize)
	maxFrameSize uint32
	closed       bool
}

func newAVIRecorder(path string, width, height int, opts VideoOptions) (*aviRecorder, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("avi recorder: create directory %s: %w", dir, err)
		}
	}

	f, err := os.Create(path)
	if err != nil {
		return nil, fmt.Errorf("avi recorder: create %s: %w", path, err)
	}

	rec := &aviRecorder{
		path:        path,
		width:       width,
		height:      height,
		fps:         opts.FPS,
		jpegQuality: opts.JPEGQuality,
		file:        f,
		bw:          bufio.NewWriterSize(f, 256*1024),
	}

	// Write initial 224-byte RIFF/AVI/hdrl/movi header (sizes and frame counts are patched in Close).
	hdr := rec.buildHeader(0, 0)
	if _, err := rec.bw.Write(hdr[:]); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("avi recorder: write header: %w", err)
	}

	return rec, nil
}

// buildHeader builds the exact 224-byte RIFF AVI 1.0 header prefix up to the start of movi chunks.
func (r *aviRecorder) buildHeader(riffSize uint32, moviListSize uint32) [aviHeaderTotalSize]byte {
	var h [aviHeaderTotalSize]byte
	frameCount := uint32(len(r.index))
	microSecPerFrame := uint32(math.Round(1_000_000.0 / float64(r.fps)))
	maxBytesPerSec64 := uint64(r.maxFrameSize) * uint64(r.fps)
	if maxBytesPerSec64 > math.MaxUint32 {
		maxBytesPerSec64 = math.MaxUint32
	}
	maxBytesPerSec := uint32(maxBytesPerSec64)

	// RIFF header (bytes 0..11)
	copy(h[0:4], "RIFF")
	binary.LittleEndian.PutUint32(h[4:8], riffSize)
	copy(h[8:12], "AVI ")

	// LIST hdrl (bytes 12..211; size = 4 + 64 + 124 = 192)
	copy(h[12:16], "LIST")
	binary.LittleEndian.PutUint32(h[16:20], 192)
	copy(h[20:24], "hdrl")

	// avih chunk (bytes 24..87; 8 header + 56 payload)
	copy(h[24:28], "avih")
	binary.LittleEndian.PutUint32(h[28:32], 56)
	binary.LittleEndian.PutUint32(h[32:36], microSecPerFrame) // dwMicroSecPerFrame
	binary.LittleEndian.PutUint32(h[36:40], maxBytesPerSec)   // dwMaxBytesPerSec
	binary.LittleEndian.PutUint32(h[40:44], 0)                // dwPaddingGranularity
	binary.LittleEndian.PutUint32(h[44:48], avifHasIndex)     // dwFlags
	binary.LittleEndian.PutUint32(h[48:52], frameCount)       // dwTotalFrames
	binary.LittleEndian.PutUint32(h[52:56], 0)                // dwInitialFrames
	binary.LittleEndian.PutUint32(h[56:60], 1)                // dwStreams
	binary.LittleEndian.PutUint32(h[60:64], r.maxFrameSize)   // dwSuggestedBufferSize
	binary.LittleEndian.PutUint32(h[64:68], uint32(r.width))  // dwWidth
	binary.LittleEndian.PutUint32(h[68:72], uint32(r.height)) // dwHeight
	// bytes 72..87: dwReserved[4] = 0

	// LIST strl (bytes 88..211; size = 4 + 64 + 48 = 116)
	copy(h[88:92], "LIST")
	binary.LittleEndian.PutUint32(h[92:96], 116)
	copy(h[96:100], "strl")

	// strh chunk (bytes 100..163; 8 header + 56 payload)
	copy(h[100:104], "strh")
	binary.LittleEndian.PutUint32(h[104:108], 56)
	copy(h[108:112], "vids")                                    // fccType
	copy(h[112:116], "MJPG")                                    // fccHandler
	binary.LittleEndian.PutUint32(h[116:120], 0)                // dwFlags
	binary.LittleEndian.PutUint16(h[120:122], 0)                // wPriority
	binary.LittleEndian.PutUint16(h[122:124], 0)                // wLanguage
	binary.LittleEndian.PutUint32(h[124:128], 0)                // dwInitialFrames
	binary.LittleEndian.PutUint32(h[128:132], 1)                // dwScale
	binary.LittleEndian.PutUint32(h[132:136], uint32(r.fps))    // dwRate
	binary.LittleEndian.PutUint32(h[136:140], 0)                // dwStart
	binary.LittleEndian.PutUint32(h[140:144], frameCount)       // dwLength
	binary.LittleEndian.PutUint32(h[144:148], r.maxFrameSize)   // dwSuggestedBufferSize
	binary.LittleEndian.PutUint32(h[148:152], 0xFFFFFFFF)       // dwQuality (default)
	binary.LittleEndian.PutUint32(h[152:156], 0)                // dwSampleSize (variable)
	binary.LittleEndian.PutUint16(h[156:158], 0)                // rcFrame.left
	binary.LittleEndian.PutUint16(h[158:160], 0)                // rcFrame.top
	binary.LittleEndian.PutUint16(h[160:162], uint16(r.width))  // rcFrame.right
	binary.LittleEndian.PutUint16(h[162:164], uint16(r.height)) // rcFrame.bottom

	// strf chunk (bytes 164..211; 8 header + 40 BITMAPINFOHEADER)
	copy(h[164:168], "strf")
	binary.LittleEndian.PutUint32(h[168:172], 40)
	binary.LittleEndian.PutUint32(h[172:176], 40)                         // biSize
	binary.LittleEndian.PutUint32(h[176:180], uint32(int32(r.width)))     // biWidth
	binary.LittleEndian.PutUint32(h[180:184], uint32(int32(r.height)))    // biHeight
	binary.LittleEndian.PutUint16(h[184:186], 1)                          // biPlanes
	binary.LittleEndian.PutUint16(h[186:188], 24)                         // biBitCount
	copy(h[188:192], "MJPG")                                              // biCompression
	binary.LittleEndian.PutUint32(h[192:196], uint32(r.width*r.height*3)) // biSizeImage
	// bytes 196..211: biXPelsPerMeter, biYPelsPerMeter, biClrUsed, biClrImportant = 0

	// LIST movi header (bytes 212..223)
	copy(h[212:216], "LIST")
	binary.LittleEndian.PutUint32(h[216:220], moviListSize)
	copy(h[220:224], "movi")

	return h
}

func (r *aviRecorder) WriteFrame(img *image.RGBA) error {
	if img == nil {
		return errors.New("avi recorder: nil frame")
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.closed {
		return errors.New("avi recorder: already closed")
	}

	src := img
	if img.Bounds().Dx() != r.width || img.Bounds().Dy() != r.height {
		src = fitRGBA(img, r.width, r.height)
	}

	r.jpegBuf.Reset()
	if err := jpeg.Encode(&r.jpegBuf, src, &jpeg.Options{Quality: r.jpegQuality}); err != nil {
		return fmt.Errorf("avi recorder: encode jpeg frame: %w", err)
	}
	payload := r.jpegBuf.Bytes()
	payloadLen := uint32(len(payload))
	pad := len(payload) & 1

	// Guard standard RIFF AVI 1.0 32-bit size limit (~4 GB).
	nextMoviSize := r.moviDataSize + 8 + uint64(payloadLen) + uint64(pad)
	estTotal := uint64(aviHeaderTotalSize) + nextMoviSize + 8 + uint64(len(r.index)+1)*16
	if estTotal > math.MaxUint32 {
		return errors.New("avi recorder: AVI 1.0 4GB file size limit reached")
	}

	// Offset of this "00dc" chunk relative to the "movi" FourCC (byte 220).
	chunkOffset := uint32(4 + r.moviDataSize)

	var chunkHdr [8]byte
	copy(chunkHdr[0:4], "00dc")
	binary.LittleEndian.PutUint32(chunkHdr[4:8], payloadLen)
	if _, err := r.bw.Write(chunkHdr[:]); err != nil {
		return fmt.Errorf("avi recorder: write chunk header: %w", err)
	}
	if _, err := r.bw.Write(payload); err != nil {
		return fmt.Errorf("avi recorder: write frame payload: %w", err)
	}
	if pad == 1 {
		if err := r.bw.WriteByte(0); err != nil {
			return fmt.Errorf("avi recorder: write pad byte: %w", err)
		}
	}

	r.index = append(r.index, aviIndexEntry{
		offset: chunkOffset,
		size:   payloadLen,
	})
	r.moviDataSize = nextMoviSize
	if payloadLen > r.maxFrameSize {
		r.maxFrameSize = payloadLen
	}
	return nil
}

func (r *aviRecorder) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.closed {
		return nil
	}
	r.closed = true

	// Write idx1 index table.
	idx1DataSize := uint32(len(r.index) * 16)
	var idxHdr [8]byte
	copy(idxHdr[0:4], "idx1")
	binary.LittleEndian.PutUint32(idxHdr[4:8], idx1DataSize)
	if _, err := r.bw.Write(idxHdr[:]); err != nil {
		_ = r.file.Close()
		return fmt.Errorf("avi recorder: write idx1 header: %w", err)
	}

	var entryBuf [16]byte
	copy(entryBuf[0:4], "00dc")
	binary.LittleEndian.PutUint32(entryBuf[4:8], aviifKeyFrame)
	for _, e := range r.index {
		binary.LittleEndian.PutUint32(entryBuf[8:12], e.offset)
		binary.LittleEndian.PutUint32(entryBuf[12:16], e.size)
		if _, err := r.bw.Write(entryBuf[:]); err != nil {
			_ = r.file.Close()
			return fmt.Errorf("avi recorder: write idx1 entry: %w", err)
		}
	}

	if err := r.bw.Flush(); err != nil {
		_ = r.file.Close()
		return fmt.Errorf("avi recorder: flush: %w", err)
	}

	moviListSize := uint32(4 + r.moviDataSize)
	totalFileSize := uint64(aviHeaderTotalSize) + r.moviDataSize + 8 + uint64(idx1DataSize)
	riffSize := uint32(totalFileSize - 8)

	// Patch complete RIFF/AVI/hdrl/movi header at file offset 0.
	hdr := r.buildHeader(riffSize, moviListSize)
	if _, err := r.file.WriteAt(hdr[:], 0); err != nil {
		_ = r.file.Close()
		return fmt.Errorf("avi recorder: patch header: %w", err)
	}

	if err := r.file.Close(); err != nil {
		return fmt.Errorf("avi recorder: close file: %w", err)
	}
	return nil
}

func (r *aviRecorder) Backend() string    { return "avi" }
func (r *aviRecorder) OutputPath() string { return r.path }

func (r *aviRecorder) FrameCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.index)
}
