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

type mockDesktopCloser struct {
	mu        sync.Mutex
	closedIDs []uint32
}

func (c *mockDesktopCloser) CloseNotification(_ context.Context, id uint32) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closedIDs = append(c.closedIDs, id)
	return nil
}

func (c *mockDesktopCloser) Close() error { return nil }

func (c *mockDesktopCloser) Snapshot() []uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]uint32, len(c.closedIDs))
	copy(out, c.closedIDs)
	return out
}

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

func TestDaemonStateBidirectionalDesktopCloseSync(t *testing.T) {
	const baseCfg = `
[device]
name = "Atom"
brightness = 96

[dbus]
enabled = true
sync_close = true

[[rules]]
name = "desktop-default"
source = "dbus"
color = "#2979FF"
pattern = "solid"
icon = "dot"
priority = 20
ttl_sec = 0
`
	now := time.Date(2026, 12, 10, 22, 30, 0, 0, time.UTC)
	d, tr, _ := newTestDaemon(t, baseCfg, now)
	closer := &mockDesktopCloser{}
	d.desktopCloser = closer
	ctx := context.Background()

	// 1. D-Bus notification ID 42 -> BUTTON_SHORT closes desktop notification 42 and clears lamp
	d.handleDesktopNotificationAt(ctx, dbusmonitor.DesktopNotification{ID: 42, AppName: "Slack", Urgency: "normal"}, now)
	d.handleDeviceEventAt(ctx, protocol.Event{Type: protocol.EventButtonShort}, now)

	if closed := closer.Snapshot(); len(closed) != 1 || closed[0] != 42 {
		t.Fatalf("expected CloseNotification(42) on button short, got %v", closed)
	}
	sent := tr.SentSnapshot()
	if len(sent) != 2 || sent[1].Opcode != protocol.OpcodeClear {
		t.Fatalf("expected CLEAR after ack, got %+v", sent)
	}

	// 1b. Echoed NotificationClosed(42) right after ack must be a complete no-op
	d.handleDesktopClosed(ctx, 42)
	if len(closer.Snapshot()) != 1 || len(tr.SentSnapshot()) != 2 {
		t.Fatalf("echoed NotificationClosed(42) caused extra work: closed=%v sent=%d", closer.Snapshot(), len(tr.SentSnapshot()))
	}

	// 2. ReplacesID removes superseded desktop notification ID without leaving stale entry
	d.handleDesktopNotificationAt(ctx, dbusmonitor.DesktopNotification{ID: 10, AppName: "A"}, now)
	d.handleDesktopNotificationAt(ctx, dbusmonitor.DesktopNotification{ID: 11, ReplacesID: 10, AppName: "A"}, now)
	if d.queue.Len() != 1 {
		t.Fatalf("expected ReplacesID to supersede old entry, len=%d", d.queue.Len())
	}

	// 3. IPC ActionClear and ActionClearAll trigger CloseNotification
	d.handleIPCAt(ctx, notify.Request{Action: notify.ActionClear, Key: "dbus:11"}, now)
	if closed := closer.Snapshot(); len(closed) != 2 || closed[1] != 11 {
		t.Fatalf("expected CloseNotification(11) on IPC clear, got %v", closed)
	}
	d.handleDesktopNotificationAt(ctx, dbusmonitor.DesktopNotification{ID: 12, AppName: "B"}, now)
	d.handleDesktopNotificationAt(ctx, dbusmonitor.DesktopNotification{ID: 13, AppName: "C"}, now)
	d.handleIPCAt(ctx, notify.Request{Action: notify.ActionClearAll}, now)
	if closed := closer.Snapshot(); len(closed) != 4 || closed[2] != 13 || closed[3] != 12 {
		t.Fatalf("expected CloseNotification(13, 12) on IPC clear-all, got %v", closed)
	}

	// 4. Multiple D-Bus notifications -> BUTTON_LONG closes all IDs
	d.handleDesktopNotificationAt(ctx, dbusmonitor.DesktopNotification{ID: 20, AppName: "D"}, now)
	d.handleDesktopNotificationAt(ctx, dbusmonitor.DesktopNotification{ID: 21, AppName: "E"}, now)
	d.handleDeviceEventAt(ctx, protocol.Event{Type: protocol.EventButtonLong}, now)
	closed := closer.Snapshot()
	if len(closed) != 6 || closed[4] != 21 || closed[5] != 20 {
		t.Fatalf("expected CloseNotification for 21 and 20 on long press, got %v", closed)
	}

	// 5. NotificationClosed signal from desktop removes lamp notification without re-calling CloseNotification
	d.handleDesktopNotificationAt(ctx, dbusmonitor.DesktopNotification{ID: 55, AppName: "Mail"}, now)
	beforeClosed := len(closer.Snapshot())
	d.handleDesktopClosed(ctx, 55)
	if d.queue.Len() != 0 {
		t.Fatalf("expected queue empty after desktop NotificationClosed, len=%d", d.queue.Len())
	}
	if len(closer.Snapshot()) != beforeClosed {
		t.Fatalf("NotificationClosed must not re-trigger CloseNotification")
	}
	sent = tr.SentSnapshot()
	if sent[len(sent)-1].Opcode != protocol.OpcodeClear {
		t.Fatalf("expected CLEAR after desktop NotificationClosed, got %+v", sent)
	}

	// 4. sync_close = false disables CloseNotification on button ack
	const noSyncCfg = `
[device]
name = "Atom"

[dbus]
enabled = true
sync_close = false

[[rules]]
name = "desktop-default"
source = "dbus"
color = "#2979FF"
pattern = "solid"
icon = "dot"
priority = 20
ttl_sec = 0
`
	dNoSync, _, _ := newTestDaemon(t, noSyncCfg, now)
	closerNoSync := &mockDesktopCloser{}
	dNoSync.desktopCloser = closerNoSync
	dNoSync.handleDesktopNotificationAt(ctx, dbusmonitor.DesktopNotification{ID: 77, AppName: "Mail"}, now)
	dNoSync.handleDeviceEventAt(ctx, protocol.Event{Type: protocol.EventButtonShort}, now)
	if len(closerNoSync.Snapshot()) != 0 {
		t.Fatalf("expected no CloseNotification when sync_close = false, got %v", closerNoSync.Snapshot())
	}
}

func TestDaemonStateAsyncCloserWorker(t *testing.T) {
	const cfgText = `
[device]
name = "Atom"

[dbus]
enabled = true
sync_close = true

[[rules]]
name = "desktop-default"
source = "dbus"
color = "#2979FF"
pattern = "solid"
icon = "dot"
priority = 20
ttl_sec = 0
`
	now := time.Date(2026, 12, 10, 22, 50, 0, 0, time.UTC)
	d, _, _ := newTestDaemon(t, cfgText, now)
	d.syncInline = false
	d.syncTrigger = make(chan struct{}, 1)
	d.closeQueue = make(chan uint32, 16)
	d.nowFn = time.Now

	closer := &mockDesktopCloser{}
	d.desktopCloser = closer

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		d.runSender(ctx)
	}()
	go func() {
		defer wg.Done()
		d.runCloser(ctx)
	}()

	d.handleDesktopNotification(ctx, dbusmonitor.DesktopNotification{ID: 77, AppName: "Slack", Urgency: "normal"})
	d.handleDeviceEvent(ctx, protocol.Event{Type: protocol.EventButtonShort})

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if snap := closer.Snapshot(); len(snap) == 1 && snap[0] == 77 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	wg.Wait()

	if snap := closer.Snapshot(); len(snap) != 1 || snap[0] != 77 {
		t.Fatalf("expected async runCloser to call CloseNotification(77), got %v", snap)
	}
}

func TestDaemonStateLampTimeoutKeepsDesktopToastClose(t *testing.T) {
	const cfgText = `
[device]
name = "Atom"
brightness = 96
lamp_timeout_sec = 20

[dbus]
enabled = true
sync_close = true

[[rules]]
name = "desktop-default"
source = "dbus"
color = "#2979FF"
pattern = "box_pulse"
icon = "full"
priority = 20
ttl_sec = 0
`
	t0 := time.Date(2026, 12, 11, 23, 15, 0, 0, time.UTC)
	d, tr, clock := newTestDaemon(t, cfgText, t0)
	closer := &mockDesktopCloser{}
	d.desktopCloser = closer
	ctx := context.Background()

	// 1. Receive desktop notification ID=88 -> sends active SET_STATE
	d.handleDesktopNotificationAt(ctx, dbusmonitor.DesktopNotification{ID: 88, AppName: "Slack", Urgency: "normal"}, *clock)
	sent := tr.SentSnapshot()
	if len(sent) != 1 || sent[0].Opcode != protocol.OpcodeSetState || sent[0].Pattern != protocol.PatternBoxPulse {
		t.Fatalf("expected active SET_STATE on initial notification, sent=%+v", sent)
	}

	// 2. At 20s, handleTick sends SET_STATE(PATTERN_OFF) once and preserves queue item
	*clock = t0.Add(20 * time.Second)
	d.handleTick(ctx, *clock)
	sent = tr.SentSnapshot()
	if len(sent) != 2 || sent[1].Opcode != protocol.OpcodeSetState || sent[1].Pattern != protocol.PatternOff {
		t.Fatalf("expected SET_STATE(PatternOff) at 20s timeout, sent=%+v", sent)
	}
	if d.queue.Len() != 1 {
		t.Fatalf("expected queue to keep unread item after lamp timeout, len=%d", d.queue.Len())
	}

	// Subsequent tick must not re-send duplicate PatternOff frame
	*clock = t0.Add(21 * time.Second)
	d.handleTick(ctx, *clock)
	if len(tr.SentSnapshot()) != 2 {
		t.Fatalf("expected duplicate PatternOff frame suppressed, got sent=%d", len(tr.SentSnapshot()))
	}

	// 3. Button short press after lamp timeout still closes desktop notification 88 and sends CLEAR
	d.handleDeviceEventAt(ctx, protocol.Event{Type: protocol.EventButtonShort}, *clock)
	if closed := closer.Snapshot(); len(closed) != 1 || closed[0] != 88 {
		t.Fatalf("expected CloseNotification(88) on button short after timeout, got %v", closed)
	}
	sent = tr.SentSnapshot()
	if d.queue.Len() != 0 || len(sent) != 3 || sent[2].Opcode != protocol.OpcodeClear {
		t.Fatalf("expected CLEAR after button short, len=%d sent=%+v", d.queue.Len(), sent)
	}

	// 4. Multiple notifications timed out -> button long press closes all desktop notifications and sends CLEAR
	*clock = t0.Add(30 * time.Second)
	d.handleDesktopNotificationAt(ctx, dbusmonitor.DesktopNotification{ID: 91, AppName: "A"}, *clock)
	d.handleDesktopNotificationAt(ctx, dbusmonitor.DesktopNotification{ID: 92, AppName: "B"}, *clock)
	*clock = t0.Add(50 * time.Second)
	d.handleTick(ctx, *clock)
	d.handleDeviceEventAt(ctx, protocol.Event{Type: protocol.EventButtonLong}, *clock)
	closed := closer.Snapshot()
	if len(closed) != 3 || closed[1] != 92 || closed[2] != 91 {
		t.Fatalf("expected CloseNotification(92, 91) on button long after timeout, got %v", closed)
	}
	sent = tr.SentSnapshot()
	if d.queue.Len() != 0 || sent[len(sent)-1].Opcode != protocol.OpcodeClear {
		t.Fatalf("expected CLEAR after button long, len=%d sent=%+v", d.queue.Len(), sent)
	}
}
