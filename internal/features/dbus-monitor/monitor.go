package dbusmonitor

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	notificationsIface = "org.freedesktop.Notifications"
	notificationsPath  = dbus.ObjectPath("/org/freedesktop/Notifications")
	closeCallTimeout   = 2 * time.Second
)

// Monitor listens to org.freedesktop.Notifications Notify calls, returns, and NotificationClosed signals.
type Monitor struct {
	handler    HandlerFunc
	onClosed   ClosedHandlerFunc
	correlator *Correlator
}

// NewMonitor creates a D-Bus notification monitor that invokes handler on parsed notifications.
func NewMonitor(handler HandlerFunc) *Monitor {
	return NewMonitorWithClose(handler, nil)
}

// NewMonitorWithClose creates a D-Bus monitor handling both incoming Notify calls and NotificationClosed signals.
func NewMonitorWithClose(onNotify HandlerFunc, onClosed ClosedHandlerFunc) *Monitor {
	return &Monitor{
		handler:    onNotify,
		onClosed:   onClosed,
		correlator: NewCorrelator(),
	}
}

// Run opens a private session bus connection, calls BecomeMonitor, and streams notification events.
func (m *Monitor) Run(ctx context.Context) error {
	if m.handler == nil {
		return errors.New("dbusmonitor: handler must not be nil")
	}

	conn, err := dbus.SessionBusPrivate()
	if err != nil {
		return fmt.Errorf("dbusmonitor: connect private session bus: %w", err)
	}
	defer conn.Close()

	if err := conn.Auth(nil); err != nil {
		return fmt.Errorf("dbusmonitor: auth session bus: %w", err)
	}
	if err := conn.Hello(); err != nil {
		return fmt.Errorf("dbusmonitor: hello session bus: %w", err)
	}

	matchRules := []string{
		"type='method_call',interface='org.freedesktop.Notifications',member='Notify'",
		"type='method_return'",
		"type='signal',interface='org.freedesktop.Notifications',member='NotificationClosed'",
	}
	if err := conn.BusObject().CallWithContext(
		ctx,
		"org.freedesktop.DBus.Monitoring.BecomeMonitor",
		0,
		matchRules,
		uint32(0),
	).Err; err != nil {
		return fmt.Errorf("dbusmonitor: BecomeMonitor: %w", err)
	}

	ch := make(chan *dbus.Message, 64)
	conn.Eavesdrop(ch)
	defer conn.Eavesdrop(nil)

	for {
		select {
		case <-ctx.Done():
			return nil
		case msg, ok := <-ch:
			if !ok {
				return nil
			}
			m.handleMessage(ctx, msg)
		}
	}
}

func (m *Monitor) handleMessage(ctx context.Context, msg *dbus.Message) {
	if msg == nil {
		return
	}
	now := time.Now()

	switch msg.Type {
	case dbus.TypeMethodCall:
		iface, _ := msg.Headers[dbus.FieldInterface].Value().(string)
		member, _ := msg.Headers[dbus.FieldMember].Value().(string)
		if iface != notificationsIface || member != "Notify" {
			return
		}
		n, ok := ParseNotifyCall(msg.Body)
		if !ok {
			return
		}
		sender, _ := msg.Headers[dbus.FieldSender].Value().(string)
		m.correlator.TrackCall(sender, msg.Serial(), n, now)

	case dbus.TypeMethodReply:
		dest, _ := msg.Headers[dbus.FieldDestination].Value().(string)
		replySerial, _ := msg.Headers[dbus.FieldReplySerial].Value().(uint32)
		if n, ok := m.correlator.MatchReturn(dest, replySerial, msg.Body, now); ok {
			m.handler(ctx, n)
		}

	case dbus.TypeSignal:
		if m.onClosed == nil {
			return
		}
		iface, _ := msg.Headers[dbus.FieldInterface].Value().(string)
		member, _ := msg.Headers[dbus.FieldMember].Value().(string)
		if iface != notificationsIface || member != "NotificationClosed" {
			return
		}
		if id, _, ok := ParseNotificationClosed(msg.Body); ok {
			m.onClosed(ctx, id)
		}
	}
}

// SessionCloser calls org.freedesktop.Notifications.CloseNotification over a dedicated private session bus connection.
type SessionCloser struct {
	mu     sync.Mutex
	closed bool
	conn   *dbus.Conn
}

// NewSessionCloser creates a Closer targeting the user's desktop notification daemon.
func NewSessionCloser() *SessionCloser {
	return &SessionCloser{}
}

// CloseNotification closes a desktop notification by its server-assigned ID.
func (s *SessionCloser) CloseNotification(ctx context.Context, id uint32) error {
	if id == 0 {
		return nil
	}
	conn, err := s.ensureConn(ctx)
	if err != nil {
		return err
	}

	callCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, closeCallTimeout)
		defer cancel()
	}

	err = conn.Object(notificationsIface, notificationsPath).CallWithContext(
		callCtx,
		notificationsIface+".CloseNotification",
		0,
		id,
	).Err
	if err != nil {
		s.resetConn(conn)
		return fmt.Errorf("dbusmonitor: CloseNotification(%d): %w", id, err)
	}
	return nil
}

// Close closes the underlying private D-Bus connection if open.
func (s *SessionCloser) Close() error {
	s.mu.Lock()
	s.closed = true
	conn := s.conn
	s.conn = nil
	s.mu.Unlock()
	if conn != nil {
		return conn.Close()
	}
	return nil
}

func (s *SessionCloser) ensureConn(ctx context.Context) (*dbus.Conn, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errors.New("dbusmonitor: session closer is closed")
	}
	if s.conn != nil {
		conn := s.conn
		s.mu.Unlock()
		return conn, nil
	}
	s.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	conn, err := dbus.SessionBusPrivate()
	if err != nil {
		return nil, fmt.Errorf("dbusmonitor: connect session bus for close: %w", err)
	}

	// Abort blocking handshake if ctx cancels during Auth/Hello
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	authErr := conn.Auth(nil)
	var helloErr error
	if authErr == nil {
		helloErr = conn.Hello()
	}
	close(done)

	if authErr != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("dbusmonitor: auth session bus for close: %w", authErr)
	}
	if helloErr != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("dbusmonitor: hello session bus for close: %w", helloErr)
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = conn.Close()
		return nil, errors.New("dbusmonitor: session closer is closed")
	}
	if s.conn != nil {
		existing := s.conn
		s.mu.Unlock()
		_ = conn.Close()
		return existing, nil
	}
	s.conn = conn
	s.mu.Unlock()
	return conn, nil
}

func (s *SessionCloser) resetConn(target *dbus.Conn) {
	s.mu.Lock()
	if s.conn == target {
		s.conn = nil
	} else {
		target = nil
	}
	s.mu.Unlock()
	if target != nil {
		_ = target.Close()
	}
}
