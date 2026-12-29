package hotkey

import (
	"fmt"
	"strings"
)

// Modifier is a platform-neutral modifier key bitmask.
type Modifier uint8

const (
	ModCtrl Modifier = 1 << iota
	ModAlt
	ModShift
	ModSuper
)

// Combo represents a parsed global hotkey combination.
type Combo struct {
	Modifiers Modifier
	Key       string // Canonical key name, e.g. "A", "F1", "Print", "Space"
}

var keyAliases = map[string]string{
	"print":        "Print",
	"printscreen":  "Print",
	"prtsc":        "Print",
	"sysreq":       "Print",
	"esc":          "Escape",
	"escape":       "Escape",
	"enter":        "Return",
	"return":       "Return",
	"space":        "Space",
	"tab":          "Tab",
	"backspace":    "BackSpace",
	"bs":           "BackSpace",
	"del":          "Delete",
	"delete":       "Delete",
	"ins":          "Insert",
	"insert":       "Insert",
	"home":         "Home",
	"end":          "End",
	"pageup":       "PageUp",
	"pgup":         "PageUp",
	"pagedown":     "PageDown",
	"pgdn":         "PageDown",
	"up":           "Up",
	"down":         "Down",
	"left":         "Left",
	"right":        "Right",
	"minus":        "Minus",
	"-":            "Minus",
	"equal":        "Equal",
	"=":            "Equal",
	"comma":        "Comma",
	",":            "Comma",
	"period":       "Period",
	".":            "Period",
	"slash":        "Slash",
	"/":            "Slash",
	"backslash":    "Backslash",
	"\\":           "Backslash",
	"semicolon":    "Semicolon",
	";":            "Semicolon",
	"grave":        "Grave",
	"`":            "Grave",
	"bracketleft":  "BracketLeft",
	"[":            "BracketLeft",
	"bracketright": "BracketRight",
	"]":            "BracketRight",
}

// Parse converts a human-readable hotkey specification such as
// "Ctrl+Alt+A", "Super+Shift+S", or "Print" into a normalized Combo.
func Parse(spec string) (Combo, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return Combo{}, fmt.Errorf("empty hotkey specification")
	}

	parts := strings.Split(spec, "+")
	var c Combo
	for _, raw := range parts {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		lower := strings.ToLower(p)
		switch lower {
		case "ctrl", "control":
			c.Modifiers |= ModCtrl
		case "alt", "opt", "option", "mod1":
			c.Modifiers |= ModAlt
		case "shift":
			c.Modifiers |= ModShift
		case "super", "win", "meta", "cmd", "command", "mod4":
			c.Modifiers |= ModSuper
		default:
			if c.Key != "" {
				return Combo{}, fmt.Errorf("hotkey %q has multiple primary keys (%q and %q)", spec, c.Key, p)
			}
			norm, err := normalizeKey(p)
			if err != nil {
				return Combo{}, fmt.Errorf("hotkey %q: %w", spec, err)
			}
			c.Key = norm
		}
	}

	if c.Key == "" {
		return Combo{}, fmt.Errorf("hotkey %q missing primary key", spec)
	}
	return c, nil
}

func normalizeKey(raw string) (string, error) {
	lower := strings.ToLower(raw)
	if canon, ok := keyAliases[lower]; ok {
		return canon, nil
	}
	if len(raw) == 1 {
		ch := raw[0]
		if ch >= 'a' && ch <= 'z' {
			return strings.ToUpper(raw), nil
		}
		if (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			return raw, nil
		}
	}
	// Function keys F1..F24
	if strings.HasPrefix(lower, "f") && len(lower) >= 2 && len(lower) <= 3 {
		n := 0
		valid := true
		for i := 1; i < len(lower); i++ {
			if lower[i] < '0' || lower[i] > '9' {
				valid = false
				break
			}
			n = n*10 + int(lower[i]-'0')
		}
		if valid && n >= 1 && n <= 24 {
			return fmt.Sprintf("F%d", n), nil
		}
	}
	return "", fmt.Errorf("unsupported key %q", raw)
}

// String formats Combo back into canonical notation (e.g. "Ctrl+Alt+A").
func (c Combo) String() string {
	var parts []string
	if c.Modifiers&ModCtrl != 0 {
		parts = append(parts, "Ctrl")
	}
	if c.Modifiers&ModAlt != 0 {
		parts = append(parts, "Alt")
	}
	if c.Modifiers&ModShift != 0 {
		parts = append(parts, "Shift")
	}
	if c.Modifiers&ModSuper != 0 {
		parts = append(parts, "Super")
	}
	parts = append(parts, c.Key)
	return strings.Join(parts, "+")
}
