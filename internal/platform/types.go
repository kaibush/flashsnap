package platform

import (
	"context"
	"fmt"
	"image"
	"time"
)

// Rect represents a screen-space rectangle.
type Rect struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

func (r Rect) Empty() bool {
	return r.W <= 0 || r.H <= 0
}

func (r Rect) Normalize() Rect {
	if r.W < 0 {
		r.X += r.W
		r.W = -r.W
	}
	if r.H < 0 {
		r.Y += r.H
		r.H = -r.H
	}
	return r
}

func (r Rect) Clamp(bounds Rect) Rect {
	r = r.Normalize()
	if r.X < bounds.X {
		r.W -= bounds.X - r.X
		r.X = bounds.X
	}
	if r.Y < bounds.Y {
		r.H -= bounds.Y - r.Y
		r.Y = bounds.Y
	}
	maxX := bounds.X + bounds.W
	maxY := bounds.Y + bounds.H
	if r.X+r.W > maxX {
		r.W = maxX - r.X
	}
	if r.Y+r.H > maxY {
		r.H = maxY - r.Y
	}
	if r.W < 0 {
		r.W = 0
	}
	if r.H < 0 {
		r.H = 0
	}
	return r
}

func (r Rect) Contains(x, y int) bool {
	return x >= r.X && x < r.X+r.W && y >= r.Y && y < r.Y+r.H
}

func (r Rect) String() string {
	return fmt.Sprintf("%dx%d+%d+%d", r.W, r.H, r.X, r.Y)
}

// Monitor describes a physical display output.
type Monitor struct {
	Name    string `json:"name"`
	Bounds  Rect   `json:"bounds"`
	Primary bool   `json:"primary"`
}

// WindowInfo describes a top-level visible window for snap-to-window selection.
type WindowInfo struct {
	ID     uint32
	Bounds Rect
	Title  string
}

// Action describes what the user chose in the interactive selection overlay.
type Action int

const (
	ActionCancel Action = iota
	ActionCopy
	ActionSave
	ActionCopyAndSave
	ActionGIF
	ActionAPNG
	ActionLong
	ActionVideo
	ActionPin
	ActionColor
)

func (a Action) String() string {
	switch a {
	case ActionCopy:
		return "copy"
	case ActionSave:
		return "save"
	case ActionCopyAndSave:
		return "copy+save"
	case ActionGIF:
		return "gif"
	case ActionAPNG:
		return "apng"
	case ActionLong:
		return "long"
	case ActionVideo:
		return "video"
	case ActionPin:
		return "pin"
	case ActionColor:
		return "color"
	default:
		return "cancel"
	}
}

// SelectOptions configures interactive region selection.
type SelectOptions struct {
	// InitialMode: "shot", "gif", "apng", "long", "video", "pin".
	// When set to gif/apng/long/video, releasing the drag or pressing Enter starts that mode directly.
	InitialMode      string
	ShowWindowSnap   bool
	AllowAnnotations bool
	Hint             string
}

// SelectResult is returned when the user completes or cancels interactive selection.
type SelectResult struct {
	Action   Action
	Region   Rect
	Image    *image.RGBA // Populated when user confirmed static capture (includes annotations)
	ColorHex string      // Populated when Action == ActionColor
}

// HotkeyBinding maps a logical action name to a key combo specification.
type HotkeyBinding struct {
	Name string
	Spec string
}

// HotkeyEvent is emitted whenever a registered global hotkey is pressed.
type HotkeyEvent struct {
	Name string
	Spec string
}

// HUDAction represents user clicks/hotkeys on the floating recording HUD.
type HUDAction int

const (
	HUDNone HUDAction = iota
	HUDStop
	HUDPause
	HUDToggleManual
	HUDCancel
)

// HUDState updates the live indicator shown during GIF / Long / Video capture.
type HUDState struct {
	Mode    string // "GIF", "APNG", "LONG", "VIDEO"
	Elapsed time.Duration
	Frames  int
	Height  int
	FPS     float64
	Paused  bool
	Manual  bool
	Message string
}

// RecordingOverlay draws a non-intrusive hollow border around the capture region
// plus a small interactive floating HUD bar outside the capture region.
type RecordingOverlay interface {
	Update(state HUDState) error
	Events() <-chan HUDAction
	PointerInHUD() bool
	Close() error
}

// ClipboardPayload describes data to place on the system clipboard.
type ClipboardPayload struct {
	PNG     []byte // PNG-encoded image bytes
	GIF     []byte // GIF89a animated image bytes (advertised as image/gif)
	BMP     []byte // Optional BMP-encoded image bytes (for Windows / legacy X11 apps)
	Text    string // Plain text (e.g. hex color or path)
	FileURI string // e.g. "file:///home/user/Pictures/flashsnap/out.gif"
}

// Backend abstracts OS-specific display capture, UI overlay, hotkeys, scrolling, and clipboard.
type Backend interface {
	Name() string
	ScreenBounds() (Rect, error)
	Monitors() ([]Monitor, error)
	CaptureRect(r Rect, includeCursor bool) (*image.RGBA, error)
	CaptureInto(r Rect, dst *image.RGBA, includeCursor bool) error
	SelectRegion(opts SelectOptions) (SelectResult, error)
	OpenRecordingOverlay(region Rect, initial HUDState) (RecordingOverlay, error)
	ScrollAt(x, y int, delta int) error
	SetClipboard(payload ClipboardPayload) error
	ServeClipboard(ctx context.Context, payload ClipboardPayload) error
	PinImage(img *image.RGBA, pos Rect) error
	ListenHotkeys(ctx context.Context, bindings []HotkeyBinding) (<-chan HotkeyEvent, error)
	Close() error
}
