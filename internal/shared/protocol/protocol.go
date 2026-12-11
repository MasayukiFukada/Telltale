// Package protocol defines the transport-independent v1 binary protocol and BLE GATT UUIDs for Telltale.
package protocol

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
)

const (
	// ServiceUUID is the primary BLE GATT service UUID for Telltale.
	ServiceUUID = "7e117a1e-0001-4000-8000-00805f9b34fb"
	// CommandRXUUID is the characteristic UUID used by the host to write 12-byte command frames.
	CommandRXUUID = "7e117a1e-0002-4000-8000-00805f9b34fb"
	// EventTXUUID is the characteristic UUID used by the device to notify 6-byte event frames.
	EventTXUUID = "7e117a1e-0003-4000-8000-00805f9b34fb"

	// VersionV1 identifies protocol version 1.
	VersionV1 uint8 = 0x01

	// CommandFrameSize is the fixed byte length of host-to-device frames.
	CommandFrameSize = 12
	// EventFrameSize is the fixed byte length of device-to-host frames.
	EventFrameSize = 6

	// MaxSafeBrightness enforces the WS2812C thermal protection cap (80% of 255) documented in protocol.md.
	MaxSafeBrightness uint8 = 204
)

var (
	ErrInvalidLength      = errors.New("protocol: invalid frame length")
	ErrUnsupportedVersion = errors.New("protocol: unsupported protocol version")
	ErrUnknownOpcode      = errors.New("protocol: unknown opcode")
	ErrUnknownPattern     = errors.New("protocol: unknown pattern")
	ErrUnknownIcon        = errors.New("protocol: unknown icon")
	ErrUnknownEventType   = errors.New("protocol: unknown event type")
	ErrInvalidColor       = errors.New("protocol: invalid hex color")
)

// Opcode identifies a host-to-device command operation.
type Opcode uint8

const (
	OpcodeSetState      Opcode = 0x01
	OpcodeClear         Opcode = 0x02
	OpcodePing          Opcode = 0x03
	OpcodeSetBrightness Opcode = 0x04
)

func (o Opcode) valid() bool {
	switch o {
	case OpcodeSetState, OpcodeClear, OpcodePing, OpcodeSetBrightness:
		return true
	default:
		return false
	}
}

// Pattern identifies an LED animation mode.
type Pattern uint8

const (
	PatternOff           Pattern = 0x00
	PatternSolid         Pattern = 0x01
	PatternBlinkSlow     Pattern = 0x02
	PatternBlinkFast     Pattern = 0x03
	PatternPulse         Pattern = 0x04
	PatternRipple        Pattern = 0x05
	PatternRainbowRipple Pattern = 0x06
	PatternBoxPulse      Pattern = 0x07
	PatternRainbowBox    Pattern = 0x08
)

func (p Pattern) valid() bool {
	return p <= PatternRainbowBox
}

var patternNames = map[string]Pattern{
	"off":            PatternOff,
	"solid":          PatternSolid,
	"blink_slow":     PatternBlinkSlow,
	"blink_fast":     PatternBlinkFast,
	"pulse":          PatternPulse,
	"ripple":         PatternRipple,
	"rainbow_ripple": PatternRainbowRipple,
	"box_pulse":      PatternBoxPulse,
	"rainbow_box":    PatternRainbowBox,
}

// ParsePattern converts a configuration string to a Pattern value.
func ParsePattern(s string) (Pattern, error) {
	p, ok := patternNames[s]
	if !ok {
		return 0, fmt.Errorf("%w: %q", ErrUnknownPattern, s)
	}
	return p, nil
}

// Icon identifies a 5x5 LED matrix glyph.
type Icon uint8

const (
	IconFull     Icon = 0x00
	IconDot      Icon = 0x01
	IconCheck    Icon = 0x02
	IconCross    Icon = 0x03
	IconQuestion Icon = 0x04
	IconAlert    Icon = 0x05
	IconMail     Icon = 0x06
)

func (i Icon) valid() bool {
	return i <= IconMail
}

var iconNames = map[string]Icon{
	"full":     IconFull,
	"dot":      IconDot,
	"check":    IconCheck,
	"cross":    IconCross,
	"question": IconQuestion,
	"alert":    IconAlert,
	"mail":     IconMail,
}

// ParseIcon converts a configuration string to an Icon value.
func ParseIcon(s string) (Icon, error) {
	ic, ok := iconNames[s]
	if !ok {
		return 0, fmt.Errorf("%w: %q", ErrUnknownIcon, s)
	}
	return ic, nil
}

// EventType identifies a device-to-host notification type.
type EventType uint8

const (
	EventAckCmd      EventType = 0x81
	EventButtonShort EventType = 0x82
	EventButtonLong  EventType = 0x83
	EventPong        EventType = 0x84
	EventError       EventType = 0x8F
)

func (e EventType) valid() bool {
	switch e {
	case EventAckCmd, EventButtonShort, EventButtonLong, EventPong, EventError:
		return true
	default:
		return false
	}
}

// StatusCode reports command handling status from the device.
type StatusCode uint8

const (
	StatusOK                 StatusCode = 0x00
	StatusUnsupportedVersion StatusCode = 0x01
	StatusInvalidLength      StatusCode = 0x02
	StatusUnknownOpcode      StatusCode = 0x03
)

// Command represents a decoded 12-byte host-to-device frame.
type Command struct {
	Opcode     Opcode
	Seq        uint16
	R          uint8
	G          uint8
	B          uint8
	Brightness uint8
	Pattern    Pattern
	Icon       Icon
	TTLSec     uint16
}

// Event represents a decoded 6-byte device-to-host frame.
type Event struct {
	Type   EventType
	Seq    uint16
	Status StatusCode
}

// Transport abstracts the physical link to the Atom Matrix device.
type Transport interface {
	Send(ctx context.Context, frame [CommandFrameSize]byte) error
	Events() <-chan Event
	Close() error
}

// ClampBrightness limits host-requested brightness to MaxSafeBrightness.
func ClampBrightness(b uint8) uint8 {
	if b > MaxSafeBrightness {
		return MaxSafeBrightness
	}
	return b
}

// ParseHexColor parses a strict "#RRGGBB" color string into RGB components.
func ParseHexColor(s string) (r, g, b uint8, err error) {
	if len(s) != 7 || s[0] != '#' {
		return 0, 0, 0, fmt.Errorf("%w: %q", ErrInvalidColor, s)
	}
	rv, err := strconv.ParseUint(s[1:3], 16, 8)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("%w: %q", ErrInvalidColor, s)
	}
	gv, err := strconv.ParseUint(s[3:5], 16, 8)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("%w: %q", ErrInvalidColor, s)
	}
	bv, err := strconv.ParseUint(s[5:7], 16, 8)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("%w: %q", ErrInvalidColor, s)
	}
	return uint8(rv), uint8(gv), uint8(bv), nil
}

// EncodeCommand serializes a Command into a 12-byte big-endian v1 frame.
func EncodeCommand(cmd Command) ([CommandFrameSize]byte, error) {
	var frame [CommandFrameSize]byte
	if !cmd.Opcode.valid() {
		return frame, fmt.Errorf("%w: 0x%02x", ErrUnknownOpcode, uint8(cmd.Opcode))
	}
	if !cmd.Pattern.valid() {
		return frame, fmt.Errorf("%w: 0x%02x", ErrUnknownPattern, uint8(cmd.Pattern))
	}
	if !cmd.Icon.valid() {
		return frame, fmt.Errorf("%w: 0x%02x", ErrUnknownIcon, uint8(cmd.Icon))
	}

	frame[0] = VersionV1
	frame[1] = byte(cmd.Opcode)
	binary.BigEndian.PutUint16(frame[2:4], cmd.Seq)
	frame[4] = cmd.R
	frame[5] = cmd.G
	frame[6] = cmd.B
	frame[7] = cmd.Brightness
	frame[8] = byte(cmd.Pattern)
	frame[9] = byte(cmd.Icon)
	binary.BigEndian.PutUint16(frame[10:12], cmd.TTLSec)
	return frame, nil
}

// DecodeCommand validates and deserializes a 12-byte v1 command frame.
func DecodeCommand(raw []byte) (Command, error) {
	if len(raw) != CommandFrameSize {
		return Command{}, fmt.Errorf("%w: got %d, want %d", ErrInvalidLength, len(raw), CommandFrameSize)
	}
	if raw[0] != VersionV1 {
		return Command{}, fmt.Errorf("%w: 0x%02x", ErrUnsupportedVersion, raw[0])
	}

	cmd := Command{
		Opcode:     Opcode(raw[1]),
		Seq:        binary.BigEndian.Uint16(raw[2:4]),
		R:          raw[4],
		G:          raw[5],
		B:          raw[6],
		Brightness: raw[7],
		Pattern:    Pattern(raw[8]),
		Icon:       Icon(raw[9]),
		TTLSec:     binary.BigEndian.Uint16(raw[10:12]),
	}
	if !cmd.Opcode.valid() {
		return Command{}, fmt.Errorf("%w: 0x%02x", ErrUnknownOpcode, raw[1])
	}
	if !cmd.Pattern.valid() {
		return Command{}, fmt.Errorf("%w: 0x%02x", ErrUnknownPattern, raw[8])
	}
	if !cmd.Icon.valid() {
		return Command{}, fmt.Errorf("%w: 0x%02x", ErrUnknownIcon, raw[9])
	}
	return cmd, nil
}

// EncodeEvent serializes an Event into a 6-byte big-endian v1 frame.
func EncodeEvent(ev Event) ([EventFrameSize]byte, error) {
	var frame [EventFrameSize]byte
	if !ev.Type.valid() {
		return frame, fmt.Errorf("%w: 0x%02x", ErrUnknownEventType, uint8(ev.Type))
	}

	frame[0] = VersionV1
	frame[1] = byte(ev.Type)
	binary.BigEndian.PutUint16(frame[2:4], ev.Seq)
	frame[4] = byte(ev.Status)
	frame[5] = 0x00
	return frame, nil
}

// DecodeEvent validates and deserializes a 6-byte v1 event frame.
func DecodeEvent(raw []byte) (Event, error) {
	if len(raw) != EventFrameSize {
		return Event{}, fmt.Errorf("%w: got %d, want %d", ErrInvalidLength, len(raw), EventFrameSize)
	}
	if raw[0] != VersionV1 {
		return Event{}, fmt.Errorf("%w: 0x%02x", ErrUnsupportedVersion, raw[0])
	}

	ev := Event{
		Type:   EventType(raw[1]),
		Seq:    binary.BigEndian.Uint16(raw[2:4]),
		Status: StatusCode(raw[4]),
	}
	if !ev.Type.valid() {
		return Event{}, fmt.Errorf("%w: 0x%02x", ErrUnknownEventType, raw[1])
	}
	return ev, nil
}
