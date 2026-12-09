// Package bletransport implements a BlueZ D-Bus BLE GATT client transport for Telltale.
package bletransport

import (
	"errors"
	"log/slog"
	"time"

	"github.com/godbus/dbus/v5"
)

// ErrNotConnected indicates that no BLE device is currently connected and ready.
var ErrNotConnected = errors.New("bletransport: device not connected")

// ManagedObjects mirrors the return shape of org.freedesktop.DBus.ObjectManager.GetManagedObjects.
type ManagedObjects = map[dbus.ObjectPath]map[string]map[string]dbus.Variant

// DeviceInfo represents parsed properties of an org.bluez.Device1 object.
type DeviceInfo struct {
	Path             dbus.ObjectPath
	Address          string
	Name             string
	Alias            string
	Paired           bool
	HasBonded        bool
	Bonded           bool
	Connected        bool
	ServicesResolved bool
}

// Options configures BlueZTransport discovery, bonding, reconnection, and callbacks.
type Options struct {
	DeviceName        string
	DeviceMAC         string
	RequireBonding    bool
	ReconnectInitial  time.Duration
	ReconnectMax      time.Duration
	HeartbeatInterval time.Duration
	Logger            *slog.Logger
	OnConnect         func()
	OnDisconnect      func()
}
