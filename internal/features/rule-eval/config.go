package ruleeval

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"telltale/internal/shared/protocol"
)

var macRegexp = regexp.MustCompile(`^([0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}$`)

func defaultConfig() Config {
	return Config{
		Device: DeviceConfig{
			Name:           "Telltale-Atom",
			Transport:      "ble",
			Brightness:     96,
			LampTimeoutSec: 20,
		},
		BLE: BLEConfig{
			RequireBonding:     true,
			ReconnectInitialMs: 1000,
			ReconnectMaxMs:     30000,
			HeartbeatSec:       30,
		},
		DBus: DBusConfig{
			Enabled:   true,
			SyncClose: true,
		},
		QuietHours: QuietHoursConfig{
			Enabled:    false,
			Start:      "23:00",
			End:        "07:00",
			Mode:       "dim",
			Brightness: 10,
		},
	}
}

type rawConfig struct {
	Device     DeviceConfig     `toml:"device"`
	BLE        BLEConfig        `toml:"ble"`
	Socket     SocketConfig     `toml:"socket"`
	DBus       DBusConfig       `toml:"dbus"`
	QuietHours QuietHoursConfig `toml:"quiet_hours"`
	Rules      []rawRuleConfig  `toml:"rules"`
}

type rawRuleConfig struct {
	Name         string `toml:"name"`
	Source       string `toml:"source"`
	Event        string `toml:"event"`
	AppRegex     string `toml:"app_regex"`
	SummaryRegex string `toml:"summary_regex"`
	Urgency      string `toml:"urgency"`
	Color        string `toml:"color"`
	Pattern      string `toml:"pattern"`
	Icon         string `toml:"icon"`
	Priority     *int   `toml:"priority"`
	TTLSec       *int   `toml:"ttl_sec"`
}

// ParseConfig parses TOML bytes, applies defaults, validates fields, and compiles rules.
func ParseConfig(data []byte) (Config, error) {
	defaults := defaultConfig()
	raw := rawConfig{
		Device:     defaults.Device,
		BLE:        defaults.BLE,
		Socket:     defaults.Socket,
		DBus:       defaults.DBus,
		QuietHours: defaults.QuietHours,
	}
	md, err := toml.Decode(string(data), &raw)
	if err != nil {
		return Config{}, fmt.Errorf("config: invalid toml: %w", err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return Config{}, fmt.Errorf("config: unknown key %q", undecoded[0].String())
	}

	cfg := Config{
		Device:     raw.Device,
		BLE:        raw.BLE,
		Socket:     raw.Socket,
		DBus:       raw.DBus,
		QuietHours: raw.QuietHours,
		Rules:      make([]RuleConfig, 0, len(raw.Rules)),
	}

	if err := validateSections(&cfg); err != nil {
		return Config{}, err
	}

	compiled := make([]CompiledRule, 0, len(raw.Rules))
	for i, rr := range raw.Rules {
		if rr.Priority == nil {
			return Config{}, fmt.Errorf("config: rules[%d].priority is required", i)
		}
		if rr.TTLSec == nil {
			return Config{}, fmt.Errorf("config: rules[%d].ttl_sec is required", i)
		}
		rule := RuleConfig{
			Name:         rr.Name,
			Source:       rr.Source,
			Event:        rr.Event,
			AppRegex:     rr.AppRegex,
			SummaryRegex: rr.SummaryRegex,
			Urgency:      rr.Urgency,
			Color:        rr.Color,
			Pattern:      rr.Pattern,
			Icon:         rr.Icon,
			Priority:     *rr.Priority,
			TTLSec:       *rr.TTLSec,
		}
		cr, err := compileRule(i, rule)
		if err != nil {
			return Config{}, err
		}
		cfg.Rules = append(cfg.Rules, rule)
		compiled = append(compiled, cr)
	}
	cfg.CompiledRules = compiled
	return cfg, nil
}

// LoadConfigFile reads and parses a TOML configuration file from disk.
func LoadConfigFile(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	return ParseConfig(data)
}

// ResolveConfigPath returns the config file path using --config, XDG_CONFIG_HOME, or HOME fallback.
func ResolveConfigPath(flagPath string, getenv func(string) string, homeDir string) string {
	if flagPath != "" {
		return flagPath
	}
	if xdg := getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "telltale", "config.toml")
	}
	return filepath.Join(homeDir, ".config", "telltale", "config.toml")
}

func validateSections(cfg *Config) error {
	if cfg.Device.Transport != "ble" {
		return fmt.Errorf("config: device.transport must be \"ble\", got %q", cfg.Device.Transport)
	}
	if cfg.Device.Name == "" && cfg.Device.MAC == "" {
		return fmt.Errorf("config: either device.name or device.mac must be set")
	}
	if cfg.Device.MAC != "" && !macRegexp.MatchString(cfg.Device.MAC) {
		return fmt.Errorf("config: invalid device.mac %q", cfg.Device.MAC)
	}
	if cfg.Device.Brightness < 0 || cfg.Device.Brightness > 255 {
		return fmt.Errorf("config: device.brightness must be in [0, 255], got %d", cfg.Device.Brightness)
	}
	if cfg.Device.LampTimeoutSec < 0 || cfg.Device.LampTimeoutSec > 65535 {
		return fmt.Errorf("config: device.lamp_timeout_sec must be in [0, 65535], got %d", cfg.Device.LampTimeoutSec)
	}
	if cfg.BLE.ReconnectInitialMs < 100 {
		return fmt.Errorf("config: ble.reconnect_initial_ms must be >= 100, got %d", cfg.BLE.ReconnectInitialMs)
	}
	if cfg.BLE.ReconnectMaxMs < cfg.BLE.ReconnectInitialMs {
		return fmt.Errorf("config: ble.reconnect_max_ms (%d) must be >= reconnect_initial_ms (%d)", cfg.BLE.ReconnectMaxMs, cfg.BLE.ReconnectInitialMs)
	}
	if cfg.BLE.HeartbeatSec < 0 {
		return fmt.Errorf("config: ble.heartbeat_sec must be >= 0, got %d", cfg.BLE.HeartbeatSec)
	}
	if _, err := parseHHMM(cfg.QuietHours.Start); err != nil {
		return fmt.Errorf("config: quiet_hours.start: %w", err)
	}
	if _, err := parseHHMM(cfg.QuietHours.End); err != nil {
		return fmt.Errorf("config: quiet_hours.end: %w", err)
	}
	if cfg.QuietHours.Mode != "dim" && cfg.QuietHours.Mode != "mute" {
		return fmt.Errorf("config: quiet_hours.mode must be \"dim\" or \"mute\", got %q", cfg.QuietHours.Mode)
	}
	if cfg.QuietHours.Brightness < 0 || cfg.QuietHours.Brightness > 255 {
		return fmt.Errorf("config: quiet_hours.brightness must be in [0, 255], got %d", cfg.QuietHours.Brightness)
	}
	return nil
}

func compileRule(idx int, r RuleConfig) (CompiledRule, error) {
	if strings.TrimSpace(r.Name) == "" {
		return CompiledRule{}, fmt.Errorf("config: rules[%d].name must not be empty", idx)
	}
	if r.Source != "cli" && r.Source != "dbus" {
		return CompiledRule{}, fmt.Errorf("config: rules[%d].source must be \"cli\" or \"dbus\", got %q", idx, r.Source)
	}
	if r.Urgency != "" && r.Urgency != "low" && r.Urgency != "normal" && r.Urgency != "critical" {
		return CompiledRule{}, fmt.Errorf("config: rules[%d].urgency invalid: %q", idx, r.Urgency)
	}
	if r.TTLSec < 0 || r.TTLSec > 65535 {
		return CompiledRule{}, fmt.Errorf("config: rules[%d].ttl_sec must be in [0, 65535], got %d", idx, r.TTLSec)
	}

	red, green, blue, err := protocol.ParseHexColor(r.Color)
	if err != nil {
		return CompiledRule{}, fmt.Errorf("config: rules[%d].color: %w", idx, err)
	}
	pat, err := protocol.ParsePattern(r.Pattern)
	if err != nil {
		return CompiledRule{}, fmt.Errorf("config: rules[%d].pattern: %w", idx, err)
	}
	icon, err := protocol.ParseIcon(r.Icon)
	if err != nil {
		return CompiledRule{}, fmt.Errorf("config: rules[%d].icon: %w", idx, err)
	}

	var appRe, summaryRe *regexp.Regexp
	if r.AppRegex != "" {
		appRe, err = regexp.Compile(r.AppRegex)
		if err != nil {
			return CompiledRule{}, fmt.Errorf("config: rules[%d].app_regex: %w", idx, err)
		}
	}
	if r.SummaryRegex != "" {
		summaryRe, err = regexp.Compile(r.SummaryRegex)
		if err != nil {
			return CompiledRule{}, fmt.Errorf("config: rules[%d].summary_regex: %w", idx, err)
		}
	}

	return CompiledRule{
		RuleConfig:    r,
		AppRe:         appRe,
		SummaryRe:     summaryRe,
		R:             red,
		G:             green,
		B:             blue,
		ParsedPattern: pat,
		ParsedIcon:    icon,
	}, nil
}

func parseHHMM(s string) (int, error) {
	if len(s) != 5 || s[2] != ':' {
		return 0, fmt.Errorf("invalid HH:MM time %q", s)
	}
	for _, idx := range []int{0, 1, 3, 4} {
		if s[idx] < '0' || s[idx] > '9' {
			return 0, fmt.Errorf("invalid digit in %q", s)
		}
	}
	h, err := strconv.Atoi(s[0:2])
	if err != nil || h < 0 || h > 23 {
		return 0, fmt.Errorf("invalid hour in %q", s)
	}
	m, err := strconv.Atoi(s[3:5])
	if err != nil || m < 0 || m > 59 {
		return 0, fmt.Errorf("invalid minute in %q", s)
	}
	return h*60 + m, nil
}
