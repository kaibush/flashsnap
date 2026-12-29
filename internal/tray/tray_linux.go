//go:build linux

package tray

import (
	"context"
	"sync"
	"time"
)

const trayRetryInterval = 3 * time.Second

// Start initializes the Linux system tray, preferring D-Bus StatusNotifierItem (SNI)
// and falling back to X11 XEmbed. If neither is currently available (for example,
// while the desktop panel is still starting up at login), Start returns a lightweight
// retrying tray that polls every 3 seconds in the background until a tray host appears.
func Start(ctx context.Context, cb Callbacks) (Tray, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	if t, err := startSNI(ctx, cb); err == nil {
		return t, nil
	}
	if t, err := startXEmbed(ctx, cb); err == nil {
		return t, nil
	}

	rt := &retryingTray{
		ctx:    ctx,
		cb:     cb,
		stopCh: make(chan struct{}),
	}
	go rt.retryLoop()
	return rt, nil
}

type retryingTray struct {
	ctx context.Context
	cb  Callbacks

	mu     sync.Mutex
	active Tray
	closed bool

	closeOnce sync.Once
	stopCh    chan struct{}
}

func (r *retryingTray) retryLoop() {
	ticker := time.NewTicker(trayRetryInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.ctx.Done():
			return
		case <-r.stopCh:
			return
		case <-ticker.C:
			var t Tray
			var err error
			if st, sErr := startSNI(r.ctx, r.cb); sErr == nil {
				t = st
			} else if xt, xErr := startXEmbed(r.ctx, r.cb); xErr == nil {
				t = xt
			} else {
				err = xErr
			}
			if err != nil || t == nil {
				continue
			}

			r.mu.Lock()
			if r.closed {
				r.mu.Unlock()
				_ = t.Close()
				return
			}
			r.active = t
			r.mu.Unlock()
			return
		}
	}
}

func (r *retryingTray) Refresh() {
	r.mu.Lock()
	active := r.active
	r.mu.Unlock()
	if active != nil {
		active.Refresh()
	}
}

func (r *retryingTray) Backend() string {
	r.mu.Lock()
	active := r.active
	r.mu.Unlock()
	if active != nil {
		return active.Backend()
	}
	return "pending"
}

func (r *retryingTray) Close() error {
	var err error
	r.closeOnce.Do(func() {
		close(r.stopCh)
		r.mu.Lock()
		r.closed = true
		active := r.active
		r.active = nil
		r.mu.Unlock()

		if active != nil {
			err = active.Close()
		}
	})
	return err
}
