package dbusmonitor

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

func TestMonitorRunRejectsNilHandler(t *testing.T) {
	m := NewMonitor(nil)
	if err := m.Run(context.Background()); err == nil {
		t.Fatalf("expected error when handler is nil")
	}
}

func TestParseNotifyCallValidAndUrgencies(t *testing.T) {
	makeBody := func(app, summary string, hints map[string]dbus.Variant) []any {
		return []any{
			app,                // 0: app_name
			uint32(1),          // 1: replaces_id
			"icon",             // 2: app_icon
			summary,            // 3: summary
			"ignored secret",   // 4: body (must not be returned)
			[]string{},         // 5: actions
			hints,              // 6: hints
			int32(5000),        // 7: expire_timeout
		}
	}

	cases := []struct {
		name        string
		hints       map[string]dbus.Variant
		wantUrgency string
	}{
		{"nil_hints", nil, "normal"},
		{"empty_hints", map[string]dbus.Variant{}, "normal"},
		{"byte_low", map[string]dbus.Variant{"urgency": dbus.MakeVariant(byte(0))}, "low"},
		{"byte_normal", map[string]dbus.Variant{"urgency": dbus.MakeVariant(byte(1))}, "normal"},
		{"byte_critical", map[string]dbus.Variant{"urgency": dbus.MakeVariant(byte(2))}, "critical"},
		{"uint32_critical", map[string]dbus.Variant{"urgency": dbus.MakeVariant(uint32(2))}, "critical"},
		{"int32_low", map[string]dbus.Variant{"urgency": dbus.MakeVariant(int32(0))}, "low"},
		{"unknown_urgency_falls_back", map[string]dbus.Variant{"urgency": dbus.MakeVariant(byte(9))}, "normal"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n, ok := ParseNotifyCall(makeBody("Slack", "New message", tc.hints))
			if !ok {
				t.Fatalf("expected ok=true")
			}
			if n.AppName != "Slack" || n.Summary != "New message" || n.Urgency != tc.wantUrgency || n.ReplacesID != 1 {
				t.Fatalf("got %+v, want urgency %q replacesID=1", n, tc.wantUrgency)
			}
		})
	}
}

func TestParseNotifyCallInvalidInputs(t *testing.T) {
	cases := []struct {
		name string
		body []any
	}{
		{"too_short", []any{"Slack", uint32(1), "", "hi"}},
		{"app_not_string", []any{123, uint32(1), "", "hi", "", []string{}, map[string]dbus.Variant{}}},
		{"summary_not_string", []any{"Slack", uint32(1), "", 456, "", []string{}, map[string]dbus.Variant{}}},
		{"empty_app_name", []any{"   ", uint32(1), "", "hi", "", []string{}, map[string]dbus.Variant{}}},
		{"control_only_app_name", []any{"\x00\n\t", uint32(1), "", "hi", "", []string{}, map[string]dbus.Variant{}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := ParseNotifyCall(tc.body); ok {
				t.Fatalf("expected ok=false for %s", tc.name)
			}
		})
	}
}

func TestParseNotifyCallSanitizeAndUTF8Truncation(t *testing.T) {
	// 3-byte Japanese rune repeated beyond MaxSummaryLen (512 bytes -> max 510 bytes aligned on rune boundary)
	longSummary := strings.Repeat("あ", 200)
	longApp := strings.Repeat("A", 150)
	invalidApp := "App\xff\xfe\x00\nName"

	n, ok := ParseNotifyCall([]any{
		invalidApp,
		uint32(0),
		"",
		longSummary,
		"",
		[]string{},
		map[string]dbus.Variant{},
	})
	if !ok {
		t.Fatalf("expected ok=true")
	}
	if !utf8.ValidString(n.AppName) || n.AppName != "AppName" {
		t.Fatalf("sanitized AppName = %q", n.AppName)
	}
	if !utf8.ValidString(n.Summary) {
		t.Fatalf("truncated Summary is not valid UTF-8")
	}
	if len(n.Summary) > MaxSummaryLen || len(n.Summary) != 510 {
		t.Fatalf("truncated Summary byte len = %d, want 510", len(n.Summary))
	}

	n2, ok := ParseNotifyCall([]any{
		longApp,
		uint32(0),
		"",
		"sum\x00\r\nmar\ty",
		"",
		[]string{},
		map[string]dbus.Variant{},
	})
	if !ok {
		t.Fatalf("expected ok=true")
	}
	if len(n2.AppName) != MaxAppNameLen {
		t.Fatalf("AppName len = %d, want %d", len(n2.AppName), MaxAppNameLen)
	}
	if n2.Summary != "summary" {
		t.Fatalf("sanitized Summary = %q, want %q", n2.Summary, "summary")
	}
}

func TestCorrelatorMatchExpirationAndCapacity(t *testing.T) {
	c := NewCorrelator()
	t0 := time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC)

	// Empty sender or zero serial must not be tracked
	c.TrackCall("", 10, DesktopNotification{AppName: "NoSender"}, t0)
	c.TrackCall(":1.10", 0, DesktopNotification{AppName: "ZeroSerial"}, t0)
	if c.Len() != 0 {
		t.Fatalf("expected empty correlator after invalid TrackCall, got %d", c.Len())
	}

	c.TrackCall(":1.10", 7, DesktopNotification{AppName: "Slack", Summary: "Ping", Urgency: "normal"}, t0)

	// Wrong destination or wrong serial must not match
	if _, ok := c.MatchReturn(":1.99", 7, []any{uint32(42)}, t0.Add(time.Second)); ok {
		t.Fatalf("expected destination mismatch to return false")
	}
	if _, ok := c.MatchReturn(":1.10", 8, []any{uint32(42)}, t0.Add(time.Second)); ok {
		t.Fatalf("expected serial mismatch to return false")
	}
	// Invalid return body or id=0 must not match
	if _, ok := c.MatchReturn(":1.10", 7, []any{"42"}, t0.Add(time.Second)); ok {
		t.Fatalf("expected non-uint32 body to return false")
	}
	if _, ok := c.MatchReturn(":1.10", 7, []any{uint32(0)}, t0.Add(time.Second)); ok {
		t.Fatalf("expected id=0 to return false")
	}

	// Valid return at exact pendingTTL boundary matches once and consumes pending entry
	matched, ok := c.MatchReturn(":1.10", 7, []any{uint32(42)}, t0.Add(pendingTTL))
	if !ok || matched.ID != 42 || matched.AppName != "Slack" {
		t.Fatalf("unexpected matched notification at exact TTL: (%+v, %v)", matched, ok)
	}
	if _, ok := c.MatchReturn(":1.10", 7, []any{uint32(42)}, t0.Add(time.Second)); ok {
		t.Fatalf("expected matched entry to be consumed")
	}

	// TTL expiration (pendingTTL + 1ms)
	c.TrackCall(":1.20", 1, DesktopNotification{AppName: "Mail"}, t0)
	if _, ok := c.MatchReturn(":1.20", 1, []any{uint32(55)}, t0.Add(pendingTTL+time.Millisecond)); ok {
		t.Fatalf("expected expired pending call not to match")
	}

	// Capacity bound (maxPending = 128) evicts oldest timestamps and preserves newest
	for i := 1; i <= maxPending+10; i++ {
		c.TrackCall(":1.30", uint32(i), DesktopNotification{AppName: fmt.Sprintf("App%d", i)}, t0.Add(time.Duration(i)*time.Millisecond))
	}
	if c.Len() != maxPending {
		t.Fatalf("correlator len = %d, want %d", c.Len(), maxPending)
	}
	evictedTime := t0.Add(time.Duration(maxPending+10) * time.Millisecond)
	if _, ok := c.MatchReturn(":1.30", 1, []any{uint32(101)}, evictedTime); ok {
		t.Fatalf("expected oldest serial=1 to be evicted")
	}
	if got, ok := c.MatchReturn(":1.30", uint32(maxPending+10), []any{uint32(202)}, evictedTime); !ok || got.ID != 202 {
		t.Fatalf("expected newest serial=%d to remain, got (%+v, %v)", maxPending+10, got, ok)
	}
}

func TestMonitorHandleMessageFlow(t *testing.T) {
	var notified []DesktopNotification
	var closedIDs []uint32

	m := NewMonitorWithClose(
		func(_ context.Context, n DesktopNotification) {
			notified = append(notified, n)
		},
		func(_ context.Context, id uint32) {
			closedIDs = append(closedIDs, id)
		},
	)

	ctx := context.Background()
	callMsg := &dbus.Message{
		Type: dbus.TypeMethodCall,
		Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldPath:      dbus.MakeVariant(dbus.ObjectPath("/org/freedesktop/Notifications")),
			dbus.FieldInterface: dbus.MakeVariant("org.freedesktop.Notifications"),
			dbus.FieldMember:    dbus.MakeVariant("Notify"),
			dbus.FieldSender:    dbus.MakeVariant(":1.42"),
		},
		Body: []any{"Slack", uint32(0), "", "Hello", "body", []string{}, map[string]dbus.Variant{"urgency": dbus.MakeVariant(byte(2))}, int32(0)},
	}
	callMsg.Headers[dbus.FieldSignature] = dbus.MakeVariant(dbus.SignatureOf(callMsg.Body...))
	var wire bytes.Buffer
	if err := callMsg.EncodeTo(&wire, binary.LittleEndian); err != nil {
		t.Fatalf("EncodeTo error: %v", err)
	}
	rawWire := wire.Bytes()
	binary.LittleEndian.PutUint32(rawWire[8:12], 15)
	decodedCall, err := dbus.DecodeMessage(bytes.NewReader(rawWire))
	if err != nil {
		t.Fatalf("DecodeMessage error: %v", err)
	}
	m.handleMessage(ctx, decodedCall)

	replyMsg := &dbus.Message{
		Type: dbus.TypeMethodReply,
		Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldDestination: dbus.MakeVariant(":1.42"),
			dbus.FieldReplySerial: dbus.MakeVariant(uint32(15)),
		},
		Body: []any{uint32(99)},
	}
	m.handleMessage(ctx, replyMsg)
	if len(notified) != 1 || notified[0].ID != 99 || notified[0].Urgency != "critical" {
		t.Fatalf("expected notified ID=99 critical via handleMessage, got %+v", notified)
	}

	// Test direct TypeSignal handling and nil onClosed safety
	sigMsg := &dbus.Message{
		Type: dbus.TypeSignal,
		Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldInterface: dbus.MakeVariant("org.freedesktop.Notifications"),
			dbus.FieldMember:    dbus.MakeVariant("NotificationClosed"),
		},
		Body: []any{uint32(88), uint32(2)},
	}
	m.handleMessage(ctx, sigMsg)
	if len(closedIDs) != 1 || closedIDs[0] != 88 {
		t.Fatalf("expected closedIDs=[88], got %v", closedIDs)
	}

	// nil onClosed must not panic on NotificationClosed signal
	mNoClose := NewMonitor(func(_ context.Context, _ DesktopNotification) {})
	mNoClose.handleMessage(ctx, sigMsg)
}

func TestParseNotificationClosed(t *testing.T) {
	id, reason, ok := ParseNotificationClosed([]any{uint32(42), uint32(2)})
	if !ok || id != 42 || reason != 2 {
		t.Fatalf("got (%d, %d, %v), want (42, 2, true)", id, reason, ok)
	}

	invalid := [][]any{
		{uint32(42)},
		{uint32(0), uint32(2)},
		{"42", uint32(2)},
		{uint32(42), "2"},
	}
	for i, body := range invalid {
		if _, _, ok := ParseNotificationClosed(body); ok {
			t.Fatalf("case %d: expected ok=false", i)
		}
	}
}

func TestSessionCloserIgnoresZeroID(t *testing.T) {
	closer := NewSessionCloser()
	defer closer.Close()
	if err := closer.CloseNotification(context.Background(), 0); err != nil {
		t.Fatalf("expected nil for id=0, got %v", err)
	}
}
