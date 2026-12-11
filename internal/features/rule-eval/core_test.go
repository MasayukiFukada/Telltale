package ruleeval

import (
	"testing"
	"time"

	"telltale/internal/shared/protocol"
)

func TestEvaluateRuleIgnoreAppsAndFirstMatch(t *testing.T) {
	cfg, err := ParseConfig([]byte(`
[dbus]
enabled = true
ignore_apps = ["Spotify"]

[[rules]]
name = "first"
source = "dbus"
app_regex = "(?i)slack"
color = "#00B8D4"
pattern = "blink_slow"
icon = "mail"
priority = 60
ttl_sec = 0

[[rules]]
name = "second"
source = "dbus"
color = "#2979FF"
pattern = "solid"
icon = "dot"
priority = 20
ttl_sec = 15
`))
	if err != nil {
		t.Fatalf("ParseConfig error: %v", err)
	}

	if _, ok := EvaluateRule(cfg, NotificationEvent{Source: "dbus", AppName: "Spotify"}); ok {
		t.Fatalf("expected Spotify to be ignored")
	}

	rule, ok := EvaluateRule(cfg, NotificationEvent{Source: "dbus", AppName: "Slack"})
	if !ok || rule.Name != "first" {
		t.Fatalf("expected first-match 'first', got (%q, %v)", rule.Name, ok)
	}

	if _, ok := EvaluateRule(cfg, NotificationEvent{Source: "cli", Event: "unmatched"}); ok {
		t.Fatalf("expected unmatched CLI event to return false")
	}
}

func TestIsQuietHoursOvernightAndSameDay(t *testing.T) {
	overnight := QuietHoursConfig{Enabled: true, Start: "23:00", End: "07:00", Mode: "dim", Brightness: 10}
	sameDay := QuietHoursConfig{Enabled: true, Start: "13:00", End: "14:00", Mode: "dim", Brightness: 10}
	disabled := QuietHoursConfig{Enabled: false, Start: "23:00", End: "07:00"}

	at := func(h, m int) time.Time {
		return time.Date(2026, 12, 9, h, m, 0, 0, time.UTC)
	}

	overnightCases := []struct {
		h, m int
		want bool
	}{
		{22, 59, false},
		{23, 0, true},
		{0, 0, true},
		{6, 59, true},
		{7, 0, false},
	}
	for _, tc := range overnightCases {
		if got := IsQuietHours(overnight, at(tc.h, tc.m)); got != tc.want {
			t.Fatalf("overnight %02d:%02d = %v, want %v", tc.h, tc.m, got, tc.want)
		}
	}

	if IsQuietHours(sameDay, at(12, 59)) || !IsQuietHours(sameDay, at(13, 0)) || !IsQuietHours(sameDay, at(13, 59)) || IsQuietHours(sameDay, at(14, 0)) {
		t.Fatalf("same-day quiet hours boundary mismatch")
	}

	if IsQuietHours(disabled, at(0, 0)) {
		t.Fatalf("disabled quiet hours must return false")
	}
}

func TestQueuePriorityOrderDedupTTLAndAck(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	q := NewQueue()

	// Priority ordering and tie-breaking by newer UpdatedAt / Order
	q.Enqueue(ActiveNotification{Key: "low", RuleName: "low", Priority: 20, UpdatedAt: base})
	q.Enqueue(ActiveNotification{Key: "mid1", RuleName: "mid1", Priority: 60, UpdatedAt: base})
	q.Enqueue(ActiveNotification{Key: "mid2", RuleName: "mid2", Priority: 60, UpdatedAt: base})
	q.Enqueue(ActiveNotification{Key: "high", RuleName: "high", Priority: 90, TTLSec: 10, UpdatedAt: base})

	if q.Len() != 4 {
		t.Fatalf("len = %d, want 4", q.Len())
	}

	top, ok := q.Top()
	if !ok || top.Key != "high" {
		t.Fatalf("top = %+v (ok=%v), want key 'high'", top, ok)
	}

	// Update existing key without duplicating
	q.Enqueue(ActiveNotification{Key: "low", RuleName: "low-updated", Priority: 95, UpdatedAt: base.Add(time.Second)})
	if q.Len() != 4 {
		t.Fatalf("len after key update = %d, want 4", q.Len())
	}
	top, _ = q.Top()
	if top.Key != "low" || top.RuleName != "low-updated" {
		t.Fatalf("expected updated 'low' at top, got %+v", top)
	}

	// AckTop removes highest priority and reveals next
	acked, ok := q.AckTop()
	if !ok || acked.Key != "low" {
		t.Fatalf("AckTop = %+v, want 'low'", acked)
	}

	// TTL boundary: 1ns before expiration stays, at exact expiration purged
	if q.PurgeExpired(base.Add(10*time.Second - time.Nanosecond)) {
		t.Fatalf("expected nothing expired 1ns before TTL")
	}
	if !q.PurgeExpired(base.Add(10 * time.Second)) {
		t.Fatalf("expected 'high' to expire at exact TTL")
	}

	// Next top should be mid2 (same priority 60 as mid1, added later)
	top, ok = q.Top()
	if !ok || top.Key != "mid2" {
		t.Fatalf("expected 'mid2' after 'high' expired, got %+v", top)
	}

	if !q.ClearByKey("mid2") || q.ClearByKey("nonexistent") {
		t.Fatalf("ClearByKey behavior mismatch")
	}
	if !q.ClearAll() || q.ClearAll() || q.Len() != 0 {
		t.Fatalf("ClearAll behavior mismatch")
	}

	// DesktopID tracking and clearing
	q.Enqueue(ActiveNotification{Key: "cli", Priority: 10, UpdatedAt: base})
	q.Enqueue(ActiveNotification{Key: "dbus:42", DesktopID: 42, Priority: 20, UpdatedAt: base})
	q.Enqueue(ActiveNotification{Key: "dbus:99", DesktopID: 99, Priority: 30, UpdatedAt: base})
	ids := q.DesktopIDs()
	if len(ids) != 2 || ids[0] != 99 || ids[1] != 42 {
		t.Fatalf("DesktopIDs = %v, want [99 42]", ids)
	}
	if q.ClearByDesktopID(0) || q.ClearByDesktopID(777) {
		t.Fatalf("expected ClearByDesktopID(0/777) to return false")
	}
	if !q.ClearByDesktopID(42) || q.Len() != 2 {
		t.Fatalf("expected ClearByDesktopID(42) to remove one item")
	}
	popped, ok := q.PopByKey("dbus:99")
	if !ok || popped.DesktopID != 99 {
		t.Fatalf("PopByKey returned (%+v, %v)", popped, ok)
	}
}

func TestResolveRenderCommandWithQuietHours(t *testing.T) {
	cfg, err := ParseConfig([]byte(`
[device]
name = "Atom"
brightness = 250
lamp_timeout_sec = 0

[quiet_hours]
enabled = true
start = "23:00"
end = "07:00"
mode = "dim"
brightness = 12
`))
	if err != nil {
		t.Fatalf("ParseConfig error: %v", err)
	}

	q := NewQueue()
	dayTime := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	nightTime := time.Date(2026, 12, 9, 23, 30, 0, 0, time.UTC)

	// Empty queue yields CLEAR
	cmd := ResolveRenderCommand(cfg, q, dayTime, 1)
	if cmd.Opcode != protocol.OpcodeClear || cmd.Seq != 1 {
		t.Fatalf("expected CLEAR on empty queue, got %+v", cmd)
	}

	q.Enqueue(ActiveNotification{
		Key:       "n1",
		Urgency:   "normal",
		R:         0xFF,
		G:         0xB8,
		B:         0x00,
		Pattern:   protocol.PatternPulse,
		Icon:      protocol.IconQuestion,
		Priority:  50,
		TTLSec:    0,
		UpdatedAt: dayTime,
	})

	// Day time: device brightness 250 is clamped to 204
	cmdDay := ResolveRenderCommand(cfg, q, dayTime, 2)
	if cmdDay.Opcode != protocol.OpcodeSetState || cmdDay.Brightness != 204 {
		t.Fatalf("day command mismatch: %+v", cmdDay)
	}

	// Night dim mode: brightness 12
	cmdNightDim := ResolveRenderCommand(cfg, q, nightTime, 3)
	if cmdNightDim.Opcode != protocol.OpcodeSetState || cmdNightDim.Brightness != 12 {
		t.Fatalf("night dim command mismatch: %+v", cmdNightDim)
	}

	// Night mute mode: normal notification suppressed -> CLEAR; critical passes through
	cfg.QuietHours.Mode = "mute"
	cmdMuted := ResolveRenderCommand(cfg, q, nightTime, 4)
	if cmdMuted.Opcode != protocol.OpcodeClear {
		t.Fatalf("expected CLEAR in mute mode for normal notification, got %+v", cmdMuted)
	}

	q.Enqueue(ActiveNotification{
		Key:       "crit",
		Urgency:   "critical",
		R:         0xFF,
		G:         0x00,
		B:         0x00,
		Pattern:   protocol.PatternBlinkFast,
		Icon:      protocol.IconAlert,
		Priority:  40, // lower than n1, but critical bypasses mute
		UpdatedAt: nightTime,
	})
	cmdCrit := ResolveRenderCommand(cfg, q, nightTime, 5)
	if cmdCrit.Opcode != protocol.OpcodeSetState || cmdCrit.Icon != protocol.IconAlert {
		t.Fatalf("expected critical notification to bypass mute, got %+v", cmdCrit)
	}

	// AckVisible during mute removes the displayed critical notification, leaving hidden normal n1
	acked, ok := AckVisible(cfg, q, nightTime)
	if !ok || acked.Key != "crit" || q.Len() != 1 {
		t.Fatalf("AckVisible = (%+v, %v), len=%d", acked, ok, q.Len())
	}
	if cmdAfter := ResolveRenderCommand(cfg, q, nightTime, 6); cmdAfter.Opcode != protocol.OpcodeClear {
		t.Fatalf("expected CLEAR after critical acked in mute mode, got %+v", cmdAfter)
	}
}

func TestResolveRenderCommandLampTimeout(t *testing.T) {
	cfgDefault, err := ParseConfig([]byte("[device]\nname = \"Atom\"\n"))
	if err != nil {
		t.Fatalf("ParseConfig default failed: %v", err)
	}

	q := NewQueue()
	t0 := time.Date(2026, 12, 11, 23, 0, 0, 0, time.UTC)
	q.Enqueue(ActiveNotification{
		Key:       "n1",
		DesktopID: 101,
		Urgency:   "normal",
		R:         0xFF,
		G:         0xB8,
		B:         0x00,
		Pattern:   protocol.PatternBoxPulse,
		Icon:      protocol.IconFull,
		Priority:  50,
		TTLSec:    0,
		UpdatedAt: t0,
	})

	cmdBefore := ResolveRenderCommand(cfgDefault, q, t0.Add(20*time.Second-time.Millisecond), 1)
	if cmdBefore.Opcode != protocol.OpcodeSetState || cmdBefore.Pattern != protocol.PatternBoxPulse {
		t.Fatalf("expected active pattern before 20s timeout, got %+v", cmdBefore)
	}

	cmdAt := ResolveRenderCommand(cfgDefault, q, t0.Add(20*time.Second), 2)
	if cmdAt.Opcode != protocol.OpcodeSetState || cmdAt.Pattern != protocol.PatternOff || cmdAt.TTLSec != 0 {
		t.Fatalf("expected SET_STATE(PatternOff) at 20s timeout, got %+v", cmdAt)
	}
	if q.Len() != 1 {
		t.Fatalf("expected unread queue item preserved after lamp timeout, len=%d", q.Len())
	}

	acked, ok := AckVisible(cfgDefault, q, t0.Add(25*time.Second))
	if !ok || acked.Key != "n1" || acked.DesktopID != 101 || q.Len() != 0 {
		t.Fatalf("expected AckVisible to succeed after lamp timeout, got (%+v, %v), len=%d", acked, ok, q.Len())
	}

	cfgInfinite, err := ParseConfig([]byte("[device]\nname = \"Atom\"\nlamp_timeout_sec = 0\n"))
	if err != nil {
		t.Fatalf("ParseConfig infinite failed: %v", err)
	}
	q.Enqueue(ActiveNotification{
		Key:       "n2",
		Urgency:   "normal",
		R:         0x00,
		G:         0xE6,
		B:         0x76,
		Pattern:   protocol.PatternRipple,
		Icon:      protocol.IconFull,
		Priority:  50,
		UpdatedAt: t0,
	})
	cmdInfinite := ResolveRenderCommand(cfgInfinite, q, t0.Add(2*time.Hour), 3)
	if cmdInfinite.Opcode != protocol.OpcodeSetState || cmdInfinite.Pattern != protocol.PatternRipple {
		t.Fatalf("expected lamp_timeout_sec=0 to stay lit indefinitely, got %+v", cmdInfinite)
	}
}
