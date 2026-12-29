package ipc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func tempSockPath(t *testing.T) string {
	t.Helper()
	// Keep Unix socket path short (< 104 bytes) across platforms.
	dir, err := os.MkdirTemp("/tmp", "flashsnap-ipc-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "flashsnap.sock")
}

func TestSocketPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)
	got := SocketPath()
	want := filepath.Join(dir, "flashsnap.sock")
	if got != want {
		t.Fatalf("expected SocketPath=%q, got %q", want, got)
	}

	t.Setenv("XDG_RUNTIME_DIR", "")
	gotFallback := SocketPath()
	wantFallback := fmt.Sprintf("/tmp/flashsnap-%d.sock", os.Getuid())
	if gotFallback != wantFallback {
		t.Fatalf("expected fallback SocketPath=%q, got %q", wantFallback, gotFallback)
	}

	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(dir, "does-not-exist"))
	if got := SocketPath(); got != wantFallback {
		t.Fatalf("expected fallback for non-existent XDG_RUNTIME_DIR, got %q", got)
	}
}

func TestServerPingPayloadAndGracefulShutdown(t *testing.T) {
	sock := tempSockPath(t)

	if IsRunning(sock) {
		t.Fatalf("expected IsRunning=false before startup")
	}

	var receivedData []byte
	srv, err := Listen(sock, func(req Request) Response {
		switch req.Action {
		case "ping":
			return Response{OK: true, Message: "pong", Data: map[string]string{"pid": "ok"}}
		case "upload-png":
			receivedData = append([]byte(nil), req.Data...)
			sum := sha256.Sum256(req.Data)
			return Response{
				OK:      true,
				Message: "stored",
				Data: map[string]string{
					"name":   req.Payload["name"],
					"bytes":  fmt.Sprintf("%d", len(req.Data)),
					"sha256": hex.EncodeToString(sum[:]),
				},
			}
		default:
			return Response{OK: false, Message: "unknown action"}
		}
	})
	if err != nil {
		t.Fatalf("Listen failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- srv.Serve(ctx)
	}()

	if !IsRunning(sock) {
		t.Fatalf("expected IsRunning=true while server is active")
	}

	// Verify second Listen fails safely without removing the live socket.
	if _, err := Listen(sock, nil); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("expected ErrAlreadyRunning when listening on live socket, got: %v", err)
	}
	if !IsRunning(sock) {
		t.Fatalf("live socket should still be running after rejected duplicate Listen")
	}

	// 1. Ping round-trip.
	pingResp, err := Send(sock, Request{Action: "ping"}, 2*time.Second)
	if err != nil {
		t.Fatalf("ping Send failed: %v", err)
	}
	if !pingResp.OK || pingResp.Message != "pong" || pingResp.Data["pid"] != "ok" {
		t.Fatalf("unexpected ping response: %+v", pingResp)
	}

	// 2. Multi-MB binary PNG payload round-trip (> 3 MiB PNG).
	pngBytes := makeMultiMBPNG(t, 1280, 900)
	if len(pngBytes) < 2<<20 {
		t.Fatalf("expected multi-MB PNG payload, got only %d bytes", len(pngBytes))
	}
	expectedSum := sha256.Sum256(pngBytes)
	expectedHex := hex.EncodeToString(expectedSum[:])

	resp, err := Send(sock, Request{
		Action:  "upload-png",
		Payload: map[string]string{"name": "scroll.png"},
		Data:    pngBytes,
	}, 10*time.Second)
	if err != nil {
		t.Fatalf("multi-MB Send failed: %v", err)
	}
	if !resp.OK || resp.Message != "stored" {
		t.Fatalf("unexpected upload response: %+v", resp)
	}
	if resp.Data["name"] != "scroll.png" || resp.Data["sha256"] != expectedHex {
		t.Fatalf("payload mismatch: got %+v, want sha256=%s", resp.Data, expectedHex)
	}
	if !bytes.Equal(receivedData, pngBytes) {
		t.Fatalf("binary PNG payload bytes did not match exactly")
	}

	// 3. Graceful shutdown via context cancellation.
	cancel()
	select {
	case err := <-serveErrCh:
		if err != nil {
			t.Fatalf("Serve returned unexpected error on shutdown: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Serve did not shut down cleanly within timeout")
	}

	if IsRunning(sock) {
		t.Fatalf("expected IsRunning=false after shutdown")
	}
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Fatalf("expected socket file to be removed on shutdown, stat err=%v", err)
	}
}

func TestStaleSocketCleanup(t *testing.T) {
	sock := tempSockPath(t)

	// Create a stale Unix socket file by binding and closing a raw listener without unlinking.
	rawLn, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("raw listen: %v", err)
	}
	if ul, ok := rawLn.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	_ = rawLn.Close()

	if _, err := os.Lstat(sock); err != nil {
		t.Fatalf("expected stale socket file to exist: %v", err)
	}
	if IsRunning(sock) {
		t.Fatalf("expected IsRunning=false for stale socket")
	}

	// Listen should clean up the stale socket and succeed.
	srv, err := Listen(sock, func(req Request) Response {
		return Response{OK: true, Message: "alive:" + req.Action}
	})
	if err != nil {
		t.Fatalf("Listen failed to clean up stale socket: %v", err)
	}
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()

	resp, err := Send(sock, Request{Action: "ping"}, 2*time.Second)
	if err != nil {
		t.Fatalf("Send after stale cleanup failed: %v", err)
	}
	if !resp.OK || resp.Message != "alive:ping" {
		t.Fatalf("unexpected response: %+v", resp)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Serve error: %v", err)
	}
}

func TestConcurrentClientsAndPanicRecovery(t *testing.T) {
	sock := tempSockPath(t)
	srv, err := Listen(sock, func(req Request) Response {
		if req.Action == "panic" {
			panic("boom")
		}
		return Response{OK: true, Message: "echo:" + req.Payload["id"]}
	})
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()

	// Panic recovery must return an error response and keep server alive.
	panicResp, err := Send(sock, Request{Action: "panic"}, 2*time.Second)
	if err != nil {
		t.Fatalf("Send panic: %v", err)
	}
	if panicResp.OK {
		t.Fatalf("expected OK=false on handler panic, got %+v", panicResp)
	}

	// Concurrent client fan-out.
	const clients = 16
	errCh := make(chan error, clients)
	for i := 0; i < clients; i++ {
		id := fmt.Sprintf("%d", i)
		go func(id string) {
			resp, err := Send(sock, Request{Action: "echo", Payload: map[string]string{"id": id}}, 5*time.Second)
			if err != nil {
				errCh <- err
				return
			}
			if !resp.OK || resp.Message != "echo:"+id {
				errCh <- fmt.Errorf("unexpected response for %s: %+v", id, resp)
				return
			}
			errCh <- nil
		}(id)
	}

	for i := 0; i < clients; i++ {
		if err := <-errCh; err != nil {
			t.Fatalf("concurrent client failed: %v", err)
		}
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Serve error: %v", err)
	}
}

func makeMultiMBPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	// Pseudo-random incompressible pixel noise so PNG output is genuinely multi-MB.
	var state uint32 = 0x12345678
	for i := 0; i < len(img.Pix); i += 4 {
		state ^= state << 13
		state ^= state >> 17
		state ^= state << 5
		img.Pix[i] = byte(state)
		img.Pix[i+1] = byte(state >> 8)
		img.Pix[i+2] = byte(state >> 16)
		img.Pix[i+3] = 255
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}
