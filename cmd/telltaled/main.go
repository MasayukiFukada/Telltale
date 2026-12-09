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

	if !*dryRun {
		return fmt.Errorf("BLE transport is scheduled for Phase 3; run with --dry-run to test rule engine and Unix socket")
	}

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
	transport := newLogTransport(logger)
	defer transport.Close()

	state := &daemonState{
		cfg:       cfg,
		queue:     ruleeval.NewQueue(),
		transport: transport,
		logger:    logger,
		nowFn:     time.Now,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	srv := notify.NewServer(sockPath, state.handleIPC)
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Run(ctx)
	}()

	logger.Info("telltaled started", "mode", "dry-run", "config", cfgPath, "socket", sockPath)

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	eventsCh := transport.Events()

	for {
		select {
		case <-ctx.Done():
			logger.Info("telltaled shutting down")
			return <-errCh
		case now := <-ticker.C:
			state.handleTick(ctx, now)
		case ev, ok := <-eventsCh:
			if !ok {
				eventsCh = nil
				continue
			}
			state.handleDeviceEvent(ctx, ev)
		case srvErr := <-errCh:
			return srvErr
		}
	}
}

type daemonState struct {
	mu           sync.Mutex
	cfg          ruleeval.Config
	queue        *ruleeval.Queue
	seq          uint16
	lastFrame    [protocol.CommandFrameSize]byte
	hasLastFrame bool
	transport    protocol.Transport
	logger       *slog.Logger
	nowFn        func() time.Time
}

func (d *daemonState) now() time.Time {
	if d.nowFn != nil {
		return d.nowFn()
	}
	return time.Now()
}

func (d *daemonState) handleIPC(ctx context.Context, req notify.Request) notify.Response {
	return d.handleIPCAt(ctx, req, d.now())
}

func (d *daemonState) handleIPCAt(ctx context.Context, req notify.Request, now time.Time) notify.Response {
	d.mu.Lock()
	defer d.mu.Unlock()

	purged := d.queue.PurgeExpired(now)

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
			if purged {
				d.syncDisplayLocked(ctx, now, false)
			}
			return notify.Response{OK: true, ActiveCount: d.queue.Len()}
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
		forceSend := rule.TTLSec > 0 && hasTop && (req.Key == "" || top.Key == req.Key)
		d.syncDisplayLocked(ctx, now, forceSend)
		return notify.Response{OK: true, ActiveCount: d.queue.Len()}

	case notify.ActionClear:
		if d.queue.ClearByKey(req.Key) || purged {
			d.logger.Info("notification cleared", "key", req.Key, "active_count", d.queue.Len())
			d.syncDisplayLocked(ctx, now, false)
		}
		return notify.Response{OK: true, ActiveCount: d.queue.Len()}

	case notify.ActionClearAll:
		if d.queue.ClearAll() || purged {
			d.logger.Info("all notifications cleared", "active_count", 0)
			d.syncDisplayLocked(ctx, now, false)
		}
		return notify.Response{OK: true, ActiveCount: d.queue.Len()}

	case notify.ActionStatus:
		if purged {
			d.syncDisplayLocked(ctx, now, false)
		}
		return notify.Response{OK: true, ActiveCount: d.queue.Len()}

	default:
		return notify.Response{OK: false, Error: "unsupported action"}
	}
}

func (d *daemonState) handleTick(ctx context.Context, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()

	purged := d.queue.PurgeExpired(now)
	if purged {
		d.logger.Info("expired notifications purged", "active_count", d.queue.Len())
	}
	if purged || d.cfg.QuietHours.Enabled {
		d.syncDisplayLocked(ctx, now, false)
	}
}

func (d *daemonState) handleDeviceEvent(ctx context.Context, ev protocol.Event) {
	d.handleDeviceEventAt(ctx, ev, d.now())
}

func (d *daemonState) handleDeviceEventAt(ctx context.Context, ev protocol.Event, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()

	switch ev.Type {
	case protocol.EventButtonShort:
		if acked, ok := ruleeval.AckVisible(d.cfg, d.queue, now); ok {
			d.logger.Info("notification acked by button", "rule", acked.RuleName, "active_count", d.queue.Len())
			d.syncDisplayLocked(ctx, now, false)
		}
	case protocol.EventButtonLong:
		if d.queue.ClearAll() {
			d.logger.Info("all notifications cleared by button", "active_count", 0)
			d.syncDisplayLocked(ctx, now, false)
		}
	default:
		d.logger.Info("device event received", "type", ev.Type, "seq", ev.Seq, "status", ev.Status)
	}
}

func (d *daemonState) syncDisplayLocked(ctx context.Context, now time.Time, forceSend bool) {
	nextSeq := d.seq + 1
	cmd := ruleeval.ResolveRenderCommand(d.cfg, d.queue, now, nextSeq)
	frame, err := protocol.EncodeCommand(cmd)
	if err != nil {
		d.logger.Error("failed to encode command", "error", err)
		return
	}
	if !forceSend && d.hasLastFrame && framesEqualIgnoringSeq(d.lastFrame, frame) {
		return
	}

	d.seq = nextSeq
	if err := d.transport.Send(ctx, frame); err != nil {
		d.logger.Error("failed to send command", "seq", d.seq, "error", err)
		return
	}
	d.lastFrame = frame
	d.hasLastFrame = true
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
