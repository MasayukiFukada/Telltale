package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"telltale/internal/features/notify"
	ruleeval "telltale/internal/features/rule-eval"
	"telltale/internal/shared/protocol"
)

type mockTransport struct {
	sent   []protocol.Command
	events chan protocol.Event
}

func newMockTransport() *mockTransport {
	return &mockTransport{events: make(chan protocol.Event)}
}

func (m *mockTransport) Send(_ context.Context, frame [protocol.CommandFrameSize]byte) error {
	cmd, err := protocol.DecodeCommand(frame[:])
	if err != nil {
		return err
	}
	m.sent = append(m.sent, cmd)
	return nil
}

func (m *mockTransport) Events() <-chan protocol.Event { return m.events }
func (m *mockTransport) Close() error                 { return nil }

func newTestDaemon(t *testing.T, tomlCfg string) (*daemonState, *mockTransport) {
	t.Helper()
	cfg, err := ruleeval.ParseConfig([]byte(tomlCfg))
	if err != nil {
		t.Fatalf("ParseConfig error: %v", err)
	}
	tr := newMockTransport()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return &daemonState{
		cfg:       cfg,
		queue:     ruleeval.NewQueue(),
		transport: tr,
		logger:    logger,
	}, tr
}

func TestDaemonStateTTLSyncQuietHoursAndTTLRefresh(t *testing.T) {
	const testCfg = `
[device]
name = "Atom"
brightness = 40

[quiet_hours]
enabled = true
start = "23:00"
end = "07:00"
mode = "dim"
brightness = 10

[[rules]]
name = "done"
source = "cli"
event = "ai.done"
color = "#00E676"
pattern = "solid"
icon = "check"
priority = 50
ttl_sec = 30

[[rules]]
name = "wait"
source = "cli"
event = "ai.waiting"
color = "#FFB800"
pattern = "pulse"
icon = "question"
priority = 90
ttl_sec = 0
`
	d, tr := newTestDaemon(t, testCfg)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 9, 22, 59, 0, 0, time.UTC)

	// 1. Enqueue TTL=30 notification and refresh same key -> must re-send frame to reset device timer
	resp := d.handleIPCAt(ctx, notify.Request{Action: notify.ActionNotify, Event: "ai.done", Key: "k1"}, t0)
	if !resp.OK || resp.ActiveCount != 1 || len(tr.sent) != 1 {
		t.Fatalf("initial notify failed: resp=%+v sent=%d", resp, len(tr.sent))
	}
	resp = d.handleIPCAt(ctx, notify.Request{Action: notify.ActionNotify, Event: "ai.done", Key: "k1"}, t0.Add(10*time.Second))
	if !resp.OK || len(tr.sent) != 2 {
		t.Fatalf("expected TTL refresh to re-send frame, sent=%d", len(tr.sent))
	}

	// 2. Status right after TTL expiration must sync CLEAR to device immediately
	resp = d.handleIPCAt(ctx, notify.Request{Action: notify.ActionStatus}, t0.Add(40*time.Second))
	if !resp.OK || resp.ActiveCount != 0 || len(tr.sent) != 3 || tr.sent[2].Opcode != protocol.OpcodeClear {
		t.Fatalf("expected immediate CLEAR on expired status check, resp=%+v sent=%+v", resp, tr.sent)
	}

	// 3. Persistent notification crossing 23:00 boundary updates brightness on handleTick
	d.handleIPCAt(ctx, notify.Request{Action: notify.ActionNotify, Event: "ai.waiting", Key: "w1"}, t0.Add(45*time.Second))
	if tr.sent[3].Brightness != 40 {
		t.Fatalf("expected daytime brightness 40, got %d", tr.sent[3].Brightness)
	}
	tQuiet := time.Date(2026, 12, 9, 23, 0, 0, 0, time.UTC)
	d.handleTick(ctx, tQuiet)
	if len(tr.sent) != 5 || tr.sent[4].Brightness != 10 {
		t.Fatalf("expected quiet hours brightness 10 on tick, sent=%+v", tr.sent)
	}
}

func TestDaemonStateMuteButtonShortAcksVisibleCritical(t *testing.T) {
	const testCfg = `
[device]
name = "Atom"
brightness = 40

[quiet_hours]
enabled = true
start = "23:00"
end = "07:00"
mode = "mute"
brightness = 10

[[rules]]
name = "wait"
source = "cli"
event = "ai.waiting"
color = "#FFB800"
pattern = "pulse"
icon = "question"
priority = 90
ttl_sec = 0

[[rules]]
name = "err"
source = "cli"
event = "ai.error"
urgency = "critical"
color = "#FF2A2A"
pattern = "blink_fast"
icon = "cross"
priority = 50
ttl_sec = 0
`
	d, tr := newTestDaemon(t, testCfg)
	ctx := context.Background()
	tNight := time.Date(2026, 12, 9, 23, 30, 0, 0, time.UTC)

	d.handleIPCAt(ctx, notify.Request{Action: notify.ActionNotify, Event: "ai.waiting", Key: "w"}, tNight)
	d.handleIPCAt(ctx, notify.Request{Action: notify.ActionNotify, Event: "ai.error", Key: "e", Urgency: "critical"}, tNight)

	if len(tr.sent) != 2 || tr.sent[0].Opcode != protocol.OpcodeClear || tr.sent[1].Icon != protocol.IconCross {
		t.Fatalf("unexpected pre-ack frames: %+v", tr.sent)
	}

	d.handleDeviceEventAt(ctx, protocol.Event{Type: protocol.EventButtonShort}, tNight)
	if d.queue.Len() != 1 || len(tr.sent) != 3 || tr.sent[2].Opcode != protocol.OpcodeClear {
		t.Fatalf("expected critical notification acked and hidden normal remaining, len=%d sent=%+v", d.queue.Len(), tr.sent)
	}
}
