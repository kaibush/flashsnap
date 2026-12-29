package ipc

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

const (
	defaultSendTimeout = 5 * time.Second
	probeDialTimeout   = 300 * time.Millisecond
	connIOTimeout      = 30 * time.Second

	maxMetaBytes = 16 << 20  // 16 MiB JSON metadata cap
	maxDataBytes = 128 << 20 // 128 MiB binary payload cap
)

// ErrAlreadyRunning is returned by Listen when another live daemon is already bound to the socket.
var ErrAlreadyRunning = errors.New("ipc: daemon already running on socket")

// Request is an IPC command sent from the CLI client to the daemon.
type Request struct {
	Action  string            `json:"action"`
	Payload map[string]string `json:"payload,omitempty"`
	Data    []byte            `json:"-"`
}

// Response is the daemon's reply to an IPC Request.
type Response struct {
	OK      bool              `json:"ok"`
	Message string            `json:"message,omitempty"`
	Data    map[string]string `json:"data,omitempty"`
}

// Handler processes a single IPC Request and returns a Response.
type Handler func(req Request) Response

// Server serves IPC requests over a Unix domain socket.
type Server struct {
	sockPath string
	listener net.Listener
	handler  Handler

	closeOnce sync.Once
	closedCh  chan struct{}
	wg        sync.WaitGroup
}

// SocketPath returns the default IPC socket path:
// $XDG_RUNTIME_DIR/flashsnap.sock if set and writable, otherwise /tmp/flashsnap-<uid>.sock
// (or temp-dir fallback on Windows).
func SocketPath() string {
	if runtimeDir := os.Getenv("XDG_RUNTIME_DIR"); runtimeDir != "" && isWritableDir(runtimeDir) {
		return filepath.Join(runtimeDir, "flashsnap.sock")
	}
	if runtime.GOOS == "windows" {
		return filepath.Join(os.TempDir(), fmt.Sprintf("flashsnap-%d.sock", os.Getuid()))
	}
	return fmt.Sprintf("/tmp/flashsnap-%d.sock", os.Getuid())
}

func isWritableDir(dir string) bool {
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		return false
	}
	f, err := os.CreateTemp(dir, ".flashsnap-probe-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

// IsRunning reports whether a live server is currently accepting connections on sockPath.
func IsRunning(sockPath string) bool {
	if sockPath == "" {
		sockPath = SocketPath()
	}
	conn, err := net.DialTimeout("unix", sockPath, probeDialTimeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// Listen binds a Unix domain socket at sockPath. If an existing socket file is present,
// Listen safely probes whether a live daemon is listening before cleaning up a stale socket.
func Listen(sockPath string, handler Handler) (*Server, error) {
	if sockPath == "" {
		sockPath = SocketPath()
	}

	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		return nil, fmt.Errorf("ipc: create socket dir: %w", err)
	}

	if fi, err := os.Lstat(sockPath); err == nil {
		if fi.IsDir() {
			return nil, fmt.Errorf("ipc: socket path %q is a directory", sockPath)
		}
		if IsRunning(sockPath) {
			return nil, fmt.Errorf("%w: %s", ErrAlreadyRunning, sockPath)
		}
		if err := os.Remove(sockPath); err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("ipc: remove stale socket %q: %w", sockPath, err)
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("ipc: stat socket %q: %w", sockPath, err)
	}

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, fmt.Errorf("ipc: listen %q: %w", sockPath, err)
	}

	// Best-effort restrict permissions to the owning user.
	_ = os.Chmod(sockPath, 0o600)

	return &Server{
		sockPath: sockPath,
		listener: ln,
		handler:  handler,
		closedCh: make(chan struct{}),
	}, nil
}

// Serve accepts and dispatches incoming IPC connections until ctx is canceled or Close is called.
func (s *Server) Serve(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	stopDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = s.Close()
		case <-s.closedCh:
		}
		close(stopDone)
	}()

	var serveErr error
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if s.isClosed() || ctx.Err() != nil {
				break
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			serveErr = err
			break
		}

		s.wg.Add(1)
		go func(c net.Conn) {
			defer s.wg.Done()
			s.handleConn(c)
		}(conn)
	}

	s.wg.Wait()
	_ = s.Close()
	<-stopDone
	return serveErr
}

// Close stops accepting new connections and removes the socket file. Safe to call multiple times.
func (s *Server) Close() error {
	var closeErr error
	s.closeOnce.Do(func() {
		close(s.closedCh)
		if s.listener != nil {
			closeErr = s.listener.Close()
		}
		if s.sockPath != "" {
			if err := os.Remove(s.sockPath); err != nil && !os.IsNotExist(err) && closeErr == nil {
				closeErr = err
			}
		}
	})
	return closeErr
}

func (s *Server) isClosed() bool {
	select {
	case <-s.closedCh:
		return true
	default:
		return false
	}
}

func (s *Server) handleConn(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(connIOTimeout))

	br := bufio.NewReader(conn)
	req, err := readRequest(br)
	if err != nil {
		// Probe dials (IsRunning / Listen check) close without sending bytes.
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return
		}
		_ = writeResponse(conn, Response{OK: false, Message: fmt.Sprintf("bad request: %v", err)})
		return
	}

	resp := s.dispatch(req)
	_ = writeResponse(conn, resp)
}

func (s *Server) dispatch(req Request) (resp Response) {
	defer func() {
		if r := recover(); r != nil {
			resp = Response{
				OK:      false,
				Message: fmt.Sprintf("handler panic: %v", r),
			}
		}
	}()

	if s.handler == nil {
		if req.Action == "ping" {
			return Response{OK: true, Message: "pong"}
		}
		return Response{OK: false, Message: "no handler registered"}
	}
	return s.handler(req)
}

// Send connects to the daemon socket, sends req, and waits for a Response within timeout.
func Send(sockPath string, req Request, timeout time.Duration) (Response, error) {
	if sockPath == "" {
		sockPath = SocketPath()
	}
	if timeout <= 0 {
		timeout = defaultSendTimeout
	}

	deadline := time.Now().Add(timeout)
	conn, err := net.DialTimeout("unix", sockPath, timeout)
	if err != nil {
		return Response{}, fmt.Errorf("ipc: dial %q: %w", sockPath, err)
	}
	defer conn.Close()

	if err := conn.SetDeadline(deadline); err != nil {
		return Response{}, fmt.Errorf("ipc: set deadline: %w", err)
	}

	if err := writeRequest(conn, req); err != nil {
		return Response{}, fmt.Errorf("ipc: write request: %w", err)
	}

	br := bufio.NewReader(conn)
	resp, err := readResponse(br)
	if err != nil {
		return Response{}, fmt.Errorf("ipc: read response: %w", err)
	}
	return resp, nil
}

// Wire format for Request:
//
//	[4B big-endian metaLen][metaLen JSON bytes][4B big-endian dataLen][dataLen raw bytes]
func writeRequest(w io.Writer, req Request) error {
	meta, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if len(meta) > maxMetaBytes {
		return fmt.Errorf("request metadata too large (%d bytes)", len(meta))
	}
	if len(req.Data) > maxDataBytes {
		return fmt.Errorf("request data too large (%d bytes)", len(req.Data))
	}

	bw := bufio.NewWriter(w)
	var hdr [4]byte

	binary.BigEndian.PutUint32(hdr[:], uint32(len(meta)))
	if _, err := bw.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := bw.Write(meta); err != nil {
		return err
	}

	binary.BigEndian.PutUint32(hdr[:], uint32(len(req.Data)))
	if _, err := bw.Write(hdr[:]); err != nil {
		return err
	}
	if len(req.Data) > 0 {
		if _, err := bw.Write(req.Data); err != nil {
			return err
		}
	}
	return bw.Flush()
}

func readRequest(r io.Reader) (Request, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return Request{}, err
	}
	metaLen := binary.BigEndian.Uint32(hdr[:])
	if metaLen > maxMetaBytes {
		return Request{}, fmt.Errorf("request metadata exceeds limit (%d bytes)", metaLen)
	}

	meta := make([]byte, metaLen)
	if _, err := io.ReadFull(r, meta); err != nil {
		return Request{}, err
	}

	var req Request
	if err := json.Unmarshal(meta, &req); err != nil {
		return Request{}, err
	}

	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return Request{}, err
	}
	dataLen := binary.BigEndian.Uint32(hdr[:])
	if dataLen > maxDataBytes {
		return Request{}, fmt.Errorf("request data exceeds limit (%d bytes)", dataLen)
	}
	if dataLen > 0 {
		req.Data = make([]byte, dataLen)
		if _, err := io.ReadFull(r, req.Data); err != nil {
			return Request{}, err
		}
	}
	return req, nil
}

// Wire format for Response:
//
//	[4B big-endian respLen][respLen JSON bytes]
func writeResponse(w io.Writer, resp Response) error {
	raw, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	if len(raw) > maxMetaBytes {
		return fmt.Errorf("response too large (%d bytes)", len(raw))
	}

	bw := bufio.NewWriter(w)
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(raw)))
	if _, err := bw.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := bw.Write(raw); err != nil {
		return err
	}
	return bw.Flush()
}

func readResponse(r io.Reader) (Response, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return Response{}, err
	}
	respLen := binary.BigEndian.Uint32(hdr[:])
	if respLen > maxMetaBytes {
		return Response{}, fmt.Errorf("response exceeds limit (%d bytes)", respLen)
	}

	raw := make([]byte, respLen)
	if _, err := io.ReadFull(r, raw); err != nil {
		return Response{}, err
	}

	var resp Response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return Response{}, err
	}
	return resp, nil
}
