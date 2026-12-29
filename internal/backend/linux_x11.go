//go:build linux

package backend

import (
	"context"
	"fmt"
	"image"
	"os"
	"os/exec"
	"sync"

	"flashsnap/internal/platform"
	"flashsnap/internal/x11"
)

// New creates the pure-Go Linux X11 backend (zero CGO, zero glibc dependency).
func New() (platform.Backend, error) {
	conn, err := x11.Open()
	if err != nil {
		return nil, err
	}
	return &linuxX11Backend{conn: conn}, nil
}

type linuxX11Backend struct {
	mu   sync.Mutex
	conn *x11.Conn
}

func (b *linuxX11Backend) Name() string {
	return "linux-x11"
}

func (b *linuxX11Backend) ScreenBounds() (platform.Rect, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.conn.ScreenBounds(), nil
}

func (b *linuxX11Backend) Monitors() ([]platform.Monitor, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.conn.Monitors()
}

func (b *linuxX11Backend) CaptureRect(r platform.Rect, includeCursor bool) (*image.RGBA, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.conn.CaptureRect(r, includeCursor)
}

func (b *linuxX11Backend) CaptureInto(r platform.Rect, dst *image.RGBA, includeCursor bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.conn.CaptureInto(r, dst, includeCursor)
}

func (b *linuxX11Backend) SelectRegion(opts platform.SelectOptions) (platform.SelectResult, error) {
	return x11.SelectRegion(opts)
}

func (b *linuxX11Backend) OpenRecordingOverlay(region platform.Rect, initial platform.HUDState) (platform.RecordingOverlay, error) {
	return x11.OpenRecordingOverlay(region, initial)
}

func (b *linuxX11Backend) ScrollAt(x, y int, delta int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.conn.ScrollAt(x, y, delta)
}

// SetClipboard spawns a lightweight self-terminating background clipboard helper
// process so X11 clipboard ownership survives after a one-shot CLI exits.
func (b *linuxX11Backend) SetClipboard(payload platform.ClipboardPayload) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate executable for clipboard helper: %w", err)
	}
	tmp, err := os.CreateTemp("", "flashsnap-clip-*.bin")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	var mode string
	var data []byte
	switch {
	case len(payload.GIF) > 0:
		mode = "gif"
		data = payload.GIF
	case len(payload.PNG) > 0:
		mode = "png"
		data = payload.PNG
	case payload.FileURI != "":
		mode = "uri"
		data = []byte(payload.FileURI)
	default:
		mode = "text"
		data = []byte(payload.Text)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	tmp.Close()

	args := []string{"__clip-serve", "--mode", mode, "--file", tmpPath}
	if payload.FileURI != "" && mode != "uri" {
		args = append(args, "--uri", payload.FileURI)
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("start clipboard helper: %w", err)
	}
	_ = cmd.Process.Release()
	return nil
}

func (b *linuxX11Backend) ServeClipboard(ctx context.Context, payload platform.ClipboardPayload) error {
	return x11.ServeClipboard(ctx, payload)
}

func (b *linuxX11Backend) PinImage(img *image.RGBA, pos platform.Rect) error {
	return x11.PinImage(img, pos)
}

func (b *linuxX11Backend) ListenHotkeys(ctx context.Context, bindings []platform.HotkeyBinding) (<-chan platform.HotkeyEvent, error) {
	return x11.ListenHotkeys(ctx, bindings)
}

func (b *linuxX11Backend) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn != nil {
		b.conn.Close()
		b.conn = nil
	}
	return nil
}
