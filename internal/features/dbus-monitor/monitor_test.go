package dbusmonitor

import (
	"context"
	"strings"
	"testing"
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
			if n.AppName != "Slack" || n.Summary != "New message" || n.Urgency != tc.wantUrgency {
				t.Fatalf("got %+v, want urgency %q", n, tc.wantUrgency)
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
