package dbusmonitor

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

// ParseNotifyCall extracts and sanitizes metadata from org.freedesktop.Notifications.Notify args.
func ParseNotifyCall(body []any) (DesktopNotification, bool) {
	if len(body) < 7 {
		return DesktopNotification{}, false
	}
	rawApp, okApp := body[0].(string)
	rawSummary, okSummary := body[3].(string)
	if !okApp || !okSummary {
		return DesktopNotification{}, false
	}

	appName := strings.TrimSpace(sanitizeText(rawApp, MaxAppNameLen))
	if appName == "" {
		return DesktopNotification{}, false
	}
	summary := sanitizeText(rawSummary, MaxSummaryLen)

	replacesID, _ := body[1].(uint32)

	urgency := "normal"
	if hints, ok := body[6].(map[string]dbus.Variant); ok && hints != nil {
		urgency = extractUrgency(hints)
	}

	return DesktopNotification{
		ReplacesID: replacesID,
		AppName:    appName,
		Summary:    summary,
		Urgency:    urgency,
	}, true
}

func extractUrgency(hints map[string]dbus.Variant) string {
	v, ok := hints["urgency"]
	if !ok {
		return "normal"
	}
	switch val := v.Value().(type) {
	case byte:
		return urgencyFromCode(uint64(val))
	case uint32:
		return urgencyFromCode(uint64(val))
	case int32:
		if val < 0 {
			return "normal"
		}
		return urgencyFromCode(uint64(val))
	default:
		return "normal"
	}
}

func urgencyFromCode(code uint64) string {
	switch code {
	case 0:
		return "low"
	case 1:
		return "normal"
	case 2:
		return "critical"
	default:
		return "normal"
	}
}

func sanitizeText(s string, maxBytes int) string {
	if s == "" || maxBytes <= 0 {
		return ""
	}

	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			i++
			continue
		}
		i += size
		if unicode.IsControl(r) {
			continue
		}
		if b.Len()+size > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}
