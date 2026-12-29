//go:build linux

package x11

import (
	"fmt"
	"sync"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/shape"
	"github.com/jezek/xgb/shm"
	"github.com/jezek/xgb/xfixes"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"

	"flashsnap/internal/platform"
)

// Common X11 keysym constants (from X11/keysymdef.h).
const (
	KeysymNoSymbol  xproto.Keysym = 0x0000
	KeysymSpace     xproto.Keysym = 0x0020
	KeysymBackSpace xproto.Keysym = 0xff08
	KeysymTab       xproto.Keysym = 0xff09
	KeysymReturn    xproto.Keysym = 0xff0d
	KeysymEscape    xproto.Keysym = 0xff1b
	KeysymHome      xproto.Keysym = 0xff50
	KeysymLeft      xproto.Keysym = 0xff51
	KeysymUp        xproto.Keysym = 0xff52
	KeysymRight     xproto.Keysym = 0xff53
	KeysymDown      xproto.Keysym = 0xff54
	KeysymPageUp    xproto.Keysym = 0xff55
	KeysymPageDown  xproto.Keysym = 0xff56
	KeysymEnd       xproto.Keysym = 0xff57
	KeysymPrint     xproto.Keysym = 0xff61
	KeysymInsert    xproto.Keysym = 0xff63
	KeysymKPEnter   xproto.Keysym = 0xff8d
	KeysymF1        xproto.Keysym = 0xffbe
	KeysymF2        xproto.Keysym = 0xffbf
	KeysymF3        xproto.Keysym = 0xffc0
	KeysymF4        xproto.Keysym = 0xffc1
	KeysymF5        xproto.Keysym = 0xffc2
	KeysymF6        xproto.Keysym = 0xffc3
	KeysymF7        xproto.Keysym = 0xffc4
	KeysymF8        xproto.Keysym = 0xffc5
	KeysymF9        xproto.Keysym = 0xffc6
	KeysymF10       xproto.Keysym = 0xffc7
	KeysymF11       xproto.Keysym = 0xffc8
	KeysymF12       xproto.Keysym = 0xffc9
	KeysymShiftL    xproto.Keysym = 0xffe1
	KeysymShiftR    xproto.Keysym = 0xffe2
	KeysymControlL  xproto.Keysym = 0xffe3
	KeysymControlR  xproto.Keysym = 0xffe4
	KeysymAltL      xproto.Keysym = 0xffe9
	KeysymAltR      xproto.Keysym = 0xffea
	KeysymSuperL    xproto.Keysym = 0xffeb
	KeysymSuperR    xproto.Keysym = 0xffec
	KeysymDelete    xproto.Keysym = 0xffff
)

// Conn wraps an X11 connection along with probed extensions, cached atoms,
// keyboard mapping, and reusable SHM capture state.
type Conn struct {
	X         *xgb.Conn
	Root      xproto.Window
	Screen    *xproto.ScreenInfo
	Depth     byte
	Visual    xproto.Visualid
	HasSHM    bool
	HasRandR  bool
	HasXTest  bool
	HasXFixes bool
	HasShape  bool

	atomMu sync.RWMutex
	atoms  map[string]xproto.Atom

	kbMu           sync.RWMutex
	minKeycode     xproto.Keycode
	maxKeycode     xproto.Keycode
	keysymsPerCode int
	keysyms        []xproto.Keysym

	capMu    sync.Mutex
	capShm   *ShmSurface
	capShmOK bool

	closeOnce sync.Once
}

// Open connects to the X11 server, probes optional extensions gracefully,
// and loads the initial keyboard mapping.
func Open() (*Conn, error) {
	xconn, err := xgb.NewConn()
	if err != nil {
		return nil, fmt.Errorf("x11 connect: %w", err)
	}

	setup := xproto.Setup(xconn)
	if setup == nil {
		xconn.Close()
		return nil, fmt.Errorf("x11 setup info unavailable")
	}
	screen := setup.DefaultScreen(xconn)
	if screen == nil {
		xconn.Close()
		return nil, fmt.Errorf("x11 default screen unavailable")
	}

	c := &Conn{
		X:          xconn,
		Root:       screen.Root,
		Screen:     screen,
		Depth:      screen.RootDepth,
		Visual:     screen.RootVisual,
		atoms:      make(map[string]xproto.Atom, 32),
		minKeycode: setup.MinKeycode,
		maxKeycode: setup.MaxKeycode,
	}

	// Probe optional X11 extensions gracefully — never fail Open if absent.
	if err := shm.Init(xconn); err == nil {
		if rep, err := shm.QueryVersion(xconn).Reply(); err == nil && rep != nil {
			c.HasSHM = true
			c.capShmOK = true
		}
	}
	if err := randr.Init(xconn); err == nil {
		if _, err := randr.QueryVersion(xconn, 1, 4).Reply(); err == nil {
			c.HasRandR = true
		}
	}
	if err := xtest.Init(xconn); err == nil {
		if _, err := xtest.GetVersion(xconn, 2, 2).Reply(); err == nil {
			c.HasXTest = true
		}
	}
	if err := xfixes.Init(xconn); err == nil {
		if _, err := xfixes.QueryVersion(xconn, 5, 0).Reply(); err == nil {
			c.HasXFixes = true
		}
	}
	if err := shape.Init(xconn); err == nil {
		if _, err := shape.QueryVersion(xconn).Reply(); err == nil {
			c.HasShape = true
		}
	}

	// Load keyboard mapping (non-fatal if unavailable on minimal servers).
	_ = c.reloadKeyboardMapping()

	return c, nil
}

// Close detaches any cached SHM surfaces and closes the X11 connection.
func (c *Conn) Close() {
	if c == nil {
		return
	}
	c.closeOnce.Do(func() {
		c.capMu.Lock()
		if c.capShm != nil {
			c.capShm.Close(c)
			c.capShm = nil
		}
		c.capMu.Unlock()

		if c.X != nil {
			c.X.Close()
		}
	})
}

// Atom interns and caches an X11 atom by name.
func (c *Conn) Atom(name string) (xproto.Atom, error) {
	c.atomMu.RLock()
	if atom, ok := c.atoms[name]; ok {
		c.atomMu.RUnlock()
		return atom, nil
	}
	c.atomMu.RUnlock()

	rep, err := xproto.InternAtom(c.X, false, uint16(len(name)), name).Reply()
	if err != nil {
		return xproto.AtomNone, fmt.Errorf("intern atom %q: %w", name, err)
	}

	c.atomMu.Lock()
	c.atoms[name] = rep.Atom
	c.atomMu.Unlock()
	return rep.Atom, nil
}

// ScreenBounds returns the bounding rectangle of the X11 root window.
func (c *Conn) ScreenBounds() platform.Rect {
	if c == nil || c.Screen == nil {
		return platform.Rect{}
	}
	return platform.Rect{
		X: 0,
		Y: 0,
		W: int(c.Screen.WidthInPixels),
		H: int(c.Screen.HeightInPixels),
	}
}

func (c *Conn) reloadKeyboardMapping() error {
	count := int(c.maxKeycode) - int(c.minKeycode) + 1
	if count <= 0 {
		return nil
	}
	if count > 255 {
		count = 255
	}
	rep, err := xproto.GetKeyboardMapping(c.X, c.minKeycode, byte(count)).Reply()
	if err != nil {
		return err
	}
	c.kbMu.Lock()
	c.keysymsPerCode = int(rep.KeysymsPerKeycode)
	c.keysyms = rep.Keysyms
	c.kbMu.Unlock()
	return nil
}

// KeycodeToKeysym resolves an X11 keycode and modifier state mask into a keysym.
func (c *Conn) KeycodeToKeysym(code xproto.Keycode, state uint16) xproto.Keysym {
	c.kbMu.RLock()
	defer c.kbMu.RUnlock()

	if c.keysymsPerCode <= 0 || code < c.minKeycode || code > c.maxKeycode {
		return KeysymNoSymbol
	}
	base := int(code-c.minKeycode) * c.keysymsPerCode
	if base < 0 || base >= len(c.keysyms) {
		return KeysymNoSymbol
	}

	ks0 := c.keysyms[base]
	var ks1 xproto.Keysym
	if c.keysymsPerCode > 1 && base+1 < len(c.keysyms) {
		ks1 = c.keysyms[base+1]
	}

	shift := state&xproto.ModMaskShift != 0
	lock := state&xproto.ModMaskLock != 0

	if shift {
		if ks1 != KeysymNoSymbol {
			return ks1
		}
		if ks0 >= 'a' && ks0 <= 'z' {
			return ks0 - ('a' - 'A')
		}
		return ks0
	}

	if ks0 == KeysymNoSymbol {
		return KeysymNoSymbol
	}
	if lock && ks0 >= 'a' && ks0 <= 'z' {
		return ks0 - ('a' - 'A')
	}
	return ks0
}

// KeysymToKeycodes finds all physical X11 keycodes mapped to the given keysym.
// For ASCII letters, both lowercase (XK_a..XK_z) and uppercase (XK_A..XK_Z)
// entries in the server keyboard map are matched.
func (c *Conn) KeysymToKeycodes(ks xproto.Keysym) []xproto.Keycode {
	c.kbMu.RLock()
	defer c.kbMu.RUnlock()

	if ks == KeysymNoSymbol || c.keysymsPerCode <= 0 || len(c.keysyms) == 0 {
		return nil
	}

	var alt xproto.Keysym
	if ks >= 'a' && ks <= 'z' {
		alt = ks - ('a' - 'A')
	} else if ks >= 'A' && ks <= 'Z' {
		alt = ks + ('a' - 'A')
	}

	numCodes := len(c.keysyms) / c.keysymsPerCode
	scanCols := func(startCol, endCol int) []xproto.Keycode {
		var out []xproto.Keycode
		for i := 0; i < numCodes; i++ {
			codeInt := int(c.minKeycode) + i
			if codeInt > int(c.maxKeycode) {
				break
			}
			base := i * c.keysymsPerCode
			for col := startCol; col < endCol && col < c.keysymsPerCode; col++ {
				k := c.keysyms[base+col]
				if k == KeysymNoSymbol {
					continue
				}
				if k == ks || (alt != 0 && k == alt) {
					out = append(out, xproto.Keycode(codeInt))
					break
				}
			}
		}
		return out
	}

	// Prefer primary group columns (unshifted/shifted) before auxiliary AltGr/level3+ columns.
	if primary := scanCols(0, 2); len(primary) > 0 {
		return primary
	}
	return scanCols(2, c.keysymsPerCode)
}

var canonicalKeysyms = map[string]xproto.Keysym{
	"Print":        KeysymPrint,
	"Escape":       KeysymEscape,
	"Return":       KeysymReturn,
	"Space":        KeysymSpace,
	"Tab":          KeysymTab,
	"BackSpace":    KeysymBackSpace,
	"Delete":       KeysymDelete,
	"Insert":       KeysymInsert,
	"Home":         KeysymHome,
	"End":          KeysymEnd,
	"PageUp":       KeysymPageUp,
	"PageDown":     KeysymPageDown,
	"Up":           KeysymUp,
	"Down":         KeysymDown,
	"Left":         KeysymLeft,
	"Right":        KeysymRight,
	"Minus":        0x002d,
	"Equal":        0x003d,
	"Comma":        0x002c,
	"Period":       0x002e,
	"Slash":        0x002f,
	"Backslash":    0x005c,
	"Semicolon":    0x003b,
	"Grave":        0x0060,
	"BracketLeft":  0x005b,
	"BracketRight": 0x005d,
}

// LookupKeysym maps a canonical key name from internal/hotkey (such as "A".."Z",
// "a".."z", "0".."9", "F1".."F24", "Print", "Escape", etc.) to its X11 keysym.
func (c *Conn) LookupKeysym(canonicalKey string) (xproto.Keysym, bool) {
	if ks, ok := canonicalKeysyms[canonicalKey]; ok {
		return ks, true
	}

	if len(canonicalKey) == 1 {
		ch := canonicalKey[0]
		switch {
		case ch >= 'a' && ch <= 'z':
			return xproto.Keysym(ch), true
		case ch >= 'A' && ch <= 'Z':
			// Map canonical uppercase letter to lowercase XK_a..XK_z (primary X11 keysym);
			// KeysymToKeycodes matches both XK_a..XK_z and XK_A..XK_Z.
			return xproto.Keysym(ch + ('a' - 'A')), true
		case ch >= '0' && ch <= '9':
			return xproto.Keysym(ch), true
		}
	}

	if len(canonicalKey) >= 2 && len(canonicalKey) <= 3 && (canonicalKey[0] == 'F' || canonicalKey[0] == 'f') {
		n := 0
		valid := true
		for i := 1; i < len(canonicalKey); i++ {
			ch := canonicalKey[i]
			if ch < '0' || ch > '9' {
				valid = false
				break
			}
			n = n*10 + int(ch-'0')
		}
		if valid && n >= 1 && n <= 24 {
			return KeysymF1 + xproto.Keysym(n-1), true
		}
	}

	return KeysymNoSymbol, false
}
