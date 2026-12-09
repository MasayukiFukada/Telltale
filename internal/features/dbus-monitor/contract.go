// Package dbusmonitor subscribes to Linux desktop notifications via org.freedesktop.Notifications
// using D-Bus BecomeMonitor in read-only mode.
package dbusmonitor

import "context"

const (
	MaxAppNameLen = 128
	MaxSummaryLen = 512
)

// DesktopNotification holds the sanitized metadata of an observed desktop notification.
// Notification body is intentionally omitted for privacy.
type DesktopNotification struct {
	AppName string
	Summary string
	Urgency string
}

// HandlerFunc processes a parsed DesktopNotification.
type HandlerFunc func(ctx context.Context, n DesktopNotification)
