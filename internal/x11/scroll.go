//go:build linux

package x11

import (
	"fmt"
	"time"

	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

// ScrollAt warps the pointer to (x, y) and injects mouse wheel scroll events
// using the XTest extension. Positive delta scrolls down (Button 5); negative
// delta scrolls up (Button 4).
func (c *Conn) ScrollAt(x, y int, delta int) error {
	if c == nil || c.X == nil {
		return fmt.Errorf("x11 connection is closed")
	}
	if !c.HasXTest {
		return fmt.Errorf("x11 XTest extension is not available; cannot synthesize scroll events")
	}
	if delta == 0 {
		return nil
	}

	// Use XTest MotionNotify first so XInput2 / libinput / Chromium / GTK apps
	// reliably register pointer entry before wheel events arrive; fall back to
	// WarpPointer if MotionNotify fails.
	if err := xtest.FakeInputChecked(
		c.X,
		xproto.MotionNotify,
		0,
		xproto.TimeCurrentTime,
		c.Root,
		int16(x), int16(y),
		0,
	).Check(); err != nil {
		xproto.WarpPointer(c.X, xproto.WindowNone, c.Root, 0, 0, 0, 0, int16(x), int16(y))
	}
	c.X.Sync()
	time.Sleep(25 * time.Millisecond)

	button := byte(5) // scroll down
	ticks := delta
	if delta < 0 {
		button = 4 // scroll up
		ticks = -delta
	}

	for i := 0; i < ticks; i++ {
		if err := xtest.FakeInputChecked(
			c.X,
			xproto.ButtonPress,
			button,
			xproto.TimeCurrentTime,
			xproto.WindowNone,
			0, 0,
			0,
		).Check(); err != nil {
			return fmt.Errorf("xtest scroll press (button %d): %w", button, err)
		}
		if err := xtest.FakeInputChecked(
			c.X,
			xproto.ButtonRelease,
			button,
			xproto.TimeCurrentTime,
			xproto.WindowNone,
			0, 0,
			0,
		).Check(); err != nil {
			return fmt.Errorf("xtest scroll release (button %d): %w", button, err)
		}
		if i+1 < ticks {
			time.Sleep(20 * time.Millisecond)
		}
	}

	c.X.Sync()
	return nil
}
