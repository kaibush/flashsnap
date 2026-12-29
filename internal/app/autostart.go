package app

import (
	"fmt"
	"os"
	"path/filepath"
)

// InstallAutostart writes an XDG autostart desktop entry (~/.config/autostart/flashsnap.desktop)
// and a systemd user unit (~/.config/systemd/user/flashsnap.service) pointing at the current binary.
func InstallAutostart() (desktopPath string, servicePath string, err error) {
	exe, err := os.Executable()
	if err != nil {
		return "", "", fmt.Errorf("resolve executable path: %w", err)
	}
	if realExe, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exe = realExe
	}

	cfgBase := os.Getenv("XDG_CONFIG_HOME")
	if cfgBase == "" {
		home, herr := os.UserHomeDir()
		if herr != nil {
			return "", "", herr
		}
		cfgBase = filepath.Join(home, ".config")
	}

	autostartDir := filepath.Join(cfgBase, "autostart")
	if err := os.MkdirAll(autostartDir, 0o755); err != nil {
		return "", "", err
	}
	desktopPath = filepath.Join(autostartDir, "flashsnap.desktop")
	desktopContent := fmt.Sprintf(`[Desktop Entry]
Type=Application
Name=flashsnap
Comment=Lightweight X11 Screenshot, GIF, Long-Scroll & Video Tool
Exec=%q daemon
Terminal=false
X-GNOME-Autostart-enabled=true
Categories=Utility;Graphics;
`, exe)
	if err := os.WriteFile(desktopPath, []byte(desktopContent), 0o644); err != nil {
		return "", "", err
	}

	systemdDir := filepath.Join(cfgBase, "systemd", "user")
	if err := os.MkdirAll(systemdDir, 0o755); err == nil {
		servicePath = filepath.Join(systemdDir, "flashsnap.service")
		serviceContent := fmt.Sprintf(`[Unit]
Description=flashsnap lightweight screenshot daemon
After=graphical-session.target

[Service]
Type=simple
ExecStart=%q daemon
Restart=on-failure
RestartSec=2
Environment=GOMEMLIMIT=48MiB

[Install]
WantedBy=graphical-session.target
`, exe)
		_ = os.WriteFile(servicePath, []byte(serviceContent), 0o644)
	}

	return desktopPath, servicePath, nil
}
