package notify

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidateRequestBoundaries(t *testing.T) {
	valid := Request{
		Action:  ActionNotify,
		Event:   strings.Repeat("a", MaxEventLen),
		Key:     strings.Repeat("k", MaxKeyLen),
		Summary: strings.Repeat("s", MaxSummaryLen),
		Urgency: "normal",
	}
	if err := ValidateRequest(valid); err != nil {
		t.Fatalf("expected valid max-length request, got %v", err)
	}

	cases := []struct {
		name string
		req  Request
	}{
		{
			name: "unknown_action",
			req:  Request{Action: "ping"},
		},
		{
			name: "notify_missing_event",
			req:  Request{Action: ActionNotify},
		},
		{
			name: "clear_missing_key",
			req:  Request{Action: ActionClear, Key: "   "},
		},
		{
			name: "event_too_long",
			req:  Request{Action: ActionNotify, Event: strings.Repeat("a", MaxEventLen+1)},
		},
		{
			name: "key_too_long",
			req:  Request{Action: ActionNotify, Event: "ai.waiting", Key: strings.Repeat("k", MaxKeyLen+1)},
		},
		{
			name: "summary_too_long",
			req:  Request{Action: ActionNotify, Event: "ai.waiting", Summary: strings.Repeat("s", MaxSummaryLen+1)},
		},
		{
			name: "invalid_utf8",
			req:  Request{Action: ActionNotify, Event: "ai.waiting", Summary: string([]byte{0xff, 0xfe})},
		},
		{
			name: "nul_byte_in_summary",
			req:  Request{Action: ActionNotify, Event: "ai.waiting", Summary: "hello\x00world"},
		},
		{
			name: "control_newline_in_event",
			req:  Request{Action: ActionNotify, Event: "ai\nwaiting"},
		},
		{
			name: "invalid_urgency",
			req:  Request{Action: ActionNotify, Event: "ai.waiting", Urgency: "urgent"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateRequest(tc.req)
			if !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("expected ErrInvalidRequest for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestResolveSocketPath(t *testing.T) {
	xdg := func(k string) string {
		if k == "XDG_RUNTIME_DIR" {
			return "/run/user/1000"
		}
		return ""
	}
	empty := func(string) string { return "" }

	p, err := ResolveSocketPath("/tmp/custom.sock", empty)
	if err != nil || p != "/tmp/custom.sock" {
		t.Fatalf("explicit path failed: (%q, %v)", p, err)
	}

	p, err = ResolveSocketPath("", xdg)
	if err != nil || p != "/run/user/1000/telltale.sock" {
		t.Fatalf("XDG_RUNTIME_DIR fallback failed: (%q, %v)", p, err)
	}

	if _, err := ResolveSocketPath("", empty); err == nil {
		t.Fatalf("expected error when both cfgPath and XDG_RUNTIME_DIR are empty")
	}
}

func TestUnixSocketRoundTripPermissionsAndPayloadLimit(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "telltale.sock")
	active := 0

	srv := NewServer(sockPath, func(_ context.Context, req Request) Response {
		switch req.Action {
		case ActionNotify:
			active++
			return Response{OK: true, ActiveCount: active}
		case ActionClear:
			if active > 0 {
				active--
			}
			return Response{OK: true, ActiveCount: active}
		case ActionStatus:
			return Response{OK: true, ActiveCount: active}
		default:
			return Response{OK: false, Error: "unsupported"}
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Run(ctx)
	}()

	// Wait until socket exists
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sockPath); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	info, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("socket stat error: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("socket permissions = %o, want 0600", perm)
	}

	// Notify -> Status -> Clear round-trips
	resp, err := Send(ctx, sockPath, Request{Action: ActionNotify, Event: "ai.waiting", Key: "k1"})
	if err != nil || !resp.OK || resp.ActiveCount != 1 {
		t.Fatalf("notify roundtrip failed: (%+v, %v)", resp, err)
	}

	resp, err = Send(ctx, sockPath, Request{Action: ActionStatus})
	if err != nil || !resp.OK || resp.ActiveCount != 1 {
		t.Fatalf("status roundtrip failed: (%+v, %v)", resp, err)
	}

	resp, err = Send(ctx, sockPath, Request{Action: ActionClear, Key: "k1"})
	if err != nil || !resp.OK || resp.ActiveCount != 0 {
		t.Fatalf("clear roundtrip failed: (%+v, %v)", resp, err)
	}

	// Oversized raw payload (4097 bytes) must be rejected safely
	conn, err := net.DialTimeout("unix", sockPath, time.Second)
	if err != nil {
		t.Fatalf("raw dial error: %v", err)
	}
	oversized := append(make([]byte, MaxPayloadBytes+1), '\n')
	for i := 0; i < MaxPayloadBytes+1; i++ {
		oversized[i] = 'a'
	}
	_, _ = conn.Write(oversized)
	buf := make([]byte, 512)
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	n, readErr := conn.Read(buf)
	_ = conn.Close()
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		t.Fatalf("unexpected read error on oversized payload: %v", readErr)
	}
	if n == 0 || !strings.Contains(string(buf[:n]), `"ok":false`) {
		t.Fatalf("expected non-empty oversized payload rejection, got n=%d body=%q", n, string(buf[:n]))
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("server shutdown error: %v", err)
	}
}
