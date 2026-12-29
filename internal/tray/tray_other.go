//go:build !linux

package tray

import "context"

type noopTray struct{}

func (noopTray) Refresh()        {}
func (noopTray) Close() error    { return nil }
func (noopTray) Backend() string { return "none" }

// Start returns a no-op tray implementation on non-Linux platforms.
func Start(ctx context.Context, cb Callbacks) (Tray, error) {
	return noopTray{}, nil
}
