package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"flashsnap/internal/app"
	"flashsnap/internal/backend"
	"flashsnap/internal/config"
	"flashsnap/internal/encode"
	"flashsnap/internal/ipc"
	"flashsnap/internal/platform"
)

const version = "1.0.0"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "flashsnap: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		// Default UX: trigger region screenshot (via daemon if running, else direct).
		if ipc.IsRunning(ipc.SocketPath()) {
			resp, err := ipc.Send(ipc.SocketPath(), ipc.Request{
				Action:  "trigger",
				Payload: map[string]string{"mode": "region"},
			}, 2*time.Second)
			if err == nil && resp.OK {
				return nil
			}
		}
		return cmdShot(nil)
	}

	sub := args[0]
	rest := args[1:]
	switch sub {
	case "-h", "--help", "help":
		printHelp()
		return nil
	case "-v", "--version", "version":
		fmt.Printf("flashsnap %s (%s/%s, pure-Go static, ffmpeg=%v)\n", version, runtime.GOOS, runtime.GOARCH, encode.HasFFmpeg())
		return nil
	case "daemon", "serve":
		return cmdDaemon(rest)
	case "shot", "screenshot", "snap":
		return cmdShot(rest)
	case "gif", "anim":
		return cmdGIF(rest)
	case "long", "scroll":
		return cmdLong(rest)
	case "video", "rec", "record":
		return cmdVideo(rest)
	case "pin":
		return cmdPin(rest)
	case "stop":
		return cmdStop()
	case "status":
		return cmdStatus(rest)
	case "settings", "ui", "gui", "prefs":
		return cmdSettings(rest)
	case "config":
		return cmdConfig(rest)
	case "install-autostart":
		return cmdInstallAutostart()
	case "__clip-serve":
		return cmdClipServe(rest)
	case "__pin-serve":
		return cmdPinServe(rest)
	default:
		// Support flags directly like `flashsnap --full`
		if strings.HasPrefix(sub, "-") {
			return cmdShot(args)
		}
		return fmt.Errorf("unknown subcommand %q (run 'flashsnap --help')", sub)
	}
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func parseRegion(spec string) (platform.Rect, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return platform.Rect{}, nil
	}
	// Accept "X,Y,W,H" or "WxH+X+Y"
	if strings.Contains(spec, ",") {
		parts := strings.Split(spec, ",")
		if len(parts) != 4 {
			return platform.Rect{}, fmt.Errorf("invalid region %q (want X,Y,W,H or WxH+X+Y)", spec)
		}
		vals := make([]int, 4)
		for i, p := range parts {
			v, err := strconv.Atoi(strings.TrimSpace(p))
			if err != nil {
				return platform.Rect{}, fmt.Errorf("invalid region %q: %w", spec, err)
			}
			vals[i] = v
		}
		return platform.Rect{X: vals[0], Y: vals[1], W: vals[2], H: vals[3]}.Normalize(), nil
	}
	// WxH+X+Y
	xIdx := strings.IndexAny(spec, "xX")
	if xIdx <= 0 {
		return platform.Rect{}, fmt.Errorf("invalid region %q (want X,Y,W,H or WxH+X+Y)", spec)
	}
	w, err := strconv.Atoi(spec[:xIdx])
	if err != nil {
		return platform.Rect{}, err
	}
	rem := spec[xIdx+1:]
	plus1 := strings.IndexByte(rem, '+')
	if plus1 <= 0 {
		return platform.Rect{}, fmt.Errorf("invalid region %q (want WxH+X+Y)", spec)
	}
	h, err := strconv.Atoi(rem[:plus1])
	if err != nil {
		return platform.Rect{}, err
	}
	rem = rem[plus1+1:]
	plus2 := strings.IndexByte(rem, '+')
	if plus2 <= 0 {
		return platform.Rect{}, fmt.Errorf("invalid region %q (want WxH+X+Y)", spec)
	}
	x, err := strconv.Atoi(rem[:plus2])
	if err != nil {
		return platform.Rect{}, err
	}
	y, err := strconv.Atoi(rem[plus2+1:])
	if err != nil {
		return platform.Rect{}, err
	}
	return platform.Rect{X: x, Y: y, W: w, H: h}.Normalize(), nil
}

func cmdDaemon(args []string) error {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to config.json")
	noTray := fs.Bool("no-tray", false, "disable system tray icon")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := signalContext()
	defer cancel()

	a, err := app.New(*cfgPath, true)
	if err != nil {
		return err
	}
	defer a.Close()
	a.SetVersion(version)
	a.SetNoTray(*noTray)

	// Support SIGHUP live config/hotkey reload.
	sighup := make(chan os.Signal, 1)
	signal.Notify(sighup, syscall.SIGHUP)
	go func() {
		for range sighup {
			_, _ = ipc.Send(a.SocketPath(), ipc.Request{Action: "reload"}, 2*time.Second)
		}
	}()

	return a.RunDaemon(ctx)
}

func cmdSettings(args []string) error {
	fs := flag.NewFlagSet("settings", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to config.json")
	noOpen := fs.Bool("no-open", false, "print settings URL without opening browser")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// If daemon is running and no custom config path was passed, delegate to daemon.
	if *cfgPath == "" && ipc.IsRunning(ipc.SocketPath()) {
		resp, err := ipc.Send(ipc.SocketPath(), ipc.Request{
			Action:  "settings",
			Payload: map[string]string{"no_open": strconv.FormatBool(*noOpen)},
		}, 3*time.Second)
		if err == nil && resp.OK {
			fmt.Printf("Settings UI: %s\n", resp.Data["url"])
			return nil
		}
	}

	ctx, cancel := signalContext()
	defer cancel()

	a, err := app.New(*cfgPath, false)
	if err != nil {
		return err
	}
	defer a.Close()
	a.SetVersion(version)

	url, err := a.OpenSettings(ctx, !*noOpen)
	if err != nil {
		return err
	}
	fmt.Printf("Settings UI running at: %s\nPress Ctrl+C to close.\n", url)
	<-ctx.Done()
	return nil
}

func cmdShot(args []string) error {
	fs := flag.NewFlagSet("shot", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config path")
	full := fs.Bool("full", false, "capture entire virtual screen")
	mon := fs.Int("monitor", -1, "capture specific monitor index (0-based)")
	regionStr := fs.String("region", "", "capture fixed region (X,Y,W,H or WxH+X+Y)")
	delaySec := fs.Float64("delay", 0, "delay seconds before capture")
	cursor := fs.Bool("cursor", false, "include mouse cursor")
	noCursor := fs.Bool("no-cursor", false, "exclude mouse cursor")
	copyFlag := fs.Bool("copy", false, "copy screenshot to clipboard (memory)")
	saveFlag := fs.Bool("save", false, "save screenshot to local disk")
	pinFlag := fs.Bool("pin", false, "pin captured screenshot floating on screen")
	format := fs.String("format", "", "output format (png or jpg)")
	out := fs.String("o", "", "output file path")
	outLong := fs.String("output", "", "output file path")
	if err := fs.Parse(args); err != nil {
		return err
	}

	reg, err := parseRegion(*regionStr)
	if err != nil {
		return err
	}
	outPath := *out
	if *outLong != "" {
		outPath = *outLong
	}

	var curPtr *bool
	if *cursor {
		v := true
		curPtr = &v
	} else if *noCursor {
		v := false
		curPtr = &v
	}

	ctx, cancel := signalContext()
	defer cancel()

	a, err := app.New(*cfgPath, false)
	if err != nil {
		return err
	}
	defer a.Close()

	res, err := a.CaptureShot(ctx, app.ShotOptions{
		FullScreen:    *full,
		MonitorIndex:  *mon,
		Region:        reg,
		Delay:         time.Duration(*delaySec * float64(time.Second)),
		IncludeCursor: curPtr,
		Copy:          *copyFlag,
		Save:          *saveFlag,
		CopyAndSave:   *copyFlag && (*saveFlag || outPath != ""),
		Pin:           *pinFlag,
		Format:        *format,
		OutputPath:    outPath,
	})
	if err != nil {
		return err
	}
	if res != "" {
		fmt.Println(res)
	}
	return nil
}

func cmdGIF(args []string) error {
	fs := flag.NewFlagSet("gif", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config path")
	regionStr := fs.String("region", "", "fixed region (X,Y,W,H or WxH+X+Y)")
	fps := fs.Int("fps", 0, "capture frames per second (default from config: 15)")
	dur := fs.Int("duration", 0, "max recording duration in seconds")
	scale := fs.Float64("scale", 0, "resize scale factor (e.g. 0.75, 1.0)")
	colors := fs.Int("colors", 0, "max GIF palette colors (16..256)")
	noDither := fs.Bool("no-dither", false, "disable Bayer ordered dithering")
	format := fs.String("format", "", "animated format: gif or apng")
	cursor := fs.Bool("cursor", false, "include mouse cursor")
	noCursor := fs.Bool("no-cursor", false, "exclude mouse cursor")
	noCopy := fs.Bool("no-copy", false, "do not copy GIF/APNG to clipboard")
	copyOnly := fs.Bool("copy-only", false, "copy to clipboard without saving into output_dir")
	saveMode := fs.String("save-mode", "", "output mode: both, clipboard, memory, or disk")
	out := fs.String("o", "", "output file path")
	outLong := fs.String("output", "", "output file path")
	if err := fs.Parse(args); err != nil {
		return err
	}

	reg, err := parseRegion(*regionStr)
	if err != nil {
		return err
	}
	outPath := *out
	if *outLong != "" {
		outPath = *outLong
	}

	var ditherPtr *bool
	if *noDither {
		v := false
		ditherPtr = &v
	}
	var curPtr *bool
	if *cursor {
		v := true
		curPtr = &v
	} else if *noCursor {
		v := false
		curPtr = &v
	}

	ctx, cancel := signalContext()
	defer cancel()

	a, err := app.New(*cfgPath, false)
	if err != nil {
		return err
	}
	defer a.Close()

	modeVal := *saveMode
	if *copyOnly && modeVal == "" {
		modeVal = "clipboard"
	}

	res, err := a.CaptureGIF(ctx, app.GIFCaptureOptions{
		Region:        reg,
		FPS:           *fps,
		MaxDuration:   time.Duration(*dur) * time.Second,
		Scale:         *scale,
		MaxColors:     *colors,
		Dither:        ditherPtr,
		Format:        *format,
		IncludeCursor: curPtr,
		OutputPath:    outPath,
		SaveMode:      modeVal,
		CopyURI:       !*noCopy,
		NoCopy:        *noCopy,
	})
	if err != nil {
		return err
	}
	if res != "" {
		fmt.Println(res)
	}
	return nil
}

func cmdLong(args []string) error {
	fs := flag.NewFlagSet("long", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config path")
	regionStr := fs.String("region", "", "fixed region (X,Y,W,H or WxH+X+Y)")
	manual := fs.Bool("manual", false, "manual scrolling mode (user scrolls while flashsnap stitches)")
	auto := fs.Bool("auto", false, "automatic XTest mouse-wheel scrolling")
	ticks := fs.Int("ticks", 0, "scroll wheel ticks per step")
	delayMs := fs.Int("delay-ms", 0, "settle delay in ms after each auto-scroll")
	maxFrames := fs.Int("max-frames", 0, "maximum scroll steps")
	maxHeight := fs.Int("max-height", 0, "maximum stitched pixel height")
	noCopy := fs.Bool("no-copy", false, "do not copy stitched image to clipboard")
	copyOnly := fs.Bool("copy-only", false, "copy stitched long image to clipboard in memory without saving")
	saveMode := fs.String("save-mode", "", "output mode: both, clipboard, or disk")
	format := fs.String("format", "", "output format (png or jpg)")
	out := fs.String("o", "", "output file path")
	outLong := fs.String("output", "", "output file path")
	if err := fs.Parse(args); err != nil {
		return err
	}

	reg, err := parseRegion(*regionStr)
	if err != nil {
		return err
	}
	outPath := *out
	if *outLong != "" {
		outPath = *outLong
	}

	var manualPtr *bool
	if *manual {
		v := true
		manualPtr = &v
	} else if *auto {
		v := false
		manualPtr = &v
	}

	ctx, cancel := signalContext()
	defer cancel()

	a, err := app.New(*cfgPath, false)
	if err != nil {
		return err
	}
	defer a.Close()

	modeVal := *saveMode
	if *copyOnly && modeVal == "" {
		modeVal = "clipboard"
	}

	res, err := a.CaptureLong(ctx, app.LongCaptureOptions{
		Region:        reg,
		Manual:        manualPtr,
		ScrollTicks:   *ticks,
		ScrollDelayMs: *delayMs,
		MaxFrames:     *maxFrames,
		MaxHeight:     *maxHeight,
		OutputPath:    outPath,
		SaveMode:      modeVal,
		CopyImage:     !*noCopy,
		NoCopy:        *noCopy,
		Format:        *format,
	})
	if err != nil {
		return err
	}
	if res != "" {
		fmt.Println(res)
	}
	return nil
}

func cmdVideo(args []string) error {
	fs := flag.NewFlagSet("video", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config path")
	regionStr := fs.String("region", "", "fixed region (X,Y,W,H or WxH+X+Y)")
	fps := fs.Int("fps", 0, "video FPS (default from config: 30)")
	dur := fs.Int("duration", 0, "max recording duration in seconds")
	format := fs.String("format", "", "mp4, webm, mkv, or avi (pure-Go zero-dep fallback)")
	crf := fs.Int("crf", 0, "FFmpeg quality CRF (lower=better, default 23)")
	preset := fs.String("preset", "", "FFmpeg x264 preset (default ultrafast)")
	audio := fs.Bool("audio", false, "capture PulseAudio desktop/mic audio (requires ffmpeg)")
	audioSrc := fs.String("audio-source", "", "PulseAudio input source (default: default)")
	cursor := fs.Bool("cursor", false, "include mouse cursor")
	noCursor := fs.Bool("no-cursor", false, "exclude mouse cursor")
	noCopy := fs.Bool("no-copy", false, "do not copy GIF/APNG to clipboard")
	copyOnly := fs.Bool("copy-only", false, "copy to clipboard without saving into output_dir")
	saveMode := fs.String("save-mode", "", "output mode: both, clipboard, memory, or disk")
	out := fs.String("o", "", "output file path")
	outLong := fs.String("output", "", "output file path")
	if err := fs.Parse(args); err != nil {
		return err
	}

	reg, err := parseRegion(*regionStr)
	if err != nil {
		return err
	}
	outPath := *out
	if *outLong != "" {
		outPath = *outLong
	}
	var audioPtr *bool
	if *audio {
		v := true
		audioPtr = &v
	}
	var curPtr *bool
	if *cursor {
		v := true
		curPtr = &v
	} else if *noCursor {
		v := false
		curPtr = &v
	}

	ctx, cancel := signalContext()
	defer cancel()

	a, err := app.New(*cfgPath, false)
	if err != nil {
		return err
	}
	defer a.Close()

	res, err := a.CaptureVideo(ctx, app.VideoCaptureOptions{
		Region:        reg,
		FPS:           *fps,
		MaxDuration:   time.Duration(*dur) * time.Second,
		Format:        *format,
		CRF:           *crf,
		Preset:        *preset,
		Audio:         audioPtr,
		AudioSource:   *audioSrc,
		IncludeCursor: curPtr,
		OutputPath:    outPath,
		CopyURI:       !*noCopy,
	})
	if err != nil {
		return err
	}
	if res != "" {
		fmt.Println(res)
	}
	return nil
}

func cmdPin(args []string) error {
	fs := flag.NewFlagSet("pin", flag.ContinueOnError)
	filePath := fs.String("file", "", "pin an existing PNG/JPG image file")
	regionStr := fs.String("region", "", "capture & pin fixed region (X,Y,W,H)")
	cfgPath := fs.String("config", "", "config path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *filePath != "" {
		return cmdPinServe([]string{"--file", *filePath, "--x", "100", "--y", "100"})
	}
	reg, err := parseRegion(*regionStr)
	if err != nil {
		return err
	}
	ctx, cancel := signalContext()
	defer cancel()
	a, err := app.New(*cfgPath, false)
	if err != nil {
		return err
	}
	defer a.Close()
	_, err = a.CaptureShot(ctx, app.ShotOptions{MonitorIndex: -1, Region: reg, Pin: true})
	return err
}

func cmdStop() error {
	sock := ipc.SocketPath()
	if !ipc.IsRunning(sock) {
		return fmt.Errorf("flashsnap daemon is not running")
	}
	resp, err := ipc.Send(sock, ipc.Request{Action: "stop"}, 2*time.Second)
	if err != nil {
		return err
	}
	fmt.Println(resp.Message)
	return nil
}

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	sock := ipc.SocketPath()
	running := ipc.IsRunning(sock)
	fmt.Printf("flashsnap %s (%s/%s)\n", version, runtime.GOOS, runtime.GOARCH)
	fmt.Printf("Daemon:  %v (socket: %s)\n", running, sock)
	fmt.Printf("FFmpeg:  %v (fallback: built-in pure-Go MJPEG AVI)\n", encode.HasFFmpeg())

	if running {
		if resp, err := ipc.Send(sock, ipc.Request{Action: "status"}, 2*time.Second); err == nil && resp.OK {
			fmt.Printf("State:   %s\n", resp.Data["state"])
			fmt.Printf("Backend: %s\n", resp.Data["backend"])
			if t := resp.Data["tray"]; t != "" {
				fmt.Printf("Tray:    %s\n", t)
			}
			fmt.Printf("Config:  %s\n", resp.Data["config"])
		}
	}

	cfg, path, err := config.EnsureDefault(*cfgPath)
	if err == nil {
		fmt.Printf("Config:  %s\n", path)
		fmt.Printf("OutDir:  %s\n", cfg.OutputDir)
		fmt.Println("Hotkeys:")
		fmt.Printf("  region     = %s\n", cfg.Hotkeys.Region)
		fmt.Printf("  fullscreen = %s\n", cfg.Hotkeys.FullScreen)
		fmt.Printf("  gif        = %s\n", cfg.Hotkeys.GIF)
		fmt.Printf("  long       = %s\n", cfg.Hotkeys.Long)
		fmt.Printf("  video      = %s\n", cfg.Hotkeys.Video)
		fmt.Printf("  pin        = %s\n", cfg.Hotkeys.Pin)
		fmt.Printf("  stop       = %s\n", cfg.Hotkeys.Stop)
	}

	if be, err := backend.New(); err == nil {
		defer be.Close()
		if mons, merr := be.Monitors(); merr == nil {
			fmt.Println("Monitors:")
			for i, m := range mons {
				prim := ""
				if m.Primary {
					prim = " (primary)"
				}
				fmt.Printf("  [%d] %s: %s%s\n", i, m.Name, m.Bounds, prim)
			}
		}
	}
	return nil
}

func cmdConfig(args []string) error {
	if len(args) == 0 || args[0] == "show" {
		cfg, path, err := config.EnsureDefault("")
		if err != nil {
			return err
		}
		fmt.Printf("# %s\n", path)
		b, _ := json.MarshalIndent(cfg, "", "  ")
		fmt.Println(string(b))
		return nil
	}

	switch args[0] {
	case "path":
		fmt.Println(config.DefaultPath())
		return nil
	case "reset":
		path := config.DefaultPath()
		if err := config.Save(path, config.Default()); err != nil {
			return err
		}
		fmt.Printf("Reset config to defaults: %s\n", path)
		notifyDaemonReload()
		return nil
	case "reload":
		sock := ipc.SocketPath()
		if !ipc.IsRunning(sock) {
			return fmt.Errorf("daemon is not running")
		}
		resp, err := ipc.Send(sock, ipc.Request{Action: "reload"}, 2*time.Second)
		if err != nil {
			return err
		}
		if !resp.OK {
			return fmt.Errorf("%s", resp.Message)
		}
		fmt.Println(resp.Message)
		return nil
	case "set-hotkey":
		if len(args) < 3 {
			return fmt.Errorf("usage: flashsnap config set-hotkey <region|fullscreen|gif|long|video|pin|stop> <Ctrl+Alt+A|none>")
		}
		cfg, path, err := config.EnsureDefault("")
		if err != nil {
			return err
		}
		if err := cfg.SetHotkey(args[1], args[2]); err != nil {
			return err
		}
		if err := config.Save(path, cfg); err != nil {
			return err
		}
		fmt.Printf("Updated hotkey %s = %q in %s\n", args[1], args[2], path)
		notifyDaemonReload()
		return nil
	case "set-dir":
		if len(args) < 2 {
			return fmt.Errorf("usage: flashsnap config set-dir <directory>")
		}
		cfg, path, err := config.EnsureDefault("")
		if err != nil {
			return err
		}
		cfg.OutputDir = args[1]
		if err := config.Save(path, cfg); err != nil {
			return err
		}
		fmt.Printf("Updated output_dir = %s in %s\n", cfg.OutputDir, path)
		notifyDaemonReload()
		return nil
	default:
		return fmt.Errorf("unknown config subcommand %q (valid: show, path, set-hotkey, set-dir, reload, reset)", args[0])
	}
}

func notifyDaemonReload() {
	sock := ipc.SocketPath()
	if ipc.IsRunning(sock) {
		if resp, err := ipc.Send(sock, ipc.Request{Action: "reload"}, 2*time.Second); err == nil && resp.OK {
			fmt.Println("Live-reloaded running daemon hotkeys.")
		}
	}
}

func cmdInstallAutostart() error {
	desktop, service, err := app.InstallAutostart()
	if err != nil {
		return err
	}
	fmt.Printf("Installed XDG autostart: %s\n", desktop)
	if service != "" {
		fmt.Printf("Installed systemd user unit: %s\n", service)
		fmt.Println("Enable with: systemctl --user enable --now flashsnap.service")
	}
	return nil
}

// cmdClipServe is an internal hidden helper spawned by one-shot CLI invocations on X11
// so clipboard content remains pasteable after the CLI command exits.
// It exits automatically the instant another application claims CLIPBOARD.
func cmdClipServe(args []string) error {
	fs := flag.NewFlagSet("__clip-serve", flag.ContinueOnError)
	mode := fs.String("mode", "png", "png|gif|uri|text")
	file := fs.String("file", "", "temp payload file")
	uri := fs.String("uri", "", "optional file:// URI advertised alongside image payload")
	if err := fs.Parse(args); err != nil {
		return err
	}
	data, err := os.ReadFile(*file)
	_ = os.Remove(*file)
	if err != nil {
		return err
	}
	var payload platform.ClipboardPayload
	switch *mode {
	case "gif":
		payload.GIF = data
		payload.FileURI = *uri
	case "png":
		payload.PNG = data
		payload.FileURI = *uri
	case "uri":
		payload.FileURI = string(data)
		payload.Text = strings.TrimPrefix(string(data), "file://")
	default:
		payload.Text = string(data)
	}
	be, err := backend.New()
	if err != nil {
		return err
	}
	defer be.Close()
	ctx, cancel := signalContext()
	defer cancel()
	return be.ServeClipboard(ctx, payload)
}

func cmdPinServe(args []string) error {
	fs := flag.NewFlagSet("__pin-serve", flag.ContinueOnError)
	file := fs.String("file", "", "image file path")
	x := fs.Int("x", 100, "x position")
	y := fs.Int("y", 100, "y position")
	cleanup := fs.Bool("cleanup", false, "delete temp file after loading")
	if err := fs.Parse(args); err != nil {
		return err
	}
	f, err := os.Open(*file)
	if err != nil {
		return err
	}
	dec, _, err := image.Decode(f)
	f.Close()
	if *cleanup {
		_ = os.Remove(*file)
	}
	if err != nil {
		return err
	}
	rgba := image.NewRGBA(image.Rect(0, 0, dec.Bounds().Dx(), dec.Bounds().Dy()))
	draw.Draw(rgba, rgba.Bounds(), dec, dec.Bounds().Min, draw.Src)
	be, err := backend.New()
	if err != nil {
		return err
	}
	defer be.Close()
	return be.PinImage(rgba, platform.Rect{X: *x, Y: *y, W: rgba.Bounds().Dx(), H: rgba.Bounds().Dy()})
}

func printHelp() {
	fmt.Printf(`flashsnap %s — Ultra-fast, zero-dependency cross-platform X11 Screenshot, GIF, Long-Scroll & Video tool

USAGE:
  flashsnap                         Interactive region screenshot (delegates to daemon if running)
  flashsnap daemon [--no-tray]      Run lightweight background daemon with system tray & global hotkeys
  flashsnap settings [--no-open]    Open visual settings page (hotkey recorder & all capture options)
  flashsnap shot [flags]            Static screenshot (region / --full / --monitor N / --region X,Y,W,H)
  flashsnap gif [flags]             Animated GIF / lossless 24-bit APNG capture (--format gif|apng)
  flashsnap long [flags]            Long scrolling screenshot (auto-scroll or --manual)
  flashsnap video [flags]           Video capture (FFmpeg H.264/VP9 pipe, or built-in pure-Go AVI fallback)
  flashsnap pin [flags]             Pin screenshot or image file floating always-on-top
  flashsnap stop                    Stop active GIF / Long / Video recording in daemon
  flashsnap status                  Show daemon state, monitors, FFmpeg support & hotkeys
  flashsnap config <subcmd>         show | path | set-hotkey <action> <combo> | set-dir <dir> | reload | reset
  flashsnap install-autostart       Install XDG autostart desktop entry & systemd user service

DEFAULT GLOBAL HOTKEYS (customizable via 'flashsnap config set-hotkey'):
  Ctrl+Alt+A   Region screenshot (with window snap, magnifier, annotations, Copy/Save/GIF/Long/Video/Pin)
  Ctrl+Alt+F   Full-screen screenshot
  Ctrl+Alt+G   Animated GIF / APNG recording
  Ctrl+Alt+L   Long scrolling screenshot
  Ctrl+Alt+V   Video recording
  Ctrl+Alt+P   Pin region screenshot to screen
  Ctrl+Alt+S   Stop active recording / long-scroll capture

OVERLAY SHORTCUTS:
  Drag / Click window -> Select region   |  Enter / Double-click -> Confirm (Copy / Start)
  1/2/3/4 -> Rect / Arrow / Pen / Mosaic |  Ctrl+Z -> Undo  |  Ctrl+Y / Ctrl+Shift+Z -> Redo
  S -> Save  |  Ctrl+S -> Copy+Save      |  G -> GIF  |  L -> Long  |  V -> Video  |  P -> Pin
  C (idle) -> Copy pixel #RRGGBB color   |  Arrows (Shift=10px) -> Fine nudge  |  Esc -> Cancel
`, version)
}
