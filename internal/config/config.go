package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"flashsnap/internal/hotkey"
)

// Config holds all persistent settings for flashsnap.
type Config struct {
	OutputDir         string       `json:"output_dir"`
	FilenamePattern   string       `json:"filename_pattern"`
	ImageFormat       string       `json:"image_format"` // "png" or "jpg"
	JPEGQuality       int          `json:"jpeg_quality"`
	DefaultShotAction string       `json:"default_shot_action"` // "copy", "save", "both"
	CursorInShot      bool         `json:"cursor_in_shot"`
	CursorInRecording bool         `json:"cursor_in_recording"`
	Notify            bool         `json:"notify"`
	Hotkeys           HotkeyConfig `json:"hotkeys"`
	GIF               GIFConfig    `json:"gif"`
	Long              LongConfig   `json:"long"`
	Video             VideoConfig  `json:"video"`
}

// HotkeyConfig defines customizable global hotkeys.
type HotkeyConfig struct {
	Region     string `json:"region"`
	FullScreen string `json:"fullscreen"`
	GIF        string `json:"gif"`
	Long       string `json:"long"`
	Video      string `json:"video"`
	Stop       string `json:"stop"`
	Pin        string `json:"pin"`
}

// GIFConfig configures animated GIF / APNG recording.
type GIFConfig struct {
	FPS            int     `json:"fps"`
	MaxDurationSec int     `json:"max_duration_sec"`
	Scale          float64 `json:"scale"`
	MaxColors      int     `json:"max_colors"`
	Dither         bool    `json:"dither"`
	Format         string  `json:"format"`    // "gif" or "apng"
	SaveMode       string  `json:"save_mode"` // "both", "clipboard", "memory", "disk"
}

// LongConfig configures long scrolling screenshot capture and stitching.
type LongConfig struct {
	AutoScroll    bool   `json:"auto_scroll"`
	ScrollTicks   int    `json:"scroll_ticks"`
	ScrollDelayMs int    `json:"scroll_delay_ms"`
	MaxFrames     int    `json:"max_frames"`
	MaxHeight     int    `json:"max_height"`
	ManualPollMs  int    `json:"manual_poll_ms"`
	SaveMode      string `json:"save_mode"` // "both", "clipboard", "disk"
}

// VideoConfig configures screen video recording.
type VideoConfig struct {
	FPS            int    `json:"fps"`
	Format         string `json:"format"` // "mp4", "webm", "mkv", "avi"
	CRF            int    `json:"crf"`
	Preset         string `json:"preset"`
	MaxDurationSec int    `json:"max_duration_sec"`
	Audio          bool   `json:"audio"`
	AudioSource    string `json:"audio_source"`
	JPEGQuality    int    `json:"jpeg_quality"` // used by built-in pure-Go AVI fallback
}

// Default returns a balanced, high-performance default configuration.
func Default() *Config {
	home, _ := os.UserHomeDir()
	outDir := filepath.Join(home, "Pictures", "flashsnap")
	if home == "" {
		outDir = "./flashsnap_captures"
	}
	return &Config{
		OutputDir:         outDir,
		FilenamePattern:   "flashsnap_{mode}_{time}",
		ImageFormat:       "png",
		JPEGQuality:       92,
		DefaultShotAction: "copy",
		CursorInShot:      false,
		CursorInRecording: true,
		Notify:            true,
		Hotkeys: HotkeyConfig{
			Region:     "Ctrl+Alt+A",
			FullScreen: "Ctrl+Alt+F",
			GIF:        "Ctrl+Alt+G",
			Long:       "Ctrl+Alt+L",
			Video:      "Ctrl+Alt+V",
			Stop:       "Ctrl+Alt+S",
			Pin:        "Ctrl+Alt+P",
		},
		GIF: GIFConfig{
			FPS:            15,
			MaxDurationSec: 60,
			Scale:          1.0,
			MaxColors:      256,
			Dither:         true,
			Format:         "gif",
			SaveMode:       "both",
		},
		Long: LongConfig{
			AutoScroll:    true,
			ScrollTicks:   4,
			ScrollDelayMs: 320,
			MaxFrames:     120,
			MaxHeight:     30000,
			ManualPollMs:  100,
			SaveMode:      "both",
		},
		Video: VideoConfig{
			FPS:            30,
			Format:         "mp4",
			CRF:            23,
			Preset:         "ultrafast",
			MaxDurationSec: 600,
			Audio:          false,
			AudioSource:    "",
			JPEGQuality:    82,
		},
	}
}

// DefaultPath returns ~/.config/flashsnap/config.json (or XDG_CONFIG_HOME/flashsnap/config.json).
func DefaultPath() string {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "flashsnap", "config.json")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "flashsnap.json"
	}
	return filepath.Join(home, ".config", "flashsnap", "config.json")
}

// Load reads config from path, merging onto defaults for any omitted fields.
func Load(path string) (*Config, error) {
	cfg := Default()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	cfg.normalize()
	return cfg, nil
}

// Save writes cfg as formatted JSON to path, creating parent directories if needed.
func Save(path string, cfg *Config) error {
	cfg.normalize()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// EnsureDefault loads the config from path (or DefaultPath if empty),
// writing a fresh default file if it does not yet exist.
func EnsureDefault(path string) (*Config, string, error) {
	if path == "" {
		path = DefaultPath()
	}
	cfg, err := Load(path)
	if err == nil {
		return cfg, path, nil
	}
	if !os.IsNotExist(err) {
		return nil, path, err
	}
	cfg = Default()
	if saveErr := Save(path, cfg); saveErr != nil {
		// Non-fatal if read-only config location; return defaults with error.
		return cfg, path, saveErr
	}
	return cfg, path, nil
}

func (c *Config) normalize() {
	if strings.HasPrefix(c.OutputDir, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			c.OutputDir = filepath.Join(home, c.OutputDir[2:])
		}
	}
	if c.OutputDir == "" {
		c.OutputDir = Default().OutputDir
	}
	if c.FilenamePattern == "" {
		c.FilenamePattern = "flashsnap_{mode}_{time}"
	}
	c.ImageFormat = strings.ToLower(strings.TrimPrefix(c.ImageFormat, "."))
	if c.ImageFormat != "png" && c.ImageFormat != "jpg" && c.ImageFormat != "jpeg" {
		c.ImageFormat = "png"
	}
	if c.JPEGQuality <= 0 || c.JPEGQuality > 100 {
		c.JPEGQuality = 92
	}
	if c.GIF.FPS <= 0 || c.GIF.FPS > 60 {
		c.GIF.FPS = 15
	}
	if c.GIF.MaxDurationSec <= 0 {
		c.GIF.MaxDurationSec = 60
	}
	if c.GIF.Scale <= 0 || c.GIF.Scale > 2.0 {
		c.GIF.Scale = 1.0
	}
	if c.GIF.MaxColors < 16 || c.GIF.MaxColors > 256 {
		c.GIF.MaxColors = 256
	}
	c.GIF.Format = strings.ToLower(c.GIF.Format)
	if c.GIF.Format != "gif" && c.GIF.Format != "apng" {
		c.GIF.Format = "gif"
	}
	c.GIF.SaveMode = strings.ToLower(strings.TrimSpace(c.GIF.SaveMode))
	switch c.GIF.SaveMode {
	case "both", "clipboard", "memory", "disk":
	default:
		c.GIF.SaveMode = "both"
	}
	if c.Long.ScrollTicks <= 0 {
		c.Long.ScrollTicks = 4
	}
	if c.Long.ScrollDelayMs < 50 {
		c.Long.ScrollDelayMs = 320
	}
	if c.Long.MaxFrames <= 0 {
		c.Long.MaxFrames = 120
	}
	if c.Long.MaxHeight < 1000 {
		c.Long.MaxHeight = 30000
	}
	if c.Long.ManualPollMs < 40 {
		c.Long.ManualPollMs = 100
	}
	c.Long.SaveMode = strings.ToLower(strings.TrimSpace(c.Long.SaveMode))
	switch c.Long.SaveMode {
	case "both", "clipboard", "disk":
	default:
		c.Long.SaveMode = "both"
	}
	if c.Video.FPS <= 0 || c.Video.FPS > 60 {
		c.Video.FPS = 30
	}
	if c.Video.CRF <= 0 || c.Video.CRF > 51 {
		c.Video.CRF = 23
	}
	if c.Video.Preset == "" {
		c.Video.Preset = "ultrafast"
	}
	if c.Video.MaxDurationSec <= 0 {
		c.Video.MaxDurationSec = 600
	}
	if c.Video.JPEGQuality <= 0 || c.Video.JPEGQuality > 100 {
		c.Video.JPEGQuality = 82
	}
}

// SetHotkey validates and updates a named hotkey action.
// Passing "" or "none" disables that hotkey.
func (c *Config) SetHotkey(action, spec string) error {
	spec = strings.TrimSpace(spec)
	var normalized string
	if spec != "" && !strings.EqualFold(spec, "none") && !strings.EqualFold(spec, "off") {
		combo, err := hotkey.Parse(spec)
		if err != nil {
			return err
		}
		normalized = combo.String()
	}

	switch strings.ToLower(strings.TrimSpace(action)) {
	case "region", "shot", "screenshot", "area":
		c.Hotkeys.Region = normalized
	case "fullscreen", "full", "screen":
		c.Hotkeys.FullScreen = normalized
	case "gif", "anim", "animated":
		c.Hotkeys.GIF = normalized
	case "long", "scroll", "scrolling":
		c.Hotkeys.Long = normalized
	case "video", "record", "rec":
		c.Hotkeys.Video = normalized
	case "stop":
		c.Hotkeys.Stop = normalized
	case "pin":
		c.Hotkeys.Pin = normalized
	default:
		return fmt.Errorf("unknown hotkey action %q (valid: region, fullscreen, gif, long, video, stop, pin)", action)
	}
	return nil
}

// HotkeyMap returns all non-empty configured hotkey bindings.
func (c *Config) HotkeyMap() map[string]string {
	m := map[string]string{}
	add := func(k, v string) {
		if strings.TrimSpace(v) != "" {
			m[k] = v
		}
	}
	add("region", c.Hotkeys.Region)
	add("fullscreen", c.Hotkeys.FullScreen)
	add("gif", c.Hotkeys.GIF)
	add("long", c.Hotkeys.Long)
	add("video", c.Hotkeys.Video)
	add("stop", c.Hotkeys.Stop)
	add("pin", c.Hotkeys.Pin)
	return m
}

// ResolveOutputPath creates the output directory if needed and returns a unique output file path.
func (c *Config) ResolveOutputPath(mode, ext string) (string, error) {
	if err := os.MkdirAll(c.OutputDir, 0o755); err != nil {
		return "", fmt.Errorf("create output dir %s: %w", c.OutputDir, err)
	}
	ext = strings.TrimPrefix(strings.ToLower(ext), ".")
	if ext == "" {
		ext = c.ImageFormat
	}
	ts := time.Now().Format("20060102_150405")
	base := strings.ReplaceAll(c.FilenamePattern, "{mode}", mode)
	base = strings.ReplaceAll(base, "{time}", ts)
	path := filepath.Join(c.OutputDir, base+"."+ext)
	if _, err := os.Stat(path); err == nil {
		// Add millisecond suffix to avoid collisions within the same second.
		ms := time.Now().Format("20060102_150405_000")
		base = strings.ReplaceAll(c.FilenamePattern, "{mode}", mode)
		base = strings.ReplaceAll(base, "{time}", ms)
		path = filepath.Join(c.OutputDir, base+"."+ext)
	}
	return path, nil
}
