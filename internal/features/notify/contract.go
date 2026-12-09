// Package notify provides the local Unix domain socket IPC contract, server, and client.
package notify

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxPayloadBytes = 4096
	MaxEventLen     = 128
	MaxKeyLen       = 128
	MaxSummaryLen   = 512

	ActionNotify   = "notify"
	ActionClear    = "clear"
	ActionClearAll = "clear_all"
	ActionStatus   = "status"
)

var ErrInvalidRequest = errors.New("notify: invalid request")

// Request represents a single IPC command sent from telltale CLI to telltaled.
type Request struct {
	Action  string `json:"action"`
	Event   string `json:"event,omitempty"`
	Key     string `json:"key,omitempty"`
	Summary string `json:"summary,omitempty"`
	Urgency string `json:"urgency,omitempty"`
}

// Response represents the daemon reply to an IPC request.
type Response struct {
	OK          bool   `json:"ok"`
	Error       string `json:"error,omitempty"`
	ActiveCount int    `json:"active_count"`
}

// HandlerFunc handles a validated IPC Request.
type HandlerFunc func(ctx context.Context, req Request) Response

// ValidateRequest validates action, field lengths, UTF-8 validity, control characters, and urgency.
func ValidateRequest(req Request) error {
	switch req.Action {
	case ActionNotify, ActionClear, ActionClearAll, ActionStatus:
	default:
		return fmt.Errorf("%w: unknown action %q", ErrInvalidRequest, req.Action)
	}

	if req.Action == ActionNotify && strings.TrimSpace(req.Event) == "" {
		return fmt.Errorf("%w: event is required for notify action", ErrInvalidRequest)
	}
	if req.Action == ActionClear && strings.TrimSpace(req.Key) == "" {
		return fmt.Errorf("%w: key is required for clear action", ErrInvalidRequest)
	}

	if err := validateTextField("event", req.Event, MaxEventLen); err != nil {
		return err
	}
	if err := validateTextField("key", req.Key, MaxKeyLen); err != nil {
		return err
	}
	if err := validateTextField("summary", req.Summary, MaxSummaryLen); err != nil {
		return err
	}

	switch req.Urgency {
	case "", "low", "normal", "critical":
	default:
		return fmt.Errorf("%w: invalid urgency %q", ErrInvalidRequest, req.Urgency)
	}

	return nil
}

func validateTextField(name, val string, maxBytes int) error {
	if len(val) > maxBytes {
		return fmt.Errorf("%w: %s exceeds max length %d", ErrInvalidRequest, name, maxBytes)
	}
	if !utf8.ValidString(val) {
		return fmt.Errorf("%w: %s contains invalid UTF-8", ErrInvalidRequest, name)
	}
	for _, r := range val {
		if unicode.IsControl(r) {
			return fmt.Errorf("%w: %s contains control character", ErrInvalidRequest, name)
		}
	}
	return nil
}
