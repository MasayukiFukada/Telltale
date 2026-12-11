package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	bletransport "telltale/internal/features/ble-transport"
	dbusmonitor "telltale/internal/features/dbus-monitor"
	"telltale/internal/features/notify"
	ruleeval "telltale/internal/features/rule-eval"
	"telltale/internal/shared/protocol"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "telltaled: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	configFlag := flag.String("config", "", "path to config.toml")
	dryRun := flag.Bool("dry-run", false, "log protocol frames instead of connecting via BLE")
	flag.Parse()

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home dir: %w", err)
	}
	cfgPath := ruleeval.ResolveConfigPath(*configFlag, os.Getenv, homeDir)
	cfg, err := ruleeval.LoadConfigFile(cfgPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("load config %q: %w (copy config.example.toml to this path)", cfgPath, err)
		}
		return fmt.Errorf("load config %q: %w", cfgPath, err)
	}

	sockPath, err := notify.ResolveSocketPath(cfg.Socket.Path, os.Getenv)
	if err != nil {
		return err
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	state := &daemonState{
		cfg:         cfg,
		queue:       ruleeval.NewQueue(),
		logger:      logger,
		nowFn:       time.Now,
		syncTrigger: make(chan struct{}, 1),
		closeQueue:  make(chan uint32, 64),
	}

	var transport protocol.Transport
	var bleTr *bletransport.BlueZTransport
	if *dryRun {
		transport = newLogTransport(logger)
	} else {
		bleTr = bletransport.NewBlueZTransport(bletransport.Options{
			DeviceName:        cfg.Device.Name,
			DeviceMAC:         cfg.Device.MAC,
			RequireBonding:    cfg.BLE.RequireBonding,
			ReconnectInitial:  time.Duration(cfg.BLE.ReconnectInitialMs) * time.Millisecond,
			ReconnectMax:      time.Duration(cfg.BLE.ReconnectMaxMs) * time.Millisecond,
			HeartbeatInterval: time.Duration(cfg.BLE.HeartbeatSec) * time.Second,
			Logger:            logger,
			OnConnect: func() {
				state.handleReconnect(ctx)
			},
			OnDisconnect: func() {
				logger.Warn("BLE device disconnected")
			},
		})
		transport = bleTr
	}
	state.transport = transport

	var bgWg sync.WaitGroup
	bgWg.Add(1)
	go func() {
		defer bgWg.Done()
		state.runSender(ctx)
	}()

	if bleTr != nil {
		bgWg.Add(1)
		go func() {
			defer bgWg.Done()
			if err := bleTr.Run(ctx); err != nil && ctx.Err() == nil {
				logger.Error("BLE transport loop stopped", "error", err)
			}
		}()
	}

	if cfg.DBus.Enabled && !*dryRun {
		if cfg.DBus.SyncClose {
			closer := dbusmonitor.NewSessionCloser()
			state.desktopCloser = closer
			defer closer.Close()

			bgWg.Add(1)
			go func() {
				defer bgWg.Done()
				state.runCloser(ctx)
			}()
		}
		var onClosed dbusmonitor.ClosedHandlerFunc
		if cfg.DBus.SyncClose {
			onClosed = state.handleDesktopClosed
		}
		mon := dbusmonitor.NewMonitorWithClose(state.handleDesktopNotification, onClosed)
		bgWg.Add(1)
		go func() {
			defer bgWg.Done()
			if err := mon.Run(ctx); err != nil && ctx.Err() == nil {
				logger.Warn("dbus monitor unavailable; continuing with CLI only", "error", err)
			}
		}()
	}

	srv := notify.NewServer(sockPath, state.handleIPC)
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Run(ctx)
	}()

	mode := "ble"
	if *dryRun {
		mode = "dry-run"
	}
	logger.Info("telltaled started", "mode", mode, "config", cfgPath, "socket", sockPath, "dbus_enabled", cfg.DBus.Enabled && !*dryRun)

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	eventsCh := transport.Events()

	shutdown := func() {
		_ = transport.Close()
		done := make(chan struct{})
		go func() {
			bgWg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			logger.Warn("timed out waiting for background workers to exit")
		}
	}

	for {
		select {
		case <-ctx.Done():
			logger.Info("telltaled shutting down")
			srvErr := <-errCh
			shutdown()
			return srvErr
		case now := <-ticker.C:
			state.handleTick(ctx, now)
		case ev, ok := <-eventsCh:
			if !ok {
				eventsCh = nil
				continue
			}
			state.handleDeviceEvent(ctx, ev)
		case srvErr := <-errCh:
			stop()
			shutdown()
			return srvErr
		}
	}
}

type daemonState struct {
	mu            sync.Mutex
	cfg           ruleeval.Config
	queue         *ruleeval.Queue
	nowFn         func() time.Time
	pendingForce  bool
	syncInline    bool
	syncTrigger   chan struct{}
	closeQueue    chan uint32
	desktopCloser dbusmonitor.Closer

	sendMu       sync.Mutex
	seq          uint16
	lastFrame    [protocol.CommandFrameSize]byte
	hasLastFrame bool
	transport    protocol.Transport
	logger       *slog.Logger
}

func (d *daemonState) now() time.Time {
	if d.nowFn != nil {
		return d.nowFn()
	}
	return time.Now()
}

func (d *daemonState) runSender(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.syncTrigger:
			d.flushDisplay(ctx)
		}
	}
}

func (d *daemonState) triggerSync(ctx context.Context) {
	if d.syncInline {
		d.flushDisplay(ctx)
		return
	}
	if d.syncTrigger != nil {
		select {
		case d.syncTrigger <- struct{}{}:
		default:
		}
	}
}

func (d *daemonState) handleIPC(ctx context.Context, req notify.Request) notify.Response {
	return d.handleIPCAt(ctx, req, d.now())
}

func (d *daemonState) handleIPCAt(ctx context.Context, req notify.Request, now time.Time) notify.Response {
	d.mu.Lock()
	purged := d.queue.PurgeExpired(now)
	needSync := purged
	var closeIDs []uint32
	syncClose := d.cfg.DBus.SyncClose

	var resp notify.Response
	switch req.Action {
	case notify.ActionNotify:
		ev := ruleeval.NotificationEvent{
			Source:  "cli",
			Event:   req.Event,
			Key:     req.Key,
			Summary: req.Summary,
			Urgency: req.Urgency,
		}
		rule, ok := ruleeval.EvaluateRule(d.cfg, ev)
		if !ok {
			d.logger.Info("notification ignored", "source", "cli", "event", req.Event)
			resp = notify.Response{OK: true, ActiveCount: d.queue.Len()}
			break
		}

		urgency := req.Urgency
		if urgency == "" {
			urgency = rule.Urgency
		}
		d.queue.Enqueue(ruleeval.ActiveNotification{
			Key:       req.Key,
			RuleName:  rule.Name,
			Urgency:   urgency,
			R:         rule.R,
			G:         rule.G,
			B:         rule.B,
			Pattern:   rule.ParsedPattern,
			Icon:      rule.ParsedIcon,
			Priority:  rule.Priority,
			TTLSec:    uint16(rule.TTLSec),
			UpdatedAt: now,
		})
		d.logger.Info("notification queued",
			"source", "cli",
			"rule", rule.Name,
			"priority", rule.Priority,
			"active_count", d.queue.Len(),
		)
		top, hasTop := d.queue.Top()
		if rule.TTLSec > 0 && hasTop && (req.Key == "" || top.Key == req.Key) {
			d.pendingForce = true
		}
		needSync = true
		resp = notify.Response{OK: true, ActiveCount: d.queue.Len()}

	case notify.ActionClear:
		if popped, ok := d.queue.PopByKey(req.Key); ok {
			d.logger.Info("notification cleared", "key", req.Key, "active_count", d.queue.Len())
			needSync = true
			if popped.DesktopID > 0 {
				closeIDs = []uint32{popped.DesktopID}
			}
		}
		resp = notify.Response{OK: true, ActiveCount: d.queue.Len()}

	case notify.ActionClearAll:
		ids := d.queue.DesktopIDs()
		if d.queue.ClearAll() {
			d.logger.Info("all notifications cleared", "active_count", 0)
			needSync = true
			closeIDs = ids
		}
		resp = notify.Response{OK: true, ActiveCount: d.queue.Len()}

	case notify.ActionStatus:
		resp = notify.Response{OK: true, ActiveCount: d.queue.Len()}

	default:
		resp = notify.Response{OK: false, Error: "unsupported action"}
	}
	d.mu.Unlock()

	if needSync {
		d.triggerSync(ctx)
	}
	if syncClose && len(closeIDs) > 0 {
		d.closeDesktopNotifications(ctx, closeIDs)
	}
	return resp
}

func (d *daemonState) handleDesktopNotification(ctx context.Context, n dbusmonitor.DesktopNotification) {
	d.handleDesktopNotificationAt(ctx, n, d.now())
}

func (d *daemonState) handleDesktopNotificationAt(ctx context.Context, n dbusmonitor.DesktopNotification, now time.Time) {
	d.mu.Lock()
	purged := d.queue.PurgeExpired(now)
	needSync := purged

	if n.ReplacesID > 0 && n.ReplacesID != n.ID {
		if d.queue.ClearByKey(fmt.Sprintf("dbus:%d", n.ReplacesID)) {
			needSync = true
		}
	}

	key := "dbus:" + n.AppName
	if n.ID > 0 {
		key = fmt.Sprintf("dbus:%d", n.ID)
	}
	ev := ruleeval.NotificationEvent{
		Source:  "dbus",
		Key:     key,
		AppName: n.AppName,
		Summary: n.Summary,
		Urgency: n.Urgency,
	}
	rule, ok := ruleeval.EvaluateRule(d.cfg, ev)
	if ok {
		urgency := n.Urgency
		if urgency == "" {
			urgency = rule.Urgency
		}
		d.queue.Enqueue(ruleeval.ActiveNotification{
			Key:       key,
			DesktopID: n.ID,
			RuleName:  rule.Name,
			Urgency:   urgency,
			R:         rule.R,
			G:         rule.G,
			B:         rule.B,
			Pattern:   rule.ParsedPattern,
			Icon:      rule.ParsedIcon,
			Priority:  rule.Priority,
			TTLSec:    uint16(rule.TTLSec),
			UpdatedAt: now,
		})
		d.logger.Info("notification queued",
			"source", "dbus",
			"app", n.AppName,
			"desktop_id", n.ID,
			"rule", rule.Name,
			"priority", rule.Priority,
			"active_count", d.queue.Len(),
		)
		top, hasTop := d.queue.Top()
		if rule.TTLSec > 0 && hasTop && top.Key == key {
			d.pendingForce = true
		}
		needSync = true
	}
	d.mu.Unlock()

	if needSync {
		d.triggerSync(ctx)
	}
}

func (d *daemonState) handleDesktopClosed(ctx context.Context, id uint32) {
	d.mu.Lock()
	cleared := d.queue.ClearByDesktopID(id)
	active := d.queue.Len()
	d.mu.Unlock()

	if cleared {
		d.logger.Info("notification closed on desktop", "desktop_id", id, "active_count", active)
		d.triggerSync(ctx)
	}
}

func (d *daemonState) handleReconnect(ctx context.Context) {
	d.handleReconnectAt(ctx, d.now())
}

func (d *daemonState) handleReconnectAt(ctx context.Context, now time.Time) {
	d.mu.Lock()
	d.queue.PurgeExpired(now)
	d.pendingForce = true
	d.mu.Unlock()

	d.triggerSync(ctx)
}

func (d *daemonState) handleTick(ctx context.Context, now time.Time) {
	d.mu.Lock()
	purged := d.queue.PurgeExpired(now)
	if purged {
		d.logger.Info("expired notifications purged", "active_count", d.queue.Len())
	}
	needSync := purged || d.cfg.QuietHours.Enabled || (d.cfg.Device.LampTimeoutSec > 0 && d.queue.Len() > 0)
	d.mu.Unlock()

	if needSync {
		d.triggerSync(ctx)
	}
}

func (d *daemonState) handleDeviceEvent(ctx context.Context, ev protocol.Event) {
	d.handleDeviceEventAt(ctx, ev, d.now())
}

func (d *daemonState) handleDeviceEventAt(ctx context.Context, ev protocol.Event, now time.Time) {
	d.mu.Lock()
	needSync := false
	var closeIDs []uint32
	syncClose := d.cfg.DBus.SyncClose
	switch ev.Type {
	case protocol.EventButtonShort:
		if acked, ok := ruleeval.AckVisible(d.cfg, d.queue, now); ok {
			d.logger.Info("notification acked by button", "rule", acked.RuleName, "desktop_id", acked.DesktopID, "active_count", d.queue.Len())
			needSync = true
			if acked.DesktopID > 0 {
				closeIDs = []uint32{acked.DesktopID}
			}
		}
	case protocol.EventButtonLong:
		ids := d.queue.DesktopIDs()
		if d.queue.ClearAll() {
			d.logger.Info("all notifications cleared by button", "active_count", 0)
			needSync = true
			closeIDs = ids
		}
	case protocol.EventError:
		d.logger.Warn("device reported protocol error", "seq", ev.Seq, "status", ev.Status)
	case protocol.EventAckCmd, protocol.EventPong:
		d.logger.Debug("device event received", "type", ev.Type, "seq", ev.Seq, "status", ev.Status)
	default:
		d.logger.Info("device event received", "type", ev.Type, "seq", ev.Seq, "status", ev.Status)
	}
	d.mu.Unlock()

	if needSync {
		d.triggerSync(ctx)
	}
	if syncClose && len(closeIDs) > 0 {
		d.closeDesktopNotifications(ctx, closeIDs)
	}
}

func (d *daemonState) closeDesktopNotifications(ctx context.Context, ids []uint32) {
	if d.desktopCloser == nil || len(ids) == 0 {
		return
	}
	if d.syncInline || d.closeQueue == nil {
		for _, id := range ids {
			d.closeOneDesktopNotification(ctx, id)
		}
		return
	}
	for _, id := range ids {
		if id == 0 {
			continue
		}
		select {
		case d.closeQueue <- id:
		default:
			d.logger.Warn("desktop close queue full; dropping close request", "desktop_id", id)
		}
	}
}

func (d *daemonState) runCloser(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-d.closeQueue:
			d.closeOneDesktopNotification(ctx, id)
		}
	}
}

func (d *daemonState) closeOneDesktopNotification(ctx context.Context, id uint32) {
	if id == 0 || d.desktopCloser == nil {
		return
	}
	if err := d.desktopCloser.CloseNotification(ctx, id); err != nil {
		d.logger.Warn("failed to close desktop notification", "desktop_id", id, "error", err)
		return
	}
	d.logger.Info("closed desktop notification", "desktop_id", id)
}

func (d *daemonState) flushDisplay(ctx context.Context) {
	d.sendMu.Lock()
	defer d.sendMu.Unlock()

	nextSeq := d.seq + 1

	d.mu.Lock()
	now := d.now()
	d.queue.PurgeExpired(now)
	force := d.pendingForce
	d.pendingForce = false
	cmd := ruleeval.ResolveRenderCommand(d.cfg, d.queue, now, nextSeq)
	d.mu.Unlock()

	frame, err := protocol.EncodeCommand(cmd)
	if err != nil {
		d.logger.Error("failed to encode command", "error", err)
		return
	}
	if !force && d.hasLastFrame && framesEqualIgnoringSeq(d.lastFrame, frame) {
		return
	}

	d.seq = nextSeq
	if err := d.transport.Send(ctx, frame); err != nil {
		d.hasLastFrame = false
		if errors.Is(err, bletransport.ErrNotConnected) {
			d.logger.Info("device not connected; notification queued for sync on reconnect", "seq", d.seq)
			return
		}
		d.logger.Error("failed to send command", "seq", d.seq, "error", err)
		return
	}
	d.lastFrame = frame
	d.hasLastFrame = true
}

func (d *daemonState) hasLastFrameSnapshot() bool {
	d.sendMu.Lock()
	defer d.sendMu.Unlock()
	return d.hasLastFrame
}

func framesEqualIgnoringSeq(a, b [protocol.CommandFrameSize]byte) bool {
	return a[0] == b[0] && a[1] == b[1] &&
		a[4] == b[4] && a[5] == b[5] && a[6] == b[6] &&
		a[7] == b[7] && a[8] == b[8] && a[9] == b[9] &&
		a[10] == b[10] && a[11] == b[11]
}

type logTransport struct {
	logger *slog.Logger
	events chan protocol.Event
	once   sync.Once
}

func newLogTransport(logger *slog.Logger) *logTransport {
	return &logTransport{
		logger: logger,
		events: make(chan protocol.Event),
	}
}

func (t *logTransport) Send(_ context.Context, frame [protocol.CommandFrameSize]byte) error {
	cmd, err := protocol.DecodeCommand(frame[:])
	if err != nil {
		return err
	}
	t.logger.Info("tx frame",
		"hex", hex.EncodeToString(frame[:]),
		"opcode", cmd.Opcode,
		"seq", cmd.Seq,
		"rgb", fmt.Sprintf("#%02X%02X%02X", cmd.R, cmd.G, cmd.B),
		"brightness", cmd.Brightness,
		"pattern", cmd.Pattern,
		"icon", cmd.Icon,
		"ttl_sec", cmd.TTLSec,
	)
	return nil
}

func (t *logTransport) Events() <-chan protocol.Event {
	return t.events
}

func (t *logTransport) Close() error {
	t.once.Do(func() {
		close(t.events)
	})
	return nil
}
