package notify

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"
)

const ioTimeout = 2 * time.Second

// ResolveSocketPath resolves the Unix socket path from explicit config or XDG_RUNTIME_DIR.
func ResolveSocketPath(cfgPath string, getenv func(string) string) (string, error) {
	if cfgPath != "" {
		return cfgPath, nil
	}
	runtimeDir := getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		return "", errors.New("notify: socket.path is empty and XDG_RUNTIME_DIR is not set")
	}
	return filepath.Join(runtimeDir, "telltale.sock"), nil
}

// Server listens on a Unix domain socket and dispatches IPC requests to HandlerFunc.
type Server struct {
	path    string
	handler HandlerFunc
}

// NewServer constructs a Unix domain socket IPC server.
func NewServer(socketPath string, handler HandlerFunc) *Server {
	return &Server{
		path:    socketPath,
		handler: handler,
	}
}

// Run binds the Unix socket with mode 0600 and serves requests until ctx is canceled.
func (s *Server) Run(ctx context.Context) error {
	if s.handler == nil {
		return errors.New("notify: handler must not be nil")
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("notify: create socket dir: %w", err)
	}
	if info, err := os.Lstat(s.path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("notify: %q exists and is not a socket", s.path)
		}
		if err := os.Remove(s.path); err != nil {
			return fmt.Errorf("notify: remove stale socket: %w", err)
		}
	}

	ln, err := net.Listen("unix", s.path)
	if err != nil {
		return fmt.Errorf("notify: listen unix %q: %w", s.path, err)
	}
	if err := os.Chmod(s.path, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(s.path)
		return fmt.Errorf("notify: chmod socket: %w", err)
	}
	defer func() {
		_ = ln.Close()
		_ = os.Remove(s.path)
	}()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = ln.Close()
		case <-done:
		}
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("notify: accept: %w", err)
		}
		go s.handleConn(ctx, conn)
	}
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(ioTimeout))

	reader := bufio.NewReaderSize(io.LimitReader(conn, MaxPayloadBytes+1), MaxPayloadBytes+1)
	line, err := reader.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		writeJSONLine(conn, Response{OK: false, Error: "read error"})
		return
	}
	if len(line) > MaxPayloadBytes {
		writeJSONLine(conn, Response{OK: false, Error: "payload too large"})
		return
	}

	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		writeJSONLine(conn, Response{OK: false, Error: "empty payload"})
		return
	}

	var req Request
	if err := json.Unmarshal(trimmed, &req); err != nil {
		writeJSONLine(conn, Response{OK: false, Error: "invalid json"})
		return
	}
	if err := ValidateRequest(req); err != nil {
		writeJSONLine(conn, Response{OK: false, Error: err.Error()})
		return
	}

	resp := s.handler(ctx, req)
	writeJSONLine(conn, resp)
}

func writeJSONLine(w io.Writer, resp Response) {
	b, err := json.Marshal(resp)
	if err != nil {
		return
	}
	b = append(b, '\n')
	_, _ = w.Write(b)
}

// Send transmits a single IPC request over the Unix socket and waits for the reply.
func Send(ctx context.Context, socketPath string, req Request) (Response, error) {
	if err := ValidateRequest(req); err != nil {
		return Response{}, err
	}

	dialer := net.Dialer{Timeout: ioTimeout}
	conn, err := dialer.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return Response{}, fmt.Errorf("notify: dial %q: %w", socketPath, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(ioTimeout))

	payload, err := json.Marshal(req)
	if err != nil {
		return Response{}, err
	}
	payload = append(payload, '\n')
	if len(payload) > MaxPayloadBytes {
		return Response{}, fmt.Errorf("%w: encoded payload exceeds %d bytes", ErrInvalidRequest, MaxPayloadBytes)
	}
	if _, err := conn.Write(payload); err != nil {
		return Response{}, fmt.Errorf("notify: write request: %w", err)
	}

	reader := bufio.NewReaderSize(io.LimitReader(conn, MaxPayloadBytes+1), MaxPayloadBytes+1)
	line, err := reader.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return Response{}, fmt.Errorf("notify: read response: %w", err)
	}
	var resp Response
	if err := json.Unmarshal(bytes.TrimSpace(line), &resp); err != nil {
		return Response{}, fmt.Errorf("notify: decode response: %w", err)
	}
	return resp, nil
}
