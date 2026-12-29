//go:build linux

package tray

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"

	"flashsnap/internal/x11"
)

const (
	xembedVersion       = 0
	xembedMapped        = 1 << 0
	sysTrayRequestDock  = 0
	defaultTrayIconSize = 24
)

type xembedTray struct {
	c   *x11.Conn
	win xproto.Window
	gc  xproto.Gcontext
	cb  Callbacks

	ctx    context.Context
	cancel context.CancelFunc

	mu     sync.Mutex
	w, h   int
	closed bool

	menuOpen  atomic.Bool
	closeOnce sync.Once
	done      chan struct{}
}

func startXEmbed(ctx context.Context, cb Callbacks) (*xembedTray, error) {
	c, err := x11.Open()
	if err != nil {
		return nil, fmt.Errorf("xembed x11 open: %w", err)
	}

	screenNum := parseDisplayScreen(os.Getenv("DISPLAY"))
	selAtomName := fmt.Sprintf("_NET_SYSTEM_TRAY_S%d", screenNum)
	selAtom, err := c.Atom(selAtomName)
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("xembed atom %s: %w", selAtomName, err)
	}

	ownerRep, err := xproto.GetSelectionOwner(c.X, selAtom).Reply()
	if err != nil || ownerRep == nil || ownerRep.Owner == xproto.WindowNone {
		c.Close()
		return nil, fmt.Errorf("xembed: no system tray manager owning %s", selAtomName)
	}
	managerWin := ownerRep.Owner

	opcodeAtom, err := c.Atom("_NET_SYSTEM_TRAY_OPCODE")
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("xembed opcode atom: %w", err)
	}
	xembedInfoAtom, err := c.Atom("_XEMBED_INFO")
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("xembed info atom: %w", err)
	}

	win, err := xproto.NewWindowId(c.X)
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("xembed new window id: %w", err)
	}

	const eventMask = xproto.EventMaskExposure |
		xproto.EventMaskStructureNotify |
		xproto.EventMaskButtonPress

	if err := xproto.CreateWindowChecked(
		c.X,
		c.Depth,
		win,
		c.Root,
		0, 0,
		defaultTrayIconSize, defaultTrayIconSize,
		0,
		xproto.WindowClassInputOutput,
		c.Visual,
		xproto.CwBackPixel|xproto.CwEventMask,
		[]uint32{0x001e293b, eventMask},
	).Check(); err != nil {
		c.Close()
		return nil, fmt.Errorf("xembed create window: %w", err)
	}

	gc, err := xproto.NewGcontextId(c.X)
	if err != nil {
		xproto.DestroyWindow(c.X, win)
		c.Close()
		return nil, fmt.Errorf("xembed new gc: %w", err)
	}
	if err := xproto.CreateGCChecked(
		c.X,
		gc,
		xproto.Drawable(win),
		xproto.GcGraphicsExposures,
		[]uint32{0},
	).Check(); err != nil {
		xproto.DestroyWindow(c.X, win)
		c.Close()
		return nil, fmt.Errorf("xembed create gc: %w", err)
	}

	// Set _XEMBED_INFO = {version=0, flags=XEMBED_MAPPED(1)}.
	xembedData := make([]byte, 8)
	xgb.Put32(xembedData[0:4], xembedVersion)
	xgb.Put32(xembedData[4:8], xembedMapped)
	xproto.ChangeProperty(c.X, xproto.PropModeReplace, win, xembedInfoAtom, xembedInfoAtom, 32, 2, xembedData)

	// Set window name and class.
	const title = "flashsnap"
	if utf8Atom, aErr := c.Atom("UTF8_STRING"); aErr == nil {
		if netWMName, aErr := c.Atom("_NET_WM_NAME"); aErr == nil {
			xproto.ChangeProperty(c.X, xproto.PropModeReplace, win, netWMName, utf8Atom, 8, uint32(len(title)), []byte(title))
		}
	}
	xproto.ChangeProperty(c.X, xproto.PropModeReplace, win, xproto.AtomWmName, xproto.AtomString, 8, uint32(len(title)), []byte(title))
	wmClass := []byte("flashsnap\x00flashsnap\x00")
	xproto.ChangeProperty(c.X, xproto.PropModeReplace, win, xproto.AtomWmClass, xproto.AtomString, 8, uint32(len(wmClass)), wmClass)

	// Set WM_NORMAL_HINTS with min size 16x16 so panels allocate a usable icon slot.
	sizeHints := make([]byte, 18*4)
	xgb.Put32(sizeHints[0:4], 1<<4) // PMinSize
	xgb.Put32(sizeHints[5*4:6*4], 16)
	xgb.Put32(sizeHints[6*4:7*4], 16)
	xproto.ChangeProperty(c.X, xproto.PropModeReplace, win, xproto.AtomWmNormalHints, xproto.AtomWmSizeHints, 32, 18, sizeHints)

	// Request docking with the system tray manager.
	dockEv := xproto.ClientMessageEvent{
		Format: 32,
		Window: managerWin,
		Type:   opcodeAtom,
		Data: xproto.ClientMessageDataUnionData32New([]uint32{
			xproto.TimeCurrentTime,
			sysTrayRequestDock,
			uint32(win),
			0,
			0,
		}),
	}
	if err := xproto.SendEventChecked(
		c.X,
		false,
		managerWin,
		xproto.EventMaskNoEvent,
		string(dockEv.Bytes()),
	).Check(); err != nil {
		xproto.FreeGC(c.X, gc)
		xproto.DestroyWindow(c.X, win)
		c.Close()
		return nil, fmt.Errorf("xembed dock request: %w", err)
	}

	trayCtx, cancel := context.WithCancel(ctx)
	t := &xembedTray{
		c:      c,
		win:    win,
		gc:     gc,
		cb:     cb,
		ctx:    trayCtx,
		cancel: cancel,
		w:      defaultTrayIconSize,
		h:      defaultTrayIconSize,
		done:   make(chan struct{}),
	}

	t.redrawIcon()

	go t.eventLoop()
	go func() {
		select {
		case <-trayCtx.Done():
			_ = t.Close()
		case <-t.done:
		}
	}()

	return t, nil
}

func (t *xembedTray) Backend() string {
	return "xembed"
}

func (t *xembedTray) Refresh() {
	t.redrawIcon()
}

func (t *xembedTray) Close() error {
	t.closeOnce.Do(func() {
		t.cancel()
		close(t.done)

		t.mu.Lock()
		t.closed = true
		c := t.c
		win := t.win
		gc := t.gc
		t.mu.Unlock()

		if c != nil {
			if gc != 0 {
				xproto.FreeGC(c.X, gc)
			}
			if win != 0 {
				xproto.DestroyWindow(c.X, win)
			}
			c.Close()
		}
	})
	return nil
}

func (t *xembedTray) redrawIcon() {
	t.mu.Lock()
	if t.closed || t.c == nil {
		t.mu.Unlock()
		return
	}
	w, h := t.w, t.h
	c := t.c
	win := t.win
	gc := t.gc
	t.mu.Unlock()

	if w <= 0 {
		w = defaultTrayIconSize
	}
	if h <= 0 {
		h = defaultTrayIconSize
	}
	iconSize := w
	if h < iconSize {
		iconSize = h
	}
	if iconSize < 1 {
		iconSize = 1
	}

	st := safeGetState(t.cb)
	const bgR, bgG, bgB uint8 = 30, 41, 59
	iconBGRX := RenderIconBGRX(iconSize, st.Recording, bgR, bgG, bgB)

	buf := iconBGRX
	if w != iconSize || h != iconSize {
		// Center the square icon inside non-square tray slots.
		buf = make([]byte, w*h*4)
		cv := x11.Canvas{Pix: buf, W: w, H: h}
		cv.FillRect(0, 0, w, h, bgR, bgG, bgB)
		offX := (w - iconSize) / 2
		offY := (h - iconSize) / 2
		cv.CopyRect(offX, offY, iconBGRX, iconSize, iconSize, 0, 0, iconSize, iconSize)
	}

	_ = c.PutBGRX(xproto.Drawable(win), gc, nil, buf, w, h, 0, 0, w, h, 0, 0)
}

func (t *xembedTray) eventLoop() {
	for {
		ev, err := t.c.X.WaitForEvent()
		if ev == nil && err == nil {
			// Connection closed.
			_ = t.Close()
			return
		}
		if ev == nil {
			continue
		}

		switch e := ev.(type) {
		case xproto.ConfigureNotifyEvent:
			if e.Window == t.win && e.Width > 0 && e.Height > 0 {
				t.mu.Lock()
				t.w = int(e.Width)
				t.h = int(e.Height)
				t.mu.Unlock()
				t.redrawIcon()
			}
		case xproto.ExposeEvent:
			if e.Window == t.win && e.Count == 0 {
				t.redrawIcon()
			}
		case xproto.MapNotifyEvent:
			if e.Window == t.win {
				t.redrawIcon()
			}
		case xproto.DestroyNotifyEvent:
			if e.Window == t.win {
				_ = t.Close()
				return
			}
		case xproto.ButtonPressEvent:
			if e.Event == t.win {
				switch e.Detail {
				case 1: // Left click: Region Shot
					dispatchAction(t.cb, ActionRegion)
				case 3: // Right click: Context Menu
					rootX, rootY := int(e.RootX), int(e.RootY)
					if t.menuOpen.CompareAndSwap(false, true) {
						go func() {
							defer t.menuOpen.Store(false)
							if act := showX11PopupMenu(t.ctx, t.cb, rootX, rootY); act != "" {
								dispatchAction(t.cb, act)
							}
						}()
					}
				}
			}
		}
	}
}

func parseDisplayScreen(display string) int {
	colon := strings.LastIndexByte(display, ':')
	if colon < 0 {
		return 0
	}
	rest := display[colon+1:]
	dot := strings.IndexByte(rest, '.')
	if dot < 0 {
		return 0
	}
	n, err := strconv.Atoi(rest[dot+1:])
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// --- Pure-Go X11 popup context menu ---

type popupRow struct {
	item MenuItem
	y    int
	h    int
}

func showX11PopupMenu(ctx context.Context, cb Callbacks, anchorX, anchorY int) Action {
	items := BuildMenuItems(safeGetState(cb))
	if len(items) == 0 {
		return ""
	}

	c, err := x11.Open()
	if err != nil {
		return ""
	}
	defer c.Close()

	const (
		padX       = 14
		padY       = 6
		itemH      = 28
		sepH       = 9
		minMenuW   = 220
		fontScale  = 1
		fontHeight = 12
	)

	// Measure labels and lay out rows.
	maxLabelW := 0
	rows := make([]popupRow, 0, len(items))
	curY := padY
	for _, it := range items {
		if it.Separator {
			rows = append(rows, popupRow{item: it, y: curY, h: sepH})
			curY += sepH
			continue
		}
		lw, _ := x11.MeasureText(it.Label, fontScale)
		if lw > maxLabelW {
			maxLabelW = lw
		}
		rows = append(rows, popupRow{item: it, y: curY, h: itemH})
		curY += itemH
	}

	menuW := maxLabelW + padX*2 + 8
	if menuW < minMenuW {
		menuW = minMenuW
	}
	menuH := curY + padY

	screen := c.ScreenBounds()
	if screen.W > 32 && menuW > screen.W-16 {
		menuW = screen.W - 16
	}
	if screen.H > 32 && menuH > screen.H-16 {
		menuH = screen.H - 16
	}

	mx, my := anchorX, anchorY
	if screen.W > 0 {
		if mx+menuW > screen.W-4 {
			mx = anchorX - menuW
		}
		if mx < 4 {
			mx = 4
		}
		if mx+menuW > screen.W-4 {
			mx = screen.W - menuW - 4
		}
	}
	if screen.H > 0 {
		if my+menuH > screen.H-4 {
			my = anchorY - menuH
		}
		if my < 4 {
			my = 4
		}
		if my+menuH > screen.H-4 {
			my = screen.H - menuH - 4
		}
	}

	wid, err := xproto.NewWindowId(c.X)
	if err != nil {
		return ""
	}

	const menuEventMask = xproto.EventMaskExposure |
		xproto.EventMaskButtonPress |
		xproto.EventMaskButtonRelease |
		xproto.EventMaskPointerMotion |
		xproto.EventMaskKeyPress |
		xproto.EventMaskLeaveWindow

	if err := xproto.CreateWindowChecked(
		c.X,
		c.Depth,
		wid,
		c.Root,
		int16(mx), int16(my),
		uint16(menuW), uint16(menuH),
		0,
		xproto.WindowClassInputOutput,
		c.Visual,
		xproto.CwBackPixel|xproto.CwOverrideRedirect|xproto.CwSaveUnder|xproto.CwEventMask,
		[]uint32{0x000f172a, 1, 1, menuEventMask},
	).Check(); err != nil {
		return ""
	}
	defer xproto.DestroyWindow(c.X, wid)

	gc, err := xproto.NewGcontextId(c.X)
	if err != nil {
		return ""
	}
	if err := xproto.CreateGCChecked(
		c.X,
		gc,
		xproto.Drawable(wid),
		xproto.GcGraphicsExposures,
		[]uint32{0},
	).Check(); err != nil {
		return ""
	}
	defer xproto.FreeGC(c.X, gc)

	xproto.MapWindow(c.X, wid)
	xproto.ConfigureWindow(c.X, wid, xproto.ConfigWindowStackMode, []uint32{xproto.StackModeAbove})

	// Grab pointer & keyboard with brief retries (panel may momentarily hold a grab after right-click).
	pointerGrabbed := false
	const ptrGrabMask = xproto.EventMaskButtonPress | xproto.EventMaskButtonRelease | xproto.EventMaskPointerMotion
	for attempt := 0; attempt < 12; attempt++ {
		rep, gErr := xproto.GrabPointer(
			c.X,
			false,
			wid,
			ptrGrabMask,
			xproto.GrabModeAsync,
			xproto.GrabModeAsync,
			xproto.WindowNone,
			xproto.CursorNone,
			xproto.TimeCurrentTime,
		).Reply()
		if gErr == nil && rep != nil && rep.Status == xproto.GrabStatusSuccess {
			pointerGrabbed = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if pointerGrabbed {
		defer xproto.UngrabPointer(c.X, xproto.TimeCurrentTime)
	}

	keyboardGrabbed := false
	for attempt := 0; attempt < 8; attempt++ {
		rep, gErr := xproto.GrabKeyboard(
			c.X,
			false,
			wid,
			xproto.TimeCurrentTime,
			xproto.GrabModeAsync,
			xproto.GrabModeAsync,
		).Reply()
		if gErr == nil && rep != nil && rep.Status == xproto.GrabStatusSuccess {
			keyboardGrabbed = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if keyboardGrabbed {
		defer xproto.UngrabKeyboard(c.X, xproto.TimeCurrentTime)
	}

	// Cancel popup automatically if parent context ends.
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			c.Close()
		case <-stopWatch:
		}
	}()

	buf := make([]byte, menuW*menuH*4)
	hoverIdx := -1
	motionSeen := false

	rowAt := func(lx, ly int) int {
		if lx < 0 || ly < 0 || lx >= menuW || ly >= menuH {
			return -1
		}
		for i, r := range rows {
			if ly >= r.y && ly < r.y+r.h {
				if r.item.Separator || !r.item.Enabled {
					return -1
				}
				return i
			}
		}
		return -1
	}

	stepHover := func(delta int) {
		n := len(rows)
		if n == 0 {
			return
		}
		idx := hoverIdx
		for step := 0; step < n; step++ {
			if idx < 0 {
				if delta > 0 {
					idx = 0
				} else {
					idx = n - 1
				}
			} else {
				idx = (idx + delta + n) % n
			}
			if !rows[idx].item.Separator && rows[idx].item.Enabled {
				hoverIdx = idx
				return
			}
		}
	}

	render := func() {
		cv := x11.Canvas{Pix: buf, W: menuW, H: menuH}
		// Dark slate background + crisp rounded border.
		cv.FillRect(0, 0, menuW, menuH, 15, 23, 42)
		cv.FillRoundedRect(1, 1, menuW-2, menuH-2, 6, 15, 23, 42)
		cv.DrawRoundedBorder(0, 0, menuW, menuH, 6, 51, 65, 85)

		for i, row := range rows {
			if row.item.Separator {
				sy := row.y + row.h/2
				cv.FillRect(10, sy, menuW-20, 1, 51, 65, 85)
				continue
			}

			hovered := i == hoverIdx
			if hovered {
				cv.FillRoundedRect(5, row.y+1, menuW-10, row.h-2, 5, 30, 58, 95)
				// Sky-blue accent bar on left of hovered row.
				cv.FillRoundedRect(7, row.y+5, 3, row.h-10, 1, 56, 189, 248)
			}

			// Text color selection.
			var tr, tg, tb uint8 = 241, 245, 249
			if !row.item.Enabled {
				tr, tg, tb = 100, 116, 139
			} else if row.item.Action == ActionStop {
				tr, tg, tb = 248, 113, 113
			} else if row.item.Action == ActionQuit && hovered {
				tr, tg, tb = 252, 165, 165
			}

			ty := row.y + (row.h-fontHeight)/2
			tx := padX + 2
			// Split optional " (Hotkey)" suffix to render it in muted slate.
			if idx := strings.LastIndex(row.item.Label, " ("); idx > 0 && strings.HasSuffix(row.item.Label, ")") {
				mainPart := row.item.Label[:idx]
				hkPart := row.item.Label[idx+1:]
				cv.DrawText(tx, ty, mainPart, fontScale, tr, tg, tb)
				mainW, _ := x11.MeasureText(mainPart+" ", fontScale)
				cv.DrawText(tx+mainW, ty, hkPart, fontScale, 148, 163, 184)
			} else {
				cv.DrawText(tx, ty, row.item.Label, fontScale, tr, tg, tb)
			}
		}

		_ = c.PutBGRX(xproto.Drawable(wid), gc, nil, buf, menuW, menuH, 0, 0, menuW, menuH, 0, 0)
	}

	render()

	for {
		ev, err := c.X.WaitForEvent()
		if ev == nil && err == nil {
			return ""
		}
		if ev == nil {
			continue
		}

		switch e := ev.(type) {
		case xproto.ExposeEvent:
			if e.Count == 0 {
				render()
			}
		case xproto.MotionNotifyEvent:
			motionSeen = true
			lx := int(e.RootX) - mx
			ly := int(e.RootY) - my
			next := rowAt(lx, ly)
			if next != hoverIdx {
				hoverIdx = next
				render()
			}
		case xproto.LeaveNotifyEvent:
			if !pointerGrabbed && hoverIdx != -1 {
				hoverIdx = -1
				render()
			}
		case xproto.ButtonPressEvent:
			lx := int(e.RootX) - mx
			ly := int(e.RootY) - my
			if lx < 0 || ly < 0 || lx >= menuW || ly >= menuH {
				return ""
			}
			if idx := rowAt(lx, ly); idx >= 0 {
				return rows[idx].item.Action
			}
		case xproto.ButtonReleaseEvent:
			if motionSeen && (e.Detail == 1 || e.Detail == 3) {
				lx := int(e.RootX) - mx
				ly := int(e.RootY) - my
				if idx := rowAt(lx, ly); idx >= 0 {
					return rows[idx].item.Action
				}
			}
		case xproto.KeyPressEvent:
			ks := c.KeycodeToKeysym(e.Detail, e.State)
			switch ks {
			case x11.KeysymEscape:
				return ""
			case x11.KeysymUp:
				stepHover(-1)
				render()
			case x11.KeysymDown:
				stepHover(1)
				render()
			case x11.KeysymReturn, x11.KeysymKPEnter, x11.KeysymSpace:
				if hoverIdx >= 0 && hoverIdx < len(rows) {
					return rows[hoverIdx].item.Action
				}
			}
		}
	}
}
