package bletransport

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"

	"telltale/internal/shared/protocol"
)

const (
	bluezBusName         = "org.bluez"
	dbusObjectMgrIface   = "org.freedesktop.DBus.ObjectManager"
	dbusPropsIface       = "org.freedesktop.DBus.Properties"
	discoveryTimeout     = 8 * time.Second
	discoveryPollStep    = 400 * time.Millisecond
	servicesWaitTimeout  = 10 * time.Second
	servicesPollInterval = 250 * time.Millisecond
)

// BlueZTransport implements protocol.Transport over Linux BlueZ D-Bus GATT.
type BlueZTransport struct {
	opts       Options
	logger     *slog.Logger
	events     chan protocol.Event
	baseCtx    context.Context
	baseCancel context.CancelFunc
	closeOnce  sync.Once
	runWg      sync.WaitGroup

	mu         sync.Mutex
	closedFlag bool
	conn       *dbus.Conn
	rxPath     dbus.ObjectPath
	txPath     dbus.ObjectPath
	devPath    dbus.ObjectPath
	connected  bool
	linkLost   chan struct{}
	lostOnce   sync.Once
	pingSeq    uint16
}

// NewBlueZTransport creates a BlueZ BLE GATT transport with automatic reconnection.
func NewBlueZTransport(opts Options) *BlueZTransport {
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &BlueZTransport{
		opts:       opts,
		logger:     logger,
		events:     make(chan protocol.Event, 16),
		baseCtx:    baseCtx,
		baseCancel: baseCancel,
	}
}

// Events returns a read-only channel of decoded 6-byte device events.
func (t *BlueZTransport) Events() <-chan protocol.Event {
	return t.events
}

// Close cancels active BLE operations, waits for Run to exit, and closes Events.
func (t *BlueZTransport) Close() error {
	t.closeOnce.Do(func() {
		t.mu.Lock()
		t.closedFlag = true
		t.mu.Unlock()
		t.baseCancel()
		t.runWg.Wait()
		t.clearConnection()
		close(t.events)
	})
	return nil
}

// Send writes a 12-byte command frame to CommandRXCharacteristic over BlueZ GATT.
func (t *BlueZTransport) Send(ctx context.Context, frame [protocol.CommandFrameSize]byte) error {
	t.mu.Lock()
	connected := t.connected
	conn := t.conn
	rxPath := t.rxPath
	t.mu.Unlock()

	if !connected || conn == nil || rxPath == "" {
		return ErrNotConnected
	}

	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	opts := map[string]dbus.Variant{"type": dbus.MakeVariant("request")}
	err := conn.Object(bluezBusName, rxPath).CallWithContext(
		callCtx,
		bluezGattChar+".WriteValue",
		0,
		frame[:],
		opts,
	).Err
	if err != nil {
		t.signalLinkLost()
		return fmt.Errorf("bletransport: write characteristic: %w", err)
	}
	return nil
}

// Run maintains the BlueZ BLE connection with exponential backoff until ctx or Close.
func (t *BlueZTransport) Run(ctx context.Context) error {
	t.mu.Lock()
	if t.closedFlag {
		t.mu.Unlock()
		return nil
	}
	t.runWg.Add(1)
	t.mu.Unlock()
	defer t.runWg.Done()

	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()
	doneWatch := make(chan struct{})
	defer close(doneWatch)
	go func() {
		select {
		case <-t.baseCtx.Done():
			runCancel()
		case <-doneWatch:
		}
	}()

	backoff := t.opts.ReconnectInitial
	consecutiveFails := 0
	for {
		if runCtx.Err() != nil {
			return nil
		}

		wasReady, err := t.connectAndServe(runCtx)
		if runCtx.Err() != nil {
			return nil
		}

		if wasReady {
			consecutiveFails = 0
			backoff = t.opts.ReconnectInitial
			if backoff <= 0 {
				backoff = time.Second
			}
			if err != nil {
				t.logger.Warn("ble link cycle ended", "error", err, "retry_in", backoff)
			}
		} else {
			consecutiveFails++
			backoff = NextBackoff(backoff, t.opts.ReconnectInitial, t.opts.ReconnectMax)
			if err != nil {
				if consecutiveFails == 1 {
					t.logger.Warn("ble device unreachable; retrying in background", "error", err, "retry_in", backoff)
				} else {
					t.logger.Debug("ble device still unreachable; retrying", "attempt", consecutiveFails, "error", err, "retry_in", backoff)
				}
			}
		}

		if !t.sleepContext(runCtx, backoff) {
			return nil
		}
	}
}

func (t *BlueZTransport) connectAndServe(ctx context.Context) (bool, error) {
	conn, err := dbus.SystemBusPrivate()
	if err != nil {
		return false, fmt.Errorf("connect system bus: %w", err)
	}
	defer conn.Close()

	if err := conn.Auth(nil); err != nil {
		return false, fmt.Errorf("auth system bus: %w", err)
	}
	if err := conn.Hello(); err != nil {
		return false, fmt.Errorf("hello system bus: %w", err)
	}

	dev, err := t.locateDevice(ctx, conn)
	if err != nil {
		return false, err
	}

	if t.opts.RequireBonding && !IsBonded(dev) {
		return false, fmt.Errorf("device %q (%s) is not bonded; pair it first with `bluetoothctl pair %s`", dev.Name, dev.Address, dev.Address)
	}

	if !dev.Connected {
		t.logger.Info("connecting to BLE device", "address", dev.Address, "name", dev.Name)
		connCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		connErr := conn.Object(bluezBusName, dev.Path).CallWithContext(connCtx, bluezDeviceIface+".Connect", 0).Err
		cancel()
		if connErr != nil {
			return false, fmt.Errorf("connect failed: %w", connErr)
		}
	}

	rxPath, txPath, err := t.waitForCharacteristics(ctx, conn, dev.Path)
	if err != nil {
		return false, err
	}

	sigCh := make(chan *dbus.Signal, 32)
	conn.Signal(sigCh)
	defer conn.RemoveSignal(sigCh)

	if err := conn.AddMatchSignalContext(
		ctx,
		dbus.WithMatchInterface(dbusPropsIface),
		dbus.WithMatchMember("PropertiesChanged"),
		dbus.WithMatchObjectPath(txPath),
	); err != nil {
		return false, fmt.Errorf("subscribe tx signal: %w", err)
	}
	if err := conn.AddMatchSignalContext(
		ctx,
		dbus.WithMatchInterface(dbusPropsIface),
		dbus.WithMatchMember("PropertiesChanged"),
		dbus.WithMatchObjectPath(dev.Path),
	); err != nil {
		return false, fmt.Errorf("subscribe device signal: %w", err)
	}

	notifyCtx, notifyCancel := context.WithTimeout(ctx, 5*time.Second)
	notifyErr := conn.Object(bluezBusName, txPath).CallWithContext(notifyCtx, bluezGattChar+".StartNotify", 0).Err
	notifyCancel()
	if notifyErr != nil {
		return false, fmt.Errorf("start notify: %w", notifyErr)
	}

	var stillConnected bool
	if propErr := conn.Object(bluezBusName, dev.Path).CallWithContext(ctx, dbusPropsIface+".Get", 0, bluezDeviceIface, "Connected").Store(&stillConnected); propErr == nil && !stillConnected {
		return false, fmt.Errorf("device disconnected during setup")
	}

	lostCh := t.setConnection(conn, dev.Path, rxPath, txPath)
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
		_ = conn.Object(bluezBusName, txPath).CallWithContext(stopCtx, bluezGattChar+".StopNotify", 0).Err
		stopCancel()
		t.clearConnection()
		if t.opts.OnDisconnect != nil {
			t.opts.OnDisconnect()
		}
	}()

	t.logger.Info("BLE GATT ready", "address", dev.Address, "rx", rxPath, "tx", txPath)
	if t.opts.OnConnect != nil {
		t.opts.OnConnect()
	}

	return true, t.serveLoop(ctx, sigCh, lostCh, dev.Path, txPath)
}

func (t *BlueZTransport) serveLoop(
	ctx context.Context,
	sigCh <-chan *dbus.Signal,
	lostCh <-chan struct{},
	devPath dbus.ObjectPath,
	txPath dbus.ObjectPath,
) error {
	var hbCh <-chan time.Time
	if t.opts.HeartbeatInterval > 0 {
		ticker := time.NewTicker(t.opts.HeartbeatInterval)
		defer ticker.Stop()
		hbCh = ticker.C
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-lostCh:
			return fmt.Errorf("write failed or link lost")
		case <-hbCh:
			t.mu.Lock()
			t.pingSeq++
			seq := t.pingSeq
			t.mu.Unlock()
			frame, err := protocol.EncodeCommand(protocol.Command{
				Opcode: protocol.OpcodePing,
				Seq:    seq,
			})
			if err != nil {
				return err
			}
			if err := t.Send(ctx, frame); err != nil {
				return fmt.Errorf("heartbeat ping: %w", err)
			}
		case sig, ok := <-sigCh:
			if !ok {
				return fmt.Errorf("dbus signal channel closed")
			}
			if sig == nil || len(sig.Body) < 2 {
				continue
			}
			changed, ok := sig.Body[1].(map[string]dbus.Variant)
			if !ok {
				continue
			}
			if sig.Path == devPath {
				if connVal, has := ExtractPropertyBool(changed, "Connected"); has && !connVal {
					return fmt.Errorf("device disconnected")
				}
			}
			if sig.Path == txPath {
				if raw, has := ExtractPropertyBytes(changed, "Value"); has {
					ev, err := protocol.DecodeEvent(raw)
					if err != nil {
						t.logger.Warn("ignored invalid device event", "error", err)
						continue
					}
					select {
					case t.events <- ev:
					case <-ctx.Done():
						return nil
					}
				}
			}
		}
	}
}

func (t *BlueZTransport) locateDevice(ctx context.Context, conn *dbus.Conn) (DeviceInfo, error) {
	objs, err := getManagedObjects(ctx, conn)
	if err != nil {
		return DeviceInfo{}, err
	}
	if dev, ok := FindDevice(objs, t.opts.DeviceName, t.opts.DeviceMAC); ok {
		return dev, nil
	}

	adapterPath, ok := FindAdapterPath(objs)
	if !ok {
		return DeviceInfo{}, fmt.Errorf("no bluetooth adapter found in BlueZ")
	}

	t.logger.Info("scanning for BLE device", "adapter", adapterPath, "name", t.opts.DeviceName, "mac", t.opts.DeviceMAC)
	adapterObj := conn.Object(bluezBusName, adapterPath)
	filter := map[string]dbus.Variant{"Transport": dbus.MakeVariant("le")}
	_ = adapterObj.CallWithContext(ctx, bluezAdapterIface+".SetDiscoveryFilter", 0, filter).Err
	if err := adapterObj.CallWithContext(ctx, bluezAdapterIface+".StartDiscovery", 0).Err; err != nil {
		return DeviceInfo{}, fmt.Errorf("start discovery: %w", err)
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = adapterObj.CallWithContext(stopCtx, bluezAdapterIface+".StopDiscovery", 0).Err
		cancel()
	}()

	deadline := time.Now().Add(discoveryTimeout)
	for time.Now().Before(deadline) {
		if !t.sleepContext(ctx, discoveryPollStep) {
			return DeviceInfo{}, ctx.Err()
		}
		objs, err := getManagedObjects(ctx, conn)
		if err != nil {
			return DeviceInfo{}, err
		}
		if dev, ok := FindDevice(objs, t.opts.DeviceName, t.opts.DeviceMAC); ok {
			return dev, nil
		}
	}
	return DeviceInfo{}, fmt.Errorf("BLE device not found (name=%q mac=%q)", t.opts.DeviceName, t.opts.DeviceMAC)
}

func (t *BlueZTransport) waitForCharacteristics(ctx context.Context, conn *dbus.Conn, devPath dbus.ObjectPath) (rxPath, txPath dbus.ObjectPath, err error) {
	deadline := time.Now().Add(servicesWaitTimeout)
	for {
		objs, err := getManagedObjects(ctx, conn)
		if err != nil {
			return "", "", err
		}
		if rx, tx, ok := FindCharacteristics(objs, devPath); ok {
			return rx, tx, nil
		}
		if time.Now().After(deadline) {
			return "", "", fmt.Errorf("timed out waiting for Telltale GATT characteristics on %s", devPath)
		}
		if !t.sleepContext(ctx, servicesPollInterval) {
			return "", "", ctx.Err()
		}
	}
}

func getManagedObjects(ctx context.Context, conn *dbus.Conn) (ManagedObjects, error) {
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	var objs ManagedObjects
	err := conn.Object(bluezBusName, "/").CallWithContext(callCtx, dbusObjectMgrIface+".GetManagedObjects", 0).Store(&objs)
	if err != nil {
		return nil, fmt.Errorf("bluez GetManagedObjects: %w", err)
	}
	return objs, nil
}

func (t *BlueZTransport) setConnection(conn *dbus.Conn, devPath, rxPath, txPath dbus.ObjectPath) chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.conn = conn
	t.devPath = devPath
	t.rxPath = rxPath
	t.txPath = txPath
	t.connected = true
	t.linkLost = make(chan struct{})
	t.lostOnce = sync.Once{}
	return t.linkLost
}

func (t *BlueZTransport) clearConnection() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.connected = false
	t.conn = nil
	t.rxPath = ""
	t.txPath = ""
	t.devPath = ""
}

func (t *BlueZTransport) signalLinkLost() {
	t.mu.Lock()
	t.connected = false
	ch := t.linkLost
	t.mu.Unlock()
	if ch != nil {
		t.lostOnce.Do(func() {
			close(ch)
		})
	}
}

func (t *BlueZTransport) sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
