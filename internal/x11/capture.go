//go:build linux

package x11

import (
	"fmt"
	"image"
	"strings"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/shm"
	"github.com/jezek/xgb/xfixes"
	"github.com/jezek/xgb/xproto"
	"golang.org/x/sys/unix"

	"flashsnap/internal/platform"
)

// ShmSurface represents a SysV shared-memory buffer attached to both this
// process and the X11 server via MIT-SHM.
type ShmSurface struct {
	Seg    shm.Seg
	ShmID  int
	Data   []byte
	Width  int
	Height int
}

// NewShmSurface allocates a 32bpp SysV shared-memory segment and attaches it to
// both the local process and the X11 server. Immediately after X11 attaches,
// IPC_RMID is set so the kernel automatically reclaims the segment on exit or crash.
func NewShmSurface(c *Conn, w, h int) (*ShmSurface, error) {
	if c == nil || c.X == nil || !c.HasSHM {
		return nil, fmt.Errorf("x11 MIT-SHM extension is not available")
	}
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("invalid SHM surface dimensions %dx%d", w, h)
	}
	size := w * h * 4
	if size <= 0 || size/4/w != h {
		return nil, fmt.Errorf("SHM surface size overflow for %dx%d", w, h)
	}

	shmID, err := unix.SysvShmGet(unix.IPC_PRIVATE, size, unix.IPC_CREAT|0o600)
	if err != nil {
		return nil, fmt.Errorf("sysv shmget(%d): %w", size, err)
	}

	data, err := unix.SysvShmAttach(shmID, 0, 0)
	if err != nil {
		_, _ = unix.SysvShmCtl(shmID, unix.IPC_RMID, nil)
		return nil, fmt.Errorf("sysv shmat(%d): %w", shmID, err)
	}

	seg, err := shm.NewSegId(c.X)
	if err != nil {
		_ = unix.SysvShmDetach(data)
		_, _ = unix.SysvShmCtl(shmID, unix.IPC_RMID, nil)
		return nil, fmt.Errorf("shm NewSegId: %w", err)
	}

	// Attach on X server BEFORE marking IPC_RMID, checking for remote/container errors.
	if err := shm.AttachChecked(c.X, seg, uint32(shmID), false).Check(); err != nil {
		_ = unix.SysvShmDetach(data)
		_, _ = unix.SysvShmCtl(shmID, unix.IPC_RMID, nil)
		return nil, fmt.Errorf("shm AttachChecked: %w", err)
	}

	// Mark segment for automatic removal once both X server and this process detach.
	_, _ = unix.SysvShmCtl(shmID, unix.IPC_RMID, nil)

	return &ShmSurface{
		Seg:    seg,
		ShmID:  shmID,
		Data:   data,
		Width:  w,
		Height: h,
	}, nil
}

// Close detaches the shared-memory segment from both the X11 server and this process.
func (s *ShmSurface) Close(c *Conn) {
	if s == nil {
		return
	}
	if s.Seg != 0 && c != nil && c.X != nil {
		_ = shm.DetachChecked(c.X, s.Seg).Check()
		s.Seg = 0
	}
	if s.Data != nil {
		_ = unix.SysvShmDetach(s.Data)
		s.Data = nil
	}
}

// BGRXToRGBA converts 32-bit little-endian BGRX pixels to RGBA with A=255.
// Safe when src and dst alias the same backing array.
func BGRXToRGBA(src []byte, dst []byte, pixels int) {
	n := pixels * 4
	if n <= 0 {
		return
	}
	if len(src) < n {
		n = len(src) &^ 3
	}
	if len(dst) < n {
		n = len(dst) &^ 3
	}
	if n <= 0 {
		return
	}
	s := src[:n]
	d := dst[:n]
	for i := 0; i < n; i += 4 {
		b := s[i]
		g := s[i+1]
		r := s[i+2]
		d[i] = r
		d[i+1] = g
		d[i+2] = b
		d[i+3] = 255
	}
}

// RGBAToBGRX converts 32-bit RGBA pixels to little-endian BGRX (setting X=0xff).
// Safe when src and dst alias the same backing array.
func RGBAToBGRX(src []byte, dst []byte, pixels int) {
	n := pixels * 4
	if n <= 0 {
		return
	}
	if len(src) < n {
		n = len(src) &^ 3
	}
	if len(dst) < n {
		n = len(dst) &^ 3
	}
	if n <= 0 {
		return
	}
	s := src[:n]
	d := dst[:n]
	for i := 0; i < n; i += 4 {
		r := s[i]
		g := s[i+1]
		b := s[i+2]
		d[i] = b
		d[i+1] = g
		d[i+2] = r
		d[i+3] = 0xff
	}
}

// captureBGRXWith captures rect r in BGRX format and invokes fn with the raw buffer
// while holding c.capMu (avoiding extra allocations on the MIT-SHM fast path).
func (c *Conn) captureBGRXWith(r platform.Rect, fn func(bgrx []byte, w, h int) error) error {
	if c == nil || c.X == nil {
		return fmt.Errorf("x11 connection is closed")
	}
	r = r.Clamp(c.ScreenBounds())
	if r.Empty() {
		return fmt.Errorf("empty capture rect")
	}

	size := r.W * r.H * 4

	c.capMu.Lock()
	defer c.capMu.Unlock()

	if c.HasSHM && c.capShmOK {
		if c.capShm == nil || len(c.capShm.Data) < size {
			if c.capShm != nil {
				c.capShm.Close(c)
				c.capShm = nil
			}
			surf, err := NewShmSurface(c, r.W, r.H)
			if err != nil {
				// Remote or container X server rejected SHM; fall back permanently on this Conn.
				c.capShmOK = false
			} else {
				c.capShm = surf
			}
		}

		if c.capShm != nil {
			rep, err := shm.GetImage(
				c.X,
				xproto.Drawable(c.Root),
				int16(r.X), int16(r.Y),
				uint16(r.W), uint16(r.H),
				0xffffffff,
				xproto.ImageFormatZPixmap,
				c.capShm.Seg,
				0,
			).Reply()
			if err == nil && rep != nil && int(rep.Size) >= size {
				return fn(c.capShm.Data[:size], r.W, r.H)
			}
		}
	}

	rep, err := xproto.GetImage(
		c.X,
		xproto.ImageFormatZPixmap,
		xproto.Drawable(c.Root),
		int16(r.X), int16(r.Y),
		uint16(r.W), uint16(r.H),
		0xffffffff,
	).Reply()
	if err != nil {
		return fmt.Errorf("x11 GetImage(%s): %w", r.String(), err)
	}
	if len(rep.Data) < size {
		return fmt.Errorf("x11 GetImage returned %d bytes, expected %d", len(rep.Data), size)
	}
	return fn(rep.Data[:size], r.W, r.H)
}

// CaptureBGRX captures the screen region r and returns a copy of the raw BGRX pixel bytes
// along with the clamped width and height.
func (c *Conn) CaptureBGRX(r platform.Rect) ([]byte, int, int, error) {
	var out []byte
	var w, h int
	err := c.captureBGRXWith(r, func(bgrx []byte, cw, ch int) error {
		out = make([]byte, len(bgrx))
		copy(out, bgrx)
		w, h = cw, ch
		return nil
	})
	if err != nil {
		return nil, 0, 0, err
	}
	return out, w, h, nil
}

// CaptureRect captures the screen region r into a newly allocated *image.RGBA.
func (c *Conn) CaptureRect(r platform.Rect, includeCursor bool) (*image.RGBA, error) {
	clamped := r.Clamp(c.ScreenBounds())
	if clamped.Empty() {
		return nil, fmt.Errorf("empty capture rect")
	}
	dst := image.NewRGBA(image.Rect(0, 0, clamped.W, clamped.H))
	if err := c.CaptureInto(clamped, dst, includeCursor); err != nil {
		return nil, err
	}
	return dst, nil
}

// CaptureInto captures the screen region r directly into dst without allocating
// intermediate pixel buffers on the MIT-SHM fast path.
func (c *Conn) CaptureInto(r platform.Rect, dst *image.RGBA, includeCursor bool) error {
	if dst == nil {
		return fmt.Errorf("nil destination image")
	}
	clamped := r.Clamp(c.ScreenBounds())
	if clamped.Empty() {
		return fmt.Errorf("empty capture rect")
	}

	dstW := dst.Bounds().Dx()
	dstH := dst.Bounds().Dy()
	if dstW <= 0 || dstH <= 0 {
		return fmt.Errorf("empty destination image bounds")
	}

	err := c.captureBGRXWith(clamped, func(bgrx []byte, w, h int) error {
		if w == dstW && h == dstH && dst.Stride == w*4 {
			BGRXToRGBA(bgrx, dst.Pix, w*h)
			return nil
		}
		copyW := w
		if dstW < copyW {
			copyW = dstW
		}
		copyH := h
		if dstH < copyH {
			copyH = dstH
		}
		srcStride := w * 4
		for y := 0; y < copyH; y++ {
			srcOff := y * srcStride
			dstOff := y * dst.Stride
			BGRXToRGBA(bgrx[srcOff:srcOff+copyW*4], dst.Pix[dstOff:dstOff+copyW*4], copyW)
		}
		return nil
	})
	if err != nil {
		return err
	}

	if includeCursor && c.HasXFixes {
		c.compositeCursor(clamped, dst)
	}
	return nil
}

func (c *Conn) compositeCursor(r platform.Rect, dst *image.RGBA) {
	cur, err := xfixes.GetCursorImage(c.X).Reply()
	if err != nil || cur == nil || cur.Width == 0 || cur.Height == 0 {
		return
	}

	cw := int(cur.Width)
	ch := int(cur.Height)
	if len(cur.CursorImage) < cw*ch {
		return
	}

	originX := int(cur.X) - int(cur.Xhot) - r.X
	originY := int(cur.Y) - int(cur.Yhot) - r.Y
	dstW := dst.Bounds().Dx()
	dstH := dst.Bounds().Dy()

	// Fast reject when cursor is completely outside capture rect.
	if originX+cw <= 0 || originY+ch <= 0 || originX >= dstW || originY >= dstH {
		return
	}

	for cy := 0; cy < ch; cy++ {
		dy := originY + cy
		if dy < 0 || dy >= dstH {
			continue
		}
		rowOff := cy * cw
		dstRow := dy * dst.Stride
		for cx := 0; cx < cw; cx++ {
			dx := originX + cx
			if dx < 0 || dx >= dstW {
				continue
			}
			px := cur.CursorImage[rowOff+cx]
			sa := (px >> 24) & 0xff
			if sa == 0 {
				continue
			}
			sr := (px >> 16) & 0xff
			sg := (px >> 8) & 0xff
			sb := px & 0xff

			di := dstRow + dx*4
			if sa == 255 {
				dst.Pix[di] = byte(sr)
				dst.Pix[di+1] = byte(sg)
				dst.Pix[di+2] = byte(sb)
				dst.Pix[di+3] = 255
				continue
			}

			// Premultiplied ARGB SrcOver opaque RGBA destination.
			invA := 255 - sa
			outR := sr + (uint32(dst.Pix[di])*invA+127)/255
			outG := sg + (uint32(dst.Pix[di+1])*invA+127)/255
			outB := sb + (uint32(dst.Pix[di+2])*invA+127)/255
			if outR > 255 {
				outR = 255
			}
			if outG > 255 {
				outG = 255
			}
			if outB > 255 {
				outB = 255
			}
			dst.Pix[di] = byte(outR)
			dst.Pix[di+1] = byte(outG)
			dst.Pix[di+2] = byte(outB)
			dst.Pix[di+3] = 255
		}
	}
}

// PutBGRX blits a sub-rectangle (srcX, srcY, w, h) from a totalW x totalH BGRX buffer
// onto drawable at (dstX, dstY). Uses MIT-SHM when surf is provided and valid; otherwise
// falls back to xproto.PutImage split into <= 64 KB strips.
func (c *Conn) PutBGRX(
	drawable xproto.Drawable,
	gc xproto.Gcontext,
	surf *ShmSurface,
	buf []byte,
	totalW, totalH int,
	srcX, srcY, w, h int,
	dstX, dstY int,
) error {
	if c == nil || c.X == nil {
		return fmt.Errorf("x11 connection is closed")
	}
	if totalW <= 0 || totalH <= 0 || w <= 0 || h <= 0 {
		return nil
	}

	// Clamp sub-rectangle to source buffer bounds.
	if srcX < 0 {
		dstX -= srcX
		w += srcX
		srcX = 0
	}
	if srcY < 0 {
		dstY -= srcY
		h += srcY
		srcY = 0
	}
	if srcX+w > totalW {
		w = totalW - srcX
	}
	if srcY+h > totalH {
		h = totalH - srcY
	}
	if w <= 0 || h <= 0 {
		return nil
	}

	needBytes := totalW * totalH * 4
	if buf == nil && surf != nil && len(surf.Data) >= needBytes {
		buf = surf.Data
	}
	if len(buf) < needBytes {
		return fmt.Errorf("PutBGRX buffer too small: got %d, need %d", len(buf), needBytes)
	}

	// MIT-SHM fast path.
	if surf != nil && surf.Seg != 0 && c.HasSHM && len(surf.Data) >= needBytes {
		if &buf[0] != &surf.Data[0] {
			stride := totalW * 4
			if srcX == 0 && w == totalW {
				start := srcY * stride
				end := (srcY + h) * stride
				copy(surf.Data[start:end], buf[start:end])
			} else {
				rowBytes := w * 4
				for row := 0; row < h; row++ {
					off := (srcY+row)*stride + srcX*4
					copy(surf.Data[off:off+rowBytes], buf[off:off+rowBytes])
				}
			}
		}

		err := shm.PutImageChecked(
			c.X,
			drawable,
			gc,
			uint16(totalW),
			uint16(totalH),
			uint16(srcX),
			uint16(srcY),
			uint16(w),
			uint16(h),
			int16(dstX),
			int16(dstY),
			c.Depth,
			xproto.ImageFormatZPixmap,
			0,
			surf.Seg,
			0,
		).Check()
		if err == nil {
			return nil
		}
		// Fall back to core PutImage if SHM blit fails.
	}

	// Core X11 fallback: split into horizontal strips <= 64 KB (and <= X11 MaxRequestLength).
	maxStripBytes := 64 * 1024
	if setup := xproto.Setup(c.X); setup != nil && setup.MaximumRequestLength > 0 {
		serverMax := int(setup.MaximumRequestLength)*4 - 64
		if serverMax > 0 && serverMax < maxStripBytes {
			maxStripBytes = serverMax
		}
	}
	if maxStripBytes < 4096 {
		maxStripBytes = 4096
	}

	stride := totalW * 4
	rowBytes := w * 4
	rowsPerStrip := maxStripBytes / rowBytes
	if rowsPerStrip < 1 {
		// Extremely wide single row: tile horizontally 1 row at a time.
		colW := maxStripBytes / 4
		if colW < 1 {
			colW = 1
		}
		for row := 0; row < h; row++ {
			for col := 0; col < w; col += colW {
				cw := colW
				if col+cw > w {
					cw = w - col
				}
				off := (srcY+row)*stride + (srcX+col)*4
				xproto.PutImage(
					c.X,
					xproto.ImageFormatZPixmap,
					drawable,
					gc,
					uint16(cw),
					1,
					int16(dstX+col),
					int16(dstY+row),
					0,
					c.Depth,
					buf[off:off+cw*4],
				)
			}
		}
		return nil
	}

	var stripBuf []byte
	if srcX != 0 || w != totalW {
		stripBuf = make([]byte, rowsPerStrip*rowBytes)
	}

	for yOff := 0; yOff < h; yOff += rowsPerStrip {
		stripH := rowsPerStrip
		if yOff+stripH > h {
			stripH = h - yOff
		}

		var data []byte
		if srcX == 0 && w == totalW {
			start := (srcY + yOff) * stride
			data = buf[start : start+stripH*stride]
		} else {
			data = stripBuf[:stripH*rowBytes]
			for r := 0; r < stripH; r++ {
				srcOff := (srcY+yOff+r)*stride + srcX*4
				copy(data[r*rowBytes:(r+1)*rowBytes], buf[srcOff:srcOff+rowBytes])
			}
		}

		xproto.PutImage(
			c.X,
			xproto.ImageFormatZPixmap,
			drawable,
			gc,
			uint16(w),
			uint16(stripH),
			int16(dstX),
			int16(dstY+yOff),
			0,
			c.Depth,
			data,
		)
	}
	return nil
}

// Monitors enumerates connected physical monitors via XRandR, falling back to
// a single monitor spanning the root window if XRandR is unavailable.
func (c *Conn) Monitors() ([]platform.Monitor, error) {
	fallback := []platform.Monitor{
		{
			Name:    "default",
			Bounds:  c.ScreenBounds(),
			Primary: true,
		},
	}
	if !c.HasRandR {
		return fallback, nil
	}

	var (
		crtcs           []randr.Crtc
		configTimestamp xproto.Timestamp
	)

	if cur, err := randr.GetScreenResourcesCurrent(c.X, c.Root).Reply(); err == nil && cur != nil {
		crtcs = cur.Crtcs
		configTimestamp = cur.ConfigTimestamp
	} else if res, err := randr.GetScreenResources(c.X, c.Root).Reply(); err == nil && res != nil {
		crtcs = res.Crtcs
		configTimestamp = res.ConfigTimestamp
	} else {
		return fallback, nil
	}

	var primaryOutput randr.Output
	if pRep, err := randr.GetOutputPrimary(c.X, c.Root).Reply(); err == nil && pRep != nil {
		primaryOutput = pRep.Output
	}

	var monitors []platform.Monitor
	for _, crtc := range crtcs {
		info, err := randr.GetCrtcInfo(c.X, crtc, configTimestamp).Reply()
		if err != nil || info == nil || info.Mode == 0 || info.Width == 0 || info.Height == 0 {
			continue
		}

		var name string
		isPrimary := false
		for _, out := range info.Outputs {
			if out == primaryOutput {
				isPrimary = true
			}
			if name == "" {
				if outInfo, err := randr.GetOutputInfo(c.X, out, configTimestamp).Reply(); err == nil && outInfo != nil && len(outInfo.Name) > 0 {
					name = string(outInfo.Name)
				}
			}
		}
		if name == "" {
			name = fmt.Sprintf("CRTC-%d", crtc)
		}

		monitors = append(monitors, platform.Monitor{
			Name: name,
			Bounds: platform.Rect{
				X: int(info.X),
				Y: int(info.Y),
				W: int(info.Width),
				H: int(info.Height),
			},
			Primary: isPrimary,
		})
	}

	if len(monitors) == 0 {
		return fallback, nil
	}

	hasPrimary := false
	for _, m := range monitors {
		if m.Primary {
			hasPrimary = true
			break
		}
	}
	if !hasPrimary {
		monitors[0].Primary = true
	}
	return monitors, nil
}

// Windows returns viewable top-level windows ordered top-most first for
// snap-to-window selection.
func (c *Conn) Windows() ([]platform.WindowInfo, error) {
	if c == nil || c.X == nil {
		return nil, fmt.Errorf("x11 connection is closed")
	}

	var wids []xproto.Window
	fromEWMH := false

	if stackingAtom, err := c.Atom("_NET_CLIENT_LIST_STACKING"); err == nil && stackingAtom != xproto.AtomNone {
		if prop, err := xproto.GetProperty(c.X, false, c.Root, stackingAtom, xproto.AtomAny, 0, 4096).Reply(); err == nil && prop != nil && prop.Format == 32 && len(prop.Value) >= 4 {
			count := len(prop.Value) / 4
			wids = make([]xproto.Window, 0, count)
			// _NET_CLIENT_LIST_STACKING is ordered bottom-to-top; reverse for top-most first.
			for i := count - 1; i >= 0; i-- {
				wid := xproto.Window(xgb.Get32(prop.Value[i*4:]))
				if wid != xproto.WindowNone {
					wids = append(wids, wid)
				}
			}
			fromEWMH = true
		}
	}

	// Fallback for non-EWMH WMs / bare X servers.
	if len(wids) == 0 {
		tree, err := xproto.QueryTree(c.X, c.Root).Reply()
		if err != nil {
			return nil, fmt.Errorf("x11 QueryTree: %w", err)
		}
		wids = make([]xproto.Window, 0, len(tree.Children))
		for i := len(tree.Children) - 1; i >= 0; i-- {
			wids = append(wids, tree.Children[i])
		}
	}

	netWMNameAtom, _ := c.Atom("_NET_WM_NAME")
	frameExtentsAtom, _ := c.Atom("_NET_FRAME_EXTENTS")
	wmStateAtom, _ := c.Atom("_NET_WM_STATE")
	wmStateHiddenAtom, _ := c.Atom("_NET_WM_STATE_HIDDEN")
	wmTypeAtom, _ := c.Atom("_NET_WM_WINDOW_TYPE")
	wmTypeDesktopAtom, _ := c.Atom("_NET_WM_WINDOW_TYPE_DESKTOP")

	screen := c.ScreenBounds()
	windows := make([]platform.WindowInfo, 0, len(wids))

	for _, wid := range wids {
		attr, err := xproto.GetWindowAttributes(c.X, wid).Reply()
		if err != nil || attr == nil {
			continue
		}
		if attr.MapState != xproto.MapStateViewable || attr.Class == xproto.WindowClassInputOnly {
			continue
		}

		// Skip hidden/minimized or desktop background windows reported by EWMH.
		if fromEWMH {
			if wmStateAtom != xproto.AtomNone && wmStateHiddenAtom != xproto.AtomNone && c.windowHasAtom(wid, wmStateAtom, wmStateHiddenAtom) {
				continue
			}
			if wmTypeAtom != xproto.AtomNone && wmTypeDesktopAtom != xproto.AtomNone && c.windowHasAtom(wid, wmTypeAtom, wmTypeDesktopAtom) {
				continue
			}
		}

		geom, err := xproto.GetGeometry(c.X, xproto.Drawable(wid)).Reply()
		if err != nil || geom == nil || geom.Width == 0 || geom.Height == 0 {
			continue
		}

		trans, err := xproto.TranslateCoordinates(c.X, wid, c.Root, 0, 0).Reply()
		if err != nil || trans == nil || !trans.SameScreen {
			continue
		}

		rect := platform.Rect{
			X: int(trans.DstX),
			Y: int(trans.DstY),
			W: int(geom.Width),
			H: int(geom.Height),
		}

		// Expand client geometry by WM frame decorations if present.
		if fromEWMH && frameExtentsAtom != xproto.AtomNone {
			if ext, err := xproto.GetProperty(c.X, false, wid, frameExtentsAtom, xproto.AtomCardinal, 0, 4).Reply(); err == nil && ext != nil && ext.Format == 32 && len(ext.Value) >= 16 {
				left := int(xgb.Get32(ext.Value[0:4]))
				right := int(xgb.Get32(ext.Value[4:8]))
				top := int(xgb.Get32(ext.Value[8:12]))
				bottom := int(xgb.Get32(ext.Value[12:16]))
				rect.X -= left
				rect.Y -= top
				rect.W += left + right
				rect.H += top + bottom
			}
		}

		rect = rect.Clamp(screen)
		if rect.Empty() {
			continue
		}

		title := c.windowTitle(wid, netWMNameAtom)
		windows = append(windows, platform.WindowInfo{
			ID:     uint32(wid),
			Bounds: rect,
			Title:  title,
		})
	}

	return windows, nil
}

func (c *Conn) windowHasAtom(wid xproto.Window, propAtom, target xproto.Atom) bool {
	prop, err := xproto.GetProperty(c.X, false, wid, propAtom, xproto.AtomAtom, 0, 64).Reply()
	if err != nil || prop == nil || prop.Format != 32 {
		return false
	}
	for i := 0; i+4 <= len(prop.Value); i += 4 {
		if xproto.Atom(xgb.Get32(prop.Value[i:i+4])) == target {
			return true
		}
	}
	return false
}

func (c *Conn) windowTitle(wid xproto.Window, netWMNameAtom xproto.Atom) string {
	if netWMNameAtom != xproto.AtomNone {
		if prop, err := xproto.GetProperty(c.X, false, wid, netWMNameAtom, xproto.AtomAny, 0, 1024).Reply(); err == nil && prop != nil && len(prop.Value) > 0 {
			if s := strings.TrimRight(string(prop.Value), "\x00"); s != "" {
				return s
			}
		}
	}
	if prop, err := xproto.GetProperty(c.X, false, wid, xproto.AtomWmName, xproto.AtomAny, 0, 1024).Reply(); err == nil && prop != nil && len(prop.Value) > 0 {
		return strings.TrimRight(string(prop.Value), "\x00")
	}
	return ""
}
