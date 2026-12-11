package ruleeval

import (
	"os"
	"path/filepath"
	"testing"

	"telltale/internal/shared/protocol"
)

func TestLoadExampleConfig(t *testing.T) {
	path := filepath.Join("..", "..", "..", "config.example.toml")
	cfg, err := LoadConfigFile(path)
	if err != nil {
		t.Fatalf("LoadConfigFile(%q) error: %v", path, err)
	}

	if cfg.Device.Name != "Telltale-Atom" {
		t.Fatalf("device.name = %q, want Telltale-Atom", cfg.Device.Name)
	}
	if cfg.Device.Brightness != 96 {
		t.Fatalf("device.brightness = %d, want 96", cfg.Device.Brightness)
	}
	if cfg.Device.LampTimeoutSec != 20 {
		t.Fatalf("device.lamp_timeout_sec = %d, want 20", cfg.Device.LampTimeoutSec)
	}
	if !cfg.BLE.RequireBonding {
		t.Fatalf("ble.require_bonding = false, want true")
	}
	if len(cfg.CompiledRules) != 6 {
		t.Fatalf("compiled rules count = %d, want 6", len(cfg.CompiledRules))
	}

	cases := []struct {
		name     string
		ev       NotificationEvent
		wantRule string
		wantPat  protocol.Pattern
		wantIcon protocol.Icon
	}{
		{
			name:     "ai_waiting",
			ev:       NotificationEvent{Source: "cli", Event: "ai.waiting"},
			wantRule: "ai-waiting",
			wantPat:  protocol.PatternPulse,
			wantIcon: protocol.IconQuestion,
		},
		{
			name:     "ai_error",
			ev:       NotificationEvent{Source: "cli", Event: "ai.error"},
			wantRule: "ai-error",
			wantPat:  protocol.PatternBlinkFast,
			wantIcon: protocol.IconCross,
		},
		{
			name:     "ai_done",
			ev:       NotificationEvent{Source: "cli", Event: "ai.done"},
			wantRule: "ai-done",
			wantPat:  protocol.PatternSolid,
			wantIcon: protocol.IconCheck,
		},
		{
			name:     "chat_slack",
			ev:       NotificationEvent{Source: "dbus", AppName: "Slack", Urgency: "normal"},
			wantRule: "chat-apps",
			wantPat:  protocol.PatternBlinkSlow,
			wantIcon: protocol.IconMail,
		},
		{
			name:     "desktop_critical",
			ev:       NotificationEvent{Source: "dbus", AppName: "Firefox", Urgency: "critical"},
			wantRule: "desktop-critical",
			wantPat:  protocol.PatternBlinkFast,
			wantIcon: protocol.IconAlert,
		},
		{
			name:     "desktop_default",
			ev:       NotificationEvent{Source: "dbus", AppName: "NotifyTest", Urgency: "normal"},
			wantRule: "desktop-default",
			wantPat:  protocol.PatternSolid,
			wantIcon: protocol.IconDot,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rule, ok := EvaluateRule(cfg, tc.ev)
			if !ok {
				t.Fatalf("expected rule match for %+v", tc.ev)
			}
			if rule.Name != tc.wantRule {
				t.Fatalf("rule = %q, want %q", rule.Name, tc.wantRule)
			}
			if rule.ParsedPattern != tc.wantPat || rule.ParsedIcon != tc.wantIcon {
				t.Fatalf("got (%v, %v), want (%v, %v)", rule.ParsedPattern, rule.ParsedIcon, tc.wantPat, tc.wantIcon)
			}
		})
	}
}

func TestParseConfigDefaultsAndValidation(t *testing.T) {
	// Minimal valid config relies on defaults
	minimal := []byte(`
[device]
name = "Atom-1"
`)
	cfg, err := ParseConfig(minimal)
	if err != nil {
		t.Fatalf("ParseConfig minimal failed: %v", err)
	}
	if cfg.Device.Transport != "ble" || cfg.Device.Brightness != 96 || cfg.Device.LampTimeoutSec != 20 || !cfg.BLE.RequireBonding || !cfg.DBus.SyncClose {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	lampZero, err := ParseConfig([]byte("[device]\nname = \"Atom\"\nlamp_timeout_sec = 0\n"))
	if err != nil {
		t.Fatalf("ParseConfig lamp_timeout_sec=0 failed: %v", err)
	}
	if lampZero.Device.LampTimeoutSec != 0 {
		t.Fatalf("expected device.lamp_timeout_sec = 0 when explicitly configured, got %d", lampZero.Device.LampTimeoutSec)
	}

	syncFalse, err := ParseConfig([]byte("[device]\nname = \"Atom\"\n[dbus]\nsync_close = false\n"))
	if err != nil {
		t.Fatalf("ParseConfig sync_close=false failed: %v", err)
	}
	if syncFalse.DBus.SyncClose {
		t.Fatalf("expected dbus.sync_close = false when explicitly configured")
	}

	omitSyncClose, err := ParseConfig([]byte("[device]\nname = \"Atom\"\n[dbus]\nenabled = true\nignore_apps = [\"Spotify\"]\n"))
	if err != nil {
		t.Fatalf("ParseConfig omit sync_close failed: %v", err)
	}
	if !omitSyncClose.DBus.SyncClose {
		t.Fatalf("expected dbus.sync_close = true when omitted in existing [dbus] section")
	}

	invalidCases := []struct {
		name string
		toml string
	}{
		{
			name: "invalid_toml",
			toml: `[device`,
		},
		{
			name: "missing_name_and_mac",
			toml: "[device]\nname = \"\"\nmac = \"\"\n",
		},
		{
			name: "invalid_mac",
			toml: "[device]\nmac = \"11:22:33\"\n",
		},
		{
			name: "invalid_transport",
			toml: "[device]\ntransport = \"wifi\"\n",
		},
		{
			name: "brightness_over_255",
			toml: "[device]\nbrightness = 256\n",
		},
		{
			name: "brightness_negative",
			toml: "[device]\nbrightness = -1\n",
		},
		{
			name: "lamp_timeout_negative",
			toml: "[device]\nlamp_timeout_sec = -1\n",
		},
		{
			name: "lamp_timeout_overflow",
			toml: "[device]\nlamp_timeout_sec = 65536\n",
		},
		{
			name: "ble_initial_too_small",
			toml: "[ble]\nreconnect_initial_ms = 99\n",
		},
		{
			name: "ble_max_less_than_initial",
			toml: "[ble]\nreconnect_initial_ms = 2000\nreconnect_max_ms = 1000\n",
		},
		{
			name: "ble_heartbeat_negative",
			toml: "[ble]\nheartbeat_sec = -1\n",
		},
		{
			name: "quiet_hours_bad_time",
			toml: "[quiet_hours]\nstart = \"25:00\"\n",
		},
		{
			name: "quiet_hours_signed_digit",
			toml: "[quiet_hours]\nstart = \"+1:00\"\n",
		},
		{
			name: "unknown_toml_key",
			toml: "[device]\nname = \"Atom\"\ntypo = 123\n",
		},
		{
			name: "quiet_hours_bad_mode",
			toml: "[quiet_hours]\nmode = \"off\"\n",
		},
		{
			name: "quiet_hours_bad_brightness",
			toml: "[quiet_hours]\nbrightness = 300\n",
		},
		{
			name: "rule_missing_name",
			toml: "[[rules]]\nsource = \"cli\"\ncolor = \"#FFFFFF\"\npattern = \"solid\"\nicon = \"dot\"\npriority = 10\nttl_sec = 0\n",
		},
		{
			name: "rule_missing_priority",
			toml: "[[rules]]\nname = \"r\"\nsource = \"cli\"\ncolor = \"#FFFFFF\"\npattern = \"solid\"\nicon = \"dot\"\nttl_sec = 0\n",
		},
		{
			name: "rule_missing_ttl",
			toml: "[[rules]]\nname = \"r\"\nsource = \"cli\"\ncolor = \"#FFFFFF\"\npattern = \"solid\"\nicon = \"dot\"\npriority = 10\n",
		},
		{
			name: "rule_bad_source",
			toml: "[[rules]]\nname = \"r\"\nsource = \"webhook\"\ncolor = \"#FFFFFF\"\npattern = \"solid\"\nicon = \"dot\"\npriority = 10\nttl_sec = 0\n",
		},
		{
			name: "rule_bad_regex",
			toml: "[[rules]]\nname = \"r\"\nsource = \"dbus\"\napp_regex = \"([unclosed\"\ncolor = \"#FFFFFF\"\npattern = \"solid\"\nicon = \"dot\"\npriority = 10\nttl_sec = 0\n",
		},
		{
			name: "rule_bad_urgency",
			toml: "[[rules]]\nname = \"r\"\nsource = \"dbus\"\nurgency = \"urgent\"\ncolor = \"#FFFFFF\"\npattern = \"solid\"\nicon = \"dot\"\npriority = 10\nttl_sec = 0\n",
		},
		{
			name: "rule_bad_color",
			toml: "[[rules]]\nname = \"r\"\nsource = \"cli\"\ncolor = \"red\"\npattern = \"solid\"\nicon = \"dot\"\npriority = 10\nttl_sec = 0\n",
		},
		{
			name: "rule_bad_pattern",
			toml: "[[rules]]\nname = \"r\"\nsource = \"cli\"\ncolor = \"#FFFFFF\"\npattern = \"sparkle\"\nicon = \"dot\"\npriority = 10\nttl_sec = 0\n",
		},
		{
			name: "rule_bad_icon",
			toml: "[[rules]]\nname = \"r\"\nsource = \"cli\"\ncolor = \"#FFFFFF\"\npattern = \"solid\"\nicon = \"rocket\"\npriority = 10\nttl_sec = 0\n",
		},
		{
			name: "rule_ttl_negative",
			toml: "[[rules]]\nname = \"r\"\nsource = \"cli\"\ncolor = \"#FFFFFF\"\npattern = \"solid\"\nicon = \"dot\"\npriority = 10\nttl_sec = -1\n",
		},
		{
			name: "rule_ttl_overflow",
			toml: "[[rules]]\nname = \"r\"\nsource = \"cli\"\ncolor = \"#FFFFFF\"\npattern = \"solid\"\nicon = \"dot\"\npriority = 10\nttl_sec = 65536\n",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseConfig([]byte(tc.toml)); err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}
}

func TestResolveConfigPath(t *testing.T) {
	emptyEnv := func(string) string { return "" }
	xdgEnv := func(k string) string {
		if k == "XDG_CONFIG_HOME" {
			return "/custom/xdg"
		}
		return ""
	}

	if got := ResolveConfigPath("/explicit/config.toml", xdgEnv, "/home/u"); got != "/explicit/config.toml" {
		t.Fatalf("flagPath priority failed: got %q", got)
	}
	if got := ResolveConfigPath("", xdgEnv, "/home/u"); got != "/custom/xdg/telltale/config.toml" {
		t.Fatalf("XDG_CONFIG_HOME priority failed: got %q", got)
	}
	if got := ResolveConfigPath("", emptyEnv, "/home/u"); got != "/home/u/.config/telltale/config.toml" {
		t.Fatalf("HOME fallback failed: got %q", got)
	}
}

func TestLoadConfigFileMissing(t *testing.T) {
	_, err := LoadConfigFile(filepath.Join(t.TempDir(), "does-not-exist.toml"))
	if !os.IsNotExist(err) {
		t.Fatalf("expected not-exist error, got %v", err)
	}
}

func TestParseConfigNewSquarePatterns(t *testing.T) {
	tomlData := []byte(`
[device]
name = "Telltale-Atom"

[[rules]]
name = "r-ripple"
source = "cli"
event = "ev.ripple"
color = "#00B8D4"
pattern = "ripple"
icon = "full"
priority = 10
ttl_sec = 0

[[rules]]
name = "r-rainbow-ripple"
source = "cli"
event = "ev.rainbow_ripple"
color = "#FFFFFF"
pattern = "rainbow_ripple"
icon = "full"
priority = 10
ttl_sec = 0

[[rules]]
name = "r-box-pulse"
source = "cli"
event = "ev.box_pulse"
color = "#FFB800"
pattern = "box_pulse"
icon = "full"
priority = 10
ttl_sec = 0

[[rules]]
name = "r-rainbow-box"
source = "cli"
event = "ev.rainbow_box"
color = "#FFFFFF"
pattern = "rainbow_box"
icon = "full"
priority = 10
ttl_sec = 0
`)
	cfg, err := ParseConfig(tomlData)
	if err != nil {
		t.Fatalf("ParseConfig failed: %v", err)
	}
	wantPatterns := []protocol.Pattern{
		protocol.PatternRipple,
		protocol.PatternRainbowRipple,
		protocol.PatternBoxPulse,
		protocol.PatternRainbowBox,
	}
	if len(cfg.CompiledRules) != len(wantPatterns) {
		t.Fatalf("compiled rules count = %d, want %d", len(cfg.CompiledRules), len(wantPatterns))
	}
	for i, want := range wantPatterns {
		if cfg.CompiledRules[i].ParsedPattern != want {
			t.Fatalf("rule[%d] ParsedPattern = %v, want %v", i, cfg.CompiledRules[i].ParsedPattern, want)
		}
	}
}
