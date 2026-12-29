//go:build linux

package x11

import (
	"fmt"
	"image"
	"strings"
	"time"

	"github.com/jezek/xgb/xproto"

	"flashsnap/internal/platform"
)

const (
	xkBackSpace xproto.Keysym = 0xff08
	xkReturn    xproto.Keysym = 0xff0d
	xkEscape    xproto.Keysym = 0xff1b
	xkLeft      xproto.Keysym = 0xff51
	xkUp        xproto.Keysym = 0xff52
	xkRight     xproto.Keysym = 0xff53
	xkDown      xproto.Keysym = 0xff54
	xkKPEnter   xproto.Keysym = 0xff8d
)

// Standard X11 "cursor" font glyph indices.
const (
	xcBottomLeftCorner  uint16 = 12
	xcBottomRightCorner uint16 = 14
	xcCrosshair         uint16 = 34
	xcFleur             uint16 = 52
	xcHand2             uint16 = 60
	xcLeftPtr           uint16 = 68
	xcSBHDoubleArrow    uint16 = 108
	xcSBVDoubleArrow    uint16 = 116
	xcTopLeftCorner     uint16 = 134
	xcTopRightCorner    uint16 = 136
)

type cursorSet struct {
	font     xproto.Font
	hasFont  bool
	cross    xproto.Cursor
	arrow    xproto.Cursor
	hand     xproto.Cursor
	move     xproto.Cursor
	hResize  xproto.Cursor
	vResize  xproto.Cursor
	tlResize xproto.Cursor
	trResize xproto.Cursor
	blResize xproto.Cursor
	brResize xproto.Cursor
	all      []xproto.Cursor
}

func loadCursorSet(c *Conn) *cursorSet {
	cs := &cursorSet{}
	fid, err := xproto.NewFontId(c.X)
	if err != nil {
		return cs
	}
	if err := xproto.OpenFontChecked(c.X, fid, uint16(len("cursor")), "cursor").Check(); err != nil {
		return cs
	}
	cs.font = fid
	cs.hasFont = true

	mk := func(glyph uint16) xproto.Cursor {
		cid, err := xproto.NewCursorId(c.X)
		if err != nil {
			return 0
		}
		xproto.CreateGlyphCursor(c.X, cid, fid, fid, glyph, glyph+1,
			0xFFFF, 0xFFFF, 0xFFFF,
			0x0F00, 0x1700, 0x2A00,
		)
		cs.all = append(cs.all, cid)
		return cid
	}

	cs.cross = mk(xcCrosshair)
	cs.arrow = mk(xcLeftPtr)
	cs.hand = mk(xcHand2)
	cs.move = mk(xcFleur)
	cs.hResize = mk(xcSBHDoubleArrow)
	cs.vResize = mk(xcSBVDoubleArrow)
	cs.tlResize = mk(xcTopLeftCorner)
	cs.trResize = mk(xcTopRightCorner)
	cs.blResize = mk(xcBottomLeftCorner)
	cs.brResize = mk(xcBottomRightCorner)
	return cs
}

func (cs *cursorSet) close(c *Conn) {
	if cs == nil {
		return
	}
	for _, cid := range cs.all {
		if cid != 0 {
			xproto.FreeCursor(c.X, cid)
		}
	}
	if cs.hasFont {
		xproto.CloseFont(c.X, cs.font)
	}
}

type overlayState int

const (
	stateIdle overlayState = iota
	stateDragging
	stateSelected
)

type subDragMode int

const (
	subDragNone subDragMode = iota
	subDragResize
	subDragMove
	subDragAnnot
)

type handleID int

const (
	handleNone handleID = iota
	handleTL
	handleT
	handleTR
	handleR
	handleBR
	handleB
	handleBL
	handleL
)

type annotKind int

const (
	toolNone annotKind = iota
	toolRect
	toolArrow
	toolPen
	toolMosaic
)

type annotation struct {
	kind      annotKind
	x0, y0    int
	x1, y1    int
	points    [][2]int
	r, g, b   uint8
	thickness int
}

type tbBtnKind int

const (
	btnTool tbBtnKind = iota
	btnUndo
	btnRedo
	btnAction
)

type tbButton struct {
	rect     platform.Rect
	label    string
	kind     tbBtnKind
	tool     annotKind
	action   platform.Action
	r, g, b  uint8
	darkText bool
	primary  bool
	active   bool
	disabled bool
}

type overlaySession struct {
	c        *Conn
	wid      xproto.Window
	gc       xproto.Gcontext
	surf     *ShmSurface
	frontBuf []byte
	rawBg    []byte
	dimBg    []byte
	annotBuf []byte

	screenBounds platform.Rect // absolute screen bounds
	localBounds  platform.Rect // 0, 0, W, H
	w, h         int

	opts    platform.SelectOptions
	mode    string
	windows []platform.WindowInfo // shifted into local coords

	cursors *cursorSet
	curID   xproto.Cursor

	state      overlayState
	subDrag    subDragMode
	activeHdl  handleID
	anchorRect platform.Rect

	mx, my        int
	dragStartX    int
	dragStartY    int
	dragMoved     bool
	moveOffX      int
	moveOffY      int
	sel           platform.Rect
	hoveredWin    *platform.WindowInfo
	lastClickTime time.Time
	lastClickX    int
	lastClickY    int

	activeTool  annotKind
	annotations []annotation
	redoStack   []annotation
	liveAnnot   *annotation

	tbRect    platform.Rect
	tbDivider int // x coord of vertical divider, 0 if none
	tbButtons []tbButton
	hoverBtn  int // index into tbButtons, -1 if none

	done   bool
	result platform.SelectResult
}

// SelectRegion opens a full-screen interactive pure-Go X11 overlay for region selection,
// window snapping, 4x magnifier color picking, inline annotations, and action dispatch.
func SelectRegion(opts platform.SelectOptions) (platform.SelectResult, error) {
	c, err := Open()
	if err != nil {
		return platform.SelectResult{}, fmt.Errorf("x11 overlay open: %w", err)
	}
	defer c.Close()

	bounds := c.ScreenBounds()
	if bounds.Empty() {
		return platform.SelectResult{}, fmt.Errorf("x11 overlay: empty screen bounds")
	}

	rawBg, w, h, err := c.CaptureBGRX(bounds)
	if err != nil {
		return platform.SelectResult{}, fmt.Errorf("x11 overlay capture: %w", err)
	}
	if w <= 0 || h <= 0 || len(rawBg) < w*h*4 {
		return platform.SelectResult{}, fmt.Errorf("x11 overlay: invalid capture dimensions %dx%d", w, h)
	}

	// Precompute 45% brightness darkened backdrop in one tight loop (115/256 ≈ 44.9%).
	dimBg := make([]byte, w*h*4)
	for i := 0; i < w*h*4; i += 4 {
		dimBg[i] = uint8((uint32(rawBg[i]) * 115) >> 8)
		dimBg[i+1] = uint8((uint32(rawBg[i+1]) * 115) >> 8)
		dimBg[i+2] = uint8((uint32(rawBg[i+2]) * 115) >> 8)
		dimBg[i+3] = 0xFF
	}

	localBounds := platform.Rect{X: 0, Y: 0, W: w, H: h}

	var localWins []platform.WindowInfo
	if opts.ShowWindowSnap {
		if wins, wErr := c.Windows(); wErr == nil {
			for _, win := range wins {
				r := platform.Rect{
					X: win.Bounds.X - bounds.X,
					Y: win.Bounds.Y - bounds.Y,
					W: win.Bounds.W,
					H: win.Bounds.H,
				}.Clamp(localBounds)
				if r.W >= 16 && r.H >= 16 {
					win.Bounds = r
					localWins = append(localWins, win)
				}
			}
		}
	}

	var surf *ShmSurface
	var frontBuf []byte
	if c.HasSHM {
		if s, sErr := NewShmSurface(c, w, h); sErr == nil {
			surf = s
			frontBuf = s.Data
			defer surf.Close(c)
		}
	}
	if frontBuf == nil {
		frontBuf = make([]byte, w*h*4)
	}

	wid, err := xproto.NewWindowId(c.X)
	if err != nil {
		return platform.SelectResult{}, fmt.Errorf("x11 overlay window id: %w", err)
	}

	cursors := loadCursorSet(c)
	defer cursors.close(c)

	eventMask := uint32(
		xproto.EventMaskExposure |
			xproto.EventMaskButtonPress |
			xproto.EventMaskButtonRelease |
			xproto.EventMaskPointerMotion |
			xproto.EventMaskKeyPress,
	)

	// ValueList MUST be ordered by ascending bit position of ValueMask.
	valMask := uint32(xproto.CwBackPixmap | xproto.CwOverrideRedirect | xproto.CwSaveUnder | xproto.CwEventMask)
	valList := []uint32{
		xproto.BackPixmapNone,
		1,
		1,
		eventMask,
	}
	if cursors.cross != 0 {
		valMask |= xproto.CwCursor
		valList = append(valList, uint32(cursors.cross))
	}

	if err := xproto.CreateWindowChecked(
		c.X,
		c.Depth,
		wid,
		c.Root,
		int16(bounds.X), int16(bounds.Y),
		uint16(w), uint16(h),
		0,
		xproto.WindowClassInputOutput,
		c.Visual,
		valMask,
		valList,
	).Check(); err != nil {
		return platform.SelectResult{}, fmt.Errorf("x11 overlay create window: %w", err)
	}

	gc, err := xproto.NewGcontextId(c.X)
	if err != nil {
		xproto.DestroyWindow(c.X, wid)
		return platform.SelectResult{}, fmt.Errorf("x11 overlay gc id: %w", err)
	}
	xproto.CreateGC(c.X, gc, xproto.Drawable(wid), xproto.GcGraphicsExposures, []uint32{0})

	var pointerGrabbed, keyboardGrabbed bool
	defer func() {
		if pointerGrabbed {
			xproto.UngrabPointer(c.X, xproto.TimeCurrentTime)
		}
		if keyboardGrabbed {
			xproto.UngrabKeyboard(c.X, xproto.TimeCurrentTime)
		}
		xproto.FreeGC(c.X, gc)
		xproto.UnmapWindow(c.X, wid)
		xproto.DestroyWindow(c.X, wid)
		c.X.Sync()
	}()

	xproto.MapWindow(c.X, wid)
	xproto.ConfigureWindow(c.X, wid, xproto.ConfigWindowStackMode, []uint32{xproto.StackModeAbove})
	c.X.Sync()

	// Grab pointer & keyboard with retry loop in case a global hotkey grab is still releasing.
	grabPtrMask := uint16(xproto.EventMaskButtonPress | xproto.EventMaskButtonRelease | xproto.EventMaskPointerMotion)
	for i := 0; i < 15; i++ {
		rep, gErr := xproto.GrabPointer(
			c.X, false, wid, grabPtrMask,
			xproto.GrabModeAsync, xproto.GrabModeAsync,
			wid, xproto.CursorNone, xproto.TimeCurrentTime,
		).Reply()
		if gErr == nil && rep != nil && rep.Status == xproto.GrabStatusSuccess {
			pointerGrabbed = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for i := 0; i < 15; i++ {
		rep, gErr := xproto.GrabKeyboard(
			c.X, false, wid, xproto.TimeCurrentTime,
			xproto.GrabModeAsync, xproto.GrabModeAsync,
		).Reply()
		if gErr == nil && rep != nil && rep.Status == xproto.GrabStatusSuccess {
			keyboardGrabbed = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	initX, initY := w/2, h/2
	if qp, qErr := xproto.QueryPointer(c.X, wid).Reply(); qErr == nil && qp != nil {
		initX = clampInt(int(qp.WinX), 0, w-1)
		initY = clampInt(int(qp.WinY), 0, h-1)
	}

	mode := strings.ToLower(strings.TrimSpace(opts.InitialMode))
	if mode == "" {
		mode = "shot"
	}

	s := &overlaySession{
		c:            c,
		wid:          wid,
		gc:           gc,
		surf:         surf,
		frontBuf:     frontBuf,
		rawBg:        rawBg,
		dimBg:        dimBg,
		screenBounds: bounds,
		localBounds:  localBounds,
		w:            w,
		h:            h,
		opts:         opts,
		mode:         mode,
		windows:      localWins,
		cursors:      cursors,
		curID:        cursors.cross,
		state:        stateIdle,
		mx:           initX,
		my:           initY,
		hoverBtn:     -1,
	}

	s.updateHoveredWindow()
	s.render()

	// Main event loop with MotionNotify coalescing for silky-smooth 60+ FPS dragging.
	for !s.done {
		ev, xerr := c.X.WaitForEvent()
		if ev == nil && xerr == nil {
			// X11 connection closed
			return platform.SelectResult{Action: platform.ActionCancel}, nil
		}

		needsRedraw := false
		if ev != nil {
			if s.handleEvent(ev) {
				needsRedraw = true
			}
		}

		// Drain any immediately queued events so consecutive MotionNotify events coalesce.
		for !s.done {
			ev2, xerr2 := c.X.PollForEvent()
			if ev2 == nil && xerr2 == nil {
				break
			}
			if ev2 != nil {
				if s.handleEvent(ev2) {
					needsRedraw = true
				}
			}
		}

		if !s.done && needsRedraw {
			s.render()
		}
	}

	return s.result, nil
}

func (s *overlaySession) setCursor(cur xproto.Cursor) {
	if cur == 0 || cur == s.curID {
		return
	}
	s.curID = cur
	xproto.ChangeWindowAttributes(s.c.X, s.wid, xproto.CwCursor, []uint32{uint32(cur)})
}

func (s *overlaySession) handleEvent(ev interface{}) bool {
	switch e := ev.(type) {
	case xproto.ExposeEvent:
		if e.Count == 0 {
			return true
		}
		return false
	case xproto.MotionNotifyEvent:
		return s.onMotion(int(e.EventX), int(e.EventY))
	case xproto.ButtonPressEvent:
		return s.onButtonPress(e.Detail, int(e.EventX), int(e.EventY))
	case xproto.ButtonReleaseEvent:
		return s.onButtonRelease(e.Detail, int(e.EventX), int(e.EventY))
	case xproto.KeyPressEvent:
		return s.onKeyPress(e.Detail, e.State)
	default:
		return false
	}
}

func (s *overlaySession) updateHoveredWindow() {
	s.hoveredWin = nil
	if !s.opts.ShowWindowSnap {
		return
	}
	for i := range s.windows {
		if s.windows[i].Bounds.Contains(s.mx, s.my) {
			s.hoveredWin = &s.windows[i]
			return
		}
	}
}

func (s *overlaySession) primaryAction() platform.Action {
	switch s.mode {
	case "gif":
		return platform.ActionGIF
	case "apng":
		return platform.ActionAPNG
	case "long":
		return platform.ActionLong
	case "video":
		return platform.ActionVideo
	case "pin":
		return platform.ActionPin
	default:
		return platform.ActionCopy
	}
}

func (s *overlaySession) finishCancel() {
	s.result = platform.SelectResult{Action: platform.ActionCancel}
	s.done = true
}

func (s *overlaySession) finishColorPick() {
	px := clampInt(s.mx, 0, s.w-1)
	py := clampInt(s.my, 0, s.h-1)
	off := (py*s.w + px) * 4
	b, g, r := s.rawBg[off], s.rawBg[off+1], s.rawBg[off+2]
	hex := fmt.Sprintf("#%02X%02X%02X", r, g, b)
	s.result = platform.SelectResult{
		Action: platform.ActionColor,
		Region: platform.Rect{
			X: s.screenBounds.X + px,
			Y: s.screenBounds.Y + py,
			W: 1,
			H: 1,
		},
		ColorHex: hex,
	}
	s.done = true
}

func (s *overlaySession) finishAction(act platform.Action) {
	if act == platform.ActionCancel {
		s.finishCancel()
		return
	}
	sel := s.sel.Normalize().Clamp(s.localBounds)
	if sel.Empty() {
		s.finishCancel()
		return
	}

	absRegion := platform.Rect{
		X: s.screenBounds.X + sel.X,
		Y: s.screenBounds.Y + sel.Y,
		W: sel.W,
		H: sel.H,
	}

	res := platform.SelectResult{
		Action: act,
		Region: absRegion,
	}

	// Render clean cropped *image.RGBA with annotations for static image actions.
	switch act {
	case platform.ActionCopy, platform.ActionSave, platform.ActionCopyAndSave, platform.ActionPin:
		cropBGRX := make([]byte, sel.W*sel.H*4)
		cropCanvas := Canvas{Pix: cropBGRX, W: sel.W, H: sel.H}
		cropCanvas.CopyRect(0, 0, s.rawBg, s.w, s.h, sel.X, sel.Y, sel.W, sel.H)
		renderAnnotations(&cropCanvas, s.annotations, nil, sel.X, sel.Y)
		img := image.NewRGBA(image.Rect(0, 0, sel.W, sel.H))
		BGRXToRGBA(cropBGRX, img.Pix, sel.W*sel.H)
		res.Image = img
	}

	s.result = res
	s.done = true
}

func (s *overlaySession) onMotion(x, y int) bool {
	s.mx = clampInt(x, 0, s.w-1)
	s.my = clampInt(y, 0, s.h-1)

	switch s.state {
	case stateIdle:
		s.updateHoveredWindow()
		s.setCursor(s.cursors.cross)
		return true

	case stateDragging:
		if absInt(s.mx-s.dragStartX) >= 4 || absInt(s.my-s.dragStartY) >= 4 {
			s.dragMoved = true
		}
		s.sel = platform.Rect{
			X: s.dragStartX,
			Y: s.dragStartY,
			W: s.mx - s.dragStartX,
			H: s.my - s.dragStartY,
		}.Normalize().Clamp(s.localBounds)
		s.setCursor(s.cursors.cross)
		return true

	case stateSelected:
		switch s.subDrag {
		case subDragResize:
			s.applyResize(s.mx, s.my)
			s.layoutToolbar()
			return true

		case subDragMove:
			nx := clampInt(s.mx-s.moveOffX, 0, s.w-s.sel.W)
			ny := clampInt(s.my-s.moveOffY, 0, s.h-s.sel.H)
			s.sel.X = nx
			s.sel.Y = ny
			s.layoutToolbar()
			return true

		case subDragAnnot:
			if s.liveAnnot != nil {
				cx := clampInt(s.mx, s.sel.X, s.sel.X+s.sel.W-1)
				cy := clampInt(s.my, s.sel.Y, s.sel.Y+s.sel.H-1)
				if s.liveAnnot.kind == toolPen {
					pts := s.liveAnnot.points
					if len(pts) == 0 || absInt(cx-pts[len(pts)-1][0])+absInt(cy-pts[len(pts)-1][1]) >= 2 {
						s.liveAnnot.points = append(s.liveAnnot.points, [2]int{cx, cy})
					}
				} else {
					s.liveAnnot.x1 = cx
					s.liveAnnot.y1 = cy
				}
			}
			return true

		default:
			prevHover := s.hoverBtn
			s.hoverBtn = s.hitTestToolbar(s.mx, s.my)
			s.updateSelectedCursor()
			return s.hoverBtn != prevHover
		}
	}
	return false
}

func (s *overlaySession) updateSelectedCursor() {
	if s.hoverBtn >= 0 {
		s.setCursor(s.cursors.hand)
		return
	}
	if s.tbRect.Contains(s.mx, s.my) {
		s.setCursor(s.cursors.arrow)
		return
	}
	if h := s.hitTestHandle(s.mx, s.my); h != handleNone {
		switch h {
		case handleTL:
			s.setCursor(s.cursors.tlResize)
		case handleTR:
			s.setCursor(s.cursors.trResize)
		case handleBL:
			s.setCursor(s.cursors.blResize)
		case handleBR:
			s.setCursor(s.cursors.brResize)
		case handleT, handleB:
			s.setCursor(s.cursors.vResize)
		case handleL, handleR:
			s.setCursor(s.cursors.hResize)
		}
		return
	}
	if s.sel.Contains(s.mx, s.my) {
		if s.activeTool != toolNone {
			s.setCursor(s.cursors.cross)
		} else {
			s.setCursor(s.cursors.move)
		}
		return
	}
	s.setCursor(s.cursors.arrow)
}

func (s *overlaySession) onButtonPress(btn xproto.Button, x, y int) bool {
	s.mx = clampInt(x, 0, s.w-1)
	s.my = clampInt(y, 0, s.h-1)

	// Right-click behavior: cancel in idle, reset to re-select in selected/dragging.
	if btn == 3 {
		switch s.state {
		case stateIdle:
			s.finishCancel()
			return false
		case stateDragging, stateSelected:
			s.state = stateIdle
			s.subDrag = subDragNone
			s.sel = platform.Rect{}
			s.annotations = nil
			s.redoStack = nil
			s.liveAnnot = nil
			s.activeTool = toolNone
			s.hoverBtn = -1
			s.updateHoveredWindow()
			s.setCursor(s.cursors.cross)
			return true
		}
	}

	if btn != 1 {
		return false
	}

	switch s.state {
	case stateIdle:
		s.dragStartX = s.mx
		s.dragStartY = s.my
		s.dragMoved = false
		s.sel = platform.Rect{X: s.mx, Y: s.my, W: 0, H: 0}
		s.state = stateDragging
		return true

	case stateSelected:
		// 1. Check toolbar button clicks first.
		if idx := s.hitTestToolbar(s.mx, s.my); idx >= 0 {
			b := s.tbButtons[idx]
			if b.disabled {
				return false
			}
			switch b.kind {
			case btnTool:
				if s.activeTool == b.tool {
					s.activeTool = toolNone
				} else {
					s.activeTool = b.tool
				}
				s.layoutToolbar()
				s.updateSelectedCursor()
				return true
			case btnUndo:
				return s.undoAnnotation()
			case btnRedo:
				return s.redoAnnotation()
			case btnAction:
				s.finishAction(b.action)
				return false
			}
		}
		if s.tbRect.Contains(s.mx, s.my) {
			return false
		}

		// 2. Check 8 resize handles.
		if h := s.hitTestHandle(s.mx, s.my); h != handleNone {
			s.subDrag = subDragResize
			s.activeHdl = h
			s.anchorRect = s.sel
			return true
		}

		// 3. Inside selection: annotate, double-click confirm, or move selection.
		if s.sel.Contains(s.mx, s.my) {
			if s.activeTool != toolNone {
				s.subDrag = subDragAnnot
				a := &annotation{
					kind:      s.activeTool,
					x0:        s.mx,
					y0:        s.my,
					x1:        s.mx,
					y1:        s.my,
					r:         239,
					g:         68,
					b:         68,
					thickness: 3,
				}
				if s.activeTool == toolPen {
					a.points = [][2]int{{s.mx, s.my}}
				}
				s.liveAnnot = a
				return true
			}

			// Double-click inside selection confirms the primary action immediately.
			now := time.Now()
			if now.Sub(s.lastClickTime) <= 350*time.Millisecond &&
				absInt(s.mx-s.lastClickX) <= 6 && absInt(s.my-s.lastClickY) <= 6 {
				s.finishAction(s.primaryAction())
				return false
			}
			s.lastClickTime = now
			s.lastClickX = s.mx
			s.lastClickY = s.my

			s.subDrag = subDragMove
			s.moveOffX = s.mx - s.sel.X
			s.moveOffY = s.my - s.sel.Y
			return true
		}

		// 4. Clicking outside selection starts a fresh drag selection.
		s.annotations = nil
		s.redoStack = nil
		s.liveAnnot = nil
		s.activeTool = toolNone
		s.dragStartX = s.mx
		s.dragStartY = s.my
		s.dragMoved = false
		s.sel = platform.Rect{X: s.mx, Y: s.my, W: 0, H: 0}
		s.state = stateDragging
		s.setCursor(s.cursors.cross)
		return true
	}

	return false
}

func (s *overlaySession) onButtonRelease(btn xproto.Button, x, y int) bool {
	if btn != 1 {
		return false
	}
	s.mx = clampInt(x, 0, s.w-1)
	s.my = clampInt(y, 0, s.h-1)

	switch s.state {
	case stateDragging:
		if !s.dragMoved {
			// Single click without drag -> snap to hovered window if available.
			s.updateHoveredWindow()
			if s.hoveredWin != nil && !s.hoveredWin.Bounds.Empty() {
				s.sel = s.hoveredWin.Bounds.Clamp(s.localBounds)
				s.state = stateSelected
				s.layoutToolbar()
				s.hoverBtn = s.hitTestToolbar(s.mx, s.my)
				s.updateSelectedCursor()
				return true
			}
			s.state = stateIdle
			s.sel = platform.Rect{}
			return true
		}

		s.sel = platform.Rect{
			X: s.dragStartX,
			Y: s.dragStartY,
			W: s.mx - s.dragStartX,
			H: s.my - s.dragStartY,
		}.Normalize().Clamp(s.localBounds)

		if s.sel.W < 4 || s.sel.H < 4 {
			s.state = stateIdle
			s.sel = platform.Rect{}
			return true
		}

		s.state = stateSelected
		s.layoutToolbar()
		s.hoverBtn = s.hitTestToolbar(s.mx, s.my)
		s.updateSelectedCursor()
		return true

	case stateSelected:
		if s.subDrag == subDragAnnot && s.liveAnnot != nil {
			a := *s.liveAnnot
			s.liveAnnot = nil
			keep := false
			if a.kind == toolPen {
				keep = len(a.points) >= 1
			} else {
				keep = absInt(a.x1-a.x0) >= 3 || absInt(a.y1-a.y0) >= 3
			}
			if keep {
				s.pushAnnotation(a)
			}
		}
		if s.subDrag != subDragNone {
			s.subDrag = subDragNone
			s.activeHdl = handleNone
			s.hoverBtn = s.hitTestToolbar(s.mx, s.my)
			s.updateSelectedCursor()
			return true
		}
	}

	return false
}

func (s *overlaySession) onKeyPress(code xproto.Keycode, modState uint16) bool {
	ks := s.c.KeycodeToKeysym(code, modState)
	if ks == 0 {
		ks = s.c.KeycodeToKeysym(code, 0)
	}
	ctrl := (modState & xproto.ModMaskControl) != 0
	shift := (modState & xproto.ModMaskShift) != 0

	switch ks {
	case xkEscape:
		s.finishCancel()
		return false

	case xkReturn, xkKPEnter:
		if s.state == stateSelected {
			s.finishAction(s.primaryAction())
			return false
		}
		if s.state == stateIdle && s.hoveredWin != nil && !s.hoveredWin.Bounds.Empty() {
			s.sel = s.hoveredWin.Bounds.Clamp(s.localBounds)
			s.state = stateSelected
			s.layoutToolbar()
			s.updateSelectedCursor()
			return true
		}
		return false

	case 'a', 'A':
		if ctrl {
			s.sel = s.localBounds
			s.state = stateSelected
			s.subDrag = subDragNone
			s.layoutToolbar()
			s.updateSelectedCursor()
			return true
		}
		return false

	case 'c', 'C':
		if s.state == stateIdle {
			s.finishColorPick()
			return false
		}
		if s.state == stateSelected {
			s.finishAction(platform.ActionCopy)
			return false
		}
		return false

	case 's', 'S':
		if s.state == stateSelected {
			if ctrl {
				s.finishAction(platform.ActionCopyAndSave)
			} else {
				s.finishAction(platform.ActionSave)
			}
			return false
		}
		return false

	case 'g', 'G':
		if s.state == stateSelected {
			s.finishAction(platform.ActionGIF)
			return false
		}
		return false

	case 'l', 'L':
		if s.state == stateSelected {
			s.finishAction(platform.ActionLong)
			return false
		}
		return false

	case 'v', 'V':
		if s.state == stateSelected {
			s.finishAction(platform.ActionVideo)
			return false
		}
		return false

	case 'p', 'P':
		if s.state == stateSelected {
			s.finishAction(platform.ActionPin)
			return false
		}
		return false

	case '1':
		return s.toggleTool(toolRect)
	case '2':
		return s.toggleTool(toolArrow)
	case '3':
		return s.toggleTool(toolPen)
	case '4':
		return s.toggleTool(toolMosaic)

	case 'z', 'Z':
		if s.state == stateSelected {
			if shift {
				return s.redoAnnotation()
			}
			return s.undoAnnotation()
		}
		return false

	case xkBackSpace:
		if s.state == stateSelected {
			return s.undoAnnotation()
		}
		return false

	case 'y', 'Y':
		if s.state == stateSelected {
			return s.redoAnnotation()
		}
		return false

	case xkLeft, xkRight, xkUp, xkDown:
		if s.state != stateSelected {
			return false
		}
		step := 1
		if shift {
			step = 10
		}
		switch ks {
		case xkLeft:
			s.sel.X = clampInt(s.sel.X-step, 0, s.w-s.sel.W)
		case xkRight:
			s.sel.X = clampInt(s.sel.X+step, 0, s.w-s.sel.W)
		case xkUp:
			s.sel.Y = clampInt(s.sel.Y-step, 0, s.h-s.sel.H)
		case xkDown:
			s.sel.Y = clampInt(s.sel.Y+step, 0, s.h-s.sel.H)
		}
		s.layoutToolbar()
		return true
	}

	return false
}

func (s *overlaySession) toggleTool(t annotKind) bool {
	if s.state != stateSelected || !s.opts.AllowAnnotations {
		return false
	}
	if s.activeTool == t {
		s.activeTool = toolNone
	} else {
		s.activeTool = t
	}
	s.layoutToolbar()
	s.updateSelectedCursor()
	return true
}

func (s *overlaySession) pushAnnotation(a annotation) {
	s.annotations = append(s.annotations, a)
	s.redoStack = nil
	s.layoutToolbar()
}

func (s *overlaySession) undoAnnotation() bool {
	if len(s.annotations) == 0 {
		return false
	}
	last := s.annotations[len(s.annotations)-1]
	s.annotations = s.annotations[:len(s.annotations)-1]
	s.redoStack = append(s.redoStack, last)
	s.layoutToolbar()
	return true
}

func (s *overlaySession) redoAnnotation() bool {
	if len(s.redoStack) == 0 {
		return false
	}
	last := s.redoStack[len(s.redoStack)-1]
	s.redoStack = s.redoStack[:len(s.redoStack)-1]
	s.annotations = append(s.annotations, last)
	s.layoutToolbar()
	return true
}

func (s *overlaySession) handleCenters() [8]struct {
	id   handleID
	x, y int
} {
	x0, y0 := s.sel.X, s.sel.Y
	x1, y1 := s.sel.X+s.sel.W, s.sel.Y+s.sel.H
	xm, ym := x0+s.sel.W/2, y0+s.sel.H/2
	return [8]struct {
		id   handleID
		x, y int
	}{
		{handleTL, x0, y0},
		{handleT, xm, y0},
		{handleTR, x1, y0},
		{handleR, x1, ym},
		{handleBR, x1, y1},
		{handleB, xm, y1},
		{handleBL, x0, y1},
		{handleL, x0, ym},
	}
}

func (s *overlaySession) hitTestHandle(mx, my int) handleID {
	const hitR = 7
	for _, hc := range s.handleCenters() {
		if absInt(mx-hc.x) <= hitR && absInt(my-hc.y) <= hitR {
			return hc.id
		}
	}
	return handleNone
}

func (s *overlaySession) applyResize(mx, my int) {
	left := s.anchorRect.X
	right := s.anchorRect.X + s.anchorRect.W
	top := s.anchorRect.Y
	bottom := s.anchorRect.Y + s.anchorRect.H

	mx = clampInt(mx, 0, s.w)
	my = clampInt(my, 0, s.h)

	switch s.activeHdl {
	case handleTL:
		left, top = mx, my
	case handleT:
		top = my
	case handleTR:
		right, top = mx, my
	case handleR:
		right = mx
	case handleBR:
		right, bottom = mx, my
	case handleB:
		bottom = my
	case handleBL:
		left, bottom = mx, my
	case handleL:
		left = mx
	}

	if left > right {
		left, right = right, left
	}
	if top > bottom {
		top, bottom = bottom, top
	}

	const minSize = 8
	if right-left < minSize {
		if left+minSize <= s.w {
			right = left + minSize
		} else {
			left = maxInt(0, s.w-minSize)
			right = s.w
		}
	}
	if bottom-top < minSize {
		if top+minSize <= s.h {
			bottom = top + minSize
		} else {
			top = maxInt(0, s.h-minSize)
			bottom = s.h
		}
	}

	s.sel = platform.Rect{X: left, Y: top, W: right - left, H: bottom - top}.Clamp(s.localBounds)
}

func (s *overlaySession) hitTestToolbar(mx, my int) int {
	for i := range s.tbButtons {
		if s.tbButtons[i].rect.Contains(mx, my) {
			return i
		}
	}
	return -1
}

func (s *overlaySession) layoutToolbar() {
	type btnSpec struct {
		label    string
		kind     tbBtnKind
		tool     annotKind
		action   platform.Action
		r, g, b  uint8
		darkText bool
		primary  bool
		active   bool
		disabled bool
	}

	var specs []btnSpec
	dividerAfter := -1

	if s.opts.AllowAnnotations {
		specs = append(specs,
			btnSpec{label: "Rect", kind: btnTool, tool: toolRect, r: 56, g: 189, b: 248, active: s.activeTool == toolRect},
			btnSpec{label: "Arrow", kind: btnTool, tool: toolArrow, r: 56, g: 189, b: 248, active: s.activeTool == toolArrow},
			btnSpec{label: "Pen", kind: btnTool, tool: toolPen, r: 56, g: 189, b: 248, active: s.activeTool == toolPen},
			btnSpec{label: "Mosaic", kind: btnTool, tool: toolMosaic, r: 56, g: 189, b: 248, active: s.activeTool == toolMosaic},
			btnSpec{label: "Undo", kind: btnUndo, r: 148, g: 163, b: 184, disabled: len(s.annotations) == 0},
			btnSpec{label: "Redo", kind: btnRedo, r: 148, g: 163, b: 184, disabled: len(s.redoStack) == 0},
		)
		dividerAfter = len(specs) - 1
	}

	// Build action buttons with prominent primary button when launched in a dedicated mode.
	switch s.mode {
	case "gif":
		specs = append(specs,
			btnSpec{label: "Start GIF (Enter)", kind: btnAction, action: platform.ActionGIF, r: 245, g: 158, b: 11, darkText: true, primary: true},
			btnSpec{label: "Copy", kind: btnAction, action: platform.ActionCopy, r: 34, g: 197, b: 94},
			btnSpec{label: "Save", kind: btnAction, action: platform.ActionSave, r: 59, g: 130, b: 246},
			btnSpec{label: "Long", kind: btnAction, action: platform.ActionLong, r: 139, g: 92, b: 246},
			btnSpec{label: "Video", kind: btnAction, action: platform.ActionVideo, r: 239, g: 68, b: 68},
			btnSpec{label: "Pin", kind: btnAction, action: platform.ActionPin, r: 6, g: 182, b: 212},
			btnSpec{label: "X", kind: btnAction, action: platform.ActionCancel, r: 239, g: 68, b: 68},
		)
	case "apng":
		specs = append(specs,
			btnSpec{label: "Start APNG (Enter)", kind: btnAction, action: platform.ActionAPNG, r: 245, g: 158, b: 11, darkText: true, primary: true},
			btnSpec{label: "Copy", kind: btnAction, action: platform.ActionCopy, r: 34, g: 197, b: 94},
			btnSpec{label: "Save", kind: btnAction, action: platform.ActionSave, r: 59, g: 130, b: 246},
			btnSpec{label: "GIF", kind: btnAction, action: platform.ActionGIF, r: 245, g: 158, b: 11},
			btnSpec{label: "Video", kind: btnAction, action: platform.ActionVideo, r: 239, g: 68, b: 68},
			btnSpec{label: "X", kind: btnAction, action: platform.ActionCancel, r: 239, g: 68, b: 68},
		)
	case "long":
		specs = append(specs,
			btnSpec{label: "Start Long (Enter)", kind: btnAction, action: platform.ActionLong, r: 139, g: 92, b: 246, primary: true},
			btnSpec{label: "Copy", kind: btnAction, action: platform.ActionCopy, r: 34, g: 197, b: 94},
			btnSpec{label: "Save", kind: btnAction, action: platform.ActionSave, r: 59, g: 130, b: 246},
			btnSpec{label: "GIF", kind: btnAction, action: platform.ActionGIF, r: 245, g: 158, b: 11},
			btnSpec{label: "Video", kind: btnAction, action: platform.ActionVideo, r: 239, g: 68, b: 68},
			btnSpec{label: "X", kind: btnAction, action: platform.ActionCancel, r: 239, g: 68, b: 68},
		)
	case "video":
		specs = append(specs,
			btnSpec{label: "Start Video (Enter)", kind: btnAction, action: platform.ActionVideo, r: 239, g: 68, b: 68, primary: true},
			btnSpec{label: "Copy", kind: btnAction, action: platform.ActionCopy, r: 34, g: 197, b: 94},
			btnSpec{label: "Save", kind: btnAction, action: platform.ActionSave, r: 59, g: 130, b: 246},
			btnSpec{label: "GIF", kind: btnAction, action: platform.ActionGIF, r: 245, g: 158, b: 11},
			btnSpec{label: "Long", kind: btnAction, action: platform.ActionLong, r: 139, g: 92, b: 246},
			btnSpec{label: "X", kind: btnAction, action: platform.ActionCancel, r: 239, g: 68, b: 68},
		)
	case "pin":
		specs = append(specs,
			btnSpec{label: "Pin (Enter)", kind: btnAction, action: platform.ActionPin, r: 6, g: 182, b: 212, darkText: true, primary: true},
			btnSpec{label: "Copy", kind: btnAction, action: platform.ActionCopy, r: 34, g: 197, b: 94},
			btnSpec{label: "Save", kind: btnAction, action: platform.ActionSave, r: 59, g: 130, b: 246},
			btnSpec{label: "GIF", kind: btnAction, action: platform.ActionGIF, r: 245, g: 158, b: 11},
			btnSpec{label: "Long", kind: btnAction, action: platform.ActionLong, r: 139, g: 92, b: 246},
			btnSpec{label: "Video", kind: btnAction, action: platform.ActionVideo, r: 239, g: 68, b: 68},
			btnSpec{label: "X", kind: btnAction, action: platform.ActionCancel, r: 239, g: 68, b: 68},
		)
	default:
		specs = append(specs,
			btnSpec{label: "Copy", kind: btnAction, action: platform.ActionCopy, r: 34, g: 197, b: 94, primary: true},
			btnSpec{label: "Save", kind: btnAction, action: platform.ActionSave, r: 59, g: 130, b: 246},
			btnSpec{label: "GIF", kind: btnAction, action: platform.ActionGIF, r: 245, g: 158, b: 11},
			btnSpec{label: "Long", kind: btnAction, action: platform.ActionLong, r: 139, g: 92, b: 246},
			btnSpec{label: "Video", kind: btnAction, action: platform.ActionVideo, r: 239, g: 68, b: 68},
			btnSpec{label: "Pin", kind: btnAction, action: platform.ActionPin, r: 6, g: 182, b: 212},
			btnSpec{label: "X", kind: btnAction, action: platform.ActionCancel, r: 239, g: 68, b: 68},
		)
	}

	const (
		tbPadX   = 7
		tbPadY   = 5
		btnH     = 26
		btnGap   = 4
		divExtra = 9
	)
	btnPadX := 7

	measureTotal := func(padX int) int {
		total := tbPadX * 2
		for i, sp := range specs {
			tw, _ := MeasureText(sp.label, 1)
			total += tw + padX*2
			if i < len(specs)-1 {
				total += btnGap
			}
			if i == dividerAfter {
				total += divExtra
			}
		}
		return total
	}

	tbW := measureTotal(btnPadX)
	// Compact automatically on narrow displays so the toolbar never overflows screen bounds.
	if tbW > s.w-16 {
		for i := range specs {
			specs[i].label = strings.TrimSuffix(specs[i].label, " (Enter)")
		}
		btnPadX = 5
		tbW = measureTotal(btnPadX)
	}
	tbH := btnH + tbPadY*2

	// Position below selection right-aligned, else above, else inside bottom-right.
	tbX := s.sel.X + s.sel.W - tbW
	tbX = clampInt(tbX, 8, maxInt(8, s.w-tbW-8))

	tbY := s.sel.Y + s.sel.H + 10
	if tbY+tbH > s.h-8 {
		aboveY := s.sel.Y - tbH - 10
		if aboveY >= 8 {
			tbY = aboveY
		} else {
			tbY = clampInt(s.sel.Y+s.sel.H-tbH-12, 8, maxInt(8, s.h-tbH-8))
		}
	}

	s.tbRect = platform.Rect{X: tbX, Y: tbY, W: tbW, H: tbH}
	s.tbDivider = 0
	s.tbButtons = make([]tbButton, 0, len(specs))

	curX := tbX + tbPadX
	btnY := tbY + tbPadY
	for i, sp := range specs {
		tw, _ := MeasureText(sp.label, 1)
		bw := tw + btnPadX*2
		s.tbButtons = append(s.tbButtons, tbButton{
			rect:     platform.Rect{X: curX, Y: btnY, W: bw, H: btnH},
			label:    sp.label,
			kind:     sp.kind,
			tool:     sp.tool,
			action:   sp.action,
			r:        sp.r,
			g:        sp.g,
			b:        sp.b,
			darkText: sp.darkText,
			primary:  sp.primary,
			active:   sp.active,
			disabled: sp.disabled,
		})
		curX += bw + btnGap
		if i == dividerAfter {
			s.tbDivider = curX + 2
			curX += divExtra
		}
	}
}

func renderAnnotations(cv *Canvas, list []annotation, live *annotation, offX, offY int) {
	drawOne := func(a *annotation) {
		switch a.kind {
		case toolRect:
			r := platform.Rect{
				X: a.x0 - offX,
				Y: a.y0 - offY,
				W: a.x1 - a.x0,
				H: a.y1 - a.y0,
			}.Normalize()
			if r.W > 0 && r.H > 0 {
				cv.DrawBorder(r.X, r.Y, r.W, r.H, a.thickness, a.r, a.g, a.b)
			}
		case toolArrow:
			cv.DrawArrow(a.x0-offX, a.y0-offY, a.x1-offX, a.y1-offY, a.thickness, a.r, a.g, a.b)
		case toolPen:
			if len(a.points) == 1 {
				cv.stampDisc(a.points[0][0]-offX, a.points[0][1]-offY, maxInt(1, a.thickness/2), a.r, a.g, a.b)
			} else {
				for i := 1; i < len(a.points); i++ {
					cv.DrawLine(
						a.points[i-1][0]-offX, a.points[i-1][1]-offY,
						a.points[i][0]-offX, a.points[i][1]-offY,
						a.thickness, a.r, a.g, a.b,
					)
				}
			}
		case toolMosaic:
			r := platform.Rect{
				X: a.x0 - offX,
				Y: a.y0 - offY,
				W: a.x1 - a.x0,
				H: a.y1 - a.y0,
			}.Normalize()
			if r.W > 0 && r.H > 0 {
				cv.ApplyMosaic(r.X, r.Y, r.W, r.H, 12)
			}
		}
	}

	for i := range list {
		drawOne(&list[i])
	}
	if live != nil {
		drawOne(live)
	}
}

func (s *overlaySession) render() {
	// 1. Start from precomputed dimmed backdrop (single fast memmove).
	copy(s.frontBuf, s.dimBg)
	cv := Canvas{Pix: s.frontBuf, W: s.w, H: s.h}

	switch s.state {
	case stateIdle:
		if s.hoveredWin != nil && !s.hoveredWin.Bounds.Empty() {
			wr := s.hoveredWin.Bounds
			cv.CopyRect(wr.X, wr.Y, s.rawBg, s.w, s.h, wr.X, wr.Y, wr.W, wr.H)
			cv.DrawBorder(wr.X, wr.Y, wr.W, wr.H, 2, 56, 189, 248)
			s.drawDimensionPill(&cv, wr, s.hoveredWin.Title)
		}
		// Subtle alignment crosshair guides across screen.
		cv.FillRectAlpha(s.mx, 0, 1, s.h, 56, 189, 248, 70)
		cv.FillRectAlpha(0, s.my, s.w, 1, 56, 189, 248, 70)
		s.drawHintBanner(&cv)
		s.drawLoupe(&cv)

	case stateDragging:
		if !s.sel.Empty() {
			cv.CopyRect(s.sel.X, s.sel.Y, s.rawBg, s.w, s.h, s.sel.X, s.sel.Y, s.sel.W, s.sel.H)
			cv.DrawBorder(s.sel.X, s.sel.Y, s.sel.W, s.sel.H, 2, 56, 189, 248)
			s.drawDimensionPill(&cv, s.sel, "")
		}
		s.drawLoupe(&cv)

	case stateSelected:
		if !s.sel.Empty() {
			if len(s.annotations) > 0 || s.liveAnnot != nil {
				need := s.sel.W * s.sel.H * 4
				if cap(s.annotBuf) < need {
					s.annotBuf = make([]byte, need)
				}
				buf := s.annotBuf[:need]
				acv := Canvas{Pix: buf, W: s.sel.W, H: s.sel.H}
				acv.CopyRect(0, 0, s.rawBg, s.w, s.h, s.sel.X, s.sel.Y, s.sel.W, s.sel.H)
				renderAnnotations(&acv, s.annotations, s.liveAnnot, s.sel.X, s.sel.Y)
				cv.CopyRect(s.sel.X, s.sel.Y, buf, s.sel.W, s.sel.H, 0, 0, s.sel.W, s.sel.H)
			} else {
				cv.CopyRect(s.sel.X, s.sel.Y, s.rawBg, s.w, s.h, s.sel.X, s.sel.Y, s.sel.W, s.sel.H)
			}

			// Crisp sky-blue selection outline + subtle outer dark contrast hairline.
			cv.DrawBorder(s.sel.X-1, s.sel.Y-1, s.sel.W+2, s.sel.H+2, 1, 15, 23, 42)
			cv.DrawBorder(s.sel.X, s.sel.Y, s.sel.W, s.sel.H, 2, 56, 189, 248)

			// 8 crisp resize handles.
			for _, hc := range s.handleCenters() {
				cv.FillRect(hc.x-4, hc.y-4, 9, 9, 248, 250, 252)
				cv.DrawBorder(hc.x-4, hc.y-4, 9, 9, 1, 56, 189, 248)
			}

			s.drawDimensionPill(&cv, s.sel, "")
			s.drawToolbar(&cv)
			if s.subDrag == subDragResize {
				s.drawLoupe(&cv)
			}
		}
	}

	_ = s.c.PutBGRX(xproto.Drawable(s.wid), s.gc, s.surf, s.frontBuf, s.w, s.h, 0, 0, s.w, s.h, 0, 0)
}

func (s *overlaySession) hintText() string {
	if s.opts.Hint != "" {
		return s.opts.Hint
	}
	switch s.mode {
	case "gif":
		return "GIF Mode: Drag region to record | Click window | Esc: cancel"
	case "apng":
		return "APNG Mode: Drag region to record | Click window | Esc: cancel"
	case "long":
		return "Long Screenshot: Drag scrollable area | Click window | Esc: cancel"
	case "video":
		return "Video Mode: Drag region to record | Click window | Esc: cancel"
	case "pin":
		return "Pin Mode: Drag region to pin on screen | Click window | Esc: cancel"
	default:
		return "Drag to select | Click window | C: copy color | Esc: cancel"
	}
}

func (s *overlaySession) drawHintBanner(cv *Canvas) {
	msg := s.hintText()
	tw, th := MeasureText(msg, 1)
	padX, padY := 14, 7
	pw, ph := tw+padX*2, th+padY*2
	if pw > s.w-16 {
		maxChars := (s.w - 16 - padX*2) / fontWidth
		if maxChars > 4 && len(msg) > maxChars {
			msg = msg[:maxChars-3] + "..."
			tw, _ = MeasureText(msg, 1)
			pw = tw + padX*2
		}
	}
	px := (s.w - pw) / 2
	py := 16
	cv.FillRoundedRectAlpha(px, py, pw, ph, 6, 15, 23, 42, 230)
	cv.DrawRoundedBorder(px, py, pw, ph, 6, 71, 85, 105)
	cv.DrawText(px+padX, py+padY, msg, 1, 241, 245, 249)
}

func (s *overlaySession) drawDimensionPill(cv *Canvas, r platform.Rect, title string) {
	label := fmt.Sprintf("%d x %d", r.W, r.H)
	if title != "" {
		clean := strings.TrimSpace(title)
		if len(clean) > 28 {
			clean = clean[:25] + "..."
		}
		if clean != "" {
			label = fmt.Sprintf("%s  |  %s", label, clean)
		}
	}
	tw, th := MeasureText(label, 1)
	padX, padY := 8, 4
	pw, ph := tw+padX*2, th+padY*2

	px := clampInt(r.X, 4, maxInt(4, s.w-pw-4))
	py := r.Y - ph - 6
	if py < 4 {
		py = clampInt(r.Y+6, 4, maxInt(4, s.h-ph-4))
		px = clampInt(r.X+6, 4, maxInt(4, s.w-pw-4))
	}

	cv.FillRoundedRectAlpha(px, py, pw, ph, 4, 15, 23, 42, 232)
	cv.DrawRoundedBorder(px, py, pw, ph, 4, 56, 189, 248)
	cv.DrawText(px+padX, py+padY, label, 1, 248, 250, 252)
}

func (s *overlaySession) drawLoupe(cv *Canvas) {
	const (
		zoom      = 4
		gridCells = 28 // 28 * 4 = 112px viewport
		viewSize  = gridCells * zoom
		footerH   = 38
		pad       = 2
		cardW     = viewSize + pad*2
		cardH     = viewSize + footerH + pad*2
	)

	// Avoid overlapping cursor: default bottom-right, flip left/up near screen edges.
	lx := s.mx + 22
	if lx+cardW > s.w-8 {
		lx = s.mx - cardW - 22
	}
	ly := s.my + 22
	if ly+cardH > s.h-8 {
		ly = s.my - cardH - 22
	}
	lx = clampInt(lx, 4, maxInt(4, s.w-cardW-4))
	ly = clampInt(ly, 4, maxInt(4, s.h-cardH-4))

	// Card frame & background
	cv.FillRoundedRectAlpha(lx-1, ly-1, cardW+2, cardH+2, 5, 15, 23, 42, 245)

	vx := lx + pad
	vy := ly + pad
	half := gridCells / 2 // 14

	// Blit 4x magnified pixels directly from rawBg.
	for gy := 0; gy < gridCells; gy++ {
		sy := s.my - half + gy
		for gx := 0; gx < gridCells; gx++ {
			sx := s.mx - half + gx
			var cr, cg, cb uint8 = 15, 23, 42
			if sx >= 0 && sx < s.w && sy >= 0 && sy < s.h {
				off := (sy*s.w + sx) * 4
				cb = s.rawBg[off]
				cg = s.rawBg[off+1]
				cr = s.rawBg[off+2]
			}
			cv.FillRect(vx+gx*zoom, vy+gy*zoom, zoom, zoom, cr, cg, cb)
		}
	}

	// Crisp crosshair highlighting the exact center pixel cell (half, half).
	cx0 := vx + half*zoom
	cy0 := vy + half*zoom
	cv.FillRectAlpha(vx, cy0+1, half*zoom, 2, 56, 189, 248, 170)
	cv.FillRectAlpha(cx0+zoom, cy0+1, viewSize-(half+1)*zoom, 2, 56, 189, 248, 170)
	cv.FillRectAlpha(cx0+1, vy, 2, half*zoom, 56, 189, 248, 170)
	cv.FillRectAlpha(cx0+1, cy0+zoom, 2, viewSize-(half+1)*zoom, 56, 189, 248, 170)
	cv.DrawBorder(cx0-1, cy0-1, zoom+2, zoom+2, 1, 15, 23, 42)
	cv.DrawBorder(cx0, cy0, zoom, zoom, 1, 56, 189, 248)

	// Sample exact pixel RGB under cursor.
	px := clampInt(s.mx, 0, s.w-1)
	py := clampInt(s.my, 0, s.h-1)
	off := (py*s.w + px) * 4
	cb, cg, cr := s.rawBg[off], s.rawBg[off+1], s.rawBg[off+2]
	hexStr := fmt.Sprintf("#%02X%02X%02X", cr, cg, cb)
	coordStr := fmt.Sprintf("(%d,%d)", s.mx, s.my)

	// Info footer below zoom viewport
	fy := vy + viewSize
	cv.FillRect(vx, fy, viewSize, footerH, 15, 23, 42)
	cv.FillRect(vx, fy, viewSize, 1, 71, 85, 105)

	// Line 1: coordinates centered
	cw, _ := MeasureText(coordStr, 1)
	cv.DrawText(vx+maxInt(4, (viewSize-cw)/2), fy+5, coordStr, 1, 203, 213, 225)

	// Line 2: color swatch + hex string centered
	hw, _ := MeasureText(hexStr, 1)
	swatchW := 12
	totalW := swatchW + 6 + hw
	sx0 := vx + maxInt(4, (viewSize-totalW)/2)
	sy0 := fy + 21
	cv.FillRect(sx0, sy0, swatchW, 12, cr, cg, cb)
	cv.DrawBorder(sx0, sy0, swatchW, 12, 1, 248, 250, 252)
	cv.DrawText(sx0+swatchW+6, sy0, hexStr, 1, 248, 250, 252)

	// Outer crisp card border
	cv.DrawRoundedBorder(lx-1, ly-1, cardW+2, cardH+2, 5, 71, 85, 105)
}

func (s *overlaySession) drawToolbar(cv *Canvas) {
	if s.tbRect.Empty() {
		return
	}
	r := s.tbRect
	// Subtle drop shadow + dark translucent slate panel
	cv.FillRoundedRectAlpha(r.X+2, r.Y+3, r.W, r.H, 6, 2, 6, 23, 140)
	cv.FillRoundedRectAlpha(r.X, r.Y, r.W, r.H, 6, 30, 41, 59, 244)
	cv.DrawRoundedBorder(r.X, r.Y, r.W, r.H, 6, 71, 85, 105)

	if s.tbDivider > 0 {
		cv.FillRect(s.tbDivider, r.Y+7, 1, r.H-14, 71, 85, 105)
	}

	for i, b := range s.tbButtons {
		hovered := i == s.hoverBtn && !b.disabled
		br := b.rect

		var bgR, bgG, bgB uint8
		var fgR, fgG, fgB uint8 = 241, 245, 249
		drawAccentBar := false

		switch {
		case b.disabled:
			bgR, bgG, bgB = 30, 41, 59
			fgR, fgG, fgB = 100, 116, 139
		case b.active:
			bgR, bgG, bgB = 2, 132, 199 // active annotation tool (#0284c7)
			fgR, fgG, fgB = 255, 255, 255
		case b.primary:
			if hovered {
				bgR = uint8(minInt(255, int(b.r)+24))
				bgG = uint8(minInt(255, int(b.g)+24))
				bgB = uint8(minInt(255, int(b.b)+24))
			} else {
				bgR, bgG, bgB = b.r, b.g, b.b
			}
			if b.darkText {
				fgR, fgG, fgB = 15, 23, 42
			} else {
				fgR, fgG, fgB = 255, 255, 255
			}
		case hovered:
			if b.action == platform.ActionCancel {
				bgR, bgG, bgB = 220, 38, 38
				fgR, fgG, fgB = 255, 255, 255
			} else {
				bgR, bgG, bgB = 51, 65, 85
				fgR, fgG, fgB = 255, 255, 255
				drawAccentBar = b.kind == btnAction
			}
		default:
			bgR, bgG, bgB = 41, 53, 72
			drawAccentBar = b.kind == btnAction && b.action != platform.ActionCancel
		}

		cv.FillRoundedRect(br.X, br.Y, br.W, br.H, 4, bgR, bgG, bgB)
		if b.active {
			cv.DrawRoundedBorder(br.X, br.Y, br.W, br.H, 4, 56, 189, 248)
		} else if hovered && !b.primary {
			cv.DrawRoundedBorder(br.X, br.Y, br.W, br.H, 4, b.r, b.g, b.b)
		}
		if drawAccentBar {
			// Crisp 2px bottom accent strip showing each action's signature color.
			cv.FillRect(br.X+4, br.Y+br.H-2, br.W-8, 2, b.r, b.g, b.b)
		}

		tw, th := MeasureText(b.label, 1)
		tx := br.X + (br.W-tw)/2
		ty := br.Y + (br.H-th)/2
		cv.DrawText(tx, ty, b.label, 1, fgR, fgG, fgB)
	}
}
