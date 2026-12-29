//go:build windows

package backend

import (
	"context"
	"fmt"
	"image"
	"runtime"
	"syscall"
	"unsafe"

	"flashsnap/internal/hotkey"
	"flashsnap/internal/platform"
)

var (
	user32               = syscall.NewLazyDLL("user32.dll")
	gdi32                = syscall.NewLazyDLL("gdi32.dll")
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	procGetSystemMetrics = user32.NewProc("GetSystemMetrics")
	procGetDC            = user32.NewProc("GetDC")
	procReleaseDC        = user32.NewProc("ReleaseDC")
	procCreateCompatDC   = gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC         = gdi32.NewProc("DeleteDC")
	procCreateCompatBmp  = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject     = gdi32.NewProc("SelectObject")
	procDeleteObject     = gdi32.NewProc("DeleteObject")
	procBitBlt           = gdi32.NewProc("BitBlt")
	procGetDIBits        = gdi32.NewProc("GetDIBits")
	procOpenClipboard    = user32.NewProc("OpenClipboard")
	procCloseClipboard   = user32.NewProc("CloseClipboard")
	procEmptyClipboard   = user32.NewProc("EmptyClipboard")
	procSetClipboardData = user32.NewProc("SetClipboardData")
	procRegisterHotKey   = user32.NewProc("RegisterHotKey")
	procUnregisterHotKey = user32.NewProc("UnregisterHotKey")
	procGetMessageW      = user32.NewProc("GetMessageW")
	procPostThreadMsgW   = user32.NewProc("PostThreadMessageW")
	procSetCursorPos     = user32.NewProc("SetCursorPos")
	procMouseEvent       = user32.NewProc("mouse_event")
	procGlobalAlloc      = kernel32.NewProc("GlobalAlloc")
	procGlobalLock       = kernel32.NewProc("GlobalLock")
	procGlobalUnlock     = kernel32.NewProc("GlobalUnlock")
	procGetCurrentTID    = kernel32.NewProc("GetCurrentThreadId")
)

const (
	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79
	srccopy           = 0x00CC0020
	dibRGBColors      = 0
	biRGB             = 0
	cfDIB             = 8
	cfUnicodeText     = 13
	gmemMoveable      = 0x0002
	wmHotkey          = 0x0312
	wmQuit            = 0x0012
	mouseeventfWheel  = 0x0800
	wheelDelta        = 120
)

type bitmapInfoHeader struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type winMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
}

// New creates a pure-Go Windows Win32 syscall backend (zero CGO).
func New() (platform.Backend, error) {
	return &windowsBackend{}, nil
}

type windowsBackend struct{}

func (b *windowsBackend) Name() string { return "windows-win32" }

func (b *windowsBackend) ScreenBounds() (platform.Rect, error) {
	x, _, _ := procGetSystemMetrics.Call(smXVirtualScreen)
	y, _, _ := procGetSystemMetrics.Call(smYVirtualScreen)
	w, _, _ := procGetSystemMetrics.Call(smCXVirtualScreen)
	h, _, _ := procGetSystemMetrics.Call(smCYVirtualScreen)
	return platform.Rect{X: int(int32(x)), Y: int(int32(y)), W: int(int32(w)), H: int(int32(h))}, nil
}

func (b *windowsBackend) Monitors() ([]platform.Monitor, error) {
	r, err := b.ScreenBounds()
	if err != nil {
		return nil, err
	}
	return []platform.Monitor{{Name: "DISPLAY1", Bounds: r, Primary: true}}, nil
}

func (b *windowsBackend) CaptureRect(r platform.Rect, includeCursor bool) (*image.RGBA, error) {
	r = r.Normalize()
	if r.Empty() {
		return nil, fmt.Errorf("empty capture rect")
	}
	img := image.NewRGBA(image.Rect(0, 0, r.W, r.H))
	if err := b.CaptureInto(r, img, includeCursor); err != nil {
		return nil, err
	}
	return img, nil
}

func (b *windowsBackend) CaptureInto(r platform.Rect, dst *image.RGBA, _ bool) error {
	r = r.Normalize()
	if r.Empty() {
		return fmt.Errorf("empty capture rect")
	}
	hdcScreen, _, _ := procGetDC.Call(0)
	if hdcScreen == 0 {
		return fmt.Errorf("GetDC failed")
	}
	defer procReleaseDC.Call(0, hdcScreen)

	hdcMem, _, _ := procCreateCompatDC.Call(hdcScreen)
	if hdcMem == 0 {
		return fmt.Errorf("CreateCompatibleDC failed")
	}
	defer procDeleteDC.Call(hdcMem)

	hBmp, _, _ := procCreateCompatBmp.Call(hdcScreen, uintptr(r.W), uintptr(r.H))
	if hBmp == 0 {
		return fmt.Errorf("CreateCompatibleBitmap failed")
	}
	defer procDeleteObject.Call(hBmp)

	oldObj, _, _ := procSelectObject.Call(hdcMem, hBmp)
	defer procSelectObject.Call(hdcMem, oldObj)

	ok, _, _ := procBitBlt.Call(hdcMem, 0, 0, uintptr(r.W), uintptr(r.H), hdcScreen, uintptr(r.X), uintptr(r.Y), srccopy)
	if ok == 0 {
		return fmt.Errorf("BitBlt failed")
	}

	hdr := bitmapInfoHeader{
		BiSize:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		BiWidth:       int32(r.W),
		BiHeight:      -int32(r.H),
		BiPlanes:      1,
		BiBitCount:    32,
		BiCompression: biRGB,
	}
	buf := make([]byte, r.W*r.H*4)
	lines, _, _ := procGetDIBits.Call(hdcMem, hBmp, 0, uintptr(r.H), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&hdr)), dibRGBColors)
	if lines == 0 {
		return fmt.Errorf("GetDIBits failed")
	}
	pix := dst.Pix
	for i := 0; i < len(buf) && i+3 < len(pix); i += 4 {
		pix[i+0] = buf[i+2]
		pix[i+1] = buf[i+1]
		pix[i+2] = buf[i+0]
		pix[i+3] = 255
	}
	return nil
}

func (b *windowsBackend) SelectRegion(opts platform.SelectOptions) (platform.SelectResult, error) {
	bounds, err := b.ScreenBounds()
	if err != nil {
		return platform.SelectResult{}, err
	}
	img, err := b.CaptureRect(bounds, false)
	if err != nil {
		return platform.SelectResult{}, err
	}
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
	return platform.SelectResult{Action: act, Region: bounds, Image: img}, nil
}

type noopOverlay struct{ ch chan platform.HUDAction }

func (n *noopOverlay) Update(platform.HUDState) error    { return nil }
func (n *noopOverlay) Events() <-chan platform.HUDAction { return n.ch }
func (n *noopOverlay) PointerInHUD() bool                { return false }
func (n *noopOverlay) Close() error                      { return nil }

func (b *windowsBackend) OpenRecordingOverlay(_ platform.Rect, _ platform.HUDState) (platform.RecordingOverlay, error) {
	return &noopOverlay{ch: make(chan platform.HUDAction)}, nil
}

func (b *windowsBackend) ScrollAt(x, y int, delta int) error {
	procSetCursorPos.Call(uintptr(x), uintptr(y))
	amount := int32(-delta * wheelDelta)
	procMouseEvent.Call(mouseeventfWheel, 0, 0, uintptr(uint32(amount)), 0)
	return nil
}

func (b *windowsBackend) SetClipboard(payload platform.ClipboardPayload) error {
	ok, _, _ := procOpenClipboard.Call(0)
	if ok == 0 {
		return fmt.Errorf("OpenClipboard failed")
	}
	defer procCloseClipboard.Call()
	procEmptyClipboard.Call()

	if len(payload.BMP) > 14 {
		return setWinGlobalClipboard(cfDIB, payload.BMP[14:])
	}
	text := payload.Text
	if text == "" {
		text = payload.FileURI
	}
	u16, err := syscall.UTF16FromString(text)
	if err != nil {
		return err
	}
	raw := unsafe.Slice((*byte)(unsafe.Pointer(&u16[0])), len(u16)*2)
	return setWinGlobalClipboard(cfUnicodeText, raw)
}

func setWinGlobalClipboard(format uintptr, data []byte) error {
	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(len(data)))
	if hMem == 0 {
		return fmt.Errorf("GlobalAlloc failed")
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		return fmt.Errorf("GlobalLock failed")
	}
	dst := unsafe.Slice((*byte)(unsafe.Pointer(ptr)), len(data))
	copy(dst, data)
	procGlobalUnlock.Call(hMem)
	ret, _, _ := procSetClipboardData.Call(format, hMem)
	if ret == 0 {
		return fmt.Errorf("SetClipboardData failed")
	}
	return nil
}

func (b *windowsBackend) ServeClipboard(ctx context.Context, payload platform.ClipboardPayload) error {
	if err := b.SetClipboard(payload); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

func (b *windowsBackend) PinImage(_ *image.RGBA, _ platform.Rect) error {
	return fmt.Errorf("pin window is currently implemented on Linux X11")
}

func (b *windowsBackend) ListenHotkeys(ctx context.Context, bindings []platform.HotkeyBinding) (<-chan platform.HotkeyEvent, error) {
	ch := make(chan platform.HotkeyEvent, 16)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(ch)

		tid, _, _ := procGetCurrentTID.Call()
		idMap := make(map[int]platform.HotkeyBinding)
		for i, bind := range bindings {
			combo, err := hotkey.Parse(bind.Spec)
			if err != nil {
				continue
			}
			var mods uintptr
			if combo.Modifiers&hotkey.ModAlt != 0 {
				mods |= 0x0001
			}
			if combo.Modifiers&hotkey.ModCtrl != 0 {
				mods |= 0x0002
			}
			if combo.Modifiers&hotkey.ModShift != 0 {
				mods |= 0x0004
			}
			if combo.Modifiers&hotkey.ModSuper != 0 {
				mods |= 0x0008
			}
			vk := winVK(combo.Key)
			if vk == 0 {
				continue
			}
			id := i + 1
			ok, _, _ := procRegisterHotKey.Call(0, uintptr(id), mods, uintptr(vk))
			if ok != 0 {
				idMap[id] = bind
				defer procUnregisterHotKey.Call(0, uintptr(id))
			}
		}

		go func() {
			<-ctx.Done()
			procPostThreadMsgW.Call(tid, wmQuit, 0, 0)
		}()

		var msg winMsg
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(r) <= 0 {
				return
			}
			if msg.Message == wmHotkey {
				if bind, ok := idMap[int(msg.WParam)]; ok {
					select {
					case ch <- platform.HotkeyEvent{Name: bind.Name, Spec: bind.Spec}:
					default:
					}
				}
			}
		}
	}()
	return ch, nil
}

func winVK(key string) uint32 {
	if len(key) == 1 {
		ch := key[0]
		if (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			return uint32(ch)
		}
	}
	switch key {
	case "Print":
		return 0x2C
	case "Escape":
		return 0x1B
	case "Return":
		return 0x0D
	case "Space":
		return 0x20
	case "F1":
		return 0x70
	case "F2":
		return 0x71
	case "F3":
		return 0x72
	case "F4":
		return 0x73
	case "F5":
		return 0x74
	case "F6":
		return 0x75
	case "F7":
		return 0x76
	case "F8":
		return 0x77
	case "F9":
		return 0x78
	case "F10":
		return 0x79
	case "F11":
		return 0x7A
	case "F12":
		return 0x7B
	}
	return 0
}

func (b *windowsBackend) Close() error { return nil }
