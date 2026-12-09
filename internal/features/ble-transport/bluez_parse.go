package bletransport

import (
	"sort"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"

	"telltale/internal/shared/protocol"
)

const (
	bluezAdapterIface = "org.bluez.Adapter1"
	bluezDeviceIface  = "org.bluez.Device1"
	bluezGattChar     = "org.bluez.GattCharacteristic1"
)

// NextBackoff computes the next exponential reconnection delay bounded by [initial, max].
func NextBackoff(current, initial, max time.Duration) time.Duration {
	if initial <= 0 {
		initial = time.Second
	}
	if max < initial {
		return initial
	}
	if current < initial {
		return initial
	}
	next := current * 2
	if next > max || next < current {
		return max
	}
	return next
}

// FindAdapterPath returns the first BlueZ adapter object path found in ManagedObjects.
func FindAdapterPath(objs ManagedObjects) (dbus.ObjectPath, bool) {
	paths := sortedPaths(objs)
	for _, p := range paths {
		if _, ok := objs[p][bluezAdapterIface]; ok {
			return p, true
		}
	}
	return "", false
}

// FindDevice searches ManagedObjects for a BlueZ device matching mac (if non-empty) or name.
func FindDevice(objs ManagedObjects, name, mac string) (DeviceInfo, bool) {
	paths := sortedPaths(objs)
	for _, p := range paths {
		props, ok := objs[p][bluezDeviceIface]
		if !ok {
			continue
		}
		bondedVal, hasBonded := ExtractPropertyBool(props, "Bonded")
		info := DeviceInfo{
			Path:             p,
			Address:          variantString(props["Address"]),
			Name:             variantString(props["Name"]),
			Alias:            variantString(props["Alias"]),
			Paired:           variantBool(props["Paired"]),
			HasBonded:        hasBonded,
			Bonded:           bondedVal,
			Connected:        variantBool(props["Connected"]),
			ServicesResolved: variantBool(props["ServicesResolved"]),
		}
		if mac != "" {
			if strings.EqualFold(info.Address, mac) {
				return info, true
			}
			continue
		}
		if name != "" && (info.Name == name || info.Alias == name) {
			return info, true
		}
	}
	return DeviceInfo{}, false
}

// IsBonded returns true if the device is persistently bonded (BlueZ 5.65+) or paired.
func IsBonded(d DeviceInfo) bool {
	if d.HasBonded {
		return d.Bonded
	}
	return d.Paired
}

// FindCharacteristics locates the CommandRX and EventTX GATT characteristic paths under devPath.
func FindCharacteristics(objs ManagedObjects, devPath dbus.ObjectPath) (rxPath, txPath dbus.ObjectPath, ok bool) {
	if devPath == "" {
		return "", "", false
	}
	prefix := string(devPath) + "/"
	paths := sortedPaths(objs)
	for _, p := range paths {
		if !strings.HasPrefix(string(p), prefix) {
			continue
		}
		props, exists := objs[p][bluezGattChar]
		if !exists {
			continue
		}
		uuid := strings.ToLower(variantString(props["UUID"]))
		switch uuid {
		case protocol.CommandRXUUID:
			rxPath = p
		case protocol.EventTXUUID:
			txPath = p
		}
	}
	return rxPath, txPath, rxPath != "" && txPath != ""
}

// ExtractPropertyBytes extracts a []byte property from a PropertiesChanged map.
func ExtractPropertyBytes(changed map[string]dbus.Variant, key string) ([]byte, bool) {
	v, ok := changed[key]
	if !ok {
		return nil, false
	}
	b, ok := v.Value().([]byte)
	return b, ok
}

// ExtractPropertyBool extracts a bool property from a PropertiesChanged map.
func ExtractPropertyBool(changed map[string]dbus.Variant, key string) (bool, bool) {
	v, ok := changed[key]
	if !ok {
		return false, false
	}
	b, ok := v.Value().(bool)
	return b, ok
}

func sortedPaths(objs ManagedObjects) []dbus.ObjectPath {
	paths := make([]dbus.ObjectPath, 0, len(objs))
	for p := range objs {
		paths = append(paths, p)
	}
	sort.Slice(paths, func(i, j int) bool {
		return paths[i] < paths[j]
	})
	return paths
}

func variantString(v dbus.Variant) string {
	s, _ := v.Value().(string)
	return s
}

func variantBool(v dbus.Variant) bool {
	b, _ := v.Value().(bool)
	return b
}
