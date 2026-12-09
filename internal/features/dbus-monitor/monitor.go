package dbusmonitor

import (
	"context"
	"errors"
	"fmt"

	"github.com/godbus/dbus/v5"
)

// Monitor listens to org.freedesktop.Notifications.Notify calls on the session D-Bus.
type Monitor struct {
	handler HandlerFunc
}

// NewMonitor creates a D-Bus notification monitor that invokes handler on parsed notifications.
func NewMonitor(handler HandlerFunc) *Monitor {
	return &Monitor{handler: handler}
}

// Run opens a private session bus connection, calls BecomeMonitor, and streams Notify calls.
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

	ch := make(chan *dbus.Message, 32)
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
			if msg == nil || msg.Type != dbus.TypeMethodCall {
				continue
			}
			iface, _ := msg.Headers[dbus.FieldInterface].Value().(string)
			member, _ := msg.Headers[dbus.FieldMember].Value().(string)
			if iface != "org.freedesktop.Notifications" || member != "Notify" {
				continue
			}
			if n, ok := ParseNotifyCall(msg.Body); ok {
				m.handler(ctx, n)
			}
		}
	}
}
