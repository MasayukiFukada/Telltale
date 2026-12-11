package ruleeval

import (
	"slices"
	"sort"
	"time"

	"telltale/internal/shared/protocol"
)

// EvaluateRule finds the first matching rule for a normalized NotificationEvent.
func EvaluateRule(cfg Config, ev NotificationEvent) (CompiledRule, bool) {
	if ev.Source == "dbus" {
		if !cfg.DBus.Enabled {
			return CompiledRule{}, false
		}
		if slices.Contains(cfg.DBus.IgnoreApps, ev.AppName) {
			return CompiledRule{}, false
		}
	}

	for _, rule := range cfg.CompiledRules {
		if matchRule(rule, ev) {
			return rule, true
		}
	}
	return CompiledRule{}, false
}

func matchRule(rule CompiledRule, ev NotificationEvent) bool {
	if rule.Source != ev.Source {
		return false
	}
	if rule.Event != "" && rule.Event != ev.Event {
		return false
	}
	if rule.Urgency != "" && rule.Urgency != ev.Urgency {
		return false
	}
	if rule.AppRe != nil && !rule.AppRe.MatchString(ev.AppName) {
		return false
	}
	if rule.SummaryRe != nil && !rule.SummaryRe.MatchString(ev.Summary) {
		return false
	}
	return true
}

// IsQuietHours checks whether now falls within configured quiet hours [start, end).
func IsQuietHours(q QuietHoursConfig, now time.Time) bool {
	if !q.Enabled {
		return false
	}
	startMin, errStart := parseHHMM(q.Start)
	endMin, errEnd := parseHHMM(q.End)
	if errStart != nil || errEnd != nil || startMin == endMin {
		return false
	}

	nowMin := now.Hour()*60 + now.Minute()
	if startMin < endMin {
		return nowMin >= startMin && nowMin < endMin
	}
	return nowMin >= startMin || nowMin < endMin
}

// Queue manages active notifications ordered by priority descending, then newest first.
type Queue struct {
	items     []ActiveNotification
	nextOrder uint64
}

// NewQueue creates an empty notification priority queue.
func NewQueue() *Queue {
	return &Queue{}
}

// Enqueue inserts a notification or updates an existing entry sharing the same non-empty Key.
func (q *Queue) Enqueue(item ActiveNotification) {
	q.nextOrder++
	item.Order = q.nextOrder

	if item.Key != "" {
		for i := range q.items {
			if q.items[i].Key == item.Key {
				q.items[i] = item
				q.sort()
				return
			}
		}
	}

	q.items = append(q.items, item)
	q.sort()
}

// PurgeExpired removes all items whose TTL has elapsed at or before now.
func (q *Queue) PurgeExpired(now time.Time) bool {
	kept := q.items[:0]
	removed := false
	for _, item := range q.items {
		if isExpired(item, now) {
			removed = true
			continue
		}
		kept = append(kept, item)
	}
	clear(q.items[len(kept):])
	q.items = kept
	return removed
}

// AckTop removes and returns the highest-priority notification.
func (q *Queue) AckTop() (ActiveNotification, bool) {
	if len(q.items) == 0 {
		return ActiveNotification{}, false
	}
	top := q.items[0]
	q.items = q.items[1:]
	return top, true
}

// PopByKey removes and returns the notification matching key.
func (q *Queue) PopByKey(key string) (ActiveNotification, bool) {
	if key == "" {
		return ActiveNotification{}, false
	}
	for i := range q.items {
		if q.items[i].Key == key {
			item := q.items[i]
			q.items = append(q.items[:i], q.items[i+1:]...)
			return item, true
		}
	}
	return ActiveNotification{}, false
}

// ClearByKey removes the notification matching key, returning true if found.
func (q *Queue) ClearByKey(key string) bool {
	_, ok := q.PopByKey(key)
	return ok
}

// ClearByDesktopID removes any notification matching a non-zero desktop notification ID.
func (q *Queue) ClearByDesktopID(id uint32) bool {
	if id == 0 {
		return false
	}
	kept := q.items[:0]
	removed := false
	for _, item := range q.items {
		if item.DesktopID == id {
			removed = true
			continue
		}
		kept = append(kept, item)
	}
	clear(q.items[len(kept):])
	q.items = kept
	return removed
}

// DesktopIDs returns all non-zero desktop notification IDs currently queued.
func (q *Queue) DesktopIDs() []uint32 {
	var ids []uint32
	for _, item := range q.items {
		if item.DesktopID > 0 {
			ids = append(ids, item.DesktopID)
		}
	}
	return ids
}

// ClearAll removes all active notifications, returning true if any existed.
func (q *Queue) ClearAll() bool {
	if len(q.items) == 0 {
		return false
	}
	q.items = nil
	return true
}

// Top returns the highest-priority notification without removing it.
func (q *Queue) Top() (ActiveNotification, bool) {
	if len(q.items) == 0 {
		return ActiveNotification{}, false
	}
	return q.items[0], true
}

// Len returns the number of items currently in the queue.
func (q *Queue) Len() int {
	return len(q.items)
}

func (q *Queue) sort() {
	sort.SliceStable(q.items, func(i, j int) bool {
		a, b := q.items[i], q.items[j]
		if a.Priority != b.Priority {
			return a.Priority > b.Priority
		}
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			return a.UpdatedAt.After(b.UpdatedAt)
		}
		return a.Order > b.Order
	})
}

func isExpired(item ActiveNotification, now time.Time) bool {
	if item.TTLSec == 0 {
		return false
	}
	expiresAt := item.UpdatedAt.Add(time.Duration(item.TTLSec) * time.Second)
	return !now.Before(expiresAt)
}

func isLampTimedOut(cfg Config, item ActiveNotification, now time.Time) bool {
	if cfg.Device.LampTimeoutSec <= 0 {
		return false
	}
	timeoutAt := item.UpdatedAt.Add(time.Duration(cfg.Device.LampTimeoutSec) * time.Second)
	return !now.Before(timeoutAt)
}

func isItemEligible(cfg Config, item ActiveNotification, now time.Time) bool {
	if isExpired(item, now) {
		return false
	}
	if IsQuietHours(cfg.QuietHours, now) && cfg.QuietHours.Mode == "mute" && item.Urgency != "critical" {
		return false
	}
	return true
}

// AckVisible removes and returns the highest-priority notification currently eligible for display.
func AckVisible(cfg Config, q *Queue, now time.Time) (ActiveNotification, bool) {
	for i, item := range q.items {
		if isItemEligible(cfg, item, now) {
			q.items = append(q.items[:i], q.items[i+1:]...)
			return item, true
		}
	}
	return ActiveNotification{}, false
}

// ResolveRenderCommand selects the command to render the highest eligible active notification.
func ResolveRenderCommand(cfg Config, q *Queue, now time.Time, seq uint16) protocol.Command {
	quiet := IsQuietHours(cfg.QuietHours, now)
	brightness := uint8(cfg.Device.Brightness)
	if quiet && cfg.QuietHours.Mode == "dim" {
		brightness = uint8(cfg.QuietHours.Brightness)
	}

	for _, item := range q.items {
		if !isItemEligible(cfg, item, now) {
			continue
		}
		if isLampTimedOut(cfg, item, now) {
			return protocol.Command{
				Opcode:     protocol.OpcodeSetState,
				Seq:        seq,
				Brightness: protocol.ClampBrightness(brightness),
				Pattern:    protocol.PatternOff,
				Icon:       protocol.IconFull,
				TTLSec:     0,
			}
		}
		return protocol.Command{
			Opcode:     protocol.OpcodeSetState,
			Seq:        seq,
			R:          item.R,
			G:          item.G,
			B:          item.B,
			Brightness: protocol.ClampBrightness(brightness),
			Pattern:    item.Pattern,
			Icon:       item.Icon,
			TTLSec:     item.TTLSec,
		}
	}

	return protocol.Command{
		Opcode: protocol.OpcodeClear,
		Seq:    seq,
	}
}
