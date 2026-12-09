package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	bletransport "telltale/internal/features/ble-transport"
	dbusmonitor "telltale/internal/features/dbus-monitor"
	"telltale/internal/features/notify"
	ruleeval "telltale/internal/features/rule-eval"
	"telltale/internal/shared/protocol"
)

type mockTransport struct {
	mu      sync.Mutex
	sent    []protocol.Command
	events  chan protocol.Event
	sendErr error
}

func newMockTransport() *mockTransport {
	return &mockTransport{events: make(chan protocol.Event)}
}

func (m *mockTransport) Send(_ context.Context, frame [protocol.CommandFrameSize]byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sendErr != nil {
		return m.sendErr
	}
	cmd, err := protocol.DecodeCommand(frame[:])
	if err != nil {
		return err
	}
	m.sent = append(m.sent, cmd)
	return nil
}

func (m *mockTransport) SentSnapshot() []protocol.Command {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]protocol.Command, len(m.sent))
	copy(out, m.sent)
	return out
}

func (m *mockTransport) SetSendErr(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sendErr = err
}

func (m *mockTransport) Events() <-chan protocol.Event { return m.events }
func (m *mockTransport) Close() error                 { return nil }

func newTestDaemon(t *testing.T, tomlCfg string, initialNow time.Time) (*daemonState, *mockTransport, *time.Time) {
	t.Helper()
	cfg, err := ruleeval.ParseConfig([]byte(tomlCfg))
	if err != nil {
		t.Fatalf("ParseConfig error: %v", err)
	}
	tr := newMockTransport()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	clock := initialNow
	return &daemonState{
		cfg:        cfg,
		queue:      ruleeval.NewQueue(),
		transport:  tr,
		logger:     logger,
		syncInline: true,
		nowFn:      func() time.Time { return clock },
	}, tr, &clock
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
	t0 := time.Date(2026, 12, 9, 22, 59, 0, 0, time.UTC)
	d, tr, clock := newTestDaemon(t, testCfg, t0)
	ctx := context.Background()

	// 1. Enqueue TTL=30 notification and refresh same key -> must re-send frame to reset device timer
	resp := d.handleIPCAt(ctx, notify.Request{Action: notify.ActionNotify, Event: "ai.done", Key: "k1"}, *clock)
	if !resp.OK || resp.ActiveCount != 1 || len(tr.SentSnapshot()) != 1 {
		t.Fatalf("initial notify failed: resp=%+v sent=%d", resp, len(tr.SentSnapshot()))
	}
	*clock = t0.Add(10 * time.Second)
	resp = d.handleIPCAt(ctx, notify.Request{Action: notify.ActionNotify, Event: "ai.done", Key: "k1"}, *clock)
	if !resp.OK || len(tr.SentSnapshot()) != 2 {
		t.Fatalf("expected TTL refresh to re-send frame, sent=%d", len(tr.SentSnapshot()))
	}

	// 2. Status right after TTL expiration must sync CLEAR to device immediately
	*clock = t0.Add(40 * time.Second)
	resp = d.handleIPCAt(ctx, notify.Request{Action: notify.ActionStatus}, *clock)
	sent := tr.SentSnapshot()
	if !resp.OK || resp.ActiveCount != 0 || len(sent) != 3 || sent[2].Opcode != protocol.OpcodeClear {
		t.Fatalf("expected immediate CLEAR on expired status check, resp=%+v sent=%+v", resp, sent)
	}

	// 3. Persistent notification crossing 23:00 boundary updates brightness on handleTick
	*clock = t0.Add(45 * time.Second)
	d.handleIPCAt(ctx, notify.Request{Action: notify.ActionNotify, Event: "ai.waiting", Key: "w1"}, *clock)
	if tr.SentSnapshot()[3].Brightness != 40 {
		t.Fatalf("expected daytime brightness 40, got %d", tr.SentSnapshot()[3].Brightness)
	}
	*clock = time.Date(2026, 12, 9, 23, 0, 0, 0, time.UTC)
	d.handleTick(ctx, *clock)
	sent = tr.SentSnapshot()
	if len(sent) != 5 || sent[4].Brightness != 10 {
		t.Fatalf("expected quiet hours brightness 10 on tick, sent=%+v", sent)
	}

	// 4. Duplicate tick at same state must not re-send identical frame
	d.handleTick(ctx, clock.Add(time.Second))
	if len(tr.SentSnapshot()) != 5 {
		t.Fatalf("expected duplicate frame to be suppressed, got sent=%d", len(tr.SentSnapshot()))
	}
}

func TestDaemonStateMuteButtonShortAndLong(t *testing.T) {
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
	tNight := time.Date(2026, 12, 9, 23, 30, 0, 0, time.UTC)
	d, tr, _ := newTestDaemon(t, testCfg, tNight)
	ctx := context.Background()

	d.handleIPCAt(ctx, notify.Request{Action: notify.ActionNotify, Event: "ai.waiting", Key: "w"}, tNight)
	d.handleIPCAt(ctx, notify.Request{Action: notify.ActionNotify, Event: "ai.error", Key: "e", Urgency: "critical"}, tNight)

	sent := tr.SentSnapshot()
	if len(sent) != 2 || sent[0].Opcode != protocol.OpcodeClear || sent[1].Icon != protocol.IconCross {
		t.Fatalf("unexpected pre-ack frames: %+v", sent)
	}

	d.handleDeviceEventAt(ctx, protocol.Event{Type: protocol.EventButtonShort}, tNight)
	sent = tr.SentSnapshot()
	if d.queue.Len() != 1 || len(sent) != 3 || sent[2].Opcode != protocol.OpcodeClear {
		t.Fatalf("expected critical notification acked and hidden normal remaining, len=%d sent=%+v", d.queue.Len(), sent)
	}

	// Button long press clears remaining hidden notification
	d.handleDeviceEventAt(ctx, protocol.Event{Type: protocol.EventButtonLong}, tNight)
	if d.queue.Len() != 0 {
		t.Fatalf("expected queue cleared on button long press, len=%d", d.queue.Len())
	}
}

func TestDaemonStateDesktopNotificationAndPrivacy(t *testing.T) {
	const testCfg = `
[device]
name = "Atom"
brightness = 96

[dbus]
enabled = true
ignore_apps = ["Spotify"]

[[rules]]
name = "chat-apps"
source = "dbus"
app_regex = "(?i)slack"
color = "#00B8D4"
pattern = "blink_slow"
icon = "mail"
priority = 60
ttl_sec = 0
`
	cfg, err := ruleeval.ParseConfig([]byte(testCfg))
	if err != nil {
		t.Fatalf("ParseConfig error: %v", err)
	}
	var logBuf bytes.Buffer
	tr := newMockTransport()
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	d := &daemonState{
		cfg:        cfg,
		queue:      ruleeval.NewQueue(),
		transport:  tr,
		logger:     slog.New(slog.NewJSONHandler(&logBuf, nil)),
		syncInline: true,
		nowFn:      func() time.Time { return now },
	}
	ctx := context.Background()

	// Ignored app produces no queued item and no frame
	d.handleDesktopNotificationAt(ctx, dbusmonitor.DesktopNotification{
		AppName: "Spotify",
		Summary: "Now Playing",
		Urgency: "low",
	}, now)
	if d.queue.Len() != 0 || len(tr.SentSnapshot()) != 0 {
		t.Fatalf("expected Spotify to be ignored, len=%d sent=%d", d.queue.Len(), len(tr.SentSnapshot()))
	}

	// Matching app queues notification and omits summary from structured logs
	d.handleDesktopNotificationAt(ctx, dbusmonitor.DesktopNotification{
		AppName: "Slack",
		Summary: "TOP_SECRET_MESSAGE",
		Urgency: "normal",
	}, now)
	sent := tr.SentSnapshot()
	if d.queue.Len() != 1 || len(sent) != 1 || sent[0].Icon != protocol.IconMail {
		t.Fatalf("expected Slack notification sent, len=%d sent=%+v", d.queue.Len(), sent)
	}
	if strings.Contains(logBuf.String(), "TOP_SECRET_MESSAGE") {
		t.Fatalf("summary text leaked into daemon logs: %s", logBuf.String())
	}
}

func TestDaemonStateReconnectSyncsQueuedNotificationAndAsyncSenderRace(t *testing.T) {
	const testCfg = `
[device]
name = "Atom"
brightness = 96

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
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	d, tr, _ := newTestDaemon(t, testCfg, now)
	ctx := context.Background()

	tr.SetSendErr(bletransport.ErrNotConnected)
	resp := d.handleIPCAt(ctx, notify.Request{Action: notify.ActionNotify, Event: "ai.waiting", Key: "k1"}, now)
	if !resp.OK || resp.ActiveCount != 1 || len(tr.SentSnapshot()) != 0 || d.hasLastFrameSnapshot() {
		t.Fatalf("expected queued while disconnected without hasLastFrame, resp=%+v sent=%d hasLast=%v", resp, len(tr.SentSnapshot()), d.hasLastFrameSnapshot())
	}

	tr.SetSendErr(nil)
	d.handleReconnectAt(ctx, now.Add(time.Second))
	sent := tr.SentSnapshot()
	if len(sent) != 1 || sent[0].Opcode != protocol.OpcodeSetState || sent[0].Icon != protocol.IconQuestion {
		t.Fatalf("expected queued notification synced on reconnect, sent=%+v", sent)
	}

	// Exercise async runSender under concurrent handlers for -race safety
	dAsync, trAsync, _ := newTestDaemon(t, testCfg, now)
	dAsync.syncInline = false
	dAsync.syncTrigger = make(chan struct{}, 1)
	dAsync.nowFn = time.Now

	asyncCtx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		dAsync.runSender(asyncCtx)
	}()

	var callers sync.WaitGroup
	for i := 0; i < 8; i++ {
		callers.Add(1)
		go func(id int) {
			defer callers.Done()
			dAsync.handleIPC(asyncCtx, notify.Request{Action: notify.ActionNotify, Event: "ai.waiting", Key: "concurrent"})
			dAsync.handleTick(asyncCtx, time.Now())
			dAsync.handleReconnect(asyncCtx)
		}(i)
	}
	callers.Wait()
	time.Sleep(20 * time.Millisecond)
	cancel()
	wg.Wait()

	if len(trAsync.SentSnapshot()) == 0 {
		t.Fatalf("expected async sender to transmit at least one frame")
	}
}
