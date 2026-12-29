//go:build linux

package x11

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"

	"flashsnap/internal/platform"
)

type clipTarget struct {
	typeAtom xproto.Atom
	data     []byte
}

type incrKey struct {
	win  xproto.Window
	prop xproto.Atom
}

type incrTransfer struct {
	data     []byte
	offset   int
	typeAtom xproto.Atom
	updated  time.Time
}

// ServeClipboard acquires ownership of the X11 CLIPBOARD selection on a dedicated
// connection and serves selection requests (including ICCCM INCR streaming for
// payloads exceeding 200 KB) until another application claims the clipboard or
// ctx is cancelled.
func ServeClipboard(ctx context.Context, payload platform.ClipboardPayload) error {
	c, err := Open()
	if err != nil {
		return err
	}
	defer c.Close()

	win, err := xproto.NewWindowId(c.X)
	if err != nil {
		return fmt.Errorf("clipboard NewWindowId: %w", err)
	}
	if err := xproto.CreateWindowChecked(
		c.X,
		c.Depth,
		win,
		c.Root,
		-10, -10,
		1, 1,
		0,
		xproto.WindowClassInputOutput,
		c.Visual,
		xproto.CwEventMask,
		[]uint32{xproto.EventMaskPropertyChange},
	).Check(); err != nil {
		return fmt.Errorf("clipboard CreateWindow: %w", err)
	}
	defer xproto.DestroyWindow(c.X, win)

	// Intern all required clipboard and MIME atoms.
	clipboardAtom, err := c.Atom("CLIPBOARD")
	if err != nil {
		return err
	}
	targetsAtom, err := c.Atom("TARGETS")
	if err != nil {
		return err
	}
	timestampAtom, err := c.Atom("TIMESTAMP")
	if err != nil {
		return err
	}
	incrAtom, err := c.Atom("INCR")
	if err != nil {
		return err
	}
	utf8StringAtom, err := c.Atom("UTF8_STRING")
	if err != nil {
		return err
	}
	textPlainAtom, err := c.Atom("text/plain")
	if err != nil {
		return err
	}
	textPlainUTF8Atom, err := c.Atom("text/plain;charset=utf-8")
	if err != nil {
		return err
	}
	imagePNGAtom, err := c.Atom("image/png")
	if err != nil {
		return err
	}
	imageGIFAtom, err := c.Atom("image/gif")
	if err != nil {
		return err
	}
	imageBMPAtom, err := c.Atom("image/bmp")
	if err != nil {
		return err
	}
	uriListAtom, err := c.Atom("text/uri-list")
	if err != nil {
		return err
	}
	gnomeCopiedAtom, err := c.Atom("x-special/gnome-copied-files")
	if err != nil {
		return err
	}

	// Build advertised target list and payload lookup table.
	supportedTargets := []xproto.Atom{targetsAtom, timestampAtom}
	targetMap := make(map[xproto.Atom]clipTarget, 8)
	addTarget := func(atom, typeAtom xproto.Atom, data []byte) {
		if _, exists := targetMap[atom]; exists {
			return
		}
		supportedTargets = append(supportedTargets, atom)
		targetMap[atom] = clipTarget{typeAtom: typeAtom, data: data}
	}

	if len(payload.PNG) > 0 {
		addTarget(imagePNGAtom, imagePNGAtom, payload.PNG)
	}
	if len(payload.GIF) > 0 {
		addTarget(imageGIFAtom, imageGIFAtom, payload.GIF)
	}
	if len(payload.BMP) > 0 {
		addTarget(imageBMPAtom, imageBMPAtom, payload.BMP)
	}
	if payload.Text != "" {
		textBytes := []byte(payload.Text)
		addTarget(utf8StringAtom, utf8StringAtom, textBytes)
		addTarget(textPlainUTF8Atom, textPlainUTF8Atom, textBytes)
		addTarget(textPlainAtom, textPlainAtom, textBytes)
		addTarget(xproto.AtomString, xproto.AtomString, textBytes)
	}
	if uri := strings.TrimSpace(payload.FileURI); uri != "" {
		addTarget(uriListAtom, uriListAtom, []byte(uri+"\r\n"))
		addTarget(gnomeCopiedAtom, gnomeCopiedAtom, []byte("copy\n"+uri))
	}

	// Obtain a valid X11 server timestamp via a zero-length PropertyNotify on our window.
	acqTime := xproto.Timestamp(xproto.TimeCurrentTime)
	if err := xproto.ChangePropertyChecked(
		c.X,
		xproto.PropModeReplace,
		win,
		timestampAtom,
		xproto.AtomInteger,
		32,
		0,
		nil,
	).Check(); err == nil {
		for i := 0; i < 8; i++ {
			ev, _ := c.X.PollForEvent()
			if ev == nil {
				break
			}
			if p, ok := ev.(xproto.PropertyNotifyEvent); ok && p.Window == win {
				acqTime = p.Time
				break
			}
		}
	}

	xproto.SetSelectionOwner(c.X, win, clipboardAtom, xproto.TimeCurrentTime)
	ownerRep, err := xproto.GetSelectionOwner(c.X, clipboardAtom).Reply()
	if err != nil {
		return fmt.Errorf("clipboard GetSelectionOwner: %w", err)
	}
	if ownerRep.Owner != win {
		return fmt.Errorf("failed to acquire X11 CLIPBOARD selection ownership")
	}

	// Determine INCR threshold (<= 200 KB) and chunk size (<= 128 KB), bounded by X11 max request length.
	incrThreshold := 200 * 1024
	incrChunkSize := 128 * 1024
	if setup := xproto.Setup(c.X); setup != nil && setup.MaximumRequestLength > 0 {
		maxReq := int(setup.MaximumRequestLength)*4 - 1024
		if maxReq > 4096 {
			if maxReq < incrThreshold {
				incrThreshold = maxReq
			}
			if maxReq < incrChunkSize {
				incrChunkSize = maxReq
			}
		}
	}

	// Pre-encode TARGETS atom list.
	targetsBuf := make([]byte, len(supportedTargets)*4)
	for i, a := range supportedTargets {
		xgb.Put32(targetsBuf[i*4:], uint32(a))
	}

	// Pre-encode TIMESTAMP reply.
	tsBuf := make([]byte, 4)
	xgb.Put32(tsBuf, uint32(acqTime))

	done := make(chan struct{})
	defer close(done)

	go func() {
		select {
		case <-ctx.Done():
			c.Close()
		case <-done:
		}
	}()

	transfers := make(map[incrKey]*incrTransfer)

	sendNotify := func(req xproto.SelectionRequestEvent, prop xproto.Atom) {
		notify := xproto.SelectionNotifyEvent{
			Time:      req.Time,
			Requestor: req.Requestor,
			Selection: req.Selection,
			Target:    req.Target,
			Property:  prop,
		}
		xproto.SendEvent(c.X, false, req.Requestor, xproto.EventMaskNoEvent, string(notify.Bytes()))
	}

	pruneStale := func(now time.Time) {
		for k, tr := range transfers {
			if now.Sub(tr.updated) > 60*time.Second {
				delete(transfers, k)
			}
		}
	}

	for {
		ev, xerr := c.X.WaitForEvent()
		if ev == nil && xerr == nil {
			return nil
		}
		if ev == nil {
			continue
		}

		switch e := ev.(type) {
		case xproto.SelectionClearEvent:
			if e.Selection == clipboardAtom {
				return nil
			}

		case xproto.SelectionRequestEvent:
			now := time.Now()
			if len(transfers) > 0 {
				pruneStale(now)
			}

			if e.Selection != clipboardAtom {
				sendNotify(e, xproto.AtomNone)
				continue
			}

			prop := e.Property
			if prop == xproto.AtomNone {
				// Per ICCCM 2.2: obsolete clients may leave Property unset, defaulting to Target.
				prop = e.Target
			}

			switch e.Target {
			case targetsAtom:
				if err := xproto.ChangePropertyChecked(
					c.X,
					xproto.PropModeReplace,
					e.Requestor,
					prop,
					xproto.AtomAtom,
					32,
					uint32(len(supportedTargets)),
					targetsBuf,
				).Check(); err != nil {
					sendNotify(e, xproto.AtomNone)
				} else {
					sendNotify(e, prop)
				}

			case timestampAtom:
				if err := xproto.ChangePropertyChecked(
					c.X,
					xproto.PropModeReplace,
					e.Requestor,
					prop,
					xproto.AtomInteger,
					32,
					1,
					tsBuf,
				).Check(); err != nil {
					sendNotify(e, xproto.AtomNone)
				} else {
					sendNotify(e, prop)
				}

			default:
				entry, ok := targetMap[e.Target]
				if !ok {
					sendNotify(e, xproto.AtomNone)
					continue
				}

				if len(entry.data) <= incrThreshold {
					if err := xproto.ChangePropertyChecked(
						c.X,
						xproto.PropModeReplace,
						e.Requestor,
						prop,
						entry.typeAtom,
						8,
						uint32(len(entry.data)),
						entry.data,
					).Check(); err != nil {
						sendNotify(e, xproto.AtomNone)
					} else {
						sendNotify(e, prop)
					}
					continue
				}

				// Large payload: initiate X11 INCR transfer.
				// Subscribe to PropertyChange on requestor BEFORE writing INCR and sending SelectionNotify.
				if err := xproto.ChangeWindowAttributesChecked(
					c.X,
					e.Requestor,
					xproto.CwEventMask,
					[]uint32{xproto.EventMaskPropertyChange},
				).Check(); err != nil {
					sendNotify(e, xproto.AtomNone)
					continue
				}

				sizeBuf := make([]byte, 4)
				xgb.Put32(sizeBuf, uint32(len(entry.data)))
				if err := xproto.ChangePropertyChecked(
					c.X,
					xproto.PropModeReplace,
					e.Requestor,
					prop,
					incrAtom,
					32,
					1,
					sizeBuf,
				).Check(); err != nil {
					sendNotify(e, xproto.AtomNone)
					continue
				}

				transfers[incrKey{win: e.Requestor, prop: prop}] = &incrTransfer{
					data:     entry.data,
					offset:   0,
					typeAtom: entry.typeAtom,
					updated:  now,
				}
				sendNotify(e, prop)
			}

		case xproto.PropertyNotifyEvent:
			if e.State != xproto.PropertyDelete {
				continue
			}
			key := incrKey{win: e.Window, prop: e.Atom}
			tr, ok := transfers[key]
			if !ok {
				continue
			}

			rem := len(tr.data) - tr.offset
			if rem <= 0 {
				// Final 0-byte property write terminates the INCR transfer.
				_ = xproto.ChangePropertyChecked(
					c.X,
					xproto.PropModeReplace,
					e.Window,
					e.Atom,
					tr.typeAtom,
					8,
					0,
					nil,
				).Check()
				delete(transfers, key)
				continue
			}

			chunkLen := rem
			if chunkLen > incrChunkSize {
				chunkLen = incrChunkSize
			}
			chunk := tr.data[tr.offset : tr.offset+chunkLen]
			tr.offset += chunkLen
			tr.updated = time.Now()

			if err := xproto.ChangePropertyChecked(
				c.X,
				xproto.PropModeReplace,
				e.Window,
				e.Atom,
				tr.typeAtom,
				8,
				uint32(chunkLen),
				chunk,
			).Check(); err != nil {
				delete(transfers, key)
			}
		}
	}
}
