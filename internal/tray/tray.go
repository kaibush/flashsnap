package tray

import (
	"fmt"
	"strings"
)

// Action identifies a user action triggered from the system tray icon or menu.
type Action string

const (
	ActionRegion     Action = "region"
	ActionFullScreen Action = "fullscreen"
	ActionGIF        Action = "gif"
	ActionLong       Action = "long"
	ActionVideo      Action = "video"
	ActionPin        Action = "pin"
	ActionStop       Action = "stop"
	ActionSettings   Action = "settings"
	ActionOpenDir    Action = "open-dir"
	ActionQuit       Action = "quit"
)

// MenuState describes the dynamic state reflected in the tray icon and menu.
type MenuState struct {
	Recording  bool
	ActiveMode string
	Hotkeys    map[string]string
}

// Callbacks connects tray user interactions to the application controller.
type Callbacks struct {
	OnAction func(Action)
	GetState func() MenuState
}

// Tray represents a running system tray integration.
type Tray interface {
	Refresh()
	Close() error
	Backend() string
}

// MenuItem represents a single entry in the tray context menu.
type MenuItem struct {
	ID        int32
	Label     string
	Action    Action
	Enabled   bool
	Separator bool
}

// Stable menu item IDs (0 is reserved for the DBusMenu root node).
const (
	menuIDRegion     int32 = 1
	menuIDFullScreen int32 = 2
	menuIDGIF        int32 = 3
	menuIDLong       int32 = 4
	menuIDVideo      int32 = 5
	menuIDPin        int32 = 6
	menuIDStop       int32 = 7
	menuIDSep1       int32 = 8
	menuIDSettings   int32 = 9
	menuIDOpenDir    int32 = 10
	menuIDSep2       int32 = 11
	menuIDQuit       int32 = 12
)

// BuildMenuItems builds the ordered list of tray menu entries for the given state,
// appending configured hotkey hints when non-empty.
func BuildMenuItems(st MenuState) []MenuItem {
	labelWithHotkey := func(base string, act Action) string {
		if st.Hotkeys != nil {
			if hk := strings.TrimSpace(st.Hotkeys[string(act)]); hk != "" {
				return fmt.Sprintf("%s (%s)", base, hk)
			}
		}
		return base
	}

	items := make([]MenuItem, 0, 12)
	items = append(items,
		MenuItem{ID: menuIDRegion, Label: labelWithHotkey("Region Shot", ActionRegion), Action: ActionRegion, Enabled: true},
		MenuItem{ID: menuIDFullScreen, Label: labelWithHotkey("Full Screen", ActionFullScreen), Action: ActionFullScreen, Enabled: true},
		MenuItem{ID: menuIDGIF, Label: labelWithHotkey("Record GIF", ActionGIF), Action: ActionGIF, Enabled: true},
		MenuItem{ID: menuIDLong, Label: labelWithHotkey("Long Scroll", ActionLong), Action: ActionLong, Enabled: true},
		MenuItem{ID: menuIDVideo, Label: labelWithHotkey("Record Video", ActionVideo), Action: ActionVideo, Enabled: true},
		MenuItem{ID: menuIDPin, Label: labelWithHotkey("Pin Region", ActionPin), Action: ActionPin, Enabled: true},
	)

	if st.Recording {
		mode := strings.TrimSpace(st.ActiveMode)
		stopBase := "Stop Recording"
		if mode != "" {
			stopBase = "Stop " + mode
		}
		items = append(items, MenuItem{
			ID:      menuIDStop,
			Label:   labelWithHotkey(stopBase, ActionStop),
			Action:  ActionStop,
			Enabled: true,
		})
	}

	items = append(items,
		MenuItem{ID: menuIDSep1, Separator: true},
		MenuItem{ID: menuIDSettings, Label: labelWithHotkey("Settings...", ActionSettings), Action: ActionSettings, Enabled: true},
		MenuItem{ID: menuIDOpenDir, Label: labelWithHotkey("Open Save Folder", ActionOpenDir), Action: ActionOpenDir, Enabled: true},
		MenuItem{ID: menuIDSep2, Separator: true},
		MenuItem{ID: menuIDQuit, Label: labelWithHotkey("Quit flashsnap", ActionQuit), Action: ActionQuit, Enabled: true},
	)

	return items
}

func safeGetState(cb Callbacks) MenuState {
	if cb.GetState == nil {
		return MenuState{}
	}
	return cb.GetState()
}

func dispatchAction(cb Callbacks, act Action) {
	if cb.OnAction == nil || act == "" {
		return
	}
	go cb.OnAction(act)
}
