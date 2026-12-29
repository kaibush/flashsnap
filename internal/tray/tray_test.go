package tray

import (
	"bytes"
	"strings"
	"testing"
)

func TestRenderIconRGBA(t *testing.T) {
	for _, size := range []int{16, 24, 32, 48, 64, 128} {
		idle := RenderIconRGBA(size, false)
		if idle.Bounds().Dx() != size || idle.Bounds().Dy() != size {
			t.Fatalf("size %d: got bounds %v", size, idle.Bounds())
		}
		if len(idle.Pix) != size*size*4 {
			t.Fatalf("size %d: pix len = %d, want %d", size, len(idle.Pix), size*size*4)
		}

		// Verify icon has visible opaque content and transparent outer corners.
		nonEmpty := 0
		for i := 3; i < len(idle.Pix); i += 4 {
			if idle.Pix[i] > 0 {
				nonEmpty++
			}
		}
		if nonEmpty < (size*size)/2 {
			t.Fatalf("size %d: too few non-transparent pixels: %d", size, nonEmpty)
		}
		// Top-left corner (0,0) lies outside the rounded square badge.
		if alpha := idle.Pix[3]; alpha != 0 {
			t.Fatalf("size %d: expected transparent top-left corner, got alpha=%d", size, alpha)
		}

		rec := RenderIconRGBA(size, true)
		if bytes.Equal(idle.Pix, rec.Pix) {
			t.Fatalf("size %d: recording icon should differ from idle icon", size)
		}

		// Check that top-right quadrant contains bright red recording dot pixels.
		redPixels := 0
		for y := 0; y < size/2; y++ {
			for x := size / 2; x < size; x++ {
				off := rec.PixOffset(x, y)
				r, g, b, a := rec.Pix[off], rec.Pix[off+1], rec.Pix[off+2], rec.Pix[off+3]
				if a > 200 && r > 200 && g < 130 && b < 130 {
					redPixels++
				}
			}
		}
		if redPixels == 0 {
			t.Fatalf("size %d: expected red recording dot pixels in top-right quadrant", size)
		}
	}
}

func TestRenderIconARGBNetwork(t *testing.T) {
	const size = 32
	rgba := RenderIconRGBA(size, false)
	argb := RenderIconARGBNetwork(size, false)

	wantLen := size * size * 4
	if len(argb) != wantLen {
		t.Fatalf("ARGB len = %d, want %d", len(argb), wantLen)
	}

	for i := 0; i < size*size; i++ {
		o := i * 4
		if argb[o] != rgba.Pix[o+3] || argb[o+1] != rgba.Pix[o] || argb[o+2] != rgba.Pix[o+1] || argb[o+3] != rgba.Pix[o+2] {
			t.Fatalf("pixel %d mismatch: ARGB=%v RGBA=%v", i, argb[o:o+4], rgba.Pix[o:o+4])
		}
	}

	argbRec := RenderIconARGBNetwork(size, true)
	if len(argbRec) != wantLen {
		t.Fatalf("recording ARGB len = %d, want %d", len(argbRec), wantLen)
	}
	if bytes.Equal(argb, argbRec) {
		t.Fatal("expected recording ARGB bytes to differ from idle ARGB bytes")
	}
}

func TestRenderIconBGRX(t *testing.T) {
	const size = 24
	const bgR, bgG, bgB uint8 = 18, 28, 44

	idle := RenderIconBGRX(size, false, bgR, bgG, bgB)
	wantLen := size * size * 4
	if len(idle) != wantLen {
		t.Fatalf("BGRX len = %d, want %d", len(idle), wantLen)
	}

	// Verify X byte is 0xFF everywhere.
	for i := 3; i < len(idle); i += 4 {
		if idle[i] != 0xFF {
			t.Fatalf("byte %d = 0x%02x, want 0xFF", i, idle[i])
		}
	}

	// Top-left corner (0,0) is transparent in RGBA, so composited BGRX must match background.
	if idle[0] != bgB || idle[1] != bgG || idle[2] != bgR {
		t.Fatalf("corner BGR = (%d,%d,%d), want (%d,%d,%d)", idle[0], idle[1], idle[2], bgB, bgG, bgR)
	}

	rec := RenderIconBGRX(size, true, bgR, bgG, bgB)
	if bytes.Equal(idle, rec) {
		t.Fatal("expected recording BGRX icon to differ from idle BGRX icon")
	}
}

func TestBuildMenuItemsIdleWithHotkeys(t *testing.T) {
	st := MenuState{
		Recording: false,
		Hotkeys: map[string]string{
			"region":     "Ctrl+Alt+A",
			"fullscreen": "Ctrl+Alt+F",
			"gif":        "",
			"pin":        "Ctrl+Alt+P",
		},
	}

	items := BuildMenuItems(st)
	if len(items) != 11 {
		t.Fatalf("idle menu item count = %d, want 11", len(items))
	}

	seenIDs := make(map[int32]bool)
	for _, it := range items {
		if it.ID <= 0 {
			t.Fatalf("invalid non-positive ID: %+v", it)
		}
		if seenIDs[it.ID] {
			t.Fatalf("duplicate menu item ID: %d", it.ID)
		}
		seenIDs[it.ID] = true
		if it.Action == ActionStop {
			t.Fatalf("unexpected ActionStop in idle menu: %+v", it)
		}
	}

	if items[0].Action != ActionRegion || items[0].Label != "Region Shot (Ctrl+Alt+A)" {
		t.Fatalf("item[0] = %+v", items[0])
	}
	if items[1].Action != ActionFullScreen || items[1].Label != "Full Screen (Ctrl+Alt+F)" {
		t.Fatalf("item[1] = %+v", items[1])
	}
	if items[2].Action != ActionGIF || items[2].Label != "Record GIF" {
		t.Fatalf("item[2] = %+v", items[2])
	}
	if items[5].Action != ActionPin || items[5].Label != "Pin Region (Ctrl+Alt+P)" {
		t.Fatalf("item[5] = %+v", items[5])
	}
	if !items[6].Separator {
		t.Fatalf("item[6] expected separator, got %+v", items[6])
	}
	if items[7].Action != ActionSettings || items[7].Label != "Settings..." {
		t.Fatalf("item[7] = %+v", items[7])
	}
	if items[8].Action != ActionOpenDir || items[8].Label != "Open Save Folder" {
		t.Fatalf("item[8] = %+v", items[8])
	}
	if !items[9].Separator {
		t.Fatalf("item[9] expected separator, got %+v", items[9])
	}
	if items[10].Action != ActionQuit || items[10].Label != "Quit flashsnap" {
		t.Fatalf("item[10] = %+v", items[10])
	}
}

func TestBuildMenuItemsRecording(t *testing.T) {
	st := MenuState{
		Recording:  true,
		ActiveMode: "GIF",
		Hotkeys: map[string]string{
			"stop": "Ctrl+Alt+S",
		},
	}

	items := BuildMenuItems(st)
	if len(items) != 12 {
		t.Fatalf("recording menu item count = %d, want 12", len(items))
	}

	stopItem := items[6]
	if stopItem.Action != ActionStop || !stopItem.Enabled {
		t.Fatalf("expected enabled ActionStop at index 6, got %+v", stopItem)
	}
	if stopItem.Label != "Stop GIF (Ctrl+Alt+S)" {
		t.Fatalf("stop label = %q, want %q", stopItem.Label, "Stop GIF (Ctrl+Alt+S)")
	}

	// Verify fallback label when ActiveMode is empty and no hotkeys configured.
	itemsFallback := BuildMenuItems(MenuState{Recording: true})
	if itemsFallback[6].Label != "Stop Recording" {
		t.Fatalf("fallback stop label = %q, want %q", itemsFallback[6].Label, "Stop Recording")
	}
	for _, it := range itemsFallback {
		if strings.Contains(it.Label, "()") {
			t.Fatalf("unexpected empty hotkey parens in label %q", it.Label)
		}
	}
}
