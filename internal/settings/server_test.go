package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"flashsnap/internal/config"
)

func newTestServer(t *testing.T) (*Server, string, string, *config.Config, *[]string) {
	t.Helper()

	var mu sync.Mutex
	current := config.Default()
	var triggered []string

	srv := NewServer(Hooks{
		LoadConfig: func() (*config.Config, string, error) {
			mu.Lock()
			defer mu.Unlock()
			cp := *current
			return &cp, "/tmp/test-flashsnap/config.json", nil
		},
		SaveConfig: func(cfg *config.Config) error {
			mu.Lock()
			defer mu.Unlock()
			cp := *cfg
			current = &cp
			return nil
		},
		ResetConfig: func() (*config.Config, error) {
			mu.Lock()
			defer mu.Unlock()
			current = config.Default()
			cp := *current
			return &cp, nil
		},
		TriggerAction: func(action string) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			if action == "fail" {
				return "", errors.New("action failed")
			}
			triggered = append(triggered, action)
			return "triggered:" + action, nil
		},
		GetStatus: func() StatusInfo {
			return StatusInfo{
				Version:       "1.2.3-test",
				Backend:       "x11",
				ConfigPath:    "/tmp/test-flashsnap/config.json",
				DaemonRunning: true,
				ActiveState:   "idle",
				HasFFmpeg:     true,
			}
		},
	})

	rawURL, err := srv.Start(context.Background())
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse url %q: %v", rawURL, err)
	}
	tok := parsed.Query().Get("token")
	if len(tok) != 32 {
		t.Fatalf("expected 32-char hex token, got %q", tok)
	}
	baseURL := parsed.Scheme + "://" + parsed.Host

	return srv, baseURL, tok, current, &triggered
}

func TestUnauthorizedAccess(t *testing.T) {
	_, baseURL, _, _, _ := newTestServer(t)

	// Missing token on GET /
	resp, err := http.Get(baseURL + "/")
	if err != nil {
		t.Fatalf("GET / error: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("GET / without token: got %d, want 403", resp.StatusCode)
	}

	// Wrong token on GET /
	resp, err = http.Get(baseURL + "/?token=00000000000000000000000000000000")
	if err != nil {
		t.Fatalf("GET / wrong token error: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("GET / with wrong token: got %d, want 403", resp.StatusCode)
	}

	// Missing token header on GET /api/config
	resp, err = http.Get(baseURL + "/api/config")
	if err != nil {
		t.Fatalf("GET /api/config error: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("GET /api/config without header: got %d, want 403", resp.StatusCode)
	}

	// Wrong token header on GET /api/config
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/api/config", nil)
	req.Header.Set("X-Flashsnap-Token", "deadbeef")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/config wrong header error: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("GET /api/config with wrong header: got %d, want 403", resp.StatusCode)
	}
}

func TestIndexWithValidToken(t *testing.T) {
	_, baseURL, tok, _, _ := newTestServer(t)

	resp, err := http.Get(baseURL + "/?token=" + tok)
	if err != nil {
		t.Fatalf("GET / error: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / got %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("unexpected Cache-Control: %q", cc)
	}

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	body := string(bodyBytes)

	expectedSnippets := []string{
		`window.FLASHSNAP_TOKEN="` + tok + `"`,
		"flashsnap 设置中心",
		"全局快捷键",
		"常规与截图设置",
		"动图设置",
		"长图滚动设置",
		"视频录制设置",
		"保存并立即生效",
		"恢复默认配置",
	}
	for _, s := range expectedSnippets {
		if !strings.Contains(body, s) {
			t.Errorf("index HTML missing expected snippet %q", s)
		}
	}
}

func TestGetAndPutConfig(t *testing.T) {
	_, baseURL, tok, _, _ := newTestServer(t)

	// GET /api/config
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/api/config", nil)
	req.Header.Set("X-Flashsnap-Token", tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/config: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/config got %d, want 200", resp.StatusCode)
	}

	var getPayload struct {
		Config config.Config `json:"config"`
		Status StatusInfo    `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&getPayload); err != nil {
		t.Fatalf("decode GET /api/config: %v", err)
	}
	if getPayload.Status.Version != "1.2.3-test" || !getPayload.Status.DaemonRunning || !getPayload.Status.HasFFmpeg {
		t.Fatalf("unexpected status: %+v", getPayload.Status)
	}
	if getPayload.Config.Hotkeys.Region != "Ctrl+Alt+A" {
		t.Fatalf("unexpected default region hotkey: %q", getPayload.Config.Hotkeys.Region)
	}

	// PUT /api/config with valid modifications (including empty disabled hotkey & PrintScreen alias)
	updated := getPayload.Config
	updated.Hotkeys.Region = "printscreen"
	updated.Hotkeys.Pin = "" // disabled
	updated.JPEGQuality = 88
	updated.GIF.FPS = 20
	updated.GIF.Format = "apng"
	updated.Video.CRF = 20
	updated.Video.Audio = true

	buf, _ := json.Marshal(&updated)
	putReq, _ := http.NewRequest(http.MethodPut, baseURL+"/api/config", bytes.NewReader(buf))
	putReq.Header.Set("X-Flashsnap-Token", tok)
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatalf("PUT /api/config: %v", err)
	}
	defer putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(putResp.Body)
		t.Fatalf("PUT /api/config got %d: %s", putResp.StatusCode, string(b))
	}

	var putResult struct {
		OK      bool          `json:"ok"`
		Config  config.Config `json:"config"`
		Message string        `json:"message"`
	}
	if err := json.NewDecoder(putResp.Body).Decode(&putResult); err != nil {
		t.Fatalf("decode PUT response: %v", err)
	}
	if !putResult.OK {
		t.Fatalf("expected ok=true")
	}
	if putResult.Config.Hotkeys.Region != "Print" {
		t.Fatalf("expected canonicalized hotkey Print, got %q", putResult.Config.Hotkeys.Region)
	}
	if putResult.Config.Hotkeys.Pin != "" {
		t.Fatalf("expected disabled Pin hotkey, got %q", putResult.Config.Hotkeys.Pin)
	}

	// Verify persistence via second GET
	req2, _ := http.NewRequest(http.MethodGet, baseURL+"/api/config", nil)
	req2.Header.Set("X-Flashsnap-Token", tok)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("second GET /api/config: %v", err)
	}
	defer resp2.Body.Close()
	var persisted struct {
		Config config.Config `json:"config"`
	}
	if err := json.NewDecoder(resp2.Body).Decode(&persisted); err != nil {
		t.Fatalf("decode second GET: %v", err)
	}
	if persisted.Config.JPEGQuality != 88 || persisted.Config.GIF.Format != "apng" || persisted.Config.Hotkeys.Region != "Print" {
		t.Fatalf("persisted config mismatch: %+v", persisted.Config)
	}

	// PUT /api/config with invalid hotkey must return 400
	bad := updated
	bad.Hotkeys.Video = "Ctrl+NotAKey999"
	badBuf, _ := json.Marshal(&bad)
	badReq, _ := http.NewRequest(http.MethodPut, baseURL+"/api/config", bytes.NewReader(badBuf))
	badReq.Header.Set("X-Flashsnap-Token", tok)
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatalf("PUT invalid hotkey: %v", err)
	}
	defer badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("PUT invalid hotkey got %d, want 400", badResp.StatusCode)
	}
	var errPayload struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(badResp.Body).Decode(&errPayload); err != nil {
		t.Fatalf("decode 400 payload: %v", err)
	}
	if errPayload.OK || !strings.Contains(errPayload.Error, "video") {
		t.Fatalf("expected clear error mentioning video hotkey, got %+v", errPayload)
	}
}

func TestResetAndAction(t *testing.T) {
	_, baseURL, tok, _, triggered := newTestServer(t)

	// Modify first, then reset
	mod := config.Default()
	mod.Hotkeys.Region = "Super+Shift+S"
	modBuf, _ := json.Marshal(mod)
	putReq, _ := http.NewRequest(http.MethodPut, baseURL+"/api/config", bytes.NewReader(modBuf))
	putReq.Header.Set("X-Flashsnap-Token", tok)
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatalf("PUT setup: %v", err)
	}
	putResp.Body.Close()

	// POST /api/reset
	resetReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/reset", nil)
	resetReq.Header.Set("X-Flashsnap-Token", tok)
	resetResp, err := http.DefaultClient.Do(resetReq)
	if err != nil {
		t.Fatalf("POST /api/reset: %v", err)
	}
	defer resetResp.Body.Close()
	if resetResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/reset got %d, want 200", resetResp.StatusCode)
	}
	var resetRes struct {
		OK     bool          `json:"ok"`
		Config config.Config `json:"config"`
	}
	if err := json.NewDecoder(resetResp.Body).Decode(&resetRes); err != nil {
		t.Fatalf("decode reset: %v", err)
	}
	if !resetRes.OK || resetRes.Config.Hotkeys.Region != "Ctrl+Alt+A" {
		t.Fatalf("unexpected reset result: %+v", resetRes)
	}

	// POST /api/action (valid)
	actReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/action", strings.NewReader(`{"action":"region"}`))
	actReq.Header.Set("X-Flashsnap-Token", tok)
	actResp, err := http.DefaultClient.Do(actReq)
	if err != nil {
		t.Fatalf("POST /api/action: %v", err)
	}
	defer actResp.Body.Close()
	if actResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/action got %d, want 200", actResp.StatusCode)
	}
	var actRes struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(actResp.Body).Decode(&actRes); err != nil {
		t.Fatalf("decode action: %v", err)
	}
	if !actRes.OK || actRes.Message != "triggered:region" {
		t.Fatalf("unexpected action result: %+v", actRes)
	}
	if len(*triggered) != 1 || (*triggered)[0] != "region" {
		t.Fatalf("unexpected triggered actions: %v", *triggered)
	}

	// POST /api/action (error from hook)
	failReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/action", strings.NewReader(`{"action":"fail"}`))
	failReq.Header.Set("X-Flashsnap-Token", tok)
	failResp, err := http.DefaultClient.Do(failReq)
	if err != nil {
		t.Fatalf("POST /api/action fail: %v", err)
	}
	failResp.Body.Close()
	if failResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST /api/action fail got %d, want 400", failResp.StatusCode)
	}
}

func TestIdempotentStartAndGracefulClose(t *testing.T) {
	srv := NewServer(Hooks{})
	if srv.URL() != "" {
		t.Fatalf("expected empty URL before Start, got %q", srv.URL())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	u1, err := srv.Start(ctx)
	if err != nil {
		t.Fatalf("first Start failed: %v", err)
	}
	if !strings.HasPrefix(u1, "http://127.0.0.1:") {
		t.Fatalf("expected loopback URL, got %q", u1)
	}

	u2, err := srv.Start(ctx)
	if err != nil {
		t.Fatalf("second Start failed: %v", err)
	}
	if u1 != u2 {
		t.Fatalf("Start is not idempotent: %q != %q", u1, u2)
	}
	if srv.URL() != u1 {
		t.Fatalf("URL() mismatch: %q != %q", srv.URL(), u1)
	}

	if err := srv.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if srv.URL() != "" {
		t.Fatalf("expected empty URL after Close, got %q", srv.URL())
	}
	// Second Close is idempotent
	if err := srv.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}

	// Server should no longer accept requests
	if resp, err := http.Get(u1); err == nil {
		resp.Body.Close()
		t.Fatalf("expected connection error after Close, got status %d", resp.StatusCode)
	}
}
