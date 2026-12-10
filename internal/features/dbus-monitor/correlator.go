package dbusmonitor

import "time"

const (
	maxPending = 128
	pendingTTL = 5 * time.Second
)

type correlatorKey struct {
	peer   string
	serial uint32
}

type pendingNotification struct {
	notification DesktopNotification
	createdAt    time.Time
}

// Correlator matches org.freedesktop.Notifications.Notify method calls with their
// MethodReturn replies to resolve server-assigned desktop notification IDs.
// Correlator is not safe for concurrent use; callers must synchronize access.
type Correlator struct {
	pending map[correlatorKey]pendingNotification
}

// NewCorrelator creates an empty notification call/reply correlator.
func NewCorrelator() *Correlator {
	return &Correlator{
		pending: make(map[correlatorKey]pendingNotification),
	}
}

// TrackCall records an outgoing Notify call keyed by (sender, serial).
func (c *Correlator) TrackCall(sender string, serial uint32, n DesktopNotification, now time.Time) {
	if sender == "" || serial == 0 {
		return
	}
	c.purgeExpired(now)

	k := correlatorKey{peer: sender, serial: serial}
	if _, exists := c.pending[k]; !exists && len(c.pending) >= maxPending {
		c.evictOldest()
	}
	c.pending[k] = pendingNotification{
		notification: n,
		createdAt:    now,
	}
}

// MatchReturn resolves a MethodReturn reply against tracked Notify calls and attaches the ID.
func (c *Correlator) MatchReturn(destination string, replySerial uint32, body []any, now time.Time) (DesktopNotification, bool) {
	if destination == "" || replySerial == 0 || len(body) < 1 {
		return DesktopNotification{}, false
	}
	id, ok := body[0].(uint32)
	if !ok || id == 0 {
		return DesktopNotification{}, false
	}

	c.purgeExpired(now)

	k := correlatorKey{peer: destination, serial: replySerial}
	entry, found := c.pending[k]
	if !found {
		return DesktopNotification{}, false
	}
	delete(c.pending, k)

	entry.notification.ID = id
	return entry.notification, true
}

// Len returns the number of currently tracked pending Notify calls.
func (c *Correlator) Len() int {
	return len(c.pending)
}

func (c *Correlator) purgeExpired(now time.Time) {
	for k, v := range c.pending {
		if now.Sub(v.createdAt) > pendingTTL {
			delete(c.pending, k)
		}
	}
}

func (c *Correlator) evictOldest() {
	var oldestKey correlatorKey
	var oldestTime time.Time
	first := true
	for k, v := range c.pending {
		if first || v.createdAt.Before(oldestTime) {
			oldestKey = k
			oldestTime = v.createdAt
			first = false
		}
	}
	if !first {
		delete(c.pending, oldestKey)
	}
}

// ParseNotificationClosed parses org.freedesktop.Notifications.NotificationClosed(id, reason).
func ParseNotificationClosed(body []any) (id uint32, reason uint32, ok bool) {
	if len(body) < 2 {
		return 0, 0, false
	}
	id, ok1 := body[0].(uint32)
	reason, ok2 := body[1].(uint32)
	if !ok1 || !ok2 || id == 0 {
		return 0, 0, false
	}
	return id, reason, true
}
