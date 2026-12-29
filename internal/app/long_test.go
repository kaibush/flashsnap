package app

import (
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"flashsnap/internal/config"
	"flashsnap/internal/platform"
)

type mockOverlay struct {
	mu       sync.Mutex
	states   []platform.HUDState
	inHUD    atomic.Bool
	events   chan platform.HUDAction
	onUpdate func(st platform.HUDState)
}

func newMockOverlay() *mockOverlay {
	return &mockOverlay{events: make(chan platform.HUDAction, 8)}
}

func (m *mockOverlay) Update(st platform.HUDState) error {
	m.mu.Lock()
	m.states = append(m.states, st)
	cb := m.onUpdate
	m.mu.Unlock()
	if cb != nil {
		cb(st)
	}
	return nil
}

func (m *mockOverlay) Events() <-chan platform.HUDAction { return m.events }
func (m *mockOverlay) PointerInHUD() bool                { return m.inHUD.Load() }
func (m *mockOverlay) Close() error                      { return nil }

type mockLongBackend struct {
	mu            sync.Mutex
	page          *image.RGBA
	viewW, viewH  int
	scrollY       int
	maxScrollY    int
	autoWorks     bool
	scrollStep    int
	scrollCalls   atomic.Int32
	overlay       *mockOverlay
	lastClipboard platform.ClipboardPayload
	clipCalls     atomic.Int32
}

func makeTexturedPage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		band := y / 24
		for x := 0; x < w; x++ {
			r := uint8((y*3 + x*5 + band*37) % 251)
			g := uint8((y*7 + x*2 + band*53) % 241)
			b := uint8((y*11 + x*3 + band*71) % 233)
			if (x/16+y/24)%3 == 0 {
				r, g = 255-r, 255-g
			}
			img.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	return img
}

func (b *mockLongBackend) Name() string { return "mock" }
func (b *mockLongBackend) ScreenBounds() (platform.Rect, error) {
	return platform.Rect{X: 0, Y: 0, W: b.viewW, H: b.viewH}, nil
}
func (b *mockLongBackend) Monitors() ([]platform.Monitor, error) { return nil, nil }

func (b *mockLongBackend) renderCurrent(dst *image.RGBA) {
	b.mu.Lock()
	sy := b.scrollY
	b.mu.Unlock()
	for y := 0; y < b.viewH; y++ {
		srcOff := (sy + y) * b.page.Stride
		dstOff := y * dst.Stride
		copy(dst.Pix[dstOff:dstOff+b.viewW*4], b.page.Pix[srcOff:srcOff+b.viewW*4])
	}
}

func (b *mockLongBackend) CaptureRect(r platform.Rect, _ bool) (*image.RGBA, error) {
	img := image.NewRGBA(image.Rect(0, 0, r.W, r.H))
	b.renderCurrent(img)
	return img, nil
}

func (b *mockLongBackend) CaptureInto(_ platform.Rect, dst *image.RGBA, _ bool) error {
	b.renderCurrent(dst)
	return nil
}

func (b *mockLongBackend) SelectRegion(_ platform.SelectOptions) (platform.SelectResult, error) {
	return platform.SelectResult{}, nil
}

func (b *mockLongBackend) OpenRecordingOverlay(_ platform.Rect, _ platform.HUDState) (platform.RecordingOverlay, error) {
	return b.overlay, nil
}

func (b *mockLongBackend) ScrollAt(_, _ int, _ int) error {
	b.scrollCalls.Add(1)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.autoWorks {
		b.scrollY += b.scrollStep
		if b.scrollY > b.maxScrollY {
			b.scrollY = b.maxScrollY
		}
	}
	return nil
}

func (b *mockLongBackend) SetClipboard(p platform.ClipboardPayload) error {
	b.mu.Lock()
	b.lastClipboard = p
	b.mu.Unlock()
	b.clipCalls.Add(1)
	return nil
}
func (b *mockLongBackend) ServeClipboard(_ context.Context, _ platform.ClipboardPayload) error {
	return nil
}
func (b *mockLongBackend) PinImage(_ *image.RGBA, _ platform.Rect) error { return nil }
func (b *mockLongBackend) ListenHotkeys(_ context.Context, _ []platform.HotkeyBinding) (<-chan platform.HotkeyEvent, error) {
	return nil, nil
}
func (b *mockLongBackend) Close() error { return nil }

func newMockApp(t *testing.T, be platform.Backend) *App {
	t.Helper()
	cfg := config.Default()
	cfg.Notify = false
	cfg.OutputDir = t.TempDir()
	cfg.Long.ScrollDelayMs = 50
	cfg.Long.ManualPollMs = 40
	return &App{
		cfg:     cfg,
		cfgPath: filepath.Join(t.TempDir(), "config.json"),
		be:      be,
	}
}

func decodePNGHeight(t *testing.T, path string) int {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return img.Bounds().Dy()
}

func TestCaptureLongAutoScrollEndOfPage(t *testing.T) {
	const (
		w      = 320
		viewH  = 240
		totalH = 600
	)
	ov := newMockOverlay()
	be := &mockLongBackend{
		page:       makeTexturedPage(w, totalH),
		viewW:      w,
		viewH:      viewH,
		maxScrollY: totalH - viewH,
		autoWorks:  true,
		scrollStep: 120,
		overlay:    ov,
	}
	a := newMockApp(t, be)

	out := filepath.Join(t.TempDir(), "auto.png")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	gotPath, err := a.CaptureLong(ctx, LongCaptureOptions{
		Region:        platform.Rect{X: 0, Y: 0, W: w, H: viewH},
		ScrollDelayMs: 50,
		OutputPath:    out,
		CopyImage:     false,
	})
	if err != nil {
		t.Fatalf("CaptureLong failed: %v", err)
	}
	if gotPath != out {
		t.Fatalf("path = %q, want %q", gotPath, out)
	}
	if h := decodePNGHeight(t, out); h != totalH {
		t.Fatalf("stitched height = %d, want %d", h, totalH)
	}
}

func TestCaptureLongAutoBlockedFallsBackToManualInsteadOfAborting(t *testing.T) {
	const (
		w      = 320
		viewH  = 240
		totalH = 480
	)
	ov := newMockOverlay()
	be := &mockLongBackend{
		page:       makeTexturedPage(w, totalH),
		viewW:      w,
		viewH:      viewH,
		maxScrollY: totalH - viewH,
		autoWorks:  false, // target window ignores XTest wheel
		overlay:    ov,
	}

	fellBackToManual := make(chan struct{}, 1)
	var manualNotified atomic.Bool
	ov.onUpdate = func(st platform.HUDState) {
		if st.Manual && manualNotified.CompareAndSwap(false, true) {
			fellBackToManual <- struct{}{}
		}
	}

	a := newMockApp(t, be)
	out := filepath.Join(t.TempDir(), "fallback.png")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	doneCh := make(chan error, 1)
	go func() {
		_, err := a.CaptureLong(ctx, LongCaptureOptions{
			Region:        platform.Rect{X: 0, Y: 0, W: w, H: viewH},
			ScrollDelayMs: 50,
			OutputPath:    out,
			CopyImage:     false,
		})
		doneCh <- err
	}()

	// Wait until auto-scroll detects zero movement and seamlessly switches to manual mode.
	select {
	case <-fellBackToManual:
	case err := <-doneCh:
		t.Fatalf("CaptureLong exited prematurely instead of falling back to manual mode (err=%v)", err)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fallback to manual mode")
	}

	// Simulate user manually scrolling twice, then clicking Done.
	be.mu.Lock()
	be.scrollY = 120
	be.mu.Unlock()
	time.Sleep(100 * time.Millisecond)

	be.mu.Lock()
	be.scrollY = 240
	be.mu.Unlock()
	time.Sleep(100 * time.Millisecond)

	ov.events <- platform.HUDStop

	if err := <-doneCh; err != nil {
		t.Fatalf("CaptureLong failed: %v", err)
	}
	if h := decodePNGHeight(t, out); h != totalH {
		t.Fatalf("manual stitched height = %d, want %d", h, totalH)
	}
}

func TestCaptureLongManualDoesNotExitOnIdlePolls(t *testing.T) {
	const (
		w      = 320
		viewH  = 240
		totalH = 360
	)
	ov := newMockOverlay()
	be := &mockLongBackend{
		page:       makeTexturedPage(w, totalH),
		viewW:      w,
		viewH:      viewH,
		maxScrollY: totalH - viewH,
		overlay:    ov,
	}
	a := newMockApp(t, be)
	manual := true
	out := filepath.Join(t.TempDir(), "manual.png")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	doneCh := make(chan error, 1)
	go func() {
		_, err := a.CaptureLong(ctx, LongCaptureOptions{
			Region:     platform.Rect{X: 0, Y: 0, W: w, H: viewH},
			Manual:     &manual,
			MaxFrames:  3, // far smaller than number of idle polls during 400ms!
			OutputPath: out,
			CopyImage:  false,
		})
		doneCh <- err
	}()

	// Stay idle for 400ms (~10 polls, way past MaxFrames=3). Must NOT exit!
	select {
	case err := <-doneCh:
		t.Fatalf("manual mode exited prematurely while idle (err=%v)", err)
	case <-time.After(400 * time.Millisecond):
	}

	be.mu.Lock()
	be.scrollY = 120
	be.mu.Unlock()
	time.Sleep(120 * time.Millisecond)
	ov.events <- platform.HUDStop

	if err := <-doneCh; err != nil {
		t.Fatalf("CaptureLong manual failed: %v", err)
	}
	if h := decodePNGHeight(t, out); h != totalH {
		t.Fatalf("stitched height = %d, want %d", h, totalH)
	}
}

func TestCaptureLongSkipsAutoScrollWhilePointerInHUD(t *testing.T) {
	const (
		w      = 320
		viewH  = 240
		totalH = 480
	)
	ov := newMockOverlay()
	ov.inHUD.Store(true)
	be := &mockLongBackend{
		page:       makeTexturedPage(w, totalH),
		viewW:      w,
		viewH:      viewH,
		maxScrollY: totalH - viewH,
		autoWorks:  true,
		scrollStep: 120,
		overlay:    ov,
	}
	a := newMockApp(t, be)
	out := filepath.Join(t.TempDir(), "hover.png")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	doneCh := make(chan error, 1)
	go func() {
		_, err := a.CaptureLong(ctx, LongCaptureOptions{
			Region:        platform.Rect{X: 0, Y: 0, W: w, H: viewH},
			ScrollDelayMs: 50,
			OutputPath:    out,
			CopyImage:     false,
		})
		doneCh <- err
	}()

	time.Sleep(450 * time.Millisecond)
	if calls := be.scrollCalls.Load(); calls != 0 {
		t.Fatalf("expected 0 ScrollAt calls while pointer is in HUD, got %d", calls)
	}
	ov.events <- platform.HUDStop
	if err := <-doneCh; err != nil {
		t.Fatalf("CaptureLong failed: %v", err)
	}
}

func TestCaptureLongClipboardOnlyNoDisk(t *testing.T) {
	const (
		w      = 240
		viewH  = 180
		totalH = 360
	)
	ov := newMockOverlay()
	be := &mockLongBackend{
		page:       makeTexturedPage(w, totalH),
		viewW:      w,
		viewH:      viewH,
		maxScrollY: totalH - viewH,
		autoWorks:  true,
		scrollStep: 180,
		overlay:    ov,
	}
	a := newMockApp(t, be)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	res, err := a.CaptureLong(ctx, LongCaptureOptions{
		Region:        platform.Rect{X: 0, Y: 0, W: w, H: viewH},
		ScrollDelayMs: 50,
		SaveMode:      "clipboard",
	})
	if err != nil {
		t.Fatalf("CaptureLong clipboard mode failed: %v", err)
	}
	if res != "clipboard" {
		t.Fatalf("expected result 'clipboard', got %q", res)
	}
	entries, _ := os.ReadDir(a.Config().OutputDir)
	if len(entries) != 0 {
		t.Fatalf("expected 0 files in OutputDir, got %d", len(entries))
	}
	be.mu.Lock()
	clip := be.lastClipboard
	be.mu.Unlock()
	if len(clip.PNG) < 8 || string(clip.PNG[:4]) != "\x89PNG" {
		t.Fatalf("expected valid PNG bytes in clipboard, got %d bytes", len(clip.PNG))
	}
}

func TestCaptureGIFClipboardModes(t *testing.T) {
	const (
		w     = 160
		viewH = 120
	)
	for _, mode := range []string{"memory", "clipboard", "both"} {
		t.Run(mode, func(t *testing.T) {
			ov := newMockOverlay()
			be := &mockLongBackend{
				page:    makeTexturedPage(w, viewH*2),
				viewW:   w,
				viewH:   viewH,
				overlay: ov,
			}
			a := newMockApp(t, be)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			res, err := a.CaptureGIF(ctx, GIFCaptureOptions{
				Region:      platform.Rect{X: 0, Y: 0, W: w, H: viewH},
				FPS:         10,
				MaxDuration: 250 * time.Millisecond,
				SaveMode:    mode,
			})
			if err != nil {
				t.Fatalf("CaptureGIF(%s) failed: %v", mode, err)
			}

			be.mu.Lock()
			clip := be.lastClipboard
			be.mu.Unlock()

			if len(clip.GIF) < 6 || string(clip.GIF[:6]) != "GIF89a" {
				t.Fatalf("mode %s: expected GIF89a bytes in clipboard, got %d bytes", mode, len(clip.GIF))
			}

			entries, _ := os.ReadDir(a.Config().OutputDir)
			switch mode {
			case "memory":
				if res != "clipboard" {
					t.Fatalf("memory mode result = %q, want clipboard", res)
				}
				if len(entries) != 0 {
					t.Fatalf("memory mode wrote %d files to OutputDir", len(entries))
				}
				if clip.FileURI != "" {
					t.Fatalf("memory mode should not set FileURI, got %q", clip.FileURI)
				}
			case "clipboard":
				if res != "clipboard" {
					t.Fatalf("clipboard mode result = %q, want clipboard", res)
				}
				if len(entries) != 0 {
					t.Fatalf("clipboard mode should keep OutputDir clean, got %d files", len(entries))
				}
				if clip.FileURI == "" {
					t.Fatalf("clipboard mode expected temp cache FileURI alongside image/gif")
				}
			case "both":
				if res == "" || res == "clipboard" {
					t.Fatalf("both mode expected saved path, got %q", res)
				}
				if len(entries) != 1 {
					t.Fatalf("both mode expected 1 file in OutputDir, got %d", len(entries))
				}
				if clip.FileURI == "" {
					t.Fatalf("both mode expected FileURI alongside image/gif")
				}
			}
		})
	}
}
