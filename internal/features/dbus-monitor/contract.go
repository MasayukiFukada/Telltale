// Package dbusmonitor subscribes to Linux desktop notifications via org.freedesktop.Notifications
// using D-Bus BecomeMonitor in read-only mode, and supports closing desktop notifications.
package dbusmonitor

import "context"

const (
	MaxAppNameLen = 128
	MaxSummaryLen = 512
)

// DesktopNotification holds the sanitized metadata of an observed desktop notification.
// Notification body is intentionally omitted for privacy.
type DesktopNotification struct {
	ID         uint32
	ReplacesID uint32
	AppName    string
	Summary    string
	Urgency    string
}

// HandlerFunc processes a parsed DesktopNotification.
type HandlerFunc func(ctx context.Context, n DesktopNotification)

// ClosedHandlerFunc handles desktop NotificationClosed events by notification ID.
type ClosedHandlerFunc func(ctx context.Context, id uint32)

// Closer closes desktop notifications by ID on the desktop notification daemon.
type Closer interface {
	CloseNotification(ctx context.Context, id uint32) error
	Close() error
}
