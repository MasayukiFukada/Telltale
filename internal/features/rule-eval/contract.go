// Package ruleeval implements configuration parsing, notification rule matching,
// quiet-hours evaluation, and the active notification priority queue.
package ruleeval

import (
	"regexp"
	"time"

	"telltale/internal/shared/protocol"
)

// Config holds the parsed and validated Telltale daemon configuration.
type Config struct {
	Device        DeviceConfig     `toml:"device"`
	BLE           BLEConfig        `toml:"ble"`
	Socket        SocketConfig     `toml:"socket"`
	DBus          DBusConfig       `toml:"dbus"`
	QuietHours    QuietHoursConfig `toml:"quiet_hours"`
	Rules         []RuleConfig     `toml:"rules"`
	CompiledRules []CompiledRule   `toml:"-"`
}

// DeviceConfig configures the target Atom Matrix device and brightness.
type DeviceConfig struct {
	Name           string `toml:"name"`
	MAC            string `toml:"mac"`
	Transport      string `toml:"transport"`
	Brightness     int    `toml:"brightness"`
	LampTimeoutSec int    `toml:"lamp_timeout_sec"`
}

// BLEConfig configures BLE bonding, reconnection backoff, and heartbeat.
type BLEConfig struct {
	RequireBonding     bool `toml:"require_bonding"`
	ReconnectInitialMs int  `toml:"reconnect_initial_ms"`
	ReconnectMaxMs     int  `toml:"reconnect_max_ms"`
	HeartbeatSec       int  `toml:"heartbeat_sec"`
}

// SocketConfig configures the Unix domain socket path.
type SocketConfig struct {
	Path string `toml:"path"`
}

// DBusConfig configures Linux desktop notification monitoring.
type DBusConfig struct {
	Enabled    bool     `toml:"enabled"`
	IgnoreApps []string `toml:"ignore_apps"`
	SyncClose  bool     `toml:"sync_close"`
}

// QuietHoursConfig configures scheduled dimming or muting.
type QuietHoursConfig struct {
	Enabled    bool   `toml:"enabled"`
	Start      string `toml:"start"`
	End        string `toml:"end"`
	Mode       string `toml:"mode"`
	Brightness int    `toml:"brightness"`
}

// RuleConfig represents one raw [[rules]] entry from TOML.
type RuleConfig struct {
	Name         string `toml:"name"`
	Source       string `toml:"source"`
	Event        string `toml:"event"`
	AppRegex     string `toml:"app_regex"`
	SummaryRegex string `toml:"summary_regex"`
	Urgency      string `toml:"urgency"`
	Color        string `toml:"color"`
	Pattern      string `toml:"pattern"`
	Icon         string `toml:"icon"`
	Priority     int    `toml:"priority"`
	TTLSec       int    `toml:"ttl_sec"`
}

// CompiledRule holds pre-validated and pre-compiled rule matchers and visual attributes.
type CompiledRule struct {
	RuleConfig
	AppRe         *regexp.Regexp
	SummaryRe     *regexp.Regexp
	R             uint8
	G             uint8
	B             uint8
	ParsedPattern protocol.Pattern
	ParsedIcon    protocol.Icon
}

// NotificationEvent is the normalized input passed into EvaluateRule.
type NotificationEvent struct {
	Source  string
	Event   string
	Key     string
	AppName string
	Summary string
	Urgency string
}

// ActiveNotification represents an active notification entry in the priority queue.
type ActiveNotification struct {
	Key       string
	DesktopID uint32
	RuleName  string
	Urgency   string
	R         uint8
	G         uint8
	B         uint8
	Pattern   protocol.Pattern
	Icon      protocol.Icon
	Priority  int
	TTLSec    uint16
	UpdatedAt time.Time
	Order     uint64
}
