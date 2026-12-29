package hotkey

import "testing"

func TestParseAndString(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Ctrl+Alt+A", "Ctrl+Alt+A"},
		{"control+option+a", "Ctrl+Alt+A"},
		{"Super+Shift+S", "Shift+Super+S"},
		{"win+shift+f12", "Shift+Super+F12"},
		{"PrintScreen", "Print"},
		{"prtsc", "Print"},
		{"Ctrl+Shift+Esc", "Ctrl+Shift+Escape"},
		{"alt+enter", "Alt+Return"},
		{"F1", "F1"},
		{"Ctrl+5", "Ctrl+5"},
	}
	for _, tc := range cases {
		c, err := Parse(tc.in)
		if err != nil {
			t.Fatalf("Parse(%q) unexpected error: %v", tc.in, err)
		}
		if got := c.String(); got != tc.want {
			t.Errorf("Parse(%q).String() = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseErrors(t *testing.T) {
	bad := []string{"", "   ", "Ctrl+Alt", "Ctrl+A+B", "Ctrl+UnknownKey123"}
	for _, s := range bad {
		if _, err := Parse(s); err == nil {
			t.Errorf("Parse(%q) expected error, got nil", s)
		}
	}
}
