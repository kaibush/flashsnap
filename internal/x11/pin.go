//go:build linux

package x11

import (
	"fmt"
	"image"
	"math"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"

	"flashsnap/internal/platform"
)

const (
	pinMinScale        = 0.25
	pinMaxScale        = 3.0
	pinZoomStep        = 1.1
	pinBorderWidth     = 2
	pinDoubleClickMs   = 350
	pinDoubleClickDist = 6
)

// PinImage displays img in a borderless always-on-top floating X11 window at pos.
// Controls:
//   - Left-drag: move window smoothly across the screen
//   - Scroll wheel (Button 4 / Button 5): zoom in/out (0.25x to 3.0x)
//   - Right-click, double-click, Esc, or Q: close window and return
func PinImage(img *image.RGBA, pos platform.Rect) error {
	if img == nil || img.Bounds().Dx() <= 0 || img.Bounds().Dy() <= 0 {
		return fmt.Errorf("cannot pin empty image")
	}

	c, err := Open()
	if err != nil {
		return err
	}
	defer c.Close()

	origW := img.Bounds().Dx()
	origH := img.Bounds().Dy()
	curW, curH := origW, origH
	winX, winY := pos.X, pos.Y

	screen := c.ScreenBounds()
	if screen.W > 0 && screen.H > 0 {
		if winX+curW <= 0 || winX >= screen.W {
			winX = (screen.W - curW) / 2
		}
		if winY+curH <= 0 || winY >= screen.H {
			winY = (screen.H - curH) / 2
		}
	}

	wid, err := xproto.NewWindowId(c.X)
	if err != nil {
		return fmt.Errorf("pin NewWindowId: %w", err)
	}

	const eventMask = xproto.EventMaskExposure |
		xproto.EventMaskKeyPress |
		xproto.EventMaskButtonPress |
		xproto.EventMaskButtonRelease |
		xproto.EventMaskButton1Motion |
		xproto.EventMaskStructureNotify

	if err := xproto.CreateWindowChecked(
		c.X,
		c.Depth,
		wid,
		c.Root,
		int16(winX), int16(winY),
		uint16(curW), uint16(curH),
		0,
		xproto.WindowClassInputOutput,
		c.Visual,
		xproto.CwBackPixel|xproto.CwEventMask,
		[]uint32{0x001e293b, eventMask},
	).Check(); err != nil {
		return fmt.Errorf("pin CreateWindow: %w", err)
	}
	defer xproto.DestroyWindow(c.X, wid)

	gc, err := xproto.NewGcontextId(c.X)
	if err != nil {
		return fmt.Errorf("pin NewGcontextId: %w", err)
	}
	if err := xproto.CreateGCChecked(
		c.X,
		gc,
		xproto.Drawable(wid),
		xproto.GcGraphicsExposures,
		[]uint32{0},
	).Check(); err != nil {
		return fmt.Errorf("pin CreateGC: %w", err)
	}
	defer xproto.FreeGC(c.X, gc)

	// Set window title & class.
	const title = "flashsnap pin"
	if utf8Atom, err := c.Atom("UTF8_STRING"); err == nil {
		if netWMName, err := c.Atom("_NET_WM_NAME"); err == nil {
			xproto.ChangeProperty(c.X, xproto.PropModeReplace, wid, netWMName, utf8Atom, 8, uint32(len(title)), []byte(title))
		}
	}
	xproto.ChangeProperty(c.X, xproto.PropModeReplace, wid, xproto.AtomWmName, xproto.AtomString, 8, uint32(len(title)), []byte(title))
	wmClass := []byte("flashsnap\x00flashsnap\x00")
	xproto.ChangeProperty(c.X, xproto.PropModeReplace, wid, xproto.AtomWmClass, xproto.AtomString, 8, uint32(len(wmClass)), wmClass)

	// Request borderless decorations via _MOTIF_WM_HINTS (flags=MWM_HINTS_DECORATIONS=2, decorations=0).
	if motifAtom, err := c.Atom("_MOTIF_WM_HINTS"); err == nil {
		hints := make([]byte, 20)
		xgb.Put32(hints[0:4], 2) // MWM_HINTS_DECORATIONS
		xgb.Put32(hints[4:8], 0)
		xgb.Put32(hints[8:12], 0) // decorations = 0
		xgb.Put32(hints[12:16], 0)
		xgb.Put32(hints[16:20], 0)
		xproto.ChangeProperty(c.X, xproto.PropModeReplace, wid, motifAtom, motifAtom, 32, 5, hints)
	}

	// Request always-on-top & sticky via _NET_WM_STATE.
	netWMState, _ := c.Atom("_NET_WM_STATE")
	netWMStateAbove, _ := c.Atom("_NET_WM_STATE_ABOVE")
	netWMStateSticky, _ := c.Atom("_NET_WM_STATE_STICKY")
	if netWMState != xproto.AtomNone && netWMStateAbove != xproto.AtomNone {
		states := []xproto.Atom{netWMStateAbove}
		if netWMStateSticky != xproto.AtomNone {
			states = append(states, netWMStateSticky)
		}
		buf := make([]byte, len(states)*4)
		for i, st := range states {
			xgb.Put32(buf[i*4:], uint32(st))
		}
		xproto.ChangeProperty(c.X, xproto.PropModeReplace, wid, netWMState, xproto.AtomAtom, 32, uint32(len(states)), buf)
	}

	// Request WM_DELETE_WINDOW protocol so WM close shuts down cleanly.
	wmProtocols, _ := c.Atom("WM_PROTOCOLS")
	wmDeleteWindow, _ := c.Atom("WM_DELETE_WINDOW")
	if wmProtocols != xproto.AtomNone && wmDeleteWindow != xproto.AtomNone {
		buf := make([]byte, 4)
		xgb.Put32(buf, uint32(wmDeleteWindow))
		xproto.ChangeProperty(c.X, xproto.PropModeReplace, wid, wmProtocols, xproto.AtomAtom, 32, 1, buf)
	}

	// Hint initial window position via WM_NORMAL_HINTS (USPosition | PPosition).
	sizeHints := make([]byte, 18*4)
	xgb.Put32(sizeHints[0:4], (1<<0)|(1<<2)) // USPosition | PPosition
	xgb.Put32(sizeHints[4:8], uint32(int32(winX)))
	xgb.Put32(sizeHints[8:12], uint32(int32(winY)))
	xproto.ChangeProperty(c.X, xproto.PropModeReplace, wid, xproto.AtomWmNormalHints, xproto.AtomWmSizeHints, 32, 18, sizeHints)

	xproto.MapWindow(c.X, wid)

	// Reinforce exact position & always-on-top state after mapping.
	xproto.ConfigureWindow(
		c.X,
		wid,
		xproto.ConfigWindowX|xproto.ConfigWindowY|xproto.ConfigWindowStackMode,
		[]uint32{uint32(int32(int16(winX))), uint32(int32(int16(winY))), xproto.StackModeAbove},
	)
	if netWMState != xproto.AtomNone && netWMStateAbove != xproto.AtomNone {
		ev := xproto.ClientMessageEvent{
			Format: 32,
			Window: wid,
			Type:   netWMState,
			Data: xproto.ClientMessageDataUnionData32New([]uint32{
				1, // _NET_WM_STATE_ADD
				uint32(netWMStateAbove),
				uint32(netWMStateSticky),
				1, // source indication: normal application
				0,
			}),
		}
		xproto.SendEvent(
			c.X,
			false,
			c.Root,
			xproto.EventMaskSubstructureRedirect|xproto.EventMaskSubstructureNotify,
			string(ev.Bytes()),
		)
	}

	var surf *ShmSurface
	defer func() {
		if surf != nil {
			surf.Close(c)
		}
	}()

	ensureSurf := func(w, h int) {
		if !c.HasSHM {
			return
		}
		need := w * h * 4
		if surf != nil && len(surf.Data) >= need {
			return
		}
		if surf != nil {
			surf.Close(c)
			surf = nil
		}
		if s, err := NewShmSurface(c, w, h); err == nil {
			surf = s
		}
	}

	bgrx := renderPinFrame(img, curW, curH)
	ensureSurf(curW, curH)

	redraw := func() {
		_ = c.PutBGRX(xproto.Drawable(wid), gc, surf, bgrx, curW, curH, 0, 0, curW, curH, 0, 0)
	}

	scale := 1.0
	dragging := false
	dragStartRootX := 0
	dragStartRootY := 0
	dragStartWinX := winX
	dragStartWinY := winY

	var lastClickTime xproto.Timestamp
	var lastClickX, lastClickY int16

	redraw()
	c.X.Sync()

	for {
		ev, xerr := c.X.WaitForEvent()
		if ev == nil && xerr == nil {
			return nil
		}
		if ev == nil {
			continue
		}

		switch e := ev.(type) {
		case xproto.ExposeEvent:
			if e.Count == 0 {
				redraw()
			}

		case xproto.KeyPressEvent:
			ks := c.KeycodeToKeysym(e.Detail, e.State)
			if ks == KeysymEscape || ks == 'q' || ks == 'Q' {
				return nil
			}

		case xproto.ButtonPressEvent:
			switch e.Detail {
			case 1: // Left click: double-click closes, otherwise start drag.
				if lastClickTime != 0 && e.Time >= lastClickTime && (e.Time-lastClickTime) <= pinDoubleClickMs {
					dx := int(e.RootX) - int(lastClickX)
					dy := int(e.RootY) - int(lastClickY)
					if dx < 0 {
						dx = -dx
					}
					if dy < 0 {
						dy = -dy
					}
					if dx <= pinDoubleClickDist && dy <= pinDoubleClickDist {
						return nil
					}
				}
				lastClickTime = e.Time
				lastClickX = e.RootX
				lastClickY = e.RootY

				// Focus window so Esc / Q work reliably.
				xproto.SetInputFocus(c.X, xproto.InputFocusPointerRoot, wid, e.Time)

				dragging = true
				dragStartRootX = int(e.RootX)
				dragStartRootY = int(e.RootY)
				if tr, err := xproto.TranslateCoordinates(c.X, wid, c.Root, 0, 0).Reply(); err == nil && tr != nil {
					winX = int(tr.DstX)
					winY = int(tr.DstY)
				}
				dragStartWinX = winX
				dragStartWinY = winY

			case 3: // Right click closes pin window.
				return nil

			case 4, 5: // Scroll wheel zooms in (4) / out (5).
				nextScale := scale
				if e.Detail == 4 {
					nextScale *= pinZoomStep
				} else {
					nextScale /= pinZoomStep
				}
				if nextScale < pinMinScale {
					nextScale = pinMinScale
				}
				if nextScale > pinMaxScale {
					nextScale = pinMaxScale
				}

				newW := int(math.Round(float64(origW) * nextScale))
				newH := int(math.Round(float64(origH) * nextScale))
				if newW < 16 {
					newW = 16
				} else if newW > 16384 {
					newW = 16384
				}
				if newH < 16 {
					newH = 16
				} else if newH > 16384 {
					newH = 16384
				}
				if newW == curW && newH == curH {
					continue
				}

				// Keep zoom anchored around pointer position inside window.
				if tr, err := xproto.TranslateCoordinates(c.X, wid, c.Root, 0, 0).Reply(); err == nil && tr != nil {
					winX = int(tr.DstX)
					winY = int(tr.DstY)
				}
				anchorX := float64(e.EventX) / float64(curW)
				anchorY := float64(e.EventY) / float64(curH)
				if anchorX < 0 {
					anchorX = 0
				} else if anchorX > 1 {
					anchorX = 1
				}
				if anchorY < 0 {
					anchorY = 0
				} else if anchorY > 1 {
					anchorY = 1
				}
				winX += int(math.Round(anchorX * float64(curW-newW)))
				winY += int(math.Round(anchorY * float64(curH-newH)))

				scale = nextScale
				curW, curH = newW, newH
				bgrx = renderPinFrame(img, curW, curH)
				ensureSurf(curW, curH)

				xproto.ConfigureWindow(
					c.X,
					wid,
					xproto.ConfigWindowX|xproto.ConfigWindowY|xproto.ConfigWindowWidth|xproto.ConfigWindowHeight,
					[]uint32{
						uint32(int32(int16(winX))),
						uint32(int32(int16(winY))),
						uint32(curW),
						uint32(curH),
					},
				)
				redraw()
			}

		case xproto.ButtonReleaseEvent:
			if e.Detail == 1 {
				dragging = false
			}

		case xproto.MotionNotifyEvent:
			if !dragging {
				continue
			}
			winX = dragStartWinX + (int(e.RootX) - dragStartRootX)
			winY = dragStartWinY + (int(e.RootY) - dragStartRootY)
			xproto.ConfigureWindow(
				c.X,
				wid,
				xproto.ConfigWindowX|xproto.ConfigWindowY,
				[]uint32{
					uint32(int32(int16(winX))),
					uint32(int32(int16(winY))),
				},
			)

		case xproto.ClientMessageEvent:
			if wmProtocols != xproto.AtomNone && e.Type == wmProtocols && len(e.Data.Data32) > 0 {
				if xproto.Atom(e.Data.Data32[0]) == wmDeleteWindow {
					return nil
				}
			}

		case xproto.DestroyNotifyEvent:
			if e.Window == wid {
				return nil
			}
		}
	}
}

// renderPinFrame resamples img to (dstW, dstH) in BGRX format and draws a 2px #38bdf8 border.
func renderPinFrame(img *image.RGBA, dstW, dstH int) []byte {
	srcBounds := img.Bounds()
	srcW := srcBounds.Dx()
	srcH := srcBounds.Dy()
	out := make([]byte, dstW*dstH*4)

	if dstW == srcW && dstH == srcH {
		for y := 0; y < dstH; y++ {
			srcOff := y * img.Stride
			dstOff := y * dstW * 4
			RGBAToBGRX(img.Pix[srcOff:srcOff+srcW*4], out[dstOff:dstOff+dstW*4], dstW)
		}
	} else {
		// Bilinear resampling directly into BGRX.
		xScale := float64(srcW) / float64(dstW)
		yScale := float64(srcH) / float64(dstH)
		maxSX := srcW - 1
		maxSY := srcH - 1

		for dy := 0; dy < dstH; dy++ {
			fy := (float64(dy)+0.5)*yScale - 0.5
			if fy < 0 {
				fy = 0
			}
			y0 := int(fy)
			if y0 > maxSY {
				y0 = maxSY
			}
			y1 := y0 + 1
			if y1 > maxSY {
				y1 = maxSY
			}
			wy := fy - float64(y0)
			if wy < 0 {
				wy = 0
			}
			wy0 := 1.0 - wy

			row0 := y0 * img.Stride
			row1 := y1 * img.Stride
			dstRow := dy * dstW * 4

			for dx := 0; dx < dstW; dx++ {
				fx := (float64(dx)+0.5)*xScale - 0.5
				if fx < 0 {
					fx = 0
				}
				x0 := int(fx)
				if x0 > maxSX {
					x0 = maxSX
				}
				x1 := x0 + 1
				if x1 > maxSX {
					x1 = maxSX
				}
				wx := fx - float64(x0)
				if wx < 0 {
					wx = 0
				}
				wx0 := 1.0 - wx

				w00 := wx0 * wy0
				w10 := wx * wy0
				w01 := wx0 * wy
				w11 := wx * wy

				p00 := row0 + x0*4
				p10 := row0 + x1*4
				p01 := row1 + x0*4
				p11 := row1 + x1*4

				r := float64(img.Pix[p00])*w00 + float64(img.Pix[p10])*w10 + float64(img.Pix[p01])*w01 + float64(img.Pix[p11])*w11
				g := float64(img.Pix[p00+1])*w00 + float64(img.Pix[p10+1])*w10 + float64(img.Pix[p01+1])*w01 + float64(img.Pix[p11+1])*w11
				b := float64(img.Pix[p00+2])*w00 + float64(img.Pix[p10+2])*w10 + float64(img.Pix[p01+2])*w01 + float64(img.Pix[p11+2])*w11

				di := dstRow + dx*4
				out[di] = clampByte(b + 0.5)
				out[di+1] = clampByte(g + 0.5)
				out[di+2] = clampByte(r + 0.5)
				out[di+3] = 0xff
			}
		}
	}

	// Draw 2px #38bdf8 border (R=0x38, G=0xbd, B=0xf8 -> BGRX: 0xf8, 0xbd, 0x38, 0xff).
	const (
		borderB = 0xf8
		borderG = 0xbd
		borderR = 0x38
	)
	bw := pinBorderWidth
	if bw*2 > dstW {
		bw = dstW / 2
	}
	if bw*2 > dstH {
		bw = dstH / 2
	}
	for y := 0; y < dstH; y++ {
		row := y * dstW * 4
		if y < bw || y >= dstH-bw {
			for x := 0; x < dstW; x++ {
				di := row + x*4
				out[di] = borderB
				out[di+1] = borderG
				out[di+2] = borderR
				out[di+3] = 0xff
			}
		} else {
			for x := 0; x < bw; x++ {
				di := row + x*4
				out[di] = borderB
				out[di+1] = borderG
				out[di+2] = borderR
				out[di+3] = 0xff
			}
			for x := dstW - bw; x < dstW; x++ {
				di := row + x*4
				out[di] = borderB
				out[di+1] = borderG
				out[di+2] = borderR
				out[di+3] = 0xff
			}
		}
	}

	return out
}

func clampByte(v float64) byte {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return byte(v)
}
