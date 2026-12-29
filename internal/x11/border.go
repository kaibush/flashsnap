//go:build linux

package x11

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/jezek/xgb/xproto"

	"flashsnap/internal/platform"
)

const (
	borderThickness = 3
	defaultHUDW     = 440
	defaultHUDH     = 34
)

type borderStrip struct {
	wid  xproto.Window
	rect platform.Rect
}

type hudButton struct {
	rect     platform.Rect
	label    string
	action   platform.HUDAction
	r, g, b  uint8
	darkText bool
	filled   bool
}

type recordingOverlay struct {
	c       *Conn
	bounds  platform.Rect
	region  platform.Rect
	cursors *cursorSet

	borders     []borderStrip
	borderGC    xproto.Gcontext
	borderPixel uint32

	hudWin     xproto.Window
	hudGC      xproto.Gcontext
	hudRect    platform.Rect
	hudSurf    *ShmSurface
	hudBuf     []byte
	hudButtons []hudButton
	hoverBtn   int
	curID      xproto.Cursor

	mu     sync.Mutex
	state  platform.HUDState
	inHUD  bool
	closed bool

	events chan platform.HUDAction
	done   chan struct{}
}

// OpenRecordingOverlay opens 4 thin 3px override-redirect border windows strictly outside
// region plus a compact interactive floating HUD bar outside region.
func OpenRecordingOverlay(region platform.Rect, initial platform.HUDState) (platform.RecordingOverlay, error) {
	c, err := Open()
	if err != nil {
		return nil, fmt.Errorf("x11 border open: %w", err)
	}

	bounds := c.ScreenBounds()
	if bounds.Empty() {
		c.Close()
		return nil, fmt.Errorf("x11 border: empty screen bounds")
	}

	reg := region.Normalize().Clamp(bounds)
	if reg.Empty() {
		c.Close()
		return nil, fmt.Errorf("x11 border: empty capture region")
	}

	r, g, b := statusAccentColor(initial)
	initPixel := rgbToPixel(r, g, b)

	ov := &recordingOverlay{
		c:           c,
		bounds:      bounds,
		region:      reg,
		cursors:     loadCursorSet(c),
		borderPixel: initPixel,
		hoverBtn:    -1,
		state:       initial,
		events:      make(chan platform.HUDAction, 16),
		done:        make(chan struct{}),
	}

	cleanupOnErr := func() {
		for _, bs := range ov.borders {
			xproto.DestroyWindow(c.X, bs.wid)
		}
		if ov.borderGC != 0 {
			xproto.FreeGC(c.X, ov.borderGC)
		}
		if ov.hudGC != 0 {
			xproto.FreeGC(c.X, ov.hudGC)
		}
		if ov.hudWin != 0 {
			xproto.DestroyWindow(c.X, ov.hudWin)
		}
		if ov.hudSurf != nil {
			ov.hudSurf.Close(c)
		}
		ov.cursors.close(c)
		c.Close()
	}

	// 1. Compute 4 thin 3px border strips strictly OUTSIDE reg and clamp to screen bounds.
	// Edges completely outside the screen become empty after Clamp and are skipped.
	t := borderThickness
	rawStrips := [4]platform.Rect{
		{X: reg.X - t, Y: reg.Y - t, W: reg.W + 2*t, H: t},     // top
		{X: reg.X - t, Y: reg.Y + reg.H, W: reg.W + 2*t, H: t}, // bottom
		{X: reg.X - t, Y: reg.Y, W: t, H: reg.H},               // left
		{X: reg.X + reg.W, Y: reg.Y, W: t, H: reg.H},           // right
	}

	borderMask := uint32(xproto.CwBackPixel | xproto.CwOverrideRedirect | xproto.CwEventMask)
	borderVals := []uint32{
		initPixel,
		1,
		xproto.EventMaskExposure,
	}

	for _, sr := range rawStrips {
		clamped := sr.Clamp(bounds)
		if clamped.Empty() {
			continue
		}
		wid, wErr := xproto.NewWindowId(c.X)
		if wErr != nil {
			cleanupOnErr()
			return nil, fmt.Errorf("x11 border wid: %w", wErr)
		}
		if err := xproto.CreateWindowChecked(
			c.X,
			c.Depth,
			wid,
			c.Root,
			int16(clamped.X), int16(clamped.Y),
			uint16(clamped.W), uint16(clamped.H),
			0,
			xproto.WindowClassInputOutput,
			c.Visual,
			borderMask,
			borderVals,
		).Check(); err != nil {
			cleanupOnErr()
			return nil, fmt.Errorf("x11 border create strip: %w", err)
		}
		ov.borders = append(ov.borders, borderStrip{wid: wid, rect: clamped})
	}

	if len(ov.borders) > 0 {
		gc, gErr := xproto.NewGcontextId(c.X)
		if gErr != nil {
			cleanupOnErr()
			return nil, fmt.Errorf("x11 border gc: %w", gErr)
		}
		ov.borderGC = gc
		xproto.CreateGC(c.X, gc, xproto.Drawable(ov.borders[0].wid),
			xproto.GcForeground|xproto.GcGraphicsExposures, []uint32{initPixel, 0})
	}

	// 2. Position and create floating HUD bar strictly outside capture region when possible.
	hudW := defaultHUDW
	if bounds.W-16 < hudW && bounds.W > 200 {
		hudW = bounds.W - 16
	}
	hudH := defaultHUDH
	ov.hudRect = placeHUDRect(reg, bounds, hudW, hudH)

	hudWin, err := xproto.NewWindowId(c.X)
	if err != nil {
		cleanupOnErr()
		return nil, fmt.Errorf("x11 hud wid: %w", err)
	}

	hudEventMask := uint32(
		xproto.EventMaskExposure |
			xproto.EventMaskButtonPress |
			xproto.EventMaskPointerMotion |
			xproto.EventMaskEnterWindow |
			xproto.EventMaskLeaveWindow,
	)
	hudValMask := uint32(xproto.CwBackPixel | xproto.CwOverrideRedirect | xproto.CwSaveUnder | xproto.CwEventMask)
	hudValList := []uint32{
		rgbToPixel(15, 23, 42),
		1,
		1,
		hudEventMask,
	}
	if ov.cursors.arrow != 0 {
		hudValMask |= xproto.CwCursor
		hudValList = append(hudValList, uint32(ov.cursors.arrow))
		ov.curID = ov.cursors.arrow
	}

	if err := xproto.CreateWindowChecked(
		c.X,
		c.Depth,
		hudWin,
		c.Root,
		int16(ov.hudRect.X), int16(ov.hudRect.Y),
		uint16(ov.hudRect.W), uint16(ov.hudRect.H),
		0,
		xproto.WindowClassInputOutput,
		c.Visual,
		hudValMask,
		hudValList,
	).Check(); err != nil {
		cleanupOnErr()
		return nil, fmt.Errorf("x11 hud create window: %w", err)
	}
	ov.hudWin = hudWin

	hudGC, err := xproto.NewGcontextId(c.X)
	if err != nil {
		cleanupOnErr()
		return nil, fmt.Errorf("x11 hud gc: %w", err)
	}
	ov.hudGC = hudGC
	xproto.CreateGC(c.X, hudGC, xproto.Drawable(hudWin), xproto.GcGraphicsExposures, []uint32{0})

	if c.HasSHM {
		if s, sErr := NewShmSurface(c, ov.hudRect.W, ov.hudRect.H); sErr == nil {
			ov.hudSurf = s
			ov.hudBuf = s.Data
		}
	}
	if ov.hudBuf == nil {
		ov.hudBuf = make([]byte, ov.hudRect.W*ov.hudRect.H*4)
	}

	// Map and raise all overlay windows above normal windows.
	for _, bs := range ov.borders {
		xproto.MapWindow(c.X, bs.wid)
		xproto.ConfigureWindow(c.X, bs.wid, xproto.ConfigWindowStackMode, []uint32{xproto.StackModeAbove})
	}
	xproto.MapWindow(c.X, ov.hudWin)
	xproto.ConfigureWindow(c.X, ov.hudWin, xproto.ConfigWindowStackMode, []uint32{xproto.StackModeAbove})

	ov.mu.Lock()
	ov.paintBordersLocked()
	ov.renderHUDLocked()
	ov.mu.Unlock()
	c.X.Sync()

	go ov.eventLoop()
	return ov, nil
}

func placeHUDRect(reg, bounds platform.Rect, hudW, hudH int) platform.Rect {
	minX := bounds.X + 8
	maxX := maxInt(minX, bounds.X+bounds.W-hudW-8)
	cx := clampInt(reg.X+(reg.W-hudW)/2, minX, maxX)

	// 1. Prefer below capture region.
	belowY := reg.Y + reg.H + 8
	if belowY+hudH <= bounds.Y+bounds.H-4 {
		return platform.Rect{X: cx, Y: belowY, W: hudW, H: hudH}
	}

	// 2. Else above capture region.
	aboveY := reg.Y - hudH - 8
	if aboveY >= bounds.Y+4 {
		return platform.Rect{X: cx, Y: aboveY, W: hudW, H: hudH}
	}

	// 3. Fallback: top-right of screen.
	fx := maxInt(bounds.X+8, bounds.X+bounds.W-hudW-12)
	fy := bounds.Y + 12
	return platform.Rect{X: fx, Y: fy, W: hudW, H: hudH}
}

func rgbToPixel(r, g, b uint8) uint32 {
	return (uint32(r) << 16) | (uint32(g) << 8) | uint32(b)
}

func statusAccentColor(st platform.HUDState) (r, g, b uint8) {
	if st.Paused {
		return 245, 158, 11 // amber (#f59e0b)
	}
	if strings.EqualFold(strings.TrimSpace(st.Mode), "LONG") {
		return 34, 197, 94 // green (#22c55e)
	}
	return 239, 68, 68 // red (#ef4444)
}

// Update refreshes the live HUD readout and border color safely from any goroutine.
func (o *recordingOverlay) Update(state platform.HUDState) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return errors.New("recording overlay closed")
	}
	o.state = state

	r, g, b := statusAccentColor(state)
	pix := rgbToPixel(r, g, b)
	if pix != o.borderPixel {
		o.borderPixel = pix
		if o.borderGC != 0 {
			xproto.ChangeGC(o.c.X, o.borderGC, xproto.GcForeground, []uint32{pix})
		}
		for _, bs := range o.borders {
			xproto.ChangeWindowAttributes(o.c.X, bs.wid, xproto.CwBackPixel, []uint32{pix})
		}
		o.paintBordersLocked()
	}

	return o.renderHUDLocked()
}

// Events returns the channel delivering user clicks from the floating HUD bar.
func (o *recordingOverlay) Events() <-chan platform.HUDAction {
	return o.events
}

// PointerInHUD reports whether the mouse pointer is currently over the floating HUD bar.
func (o *recordingOverlay) PointerInHUD() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.inHUD && !o.closed
}

// Close destroys all border & HUD windows, releases X11 resources, and stops the event loop.
func (o *recordingOverlay) Close() error {
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		<-o.done
		return nil
	}
	o.closed = true

	for _, bs := range o.borders {
		xproto.UnmapWindow(o.c.X, bs.wid)
		xproto.DestroyWindow(o.c.X, bs.wid)
	}
	if o.borderGC != 0 {
		xproto.FreeGC(o.c.X, o.borderGC)
		o.borderGC = 0
	}
	if o.hudWin != 0 {
		xproto.UnmapWindow(o.c.X, o.hudWin)
		xproto.DestroyWindow(o.c.X, o.hudWin)
		o.hudWin = 0
	}
	if o.hudGC != 0 {
		xproto.FreeGC(o.c.X, o.hudGC)
		o.hudGC = 0
	}
	if o.hudSurf != nil {
		o.hudSurf.Close(o.c)
		o.hudSurf = nil
	}
	o.cursors.close(o.c)
	o.c.X.Sync()
	o.c.Close()
	o.mu.Unlock()

	<-o.done
	return nil
}

func (o *recordingOverlay) eventLoop() {
	defer close(o.done)
	defer close(o.events)

	for {
		ev, xerr := o.c.X.WaitForEvent()
		if ev == nil && xerr == nil {
			return
		}
		if ev == nil {
			continue
		}

		// Process the event and coalesce any immediately queued events.
		var emitActions []platform.HUDAction
		o.mu.Lock()
		if o.closed {
			o.mu.Unlock()
			return
		}
		redrawHUD, redrawBorders := false, false
		if act, rHUD, rBdr := o.handleEventLocked(ev); true {
			if act != platform.HUDNone {
				emitActions = append(emitActions, act)
			}
			redrawHUD = redrawHUD || rHUD
			redrawBorders = redrawBorders || rBdr
		}

		for !o.closed {
			ev2, xerr2 := o.c.X.PollForEvent()
			if ev2 == nil && xerr2 == nil {
				break
			}
			if ev2 == nil {
				continue
			}
			act, rHUD, rBdr := o.handleEventLocked(ev2)
			if act != platform.HUDNone {
				emitActions = append(emitActions, act)
			}
			redrawHUD = redrawHUD || rHUD
			redrawBorders = redrawBorders || rBdr
		}

		if !o.closed {
			if redrawBorders {
				o.paintBordersLocked()
			}
			if redrawHUD {
				_ = o.renderHUDLocked()
			}
		}
		o.mu.Unlock()

		for _, act := range emitActions {
			select {
			case o.events <- act:
			default:
			}
		}
	}
}

func (o *recordingOverlay) handleEventLocked(ev interface{}) (act platform.HUDAction, redrawHUD bool, redrawBorders bool) {
	switch e := ev.(type) {
	case xproto.ExposeEvent:
		if e.Count > 0 {
			return platform.HUDNone, false, false
		}
		if e.Window == o.hudWin {
			return platform.HUDNone, true, false
		}
		for _, bs := range o.borders {
			if e.Window == bs.wid {
				return platform.HUDNone, false, true
			}
		}

	case xproto.EnterNotifyEvent:
		if e.Event == o.hudWin {
			o.inHUD = true
		}

	case xproto.MotionNotifyEvent:
		if e.Event != o.hudWin {
			return platform.HUDNone, false, false
		}
		o.inHUD = true
		idx := o.hitTestButtonLocked(int(e.EventX), int(e.EventY))
		if idx != o.hoverBtn {
			o.hoverBtn = idx
			o.updateCursorLocked()
			return platform.HUDNone, true, false
		}

	case xproto.LeaveNotifyEvent:
		if e.Event == o.hudWin {
			o.inHUD = false
			if o.hoverBtn != -1 {
				o.hoverBtn = -1
				o.updateCursorLocked()
				return platform.HUDNone, true, false
			}
		}

	case xproto.ButtonPressEvent:
		if e.Event != o.hudWin || e.Detail != 1 {
			return platform.HUDNone, false, false
		}
		idx := o.hitTestButtonLocked(int(e.EventX), int(e.EventY))
		if idx >= 0 && idx < len(o.hudButtons) {
			return o.hudButtons[idx].action, false, false
		}
	}
	return platform.HUDNone, false, false
}

func (o *recordingOverlay) updateCursorLocked() {
	if o.cursors == nil || o.hudWin == 0 {
		return
	}
	want := o.cursors.arrow
	if o.hoverBtn >= 0 && o.cursors.hand != 0 {
		want = o.cursors.hand
	}
	if want != 0 && want != o.curID {
		o.curID = want
		xproto.ChangeWindowAttributes(o.c.X, o.hudWin, xproto.CwCursor, []uint32{uint32(want)})
	}
}

func (o *recordingOverlay) hitTestButtonLocked(x, y int) int {
	for i := range o.hudButtons {
		if o.hudButtons[i].rect.Contains(x, y) {
			return i
		}
	}
	return -1
}

func (o *recordingOverlay) paintBordersLocked() {
	if o.borderGC == 0 {
		return
	}
	for _, bs := range o.borders {
		xproto.PolyFillRectangle(o.c.X, xproto.Drawable(bs.wid), o.borderGC, []xproto.Rectangle{
			{X: 0, Y: 0, Width: uint16(bs.rect.W), Height: uint16(bs.rect.H)},
		})
	}
}

func (o *recordingOverlay) buildButtonsLocked() int {
	w := o.hudRect.W
	h := o.hudRect.H
	const (
		btnH   = 24
		btnGap = 4
		rightM = 6
	)
	btnY := (h - btnH) / 2
	mode := strings.ToUpper(strings.TrimSpace(o.state.Mode))

	type spec struct {
		label    string
		width    int
		action   platform.HUDAction
		r, g, b  uint8
		darkText bool
		filled   bool
	}

	var specs []spec
	if mode == "LONG" {
		// Label indicates the mode clicking this button will switch to.
		toggleLabel := "Manual"
		tr, tg, tb := uint8(139), uint8(92), uint8(246)
		toggleFilled := false
		if o.state.Manual {
			toggleLabel = "Auto"
			toggleFilled = true
		}
		specs = []spec{
			{label: toggleLabel, width: 56, action: platform.HUDToggleManual, r: tr, g: tg, b: tb, filled: toggleFilled},
			{label: "Done", width: 46, action: platform.HUDStop, r: 34, g: 197, b: 94, filled: true},
			{label: "X", width: 24, action: platform.HUDCancel, r: 239, g: 68, b: 68},
		}
	} else {
		pauseLabel := "Pause"
		pr, pg, pb := uint8(245), uint8(158), uint8(11)
		pauseFilled := false
		pauseDark := false
		if o.state.Paused {
			pauseLabel = "Go"
			pauseFilled = true
			pauseDark = true
		}
		specs = []spec{
			{label: pauseLabel, width: 52, action: platform.HUDPause, r: pr, g: pg, b: pb, darkText: pauseDark, filled: pauseFilled},
			{label: "Stop", width: 46, action: platform.HUDStop, r: 239, g: 68, b: 68, filled: true},
			{label: "X", width: 24, action: platform.HUDCancel, r: 239, g: 68, b: 68},
		}
	}

	totalW := rightM
	for i, sp := range specs {
		totalW += sp.width
		if i < len(specs)-1 {
			totalW += btnGap
		}
	}

	startX := w - totalW
	o.hudButtons = o.hudButtons[:0]
	curX := startX
	for _, sp := range specs {
		o.hudButtons = append(o.hudButtons, hudButton{
			rect:     platform.Rect{X: curX, Y: btnY, W: sp.width, H: btnH},
			label:    sp.label,
			action:   sp.action,
			r:        sp.r,
			g:        sp.g,
			b:        sp.b,
			darkText: sp.darkText,
			filled:   sp.filled,
		})
		curX += sp.width + btnGap
	}
	return startX
}

func formatHUDText(st platform.HUDState) string {
	mode := strings.ToUpper(strings.TrimSpace(st.Mode))
	if mode == "" {
		mode = "REC"
	}
	if st.Message != "" {
		return fmt.Sprintf("%s %s", mode, st.Message)
	}
	if mode == "LONG" {
		tag := "AUTO"
		if st.Paused {
			tag = "PAUSED"
		} else if st.Manual {
			tag = "MANUAL - Scroll -> Done"
		}
		return fmt.Sprintf("LONG %dpx | %df | %s", st.Height, st.Frames, tag)
	}

	sec := int(st.Elapsed.Seconds())
	if sec < 0 {
		sec = 0
	}
	dur := fmt.Sprintf("%02d:%02d", sec/60, sec%60)
	if st.Paused {
		return fmt.Sprintf("%s %s | PAUSED", mode, dur)
	}
	if st.FPS > 0.5 {
		return fmt.Sprintf("%s %s | %df | %.0ffps", mode, dur, st.Frames, st.FPS)
	}
	return fmt.Sprintf("%s %s | %df", mode, dur, st.Frames)
}

func (o *recordingOverlay) renderHUDLocked() error {
	if o.closed || o.hudWin == 0 {
		return nil
	}
	w, h := o.hudRect.W, o.hudRect.H
	cv := Canvas{Pix: o.hudBuf, W: w, H: h}

	// Dark sleek background + crisp border
	cv.FillRect(0, 0, w, h, 15, 23, 42) // #0f172a
	cv.DrawBorder(0, 0, w, h, 1, 71, 85, 105)

	// Accent left edge bar + smooth glowing status dot
	ar, ag, ab := statusAccentColor(o.state)
	cv.FillRect(1, 1, 3, h-2, ar, ag, ab)
	cv.DrawCircle(15, h/2, 5, ar, ag, ab)

	// Layout buttons on the right and determine available width for status text.
	btnStartX := o.buildButtonsLocked()
	textX := 27
	maxTextW := btnStartX - textX - 8
	text := formatHUDText(o.state)
	if maxTextW > fontWidth {
		maxChars := maxTextW / fontWidth
		if len(text) > maxChars {
			if maxChars > 3 {
				text = text[:maxChars-3] + "..."
			} else {
				text = text[:maxChars]
			}
		}
		_, th := MeasureText(text, 1)
		cv.DrawText(textX, (h-th)/2, text, 1, 241, 245, 249)
	}

	// Draw interactive buttons on the right
	for i, b := range o.hudButtons {
		hovered := i == o.hoverBtn
		br := b.rect

		var bgR, bgG, bgB uint8
		var fgR, fgG, fgB uint8 = 248, 250, 252
		if b.filled {
			if hovered {
				bgR = uint8(minInt(255, int(b.r)+24))
				bgG = uint8(minInt(255, int(b.g)+24))
				bgB = uint8(minInt(255, int(b.b)+24))
			} else {
				bgR, bgG, bgB = b.r, b.g, b.b
			}
			if b.darkText {
				fgR, fgG, fgB = 15, 23, 42
			}
		} else if hovered {
			if b.action == platform.HUDCancel {
				bgR, bgG, bgB = 220, 38, 38
			} else {
				bgR, bgG, bgB = 51, 65, 85
			}
		} else {
			bgR, bgG, bgB = 30, 41, 59
		}

		cv.FillRoundedRect(br.X, br.Y, br.W, br.H, 4, bgR, bgG, bgB)
		if !b.filled {
			if hovered {
				cv.DrawRoundedBorder(br.X, br.Y, br.W, br.H, 4, b.r, b.g, b.b)
			} else {
				cv.DrawRoundedBorder(br.X, br.Y, br.W, br.H, 4, 71, 85, 105)
			}
		}

		tw, th := MeasureText(b.label, 1)
		cv.DrawText(br.X+(br.W-tw)/2, br.Y+(br.H-th)/2, b.label, 1, fgR, fgG, fgB)
	}

	return o.c.PutBGRX(xproto.Drawable(o.hudWin), o.hudGC, o.hudSurf, o.hudBuf, w, h, 0, 0, w, h, 0, 0)
}
