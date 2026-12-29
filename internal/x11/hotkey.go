//go:build linux

package x11

import (
	"context"
	"fmt"

	"github.com/jezek/xgb/xproto"

	"flashsnap/internal/hotkey"
	"flashsnap/internal/platform"
)

type hotkeyGrab struct {
	code xproto.Keycode
	mod  uint16
}

// ListenHotkeys registers global X11 key grabs on a dedicated connection and
// emits HotkeyEvent values until ctx is cancelled.
func ListenHotkeys(ctx context.Context, bindings []platform.HotkeyBinding) (<-chan platform.HotkeyEvent, error) {
	c, err := Open()
	if err != nil {
		return nil, err
	}

	const relevantMods = xproto.ModMaskShift | xproto.ModMaskControl | xproto.ModMask1 | xproto.ModMask4
	lockMasks := [4]uint16{
		0,
		xproto.ModMaskLock,
		xproto.ModMask2,
		xproto.ModMaskLock | xproto.ModMask2,
	}

	lookup := make(map[hotkeyGrab]platform.HotkeyEvent, len(bindings)*2)
	var grabbed []hotkeyGrab

	ungrabAll := func() {
		for _, g := range grabbed {
			xproto.UngrabKey(c.X, g.code, c.Root, g.mod)
		}
		c.X.Sync()
	}

	for _, b := range bindings {
		combo, err := hotkey.Parse(b.Spec)
		if err != nil {
			ungrabAll()
			c.Close()
			return nil, fmt.Errorf("parse hotkey %q (%q): %w", b.Name, b.Spec, err)
		}

		ks, ok := c.LookupKeysym(combo.Key)
		if !ok {
			ungrabAll()
			c.Close()
			return nil, fmt.Errorf("hotkey %q (%q): unknown keysym for %q", b.Name, b.Spec, combo.Key)
		}

		codes := c.KeysymToKeycodes(ks)
		if len(codes) == 0 {
			ungrabAll()
			c.Close()
			return nil, fmt.Errorf("hotkey %q (%q): no X11 keycode mapped for %q", b.Name, b.Spec, combo.Key)
		}

		var modMask uint16
		if combo.Modifiers&hotkey.ModCtrl != 0 {
			modMask |= xproto.ModMaskControl
		}
		if combo.Modifiers&hotkey.ModAlt != 0 {
			modMask |= xproto.ModMask1
		}
		if combo.Modifiers&hotkey.ModShift != 0 {
			modMask |= xproto.ModMaskShift
		}
		if combo.Modifiers&hotkey.ModSuper != 0 {
			modMask |= xproto.ModMask4
		}

		ev := platform.HotkeyEvent{
			Name: b.Name,
			Spec: b.Spec,
		}

		for _, code := range codes {
			baseKey := hotkeyGrab{code: code, mod: modMask}
			if _, exists := lookup[baseKey]; exists {
				continue
			}

			for _, lm := range lockMasks {
				m := modMask | lm
				if err := xproto.GrabKeyChecked(
					c.X,
					false,
					c.Root,
					m,
					code,
					xproto.GrabModeAsync,
					xproto.GrabModeAsync,
				).Check(); err != nil {
					ungrabAll()
					c.Close()
					return nil, fmt.Errorf("grab hotkey %q (%s): %w", b.Name, b.Spec, err)
				}
				grabbed = append(grabbed, hotkeyGrab{code: code, mod: m})
			}

			lookup[baseKey] = ev
		}
	}

	ch := make(chan platform.HotkeyEvent, 16)
	done := make(chan struct{})

	go func() {
		select {
		case <-ctx.Done():
			ungrabAll()
			c.Close()
		case <-done:
		}
	}()

	go func() {
		defer func() {
			close(done)
			c.Close()
			close(ch)
		}()

		for {
			ev, xerr := c.X.WaitForEvent()
			if ev == nil && xerr == nil {
				return
			}
			if ev == nil {
				continue
			}

			switch e := ev.(type) {
			case xproto.KeyPressEvent:
				// Strip CapsLock (ModMaskLock) and NumLock (ModMask2), and mask to modifier bits.
				state := (e.State &^ (xproto.ModMaskLock | xproto.ModMask2)) & relevantMods
				if hk, ok := lookup[hotkeyGrab{code: e.Detail, mod: state}]; ok {
					select {
					case ch <- hk:
					default:
						// Non-blocking emit to prevent stalling the X11 event loop.
					}
				}
			}
		}
	}()

	return ch, nil
}
