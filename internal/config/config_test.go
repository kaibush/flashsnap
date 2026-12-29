package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigEnsureLoadSaveAndHotkey(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")

	cfg, gotPath, err := EnsureDefault(cfgPath)
	if err != nil {
		t.Fatalf("EnsureDefault failed: %v", err)
	}
	if gotPath != cfgPath {
		t.Fatalf("path = %q, want %q", gotPath, cfgPath)
	}
	if cfg.Hotkeys.Region != "Ctrl+Alt+A" {
		t.Fatalf("default Region hotkey = %q, want Ctrl+Alt+A", cfg.Hotkeys.Region)
	}

	if err := cfg.SetHotkey("region", "Super+Shift+S"); err != nil {
		t.Fatalf("SetHotkey failed: %v", err)
	}
	if cfg.Hotkeys.Region != "Shift+Super+S" {
		t.Fatalf("normalized hotkey = %q, want Shift+Super+S", cfg.Hotkeys.Region)
	}
	if err := cfg.SetHotkey("gif", "none"); err != nil {
		t.Fatalf("disable hotkey failed: %v", err)
	}
	if cfg.Hotkeys.GIF != "" {
		t.Fatalf("expected disabled GIF hotkey, got %q", cfg.Hotkeys.GIF)
	}
	if err := cfg.SetHotkey("region", "Ctrl+InvalidKey"); err == nil {
		t.Fatalf("expected error on invalid hotkey")
	}

	cfg.OutputDir = filepath.Join(dir, "out")
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	reloaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if reloaded.Hotkeys.Region != "Shift+Super+S" {
		t.Fatalf("reloaded Region hotkey = %q", reloaded.Hotkeys.Region)
	}

	outPath, err := reloaded.ResolveOutputPath("shot", "png")
	if err != nil {
		t.Fatalf("ResolveOutputPath failed: %v", err)
	}
	if !strings.HasPrefix(outPath, cfg.OutputDir) || !strings.HasSuffix(outPath, ".png") {
		t.Fatalf("unexpected output path: %q", outPath)
	}
	if _, err := os.Stat(cfg.OutputDir); err != nil {
		t.Fatalf("output dir not created: %v", err)
	}
}
