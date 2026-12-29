package settings

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"flashsnap/internal/config"
	"flashsnap/internal/encode"
	"flashsnap/internal/hotkey"
)

//go:embed index.html
var indexHTML string

const tokenPlaceholder = "<!--FLASHSNAP_TOKEN_INJECT-->"

// StatusInfo describes the runtime state displayed in the settings web UI header.
type StatusInfo struct {
	Version       string `json:"version"`
	Backend       string `json:"backend"`
	ConfigPath    string `json:"config_path"`
	DaemonRunning bool   `json:"daemon_running"`
	ActiveState   string `json:"active_state"`
	HasFFmpeg     bool   `json:"has_ffmpeg"`
}

// Hooks connects the settings HTTP server to the host application.
type Hooks struct {
	LoadConfig    func() (*config.Config, string, error)
	SaveConfig    func(cfg *config.Config) error
	ResetConfig   func() (*config.Config, error)
	TriggerAction func(action string) (string, error)
	GetStatus     func() StatusInfo
}

// Server serves the embedded flashsnap visual settings web UI on 127.0.0.1.
type Server struct {
	hooks Hooks

	mu       sync.Mutex
	token    string
	url      string
	listener net.Listener
	httpSrv  *http.Server
	cancel   context.CancelFunc
	started  bool
}

// NewServer creates a new settings Server backed by hooks.
func NewServer(hooks Hooks) *Server {
	return &Server{hooks: hooks}
}

// Start binds an ephemeral loopback port, starts the HTTP server, and returns
// the authenticated settings URL (http://127.0.0.1:<port>/?token=<tok>).
// Calling Start on an already running server is idempotent and returns the existing URL.
func (s *Server) Start(ctx context.Context) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	if s.started {
		u := s.url
		s.mu.Unlock()
		return u, nil
	}

	tok, err := generateToken()
	if err != nil {
		s.mu.Unlock()
		return "", fmt.Errorf("generate settings token: %w", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.mu.Unlock()
		return "", fmt.Errorf("listen on loopback: %w", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/api/config", s.requireToken(s.handleConfig))
	mux.HandleFunc("/api/reset", s.requireToken(s.handleReset))
	mux.HandleFunc("/api/action", s.requireToken(s.handleAction))

	srvCtx, cancel := context.WithCancel(ctx)
	httpSrv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	s.token = tok
	s.listener = ln
	s.httpSrv = httpSrv
	s.cancel = cancel
	s.url = fmt.Sprintf("http://%s/?token=%s", ln.Addr().String(), tok)
	s.started = true
	u := s.url
	s.mu.Unlock()

	go func() {
		_ = httpSrv.Serve(ln)
	}()

	go func() {
		<-srvCtx.Done()
		_ = s.Close()
	}()

	return u, nil
}

// URL returns the authenticated URL of the running server, or "" if not started.
func (s *Server) URL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started {
		return ""
	}
	return s.url
}

// Close gracefully shuts down the settings HTTP server.
func (s *Server) Close() error {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return nil
	}
	httpSrv := s.httpSrv
	ln := s.listener
	cancel := s.cancel
	s.started = false
	s.httpSrv = nil
	s.listener = nil
	s.cancel = nil
	s.url = ""
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}

	var err error
	if httpSrv != nil {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer shutCancel()
		if shutErr := httpSrv.Shutdown(shutCtx); shutErr != nil && !errors.Is(shutErr, http.ErrServerClosed) {
			err = shutErr
		}
	}
	if ln != nil {
		if closeErr := ln.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) && err == nil {
			err = closeErr
		}
	}
	return err
}

func (s *Server) validToken(candidate string) bool {
	s.mu.Lock()
	tok := s.token
	s.mu.Unlock()
	if tok == "" || len(candidate) != len(tok) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(tok)) == 1
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	tok := r.URL.Query().Get("token")
	if !s.validToken(tok) {
		http.Error(w, "forbidden: invalid or missing token", http.StatusForbidden)
		return
	}

	inject := fmt.Sprintf(`<script>window.FLASHSNAP_TOKEN=%q;</script>`, tok)
	page := strings.Replace(indexHTML, tokenPlaceholder, inject, 1)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = io.WriteString(w, page)
	}
}

func (s *Server) requireToken(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.validToken(r.Header.Get("X-Flashsnap-Token")) {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"ok":    false,
				"error": "unauthorized: invalid or missing X-Flashsnap-Token",
			})
			return
		}
		next(w, r)
	}
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.handleGetConfig(w)
	case http.MethodPut:
		s.handlePutConfig(w, r)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"ok":    false,
			"error": "method not allowed",
		})
	}
}

func (s *Server) handleGetConfig(w http.ResponseWriter) {
	var (
		cfg     *config.Config
		cfgPath string
		err     error
	)
	if s.hooks.LoadConfig != nil {
		cfg, cfgPath, err = s.hooks.LoadConfig()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{
				"ok":    false,
				"error": fmt.Sprintf("读取配置失败: %v", err),
			})
			return
		}
	} else {
		cfg = config.Default()
	}

	var status StatusInfo
	if s.hooks.GetStatus != nil {
		status = s.hooks.GetStatus()
	} else {
		status = StatusInfo{
			HasFFmpeg: encode.HasFFmpeg(),
		}
	}
	if status.ConfigPath == "" && cfgPath != "" {
		status.ConfigPath = cfgPath
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"config": cfg,
		"status": status,
	})
}

func (s *Server) handlePutConfig(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()

	cfg := config.Default()
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(cfg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": fmt.Sprintf("请求体 JSON 解析失败 (invalid JSON): %v", err),
		})
		return
	}

	// Validate every non-empty hotkey in deterministic order and canonicalize.
	hkMap := cfg.HotkeyMap()
	actions := make([]string, 0, len(hkMap))
	for act := range hkMap {
		actions = append(actions, act)
	}
	sort.Strings(actions)

	for _, act := range actions {
		spec := hkMap[act]
		combo, err := hotkey.Parse(spec)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"ok":    false,
				"error": fmt.Sprintf("快捷键无效 (invalid hotkey for %s=%q): %v", act, spec, err),
			})
			return
		}
		_ = cfg.SetHotkey(act, combo.String())
	}

	if s.hooks.SaveConfig == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":    false,
			"error": "SaveConfig hook is not configured",
		})
		return
	}

	if err := s.hooks.SaveConfig(cfg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":    false,
			"error": fmt.Sprintf("保存配置失败: %v", err),
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"config":  cfg,
		"message": "配置已保存并立即生效",
	})
}

func (s *Server) handleReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"ok":    false,
			"error": "method not allowed",
		})
		return
	}

	var (
		cfg *config.Config
		err error
	)
	if s.hooks.ResetConfig != nil {
		cfg, err = s.hooks.ResetConfig()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{
				"ok":    false,
				"error": fmt.Sprintf("恢复默认配置失败: %v", err),
			})
			return
		}
	} else {
		cfg = config.Default()
		if s.hooks.SaveConfig != nil {
			if err := s.hooks.SaveConfig(cfg); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{
					"ok":    false,
					"error": fmt.Sprintf("保存默认配置失败: %v", err),
				})
				return
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"config":  cfg,
		"message": "已恢复默认配置",
	})
}

func (s *Server) handleAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"ok":    false,
			"error": "method not allowed",
		})
		return
	}
	defer r.Body.Close()

	var req struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": fmt.Sprintf("请求体解析失败: %v", err),
		})
		return
	}
	req.Action = strings.TrimSpace(req.Action)
	if req.Action == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "missing action",
		})
		return
	}

	if s.hooks.TriggerAction == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":    false,
			"error": "TriggerAction hook is not configured",
		})
		return
	}

	msg, err := s.hooks.TriggerAction(req.Action)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": msg,
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func generateToken() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

// OpenBrowser opens url in the user's default web browser without blocking.
func OpenBrowser(url string) error {
	url = strings.TrimSpace(url)
	if url == "" {
		return errors.New("empty URL")
	}

	switch runtime.GOOS {
	case "darwin":
		return startDetached("open", url)
	case "windows":
		return startDetached("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		candidates := []string{"xdg-open", "sensible-browser", "firefox", "chromium", "chromium-browser", "google-chrome"}
		for _, bin := range candidates {
			if path, err := exec.LookPath(bin); err == nil {
				return startDetached(path, url)
			}
		}
		return fmt.Errorf("no supported browser launcher found (tried: %s)", strings.Join(candidates, ", "))
	}
}

// OpenPath opens a local file or directory in the system file manager without blocking.
func OpenPath(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("empty path")
	}

	switch runtime.GOOS {
	case "darwin":
		return startDetached("open", path)
	case "windows":
		return startDetached("explorer", path)
	default:
		if bin, err := exec.LookPath("xdg-open"); err == nil {
			return startDetached(bin, path)
		}
		if bin, err := exec.LookPath("gio"); err == nil {
			return startDetached(bin, "open", path)
		}
		for _, bin := range []string{"nautilus", "dolphin", "thunar", "pcmanfm"} {
			if full, err := exec.LookPath(bin); err == nil {
				return startDetached(full, path)
			}
		}
		return errors.New("no supported file manager launcher found (install xdg-utils)")
	}
}

func startDetached(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		_ = cmd.Wait()
	}()
	return nil
}
