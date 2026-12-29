package app

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"flashsnap/internal/backend"
	"flashsnap/internal/config"
	"flashsnap/internal/encode"
	"flashsnap/internal/ipc"
	"flashsnap/internal/platform"
	"flashsnap/internal/settings"
	"flashsnap/internal/stitch"
	"flashsnap/internal/tray"
)

// ShotOptions controls static screenshot capture.
type ShotOptions struct {
	FullScreen    bool
	MonitorIndex  int // -1 = none
	Region        platform.Rect
	Delay         time.Duration
	IncludeCursor *bool
	Copy          bool
	Save          bool
	CopyAndSave   bool
	Pin           bool
	Format        string
	OutputPath    string
}

// GIFCaptureOptions controls GIF / APNG animated capture.
type GIFCaptureOptions struct {
	Region        platform.Rect
	FPS           int
	MaxDuration   time.Duration
	Scale         float64
	MaxColors     int
	Dither        *bool
	Format        string // "gif" or "apng"
	IncludeCursor *bool
	OutputPath    string
	SaveMode      string // "", "both", "clipboard", "memory", "disk"
	CopyURI       bool
	NoCopy        bool
}

// LongCaptureOptions controls long scrolling screenshot capture.
type LongCaptureOptions struct {
	Region        platform.Rect
	Manual        *bool
	ScrollTicks   int
	ScrollDelayMs int
	MaxFrames     int
	MaxHeight     int
	OutputPath    string
	SaveMode      string // "", "both", "clipboard", "disk"
	CopyImage     bool
	NoCopy        bool
	Format        string
}

// VideoCaptureOptions controls screen video recording.
type VideoCaptureOptions struct {
	Region        platform.Rect
	FPS           int
	MaxDuration   time.Duration
	Format        string
	CRF           int
	Preset        string
	Audio         *bool
	AudioSource   string
	IncludeCursor *bool
	OutputPath    string
	CopyURI       bool
}

// App orchestrates flashsnap workflows, daemon mode, hotkeys, IPC, tray, settings UI, and clipboard ownership.
type App struct {
	cfgMu    sync.RWMutex
	cfg      *config.Config
	cfgPath  string
	be       platform.Backend
	sockPath string
	isDaemon bool
	version  string
	noTray   bool

	busy atomic.Bool

	activeMu   sync.Mutex
	activeStop context.CancelFunc
	activeMode string

	clipMu     sync.Mutex
	clipCancel context.CancelFunc

	trayMu   sync.Mutex
	trayInst tray.Tray

	settingsMu  sync.Mutex
	settingsSrv *settings.Server

	reloadCh chan struct{}
}

// New initializes the application with config and platform backend.
func New(cfgPath string, isDaemon bool) (*App, error) {
	cfg, resolvedPath, err := config.EnsureDefault(cfgPath)
	if err != nil && cfg == nil {
		return nil, err
	}
	be, err := backend.New()
	if err != nil {
		return nil, fmt.Errorf("init display backend: %w", err)
	}
	return &App{
		cfg:      cfg,
		cfgPath:  resolvedPath,
		be:       be,
		sockPath: ipc.SocketPath(),
		isDaemon: isDaemon,
		version:  "1.0.0",
		reloadCh: make(chan struct{}, 4),
	}, nil
}

// SetVersion sets the application version string displayed in status and settings UI.
func (a *App) SetVersion(v string) {
	if v != "" {
		a.version = v
	}
}

// SetNoTray disables the system tray icon in daemon mode when true.
func (a *App) SetNoTray(v bool) {
	a.noTray = v
}

// Close releases platform resources, tray icon, settings server, and any active clipboard holder.
func (a *App) Close() error {
	a.settingsMu.Lock()
	if a.settingsSrv != nil {
		_ = a.settingsSrv.Close()
		a.settingsSrv = nil
	}
	a.settingsMu.Unlock()

	a.trayMu.Lock()
	if a.trayInst != nil {
		_ = a.trayInst.Close()
		a.trayInst = nil
	}
	a.trayMu.Unlock()

	a.clipMu.Lock()
	if a.clipCancel != nil {
		a.clipCancel()
		a.clipCancel = nil
	}
	a.clipMu.Unlock()
	if a.be != nil {
		return a.be.Close()
	}
	return nil
}

func (a *App) Config() *config.Config {
	a.cfgMu.RLock()
	defer a.cfgMu.RUnlock()
	cp := *a.cfg
	return &cp
}

func (a *App) ConfigPath() string        { return a.cfgPath }
func (a *App) Backend() platform.Backend { return a.be }
func (a *App) SocketPath() string        { return a.sockPath }

// ReloadConfig reloads config from disk.
func (a *App) ReloadConfig() error {
	cfg, err := config.Load(a.cfgPath)
	if err != nil {
		return err
	}
	a.cfgMu.Lock()
	a.cfg = cfg
	a.cfgMu.Unlock()
	return nil
}

// StopActive cancels any running GIF / Long / Video capture so it finalizes and saves immediately.
func (a *App) StopActive() bool {
	a.activeMu.Lock()
	fn := a.activeStop
	a.activeMu.Unlock()
	if fn != nil {
		fn()
		return true
	}
	return false
}

func (a *App) setActive(mode string, cancel context.CancelFunc) {
	a.activeMu.Lock()
	a.activeMode = mode
	a.activeStop = cancel
	a.activeMu.Unlock()
	a.refreshTray()
}

func (a *App) clearActive() {
	a.activeMu.Lock()
	a.activeMode = ""
	a.activeStop = nil
	a.activeMu.Unlock()
	a.refreshTray()
}

func (a *App) refreshTray() {
	a.trayMu.Lock()
	t := a.trayInst
	a.trayMu.Unlock()
	if t != nil {
		t.Refresh()
	}
}

func (a *App) trayBackend() string {
	a.trayMu.Lock()
	t := a.trayInst
	a.trayMu.Unlock()
	if t == nil {
		return "disabled"
	}
	return t.Backend()
}

func (a *App) triggerReload() {
	if a.reloadCh != nil {
		select {
		case a.reloadCh <- struct{}{}:
		default:
		}
	}
	a.refreshTray()
}

// OpenSettings lazily starts the local loopback visual settings web UI and optionally opens it in the browser.
func (a *App) OpenSettings(ctx context.Context, openBrowser bool) (string, error) {
	a.settingsMu.Lock()
	if a.settingsSrv == nil {
		a.settingsSrv = settings.NewServer(settings.Hooks{
			LoadConfig: func() (*config.Config, string, error) {
				return a.Config(), a.cfgPath, nil
			},
			SaveConfig: func(cfg *config.Config) error {
				if err := config.Save(a.cfgPath, cfg); err != nil {
					return err
				}
				if err := a.ReloadConfig(); err != nil {
					return err
				}
				if a.isDaemon {
					a.triggerReload()
				} else if ipc.IsRunning(a.sockPath) {
					_, _ = ipc.Send(a.sockPath, ipc.Request{Action: "reload"}, 2*time.Second)
				}
				return nil
			},
			ResetConfig: func() (*config.Config, error) {
				def := config.Default()
				if err := config.Save(a.cfgPath, def); err != nil {
					return nil, err
				}
				if err := a.ReloadConfig(); err != nil {
					return nil, err
				}
				if a.isDaemon {
					a.triggerReload()
				} else if ipc.IsRunning(a.sockPath) {
					_, _ = ipc.Send(a.sockPath, ipc.Request{Action: "reload"}, 2*time.Second)
				}
				return a.Config(), nil
			},
			TriggerAction: func(action string) (string, error) {
				switch action {
				case "open-dir":
					dir := a.Config().OutputDir
					if err := os.MkdirAll(dir, 0o755); err != nil {
						return "", err
					}
					if err := settings.OpenPath(dir); err != nil {
						return "", err
					}
					return "已打开保存目录: " + dir, nil
				case "install-autostart":
					desktop, service, err := InstallAutostart()
					if err != nil {
						return "", err
					}
					if service != "" {
						return fmt.Sprintf("已配置开机自启: %s (%s)", desktop, service), nil
					}
					return "已配置开机自启: " + desktop, nil
				case "stop":
					if a.isDaemon {
						if a.StopActive() {
							return "已停止当前录制", nil
						}
						return "当前没有进行中的录制", nil
					}
					if ipc.IsRunning(a.sockPath) {
						resp, err := ipc.Send(a.sockPath, ipc.Request{Action: "stop"}, 2*time.Second)
						if err != nil {
							return "", err
						}
						return resp.Message, nil
					}
					return "守护进程未运行", nil
				case "region", "fullscreen", "gif", "apng", "long", "video", "pin":
					if a.isDaemon {
						go a.dispatchAction(ctx, action)
						return "已触发 " + action, nil
					}
					if ipc.IsRunning(a.sockPath) {
						resp, err := ipc.Send(a.sockPath, ipc.Request{
							Action:  "trigger",
							Payload: map[string]string{"mode": action},
						}, 2*time.Second)
						if err == nil && resp.OK {
							return "已通过守护进程触发 " + action, nil
						}
					}
					go a.dispatchAction(ctx, action)
					return "已触发 " + action, nil
				default:
					return "", fmt.Errorf("未知操作: %s", action)
				}
			},
			GetStatus: func() settings.StatusInfo {
				running := a.isDaemon || ipc.IsRunning(a.sockPath)
				beName := ""
				if a.be != nil {
					beName = a.be.Name()
				}
				return settings.StatusInfo{
					Version:       a.version,
					Backend:       beName,
					ConfigPath:    a.cfgPath,
					DaemonRunning: running,
					ActiveState:   a.activeStatus(),
					HasFFmpeg:     encode.HasFFmpeg(),
				}
			},
		})
	}
	srv := a.settingsSrv
	a.settingsMu.Unlock()

	url, err := srv.Start(ctx)
	if err != nil {
		return "", err
	}
	if openBrowser {
		if berr := settings.OpenBrowser(url); berr != nil {
			log.Printf("[settings] open browser failed (%v); URL: %s", berr, url)
		}
	}
	return url, nil
}

func (a *App) activeStatus() string {
	a.activeMu.Lock()
	defer a.activeMu.Unlock()
	if a.activeMode == "" {
		return "idle"
	}
	return a.activeMode
}

// SetClipboard writes payload to clipboard:
// - inside daemon: serves directly in a managed goroutine (zero extra process)
// - in CLI mode: hands off to running daemon via IPC if available, else spawns lightweight helper
func (a *App) SetClipboard(payload platform.ClipboardPayload) error {
	if a.isDaemon {
		a.serveClipboardInDaemon(payload)
		return nil
	}
	if ipc.IsRunning(a.sockPath) {
		mime := "image/png"
		data := payload.PNG
		if len(payload.GIF) > 0 {
			mime = "image/gif"
			data = payload.GIF
		}
		req := ipc.Request{
			Action:  "set-clipboard",
			Payload: map[string]string{"text": payload.Text, "uri": payload.FileURI, "mime": mime},
			Data:    data,
		}
		if resp, err := ipc.Send(a.sockPath, req, 3*time.Second); err == nil && resp.OK {
			return nil
		}
	}
	return a.be.SetClipboard(payload)
}

func (a *App) serveClipboardInDaemon(payload platform.ClipboardPayload) {
	a.clipMu.Lock()
	if a.clipCancel != nil {
		a.clipCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.clipCancel = cancel
	a.clipMu.Unlock()

	go func() {
		if err := a.be.ServeClipboard(ctx, payload); err != nil && ctx.Err() == nil {
			log.Printf("[clipboard] error: %v", err)
		}
	}()
}

func (a *App) copyRGBA(img *image.RGBA) error {
	pngBytes, err := encode.EncodePNG(img, true)
	if err != nil {
		return err
	}
	payload := platform.ClipboardPayload{PNG: pngBytes}
	if runtime.GOOS == "windows" {
		if bmp, berr := encode.EncodeBMP(img); berr == nil {
			payload.BMP = bmp
		}
	}
	return a.SetClipboard(payload)
}

func (a *App) copyFilePath(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	return a.SetClipboard(platform.ClipboardPayload{
		FileURI: "file://" + abs,
		Text:    abs,
	})
}

func (a *App) notify(title, body string) {
	cfg := a.Config()
	if !cfg.Notify {
		return
	}
	if _, err := exec.LookPath("notify-send"); err != nil {
		return
	}
	go func() {
		_ = exec.Command("notify-send", "-a", "flashsnap", "-t", "2800", title, body).Run()
	}()
}

// CaptureShot executes static screenshot capture (interactive or non-interactive)
// and seamlessly dispatches to GIF/APNG/Long/Video/Pin if chosen in the overlay toolbar.
func (a *App) CaptureShot(ctx context.Context, opts ShotOptions) (string, error) {
	cfg := a.Config()
	if opts.Delay > 0 {
		select {
		case <-time.After(opts.Delay):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}

	includeCursor := cfg.CursorInShot
	if opts.IncludeCursor != nil {
		includeCursor = *opts.IncludeCursor
	}
	format := cfg.ImageFormat
	if opts.Format != "" {
		format = opts.Format
	}

	// Non-interactive direct capture paths (fullscreen, monitor, explicit region)
	if opts.FullScreen || opts.MonitorIndex >= 0 || !opts.Region.Empty() {
		region := opts.Region
		if opts.MonitorIndex >= 0 {
			mons, err := a.be.Monitors()
			if err != nil {
				return "", err
			}
			if opts.MonitorIndex >= len(mons) {
				return "", fmt.Errorf("monitor index %d out of range (found %d)", opts.MonitorIndex, len(mons))
			}
			region = mons[opts.MonitorIndex].Bounds
		} else if opts.FullScreen {
			b, err := a.be.ScreenBounds()
			if err != nil {
				return "", err
			}
			region = b
		}
		img, err := a.be.CaptureRect(region, includeCursor)
		if err != nil {
			return "", err
		}
		if opts.Pin {
			return a.launchPin(img, region)
		}
		return a.finalizeStaticImage(img, opts, format)
	}

	// Interactive overlay selection
	initialMode := "shot"
	if opts.Pin {
		initialMode = "pin"
	}
	res, err := a.be.SelectRegion(platform.SelectOptions{
		InitialMode:      initialMode,
		ShowWindowSnap:   true,
		AllowAnnotations: !opts.Pin,
	})
	if err != nil {
		return "", err
	}

	switch res.Action {
	case platform.ActionCancel:
		return "", nil
	case platform.ActionColor:
		if err := a.SetClipboard(platform.ClipboardPayload{Text: res.ColorHex}); err != nil {
			return "", err
		}
		msg := fmt.Sprintf("Copied color %s", res.ColorHex)
		a.notify("flashsnap", msg)
		return res.ColorHex, nil
	case platform.ActionGIF:
		return a.CaptureGIF(ctx, GIFCaptureOptions{Region: res.Region, Format: "gif", CopyURI: true})
	case platform.ActionAPNG:
		return a.CaptureGIF(ctx, GIFCaptureOptions{Region: res.Region, Format: "apng", CopyURI: true})
	case platform.ActionLong:
		return a.CaptureLong(ctx, LongCaptureOptions{Region: res.Region, CopyImage: true})
	case platform.ActionVideo:
		return a.CaptureVideo(ctx, VideoCaptureOptions{Region: res.Region, CopyURI: true})
	case platform.ActionPin:
		img := res.Image
		if img == nil {
			img, err = a.be.CaptureRect(res.Region, includeCursor)
			if err != nil {
				return "", err
			}
		}
		return a.launchPin(img, res.Region)
	case platform.ActionCopy:
		img := res.Image
		if img == nil {
			img, err = a.be.CaptureRect(res.Region, includeCursor)
			if err != nil {
				return "", err
			}
		}
		if opts.Save || opts.OutputPath != "" || cfg.DefaultShotAction == "both" {
			opts.CopyAndSave = true
			return a.finalizeStaticImage(img, opts, format)
		}
		if cfg.DefaultShotAction == "save" && !opts.Copy {
			opts.Save = true
			return a.finalizeStaticImage(img, opts, format)
		}
		if err := a.copyRGBA(img); err != nil {
			return "", err
		}
		msg := fmt.Sprintf("Copied %dx%d screenshot to clipboard", img.Bounds().Dx(), img.Bounds().Dy())
		a.notify("flashsnap", msg)
		return "clipboard", nil
	case platform.ActionSave:
		img := res.Image
		if img == nil {
			img, err = a.be.CaptureRect(res.Region, includeCursor)
			if err != nil {
				return "", err
			}
		}
		opts.Save = true
		opts.Copy = false
		return a.finalizeStaticImage(img, opts, format)
	case platform.ActionCopyAndSave:
		img := res.Image
		if img == nil {
			img, err = a.be.CaptureRect(res.Region, includeCursor)
			if err != nil {
				return "", err
			}
		}
		opts.CopyAndSave = true
		return a.finalizeStaticImage(img, opts, format)
	default:
		return "", nil
	}
}

func (a *App) finalizeStaticImage(img *image.RGBA, opts ShotOptions, format string) (string, error) {
	cfg := a.Config()
	doCopy := opts.Copy || opts.CopyAndSave
	doSave := opts.Save || opts.CopyAndSave || opts.OutputPath != ""
	if !doCopy && !doSave {
		switch cfg.DefaultShotAction {
		case "save":
			doSave = true
		case "both":
			doCopy = true
			doSave = true
		default:
			doCopy = true
		}
	}

	var savedPath string
	if doSave {
		outPath := opts.OutputPath
		if outPath == "" {
			var err error
			outPath, err = cfg.ResolveOutputPath("shot", format)
			if err != nil {
				return "", err
			}
		}
		if err := encode.SaveImage(outPath, img, format, cfg.JPEGQuality); err != nil {
			return "", err
		}
		savedPath = outPath
	}

	if doCopy {
		if err := a.copyRGBA(img); err != nil {
			return savedPath, err
		}
	}

	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	switch {
	case doSave && doCopy:
		a.notify("flashsnap", fmt.Sprintf("Saved & copied (%dx%d): %s", w, h, filepath.Base(savedPath)))
		return savedPath, nil
	case doSave:
		a.notify("flashsnap", fmt.Sprintf("Saved (%dx%d): %s", w, h, filepath.Base(savedPath)))
		return savedPath, nil
	default:
		a.notify("flashsnap", fmt.Sprintf("Copied (%dx%d) to clipboard", w, h))
		return "clipboard", nil
	}
}

func (a *App) launchPin(img *image.RGBA, pos platform.Rect) (string, error) {
	if a.isDaemon {
		go func() {
			if err := a.be.PinImage(img, pos); err != nil {
				log.Printf("[pin] error: %v", err)
			}
		}()
		return "pinned", nil
	}
	// Detach pin window helper so CLI exits immediately.
	exe, err := os.Executable()
	if err != nil {
		// Fall back to blocking in-process pin.
		return "pinned", a.be.PinImage(img, pos)
	}
	tmp, err := os.CreateTemp("", "flashsnap-pin-*.png")
	if err != nil {
		return "pinned", a.be.PinImage(img, pos)
	}
	tmpPath := tmp.Name()
	if err := png.Encode(tmp, img); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return "", err
	}
	tmp.Close()
	cmd := exec.Command(exe, "__pin-serve", "--file", tmpPath, "--x", strconv.Itoa(pos.X), "--y", strconv.Itoa(pos.Y), "--cleanup")
	if err := cmd.Start(); err != nil {
		os.Remove(tmpPath)
		return "", err
	}
	_ = cmd.Process.Release()
	return "pinned", nil
}

// CaptureGIF records an animated GIF or lossless 24-bit APNG of a region.
func (a *App) CaptureGIF(ctx context.Context, opts GIFCaptureOptions) (string, error) {
	cfg := a.Config()
	format := cfg.GIF.Format
	if opts.Format != "" {
		format = strings.ToLower(opts.Format)
	}
	if format != "gif" && format != "apng" {
		format = "gif"
	}

	region := opts.Region
	if region.Empty() {
		res, err := a.be.SelectRegion(platform.SelectOptions{
			InitialMode:      format,
			ShowWindowSnap:   true,
			AllowAnnotations: false,
		})
		if err != nil {
			return "", err
		}
		if res.Action == platform.ActionCancel || res.Region.Empty() {
			return "", nil
		}
		region = res.Region
		if res.Action == platform.ActionAPNG {
			format = "apng"
		} else if res.Action == platform.ActionGIF {
			format = "gif"
		}
	}
	bounds, err := a.be.ScreenBounds()
	if err == nil {
		region = region.Clamp(bounds)
	}
	if region.Empty() {
		return "", fmt.Errorf("empty capture region")
	}

	fps := cfg.GIF.FPS
	if opts.FPS > 0 {
		fps = opts.FPS
	}
	maxDur := time.Duration(cfg.GIF.MaxDurationSec) * time.Second
	if opts.MaxDuration > 0 {
		maxDur = opts.MaxDuration
	}
	scale := cfg.GIF.Scale
	if opts.Scale > 0 {
		scale = opts.Scale
	}
	maxColors := cfg.GIF.MaxColors
	if opts.MaxColors >= 16 {
		maxColors = opts.MaxColors
	}
	dither := cfg.GIF.Dither
	if opts.Dither != nil {
		dither = *opts.Dither
	}
	includeCursor := cfg.CursorInRecording
	if opts.IncludeCursor != nil {
		includeCursor = *opts.IncludeCursor
	}

	saveMode := strings.ToLower(strings.TrimSpace(opts.SaveMode))
	if saveMode == "" {
		saveMode = cfg.GIF.SaveMode
	}
	if opts.OutputPath != "" && (saveMode == "clipboard" || saveMode == "memory") {
		saveMode = "both"
	}
	if opts.NoCopy {
		saveMode = "disk"
	}
	if saveMode == "" {
		saveMode = "both"
	}

	outPath := opts.OutputPath
	if (saveMode == "both" || saveMode == "disk") && outPath == "" {
		outPath, err = cfg.ResolveOutputPath(format, format)
		if err != nil {
			return "", err
		}
	}

	recCtx, cancel := context.WithCancel(ctx)
	a.setActive(format, cancel)
	defer func() {
		cancel()
		a.clearActive()
	}()

	modeLabel := strings.ToUpper(format)
	overlay, ovErr := a.be.OpenRecordingOverlay(region, platform.HUDState{
		Mode: modeLabel,
		FPS:  float64(fps),
	})
	if ovErr == nil && overlay != nil {
		defer overlay.Close()
	}

	var gifRec *encode.GIFRecorder
	var apngRec *encode.APNGRecorder
	if format == "apng" {
		apngRec = encode.NewAPNGRecorder(fps, scale)
	} else {
		gifRec = encode.NewGIFRecorder(encode.GIFOptions{
			FPS:       fps,
			Scale:     scale,
			MaxColors: maxColors,
			Dither:    dither,
		})
	}

	// Reusable capture buffer to minimize GC allocations in tight capture loop.
	frameBuf := image.NewRGBA(image.Rect(0, 0, region.W, region.H))
	interval := time.Second / time.Duration(fps)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var hudEvents <-chan platform.HUDAction
	if overlay != nil {
		hudEvents = overlay.Events()
	}

	startTime := time.Now()
	var activeElapsed time.Duration
	lastTick := startTime
	paused := false
	canceled := false
	frames := 0
	lastHUD := time.Time{}

	captureFrame := func(now time.Time) {
		if err := a.be.CaptureInto(region, frameBuf, includeCursor); err != nil {
			return
		}
		if format == "apng" {
			apngRec.AddFrame(frameBuf, now)
		} else {
			gifRec.AddFrame(frameBuf, now)
		}
		frames++
	}

	// Capture initial frame immediately.
	captureFrame(startTime)

loop:
	for {
		select {
		case <-recCtx.Done():
			break loop
		case act, ok := <-hudEvents:
			if !ok {
				hudEvents = nil
				continue
			}
			switch act {
			case platform.HUDStop:
				break loop
			case platform.HUDCancel:
				canceled = true
				break loop
			case platform.HUDPause:
				paused = !paused
				lastTick = time.Now()
				if overlay != nil {
					_ = overlay.Update(platform.HUDState{
						Mode:    modeLabel,
						Elapsed: activeElapsed,
						Frames:  frames,
						FPS:     float64(fps),
						Paused:  paused,
					})
				}
			}
		case now := <-ticker.C:
			if paused {
				lastTick = now
				continue
			}
			activeElapsed += now.Sub(lastTick)
			lastTick = now
			captureFrame(now)

			if overlay != nil && now.Sub(lastHUD) >= 150*time.Millisecond {
				lastHUD = now
				actualFPS := float64(frames) / maxFloat(activeElapsed.Seconds(), 0.1)
				_ = overlay.Update(platform.HUDState{
					Mode:    modeLabel,
					Elapsed: activeElapsed,
					Frames:  frames,
					FPS:     actualFPS,
					Paused:  paused,
				})
			}
			if maxDur > 0 && activeElapsed >= maxDur {
				break loop
			}
		}
	}

	if overlay != nil {
		_ = overlay.Close()
	}
	if canceled || frames == 0 {
		return "", nil
	}

	var encoded bytes.Buffer
	if format == "apng" {
		if err := apngRec.Encode(&encoded); err != nil {
			return "", err
		}
	} else {
		if err := gifRec.Encode(&encoded); err != nil {
			return "", err
		}
	}
	rawBytes := encoded.Bytes()
	sizeKB := int64(len(rawBytes)) / 1024

	// Write to user output directory when saving to disk.
	var savedPath string
	if saveMode == "both" || saveMode == "disk" {
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(outPath, rawBytes, 0o644); err != nil {
			return "", err
		}
		savedPath = outPath
	}

	// Copy to clipboard: advertise raw image/gif (or image/png for APNG) bytes AND
	// file:// URI when available so BOTH browsers/editors AND chat apps (WeChat/QQ/Feishu) paste animated media!
	if saveMode != "disk" && !opts.NoCopy {
		var fileURI string
		if savedPath != "" {
			if abs, aerr := filepath.Abs(savedPath); aerr == nil {
				fileURI = "file://" + abs
			}
		} else if saveMode == "clipboard" {
			// Ephemeral single-file cache in temp dir: keeps user's OutputDir clean
			// while still enabling file:// pasting in Linux chat apps.
			cacheDir := filepath.Join(os.TempDir(), fmt.Sprintf("flashsnap-clip-%d", os.Getuid()))
			if mkErr := os.MkdirAll(cacheDir, 0o700); mkErr == nil {
				cachePath := filepath.Join(cacheDir, "latest."+format)
				if wErr := os.WriteFile(cachePath, rawBytes, 0o600); wErr == nil {
					fileURI = "file://" + cachePath
				}
			}
		}

		payload := platform.ClipboardPayload{FileURI: fileURI}
		if format == "apng" {
			payload.PNG = rawBytes
		} else {
			payload.GIF = rawBytes
		}
		if err := a.SetClipboard(payload); err != nil {
			log.Printf("[gif] copy to clipboard failed: %v", err)
		}
	}

	if savedPath != "" {
		a.notify("flashsnap", fmt.Sprintf("Saved %s (%d frames, %d KB): %s", modeLabel, frames, sizeKB, filepath.Base(savedPath)))
		return savedPath, nil
	}
	a.notify("flashsnap", fmt.Sprintf("Copied %s to clipboard (%d frames, %d KB)", modeLabel, frames, sizeKB))
	return "clipboard", nil
}

// CaptureLong executes long scrolling screenshot capture (auto XTest scroll or manual scroll).
func (a *App) CaptureLong(ctx context.Context, opts LongCaptureOptions) (string, error) {
	cfg := a.Config()
	region := opts.Region
	if region.Empty() {
		res, err := a.be.SelectRegion(platform.SelectOptions{
			InitialMode:      "long",
			ShowWindowSnap:   true,
			AllowAnnotations: false,
		})
		if err != nil {
			return "", err
		}
		if res.Action == platform.ActionCancel || res.Region.Empty() {
			return "", nil
		}
		region = res.Region
	}
	bounds, err := a.be.ScreenBounds()
	if err == nil {
		region = region.Clamp(bounds)
	}
	if region.Empty() {
		return "", fmt.Errorf("empty capture region")
	}

	manual := !cfg.Long.AutoScroll
	if opts.Manual != nil {
		manual = *opts.Manual
	}
	ticks := cfg.Long.ScrollTicks
	if opts.ScrollTicks > 0 {
		ticks = opts.ScrollTicks
	}
	delayMs := cfg.Long.ScrollDelayMs
	if opts.ScrollDelayMs > 0 {
		delayMs = opts.ScrollDelayMs
	}
	maxFrames := cfg.Long.MaxFrames
	if opts.MaxFrames > 0 {
		maxFrames = opts.MaxFrames
	}
	maxHeight := cfg.Long.MaxHeight
	if opts.MaxHeight > 0 {
		maxHeight = opts.MaxHeight
	}
	format := cfg.ImageFormat
	if opts.Format != "" {
		format = opts.Format
	}

	saveMode := strings.ToLower(strings.TrimSpace(opts.SaveMode))
	if saveMode == "" {
		saveMode = cfg.Long.SaveMode
	}
	if opts.OutputPath != "" && saveMode == "clipboard" {
		saveMode = "both"
	}
	if opts.NoCopy {
		saveMode = "disk"
	}
	if saveMode == "" {
		saveMode = "both"
	}

	outPath := opts.OutputPath
	if (saveMode == "both" || saveMode == "disk") && outPath == "" {
		outPath, err = cfg.ResolveOutputPath("long", format)
		if err != nil {
			return "", err
		}
	}

	recCtx, cancel := context.WithCancel(ctx)
	a.setActive("long", cancel)
	defer func() {
		cancel()
		a.clearActive()
	}()

	overlay, ovErr := a.be.OpenRecordingOverlay(region, platform.HUDState{
		Mode:   "LONG",
		Height: region.H,
		Frames: 1,
		Manual: manual,
	})
	if ovErr == nil && overlay != nil {
		defer overlay.Close()
	}

	var hudEvents <-chan platform.HUDAction
	if overlay != nil {
		hudEvents = overlay.Events()
	}

	st := stitch.New(stitch.Options{
		MaxHeight: maxHeight,
	})

	// Wait briefly so the selection overlay is completely unmapped and the
	// target window finishes repainting before capturing frame 0.
	select {
	case <-recCtx.Done():
		return "", nil
	case <-time.After(180 * time.Millisecond):
	}

	frame0, err := a.be.CaptureRect(region, false)
	if err != nil {
		return "", err
	}
	if _, err := st.AddFrame(frame0); err != nil {
		return "", err
	}

	startTime := time.Now()
	canceled := false
	centerX := region.X + region.W/2
	centerY := region.Y + region.H/2
	frameBuf := image.NewRGBA(image.Rect(0, 0, region.W, region.H))

	const (
		autoFallbackTries = 3 // auto-scroll attempts with zero movement before falling back to manual
		autoEndTries      = 4 // consecutive stationary auto-scrolls after movement to confirm page bottom
	)
	noMoveStreak := 0
	hudMsg := ""

	updateHUD := func(pausedForHover bool) {
		if overlay != nil {
			_ = overlay.Update(platform.HUDState{
				Mode:    "LONG",
				Elapsed: time.Since(startTime),
				Frames:  st.FrameCount(),
				Height:  st.CurrentHeight(),
				Paused:  pausedForHover,
				Manual:  manual,
				Message: hudMsg,
			})
		}
	}
	updateHUD(false)

	for st.FrameCount() < maxFrames && st.CurrentHeight() < maxHeight {
		// Drain pending HUD events before the next scroll/poll step.
		select {
		case <-recCtx.Done():
			goto finish
		case act, ok := <-hudEvents:
			if !ok {
				hudEvents = nil
			} else {
				switch act {
				case platform.HUDStop:
					goto finish
				case platform.HUDCancel:
					canceled = true
					goto finish
				case platform.HUDToggleManual:
					manual = !manual
					noMoveStreak = 0
					hudMsg = ""
					updateHUD(false)
				}
			}
		default:
		}

		// Never hijack the pointer while the user is hovering over the HUD to click a button.
		if !manual && overlay != nil && overlay.PointerInHUD() {
			updateHUD(true)
			timer := time.NewTimer(120 * time.Millisecond)
			select {
			case <-recCtx.Done():
				timer.Stop()
				goto finish
			case act, ok := <-hudEvents:
				timer.Stop()
				if !ok {
					hudEvents = nil
				} else {
					switch act {
					case platform.HUDStop:
						goto finish
					case platform.HUDCancel:
						canceled = true
						goto finish
					case platform.HUDToggleManual:
						manual = !manual
						noMoveStreak = 0
						hudMsg = ""
						updateHUD(false)
					}
				}
			case <-timer.C:
			}
			continue
		}

		waitDur := time.Duration(cfg.Long.ManualPollMs) * time.Millisecond
		if !manual {
			if err := a.be.ScrollAt(centerX, centerY, ticks); err != nil {
				// Gracefully drop into manual mode if synthetic scroll isn't available.
				manual = true
				noMoveStreak = 0
				hudMsg = fmt.Sprintf("%dpx | Scroll manually -> Done", st.CurrentHeight())
				updateHUD(false)
			} else {
				waitDur = time.Duration(delayMs) * time.Millisecond
			}
		}

		timer := time.NewTimer(waitDur)
		select {
		case <-recCtx.Done():
			timer.Stop()
			goto finish
		case act, ok := <-hudEvents:
			timer.Stop()
			if !ok {
				hudEvents = nil
			} else {
				switch act {
				case platform.HUDStop:
					goto finish
				case platform.HUDCancel:
					canceled = true
					goto finish
				case platform.HUDToggleManual:
					manual = !manual
					noMoveStreak = 0
					hudMsg = ""
					updateHUD(false)
					continue
				}
			}
		case <-timer.C:
		}

		if err := a.be.CaptureInto(region, frameBuf, false); err != nil {
			continue
		}
		res, err := st.AddFrame(frameBuf)
		if err != nil {
			continue
		}

		if res.Appended {
			noMoveStreak = 0
			hudMsg = ""
		} else if !manual {
			noMoveStreak++
			if st.FrameCount() <= 1 && noMoveStreak >= autoFallbackTries {
				// Auto-scroll produced zero movement (e.g. unfocused window or non-scrollable center).
				// Switch smoothly to manual scroll instead of prematurely aborting with a 1-frame shot.
				manual = true
				noMoveStreak = 0
				hudMsg = fmt.Sprintf("%dpx | Scroll manually -> Done", st.CurrentHeight())
			} else if st.FrameCount() >= 2 && noMoveStreak >= autoEndTries {
				updateHUD(false)
				break
			}
		}

		updateHUD(false)
		if res.TotalHeight >= maxHeight {
			break
		}
	}

finish:
	if overlay != nil {
		_ = overlay.Close()
	}
	if canceled {
		return "", nil
	}

	finalImg := st.Result()
	if finalImg == nil {
		return "", fmt.Errorf("no frames captured for long screenshot")
	}
	w, h := finalImg.Bounds().Dx(), finalImg.Bounds().Dy()
	var savedPath string
	if saveMode == "both" || saveMode == "disk" {
		if err := encode.SaveImage(outPath, finalImg, format, cfg.JPEGQuality); err != nil {
			return "", err
		}
		savedPath = outPath
	}
	doCopy := (saveMode == "both" || saveMode == "clipboard") && !opts.NoCopy
	if opts.CopyImage && saveMode != "disk" && !opts.NoCopy {
		doCopy = true
	}
	if doCopy {
		if err := a.copyRGBA(finalImg); err != nil {
			log.Printf("[long] copy to clipboard failed: %v", err)
		}
	}
	if savedPath != "" {
		a.notify("flashsnap", fmt.Sprintf("Saved long screenshot (%dx%d, %d frames): %s",
			w, h, st.FrameCount(), filepath.Base(savedPath)))
		return savedPath, nil
	}
	a.notify("flashsnap", fmt.Sprintf("Copied long screenshot (%dx%d, %d frames) to clipboard",
		w, h, st.FrameCount()))
	return "clipboard", nil
}

// CaptureVideo records a screen video via FFmpeg streaming pipe or built-in pure-Go MJPEG AVI fallback.
func (a *App) CaptureVideo(ctx context.Context, opts VideoCaptureOptions) (string, error) {
	cfg := a.Config()
	region := opts.Region
	if region.Empty() {
		res, err := a.be.SelectRegion(platform.SelectOptions{
			InitialMode:      "video",
			ShowWindowSnap:   true,
			AllowAnnotations: false,
		})
		if err != nil {
			return "", err
		}
		if res.Action == platform.ActionCancel || res.Region.Empty() {
			return "", nil
		}
		region = res.Region
	}
	bounds, err := a.be.ScreenBounds()
	if err == nil {
		region = region.Clamp(bounds)
	}
	if region.Empty() {
		return "", fmt.Errorf("empty capture region")
	}

	fps := cfg.Video.FPS
	if opts.FPS > 0 {
		fps = opts.FPS
	}
	maxDur := time.Duration(cfg.Video.MaxDurationSec) * time.Second
	if opts.MaxDuration > 0 {
		maxDur = opts.MaxDuration
	}
	format := cfg.Video.Format
	if opts.Format != "" {
		format = strings.ToLower(opts.Format)
	}
	crf := cfg.Video.CRF
	if opts.CRF > 0 {
		crf = opts.CRF
	}
	preset := cfg.Video.Preset
	if opts.Preset != "" {
		preset = opts.Preset
	}
	audio := cfg.Video.Audio
	if opts.Audio != nil {
		audio = *opts.Audio
	}
	audioSrc := cfg.Video.AudioSource
	if opts.AudioSource != "" {
		audioSrc = opts.AudioSource
	}
	includeCursor := cfg.CursorInRecording
	if opts.IncludeCursor != nil {
		includeCursor = *opts.IncludeCursor
	}

	outPath := opts.OutputPath
	if outPath == "" {
		outPath, err = cfg.ResolveOutputPath("video", format)
		if err != nil {
			return "", err
		}
	}

	rec, err := encode.NewVideoRecorder(outPath, region.W, region.H, encode.VideoOptions{
		FPS:         fps,
		Format:      format,
		CRF:         crf,
		Preset:      preset,
		Audio:       audio,
		AudioSource: audioSrc,
		JPEGQuality: cfg.Video.JPEGQuality,
	})
	if err != nil {
		return "", err
	}
	actualPath := rec.OutputPath()

	recCtx, cancel := context.WithCancel(ctx)
	a.setActive("video", cancel)
	defer func() {
		cancel()
		a.clearActive()
	}()

	overlay, ovErr := a.be.OpenRecordingOverlay(region, platform.HUDState{
		Mode: "VIDEO",
		FPS:  float64(fps),
	})
	if ovErr == nil && overlay != nil {
		defer overlay.Close()
	}

	var hudEvents <-chan platform.HUDAction
	if overlay != nil {
		hudEvents = overlay.Events()
	}

	frameBuf := image.NewRGBA(image.Rect(0, 0, region.W, region.H))
	interval := time.Second / time.Duration(fps)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	startTime := time.Now()
	lastTick := startTime
	var activeElapsed time.Duration
	paused := false
	canceled := false
	lastHUD := time.Time{}

loop:
	for {
		select {
		case <-recCtx.Done():
			break loop
		case act, ok := <-hudEvents:
			if !ok {
				hudEvents = nil
				continue
			}
			switch act {
			case platform.HUDStop:
				break loop
			case platform.HUDCancel:
				canceled = true
				break loop
			case platform.HUDPause:
				paused = !paused
				lastTick = time.Now()
				if overlay != nil {
					_ = overlay.Update(platform.HUDState{
						Mode:    "VIDEO",
						Elapsed: activeElapsed,
						Frames:  rec.FrameCount(),
						FPS:     float64(fps),
						Paused:  paused,
					})
				}
			}
		case now := <-ticker.C:
			if paused {
				lastTick = now
				continue
			}
			activeElapsed += now.Sub(lastTick)
			lastTick = now
			if err := a.be.CaptureInto(region, frameBuf, includeCursor); err == nil {
				if werr := rec.WriteFrame(frameBuf); werr != nil {
					log.Printf("[video] write frame error: %v", werr)
					break loop
				}
			}
			if overlay != nil && now.Sub(lastHUD) >= 150*time.Millisecond {
				lastHUD = now
				actualFPS := float64(rec.FrameCount()) / maxFloat(activeElapsed.Seconds(), 0.1)
				_ = overlay.Update(platform.HUDState{
					Mode:    "VIDEO",
					Elapsed: activeElapsed,
					Frames:  rec.FrameCount(),
					FPS:     actualFPS,
					Paused:  paused,
				})
			}
			if maxDur > 0 && activeElapsed >= maxDur {
				break loop
			}
		}
	}

	if overlay != nil {
		_ = overlay.Close()
	}
	closeErr := rec.Close()
	if canceled {
		_ = os.Remove(actualPath)
		return "", nil
	}
	if closeErr != nil {
		return "", closeErr
	}
	if opts.CopyURI {
		_ = a.copyFilePath(actualPath)
	}
	a.notify("flashsnap", fmt.Sprintf("Saved video [%s] (%d frames): %s", rec.Backend(), rec.FrameCount(), filepath.Base(actualPath)))
	return actualPath, nil
}

// RunDaemon starts the ultra-light background hotkey + system tray + IPC + clipboard daemon.
func (a *App) RunDaemon(ctx context.Context) error {
	// Keep idle daemon memory footprint tiny.
	debug.SetGCPercent(50)
	debug.SetMemoryLimit(64 << 20)

	daemonCtx, daemonCancel := context.WithCancel(ctx)
	defer daemonCancel()

	if a.reloadCh == nil {
		a.reloadCh = make(chan struct{}, 4)
	}
	reloadCh := a.reloadCh

	// Start system tray icon (SNI D-Bus preferred, automatic XEmbed fallback) unless disabled.
	if !a.noTray {
		t, tErr := tray.Start(daemonCtx, tray.Callbacks{
			OnAction: func(act tray.Action) {
				switch act {
				case tray.ActionQuit:
					log.Printf("[tray] quit requested")
					daemonCancel()
				case tray.ActionSettings:
					go func() {
						if url, err := a.OpenSettings(daemonCtx, true); err != nil {
							log.Printf("[settings] failed: %v", err)
							a.notify("flashsnap error", err.Error())
						} else {
							log.Printf("[settings] opened %s", url)
						}
					}()
				case tray.ActionOpenDir:
					go func() {
						dir := a.Config().OutputDir
						_ = os.MkdirAll(dir, 0o755)
						if err := settings.OpenPath(dir); err != nil {
							log.Printf("[tray] open dir failed: %v", err)
						}
					}()
				case tray.ActionStop:
					a.StopActive()
				default:
					go a.dispatchAction(daemonCtx, string(act))
				}
			},
			GetState: func() tray.MenuState {
				mode := a.activeStatus()
				return tray.MenuState{
					Recording:  mode != "idle",
					ActiveMode: strings.ToUpper(mode),
					Hotkeys:    a.Config().HotkeyMap(),
				}
			},
		})
		if tErr != nil {
			log.Printf("[tray] unavailable: %v", tErr)
		} else {
			a.trayMu.Lock()
			a.trayInst = t
			a.trayMu.Unlock()
			log.Printf("[tray] active (backend=%s)", t.Backend())
			defer func() {
				a.trayMu.Lock()
				if a.trayInst != nil {
					_ = a.trayInst.Close()
					a.trayInst = nil
				}
				a.trayMu.Unlock()
			}()
		}
	}

	srv, err := ipc.Listen(a.sockPath, func(req ipc.Request) ipc.Response {
		switch req.Action {
		case "ping":
			return ipc.Response{OK: true, Message: "pong"}
		case "status":
			cfg := a.Config()
			data := map[string]string{
				"backend": a.be.Name(),
				"tray":    a.trayBackend(),
				"state":   a.activeStatus(),
				"config":  a.cfgPath,
				"ffmpeg":  strconv.FormatBool(encode.HasFFmpeg()),
			}
			for k, v := range cfg.HotkeyMap() {
				data["hotkey."+k] = v
			}
			return ipc.Response{OK: true, Message: "running", Data: data}
		case "stop":
			stopped := a.StopActive()
			if stopped {
				return ipc.Response{OK: true, Message: "stopped active recording"}
			}
			return ipc.Response{OK: true, Message: "no active recording"}
		case "reload":
			if err := a.ReloadConfig(); err != nil {
				return ipc.Response{OK: false, Message: err.Error()}
			}
			a.triggerReload()
			return ipc.Response{OK: true, Message: "reloaded config and hotkeys"}
		case "settings":
			openBrowser := req.Payload["no_open"] != "true"
			url, err := a.OpenSettings(daemonCtx, openBrowser)
			if err != nil {
				return ipc.Response{OK: false, Message: err.Error()}
			}
			return ipc.Response{OK: true, Message: url, Data: map[string]string{"url": url}}
		case "set-clipboard":
			payload := platform.ClipboardPayload{
				Text:    req.Payload["text"],
				FileURI: req.Payload["uri"],
			}
			if req.Payload["mime"] == "image/gif" {
				payload.GIF = req.Data
			} else {
				payload.PNG = req.Data
			}
			a.serveClipboardInDaemon(payload)
			return ipc.Response{OK: true, Message: "clipboard updated"}
		case "trigger":
			mode := req.Payload["mode"]
			go a.dispatchAction(daemonCtx, mode)
			return ipc.Response{OK: true, Message: "triggered " + mode}
		default:
			return ipc.Response{OK: false, Message: "unknown action: " + req.Action}
		}
	})
	if err != nil {
		return err
	}
	defer srv.Close()

	go func() {
		if err := srv.Serve(daemonCtx); err != nil && daemonCtx.Err() == nil {
			log.Printf("[ipc] server error: %v", err)
		}
	}()

	log.Printf("[flashsnap] daemon started (backend=%s, tray=%s, socket=%s, config=%s)", a.be.Name(), a.trayBackend(), a.sockPath, a.cfgPath)

	for {
		bindings := a.hotkeyBindings()
		hkCtx, hkCancel := context.WithCancel(daemonCtx)
		events, err := a.be.ListenHotkeys(hkCtx, bindings)
		if err != nil {
			hkCancel()
			log.Printf("[hotkey] listen failed: %v (IPC/tray still active)", err)
			select {
			case <-daemonCtx.Done():
				return nil
			case <-reloadCh:
				continue
			}
		}

		reloading := false
		for !reloading {
			select {
			case <-daemonCtx.Done():
				hkCancel()
				return nil
			case <-reloadCh:
				log.Printf("[hotkey] reloading bindings...")
				hkCancel()
				reloading = true
			case ev, ok := <-events:
				if !ok {
					hkCancel()
					reloading = true
					break
				}
				log.Printf("[hotkey] triggered %s (%s)", ev.Name, ev.Spec)
				if ev.Name == "stop" {
					a.StopActive()
					continue
				}
				go a.dispatchAction(daemonCtx, ev.Name)
			}
		}
	}
}

func (a *App) hotkeyBindings() []platform.HotkeyBinding {
	cfg := a.Config()
	m := cfg.HotkeyMap()
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]platform.HotkeyBinding, 0, len(keys))
	for _, k := range keys {
		out = append(out, platform.HotkeyBinding{Name: k, Spec: m[k]})
	}
	return out
}

func (a *App) dispatchAction(ctx context.Context, action string) {
	if action == "stop" {
		a.StopActive()
		return
	}
	if !a.busy.CompareAndSwap(false, true) {
		log.Printf("[flashsnap] ignoring %q while another capture is active", action)
		return
	}
	defer a.busy.Store(false)

	var (
		res string
		err error
	)
	switch action {
	case "region", "shot", "":
		res, err = a.CaptureShot(ctx, ShotOptions{MonitorIndex: -1})
	case "fullscreen", "full":
		res, err = a.CaptureShot(ctx, ShotOptions{FullScreen: true, MonitorIndex: -1})
	case "gif":
		res, err = a.CaptureGIF(ctx, GIFCaptureOptions{CopyURI: true})
	case "apng":
		res, err = a.CaptureGIF(ctx, GIFCaptureOptions{Format: "apng", CopyURI: true})
	case "long":
		res, err = a.CaptureLong(ctx, LongCaptureOptions{CopyImage: true})
	case "video":
		res, err = a.CaptureVideo(ctx, VideoCaptureOptions{CopyURI: true})
	case "pin":
		res, err = a.CaptureShot(ctx, ShotOptions{MonitorIndex: -1, Pin: true})
	default:
		err = fmt.Errorf("unknown trigger action %q", action)
	}
	if err != nil {
		log.Printf("[flashsnap] action %q failed: %v", action, err)
		a.notify("flashsnap error", err.Error())
		return
	}
	if res != "" {
		log.Printf("[flashsnap] action %q -> %s", action, res)
	}
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
