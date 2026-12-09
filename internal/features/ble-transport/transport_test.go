package bletransport

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"telltale/internal/shared/protocol"
)

func TestNextBackoff(t *testing.T) {
	initial := time.Second
	max := 30 * time.Second

	cases := []struct {
		cur, init, max, want time.Duration
	}{
		{0, initial, max, time.Second},
		{500 * time.Millisecond, initial, max, time.Second},
		{time.Second, initial, max, 2 * time.Second},
		{16 * time.Second, initial, max, 30 * time.Second},
		{30 * time.Second, initial, max, 30 * time.Second},
		{time.Second, 5 * time.Second, 2 * time.Second, 5 * time.Second},
	}

	for _, tc := range cases {
		if got := NextBackoff(tc.cur, tc.init, tc.max); got != tc.want {
			t.Fatalf("NextBackoff(%v, %v, %v) = %v, want %v", tc.cur, tc.init, tc.max, got, tc.want)
		}
	}
}

func TestFindAdapterPath(t *testing.T) {
	empty := ManagedObjects{}
	if _, ok := FindAdapterPath(empty); ok {
		t.Fatalf("expected ok=false on empty objects")
	}

	objs := ManagedObjects{
		"/org/bluez/hci0": {
			"org.bluez.Adapter1": {"Powered": dbus.MakeVariant(true)},
		},
	}
	p, ok := FindAdapterPath(objs)
	if !ok || p != "/org/bluez/hci0" {
		t.Fatalf("FindAdapterPath = (%q, %v), want /org/bluez/hci0", p, ok)
	}
}

func TestFindDevice(t *testing.T) {
	objs := ManagedObjects{
		"/org/bluez/hci0/dev_AA_BB_CC_DD_EE_FF": {
			"org.bluez.Device1": {
				"Address":          dbus.MakeVariant("AA:BB:CC:DD:EE:FF"),
				"Name":             dbus.MakeVariant("Telltale-Atom"),
				"Alias":            dbus.MakeVariant("Telltale-Atom"),
				"Paired":           dbus.MakeVariant(true),
				"Connected":        dbus.MakeVariant(false),
				"ServicesResolved": dbus.MakeVariant(false),
			},
		},
		"/org/bluez/hci0/dev_11_22_33_44_55_66": {
			"org.bluez.Device1": {
				"Address": dbus.MakeVariant("11:22:33:44:55:66"),
				"Name":             dbus.MakeVariant("Other"),
				"Alias":            dbus.MakeVariant("Alias-Atom"),
			},
		},
	}

	// MAC match is case-insensitive
	dev, ok := FindDevice(objs, "WrongName", "aa:bb:cc:dd:ee:ff")
	if !ok || dev.Path != "/org/bluez/hci0/dev_AA_BB_CC_DD_EE_FF" || !dev.Paired {
		t.Fatalf("case-insensitive MAC match failed: (%+v, %v)", dev, ok)
	}

	// When MAC is specified and does not match, Name must not match another device
	if _, ok := FindDevice(objs, "Telltale-Atom", "00:11:22:33:44:55"); ok {
		t.Fatalf("expected MAC mismatch not to fall back to Name match")
	}

	// Empty MAC matches by Name or Alias
	dev, ok = FindDevice(objs, "Telltale-Atom", "")
	if !ok || dev.Address != "AA:BB:CC:DD:EE:FF" {
		t.Fatalf("Name match failed: (%+v, %v)", dev, ok)
	}
	dev, ok = FindDevice(objs, "Alias-Atom", "")
	if !ok || dev.Address != "11:22:33:44:55:66" {
		t.Fatalf("Alias match failed: (%+v, %v)", dev, ok)
	}

	if _, ok := FindDevice(objs, "Missing", ""); ok {
		t.Fatalf("expected missing device to return false")
	}
}

func TestFindCharacteristicsPrefixIsolation(t *testing.T) {
	devA := dbus.ObjectPath("/org/bluez/hci0/dev_AA")
	// devA_2 shares prefix "/org/bluez/hci0/dev_AA" without trailing '/'
	objs := ManagedObjects{
		"/org/bluez/hci0/dev_AA_2/service0010/char0011": {
			"org.bluez.GattCharacteristic1": {
				"UUID": dbus.MakeVariant("7E117A1E-0002-4000-8000-00805F9B34FB"),
			},
		},
		"/org/bluez/hci0/dev_AA_2/service0010/char0012": {
			"org.bluez.GattCharacteristic1": {
				"UUID": dbus.MakeVariant("7e117a1e-0003-4000-8000-00805f9b34fb"),
			},
		},
		"/org/bluez/hci0/dev_AA/service0010/char0001": {
			"org.bluez.GattCharacteristic1": {
				"UUID": dbus.MakeVariant("7E117A1E-0002-4000-8000-00805F9B34FB"),
			},
		},
		"/org/bluez/hci0/dev_AA/service0010/char0002": {
			"org.bluez.GattCharacteristic1": {
				"UUID": dbus.MakeVariant(protocol.EventTXUUID),
			},
		},
	}

	rx, tx, ok := FindCharacteristics(objs, devA)
	if !ok {
		t.Fatalf("expected characteristics for devA to be found")
	}
	if rx != "/org/bluez/hci0/dev_AA/service0010/char0001" {
		t.Fatalf("rx = %q, picked wrong device or path", rx)
	}
	if tx != "/org/bluez/hci0/dev_AA/service0010/char0002" {
		t.Fatalf("tx = %q, picked wrong device or path", tx)
	}

	// Missing one characteristic must return ok=false
	delete(objs, "/org/bluez/hci0/dev_AA/service0010/char0002")
	if _, _, ok := FindCharacteristics(objs, devA); ok {
		t.Fatalf("expected ok=false when TX characteristic is missing")
	}
}

func TestExtractPropertyHelpers(t *testing.T) {
	changed := map[string]dbus.Variant{
		"Value":     dbus.MakeVariant([]byte{0x01, 0x82, 0x00, 0x00, 0x00, 0x00}),
		"Connected": dbus.MakeVariant(true),
		"WrongType": dbus.MakeVariant("not-bytes"),
	}

	b, ok := ExtractPropertyBytes(changed, "Value")
	if !ok || !bytes.Equal(b, []byte{0x01, 0x82, 0x00, 0x00, 0x00, 0x00}) {
		t.Fatalf("ExtractPropertyBytes failed: (%x, %v)", b, ok)
	}
	if _, ok := ExtractPropertyBytes(changed, "WrongType"); ok {
		t.Fatalf("expected false on non-bytes variant")
	}
	if _, ok := ExtractPropertyBytes(changed, "Missing"); ok {
		t.Fatalf("expected false on missing key")
	}

	v, ok := ExtractPropertyBool(changed, "Connected")
	if !ok || !v {
		t.Fatalf("ExtractPropertyBool failed: (%v, %v)", v, ok)
	}
	if _, ok := ExtractPropertyBool(changed, "Value"); ok {
		t.Fatalf("expected false on non-bool variant")
	}
}

func TestIsBondedPrefersBondedOverPaired(t *testing.T) {
	if !IsBonded(DeviceInfo{Paired: true, HasBonded: false}) {
		t.Fatalf("expected Paired=true fallback when Bonded property is absent")
	}
	if IsBonded(DeviceInfo{Paired: true, HasBonded: true, Bonded: false}) {
		t.Fatalf("expected Bonded=false to take precedence over Paired=true")
	}
	if !IsBonded(DeviceInfo{Paired: false, HasBonded: true, Bonded: true}) {
		t.Fatalf("expected Bonded=true to return true")
	}
}

func TestBlueZTransportLifecycleAndSendDisconnected(t *testing.T) {
	tr := NewBlueZTransport(Options{
		DeviceName:       "Telltale-Atom",
		ReconnectInitial: 50 * time.Millisecond,
		ReconnectMax:     200 * time.Millisecond,
	})

	frame, err := protocol.EncodeCommand(protocol.Command{Opcode: protocol.OpcodePing, Seq: 1})
	if err != nil {
		t.Fatalf("EncodeCommand error: %v", err)
	}
	if err := tr.Send(context.Background(), frame); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("expected ErrNotConnected, got %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runDone := make(chan error, 1)
	go func() {
		runDone <- tr.Run(ctx)
	}()

	time.Sleep(30 * time.Millisecond)

	// Close must cancel Run cleanly, wait for exit, close Events(), and allow repeated Close()
	if err := tr.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}
	if err := tr.Close(); err != nil {
		t.Fatalf("second Close error: %v", err)
	}

	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run error after Close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Run did not exit after Close")
	}

	select {
	case _, ok := <-tr.Events():
		if ok {
			t.Fatalf("expected Events channel to be closed")
		}
	case <-time.After(time.Second):
		t.Fatalf("Events channel did not close")
	}
}
