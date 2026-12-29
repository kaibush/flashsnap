//go:build darwin

package backend

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"os"
	"os/exec"

	"flashsnap/internal/platform"
)

// New creates the macOS backend using native screencapture & pbcopy/osascript tools.
func New() (platform.Backend, error) {
	return &darwinBackend{}, nil
}

type darwinBackend struct{}

func (b *darwinBackend) Name() string { return "darwin" }

func (b *darwinBackend) ScreenBounds() (platform.Rect, error) {
	img, err := b.captureViaCmd(platform.Rect{}, false)
	if err != nil {
		return platform.Rect{}, err
	}
	return platform.Rect{X: 0, Y: 0, W: img.Bounds().Dx(), H: img.Bounds().Dy()}, nil
}

func (b *darwinBackend) Monitors() ([]platform.Monitor, error) {
	r, err := b.ScreenBounds()
	if err != nil {
		return nil, err
	}
	return []platform.Monitor{{Name: "Main", Bounds: r, Primary: true}}, nil
}

func (b *darwinBackend) captureViaCmd(r platform.Rect, includeCursor bool) (*image.RGBA, error) {
	tmp, err := os.CreateTemp("", "flashsnap-mac-*.png")
	if err != nil {
		return nil, err
	}
	path := tmp.Name()
	tmp.Close()
	defer os.Remove(path)

	args := []string{"-x", "-t", "png"}
	if includeCursor {
		args = append(args, "-C")
	}
	if !r.Empty() {
		args = append(args, "-R", fmt.Sprintf("%d,%d,%d,%d", r.X, r.Y, r.W, r.H))
	}
	args = append(args, path)
	if out, err := exec.Command("screencapture", args...).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("screencapture: %v (%s)", err, string(out))
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	rgba := image.NewRGBA(image.Rect(0, 0, dec.Bounds().Dx(), dec.Bounds().Dy()))
	draw.Draw(rgba, rgba.Bounds(), dec, dec.Bounds().Min, draw.Src)
	return rgba, nil
}

func (b *darwinBackend) CaptureRect(r platform.Rect, includeCursor bool) (*image.RGBA, error) {
	return b.captureViaCmd(r.Normalize(), includeCursor)
}

func (b *darwinBackend) CaptureInto(r platform.Rect, dst *image.RGBA, includeCursor bool) error {
	img, err := b.CaptureRect(r, includeCursor)
	if err != nil {
		return err
	}
	draw.Draw(dst, dst.Bounds(), img, image.Point{}, draw.Src)
	return nil
}

func (b *darwinBackend) SelectRegion(opts platform.SelectOptions) (platform.SelectResult, error) {
	tmp, err := os.CreateTemp("", "flashsnap-mac-sel-*.png")
	if err != nil {
		return platform.SelectResult{}, err
	}
	path := tmp.Name()
	tmp.Close()
	defer os.Remove(path)

	if err := exec.Command("screencapture", "-i", "-t", "png", path).Run(); err != nil {
		return platform.SelectResult{Action: platform.ActionCancel}, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return platform.SelectResult{Action: platform.ActionCancel}, nil
	}
	dec, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return platform.SelectResult{}, err
	}
	rgba := image.NewRGBA(image.Rect(0, 0, dec.Bounds().Dx(), dec.Bounds().Dy()))
	draw.Draw(rgba, rgba.Bounds(), dec, dec.Bounds().Min, draw.Src)
	act := platform.ActionCopy
	switch opts.InitialMode {
	case "gif":
		act = platform.ActionGIF
	case "apng":
		act = platform.ActionAPNG
	case "long":
		act = platform.ActionLong
	case "video":
		act = platform.ActionVideo
	}
	return platform.SelectResult{
		Action: act,
		Region: platform.Rect{X: 0, Y: 0, W: rgba.Bounds().Dx(), H: rgba.Bounds().Dy()},
		Image:  rgba,
	}, nil
}

type noopOverlay struct{ ch chan platform.HUDAction }

func (n *noopOverlay) Update(platform.HUDState) error    { return nil }
func (n *noopOverlay) Events() <-chan platform.HUDAction { return n.ch }
func (n *noopOverlay) PointerInHUD() bool                { return false }
func (n *noopOverlay) Close() error                      { return nil }

func (b *darwinBackend) OpenRecordingOverlay(_ platform.Rect, _ platform.HUDState) (platform.RecordingOverlay, error) {
	return &noopOverlay{ch: make(chan platform.HUDAction)}, nil
}

func (b *darwinBackend) ScrollAt(_, _ int, _ int) error {
	return fmt.Errorf("auto-scroll synthetic wheel requires Linux X11 or Windows; use --manual on macOS")
}

func (b *darwinBackend) SetClipboard(payload platform.ClipboardPayload) error {
	if len(payload.PNG) > 0 {
		tmp, err := os.CreateTemp("", "flashsnap-clip-*.png")
		if err != nil {
			return err
		}
		path := tmp.Name()
		_, werr := tmp.Write(payload.PNG)
		tmp.Close()
		defer os.Remove(path)
		if werr != nil {
			return werr
		}
		script := fmt.Sprintf(`set the clipboard to (read (POSIX file %q) as «class PNGf»)`, path)
		return exec.Command("osascript", "-e", script).Run()
	}
	text := payload.Text
	if text == "" {
		text = payload.FileURI
	}
	cmd := exec.Command("pbcopy")
	cmd.Stdin = bytes.NewBufferString(text)
	return cmd.Run()
}

func (b *darwinBackend) ServeClipboard(ctx context.Context, payload platform.ClipboardPayload) error {
	if err := b.SetClipboard(payload); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

func (b *darwinBackend) PinImage(_ *image.RGBA, _ platform.Rect) error {
	return fmt.Errorf("pin window is currently implemented on Linux X11")
}

func (b *darwinBackend) ListenHotkeys(ctx context.Context, _ []platform.HotkeyBinding) (<-chan platform.HotkeyEvent, error) {
	ch := make(chan platform.HotkeyEvent)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch, nil
}

func (b *darwinBackend) Close() error { return nil }
