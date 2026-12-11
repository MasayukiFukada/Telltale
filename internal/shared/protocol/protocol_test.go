package protocol

import (
	"bytes"
	"errors"
	"testing"
)

func TestUUIDConstants(t *testing.T) {
	if ServiceUUID != "7e117a1e-0001-4000-8000-00805f9b34fb" {
		t.Fatalf("unexpected ServiceUUID: %q", ServiceUUID)
	}
	if CommandRXUUID != "7e117a1e-0002-4000-8000-00805f9b34fb" {
		t.Fatalf("unexpected CommandRXUUID: %q", CommandRXUUID)
	}
	if EventTXUUID != "7e117a1e-0003-4000-8000-00805f9b34fb" {
		t.Fatalf("unexpected EventTXUUID: %q", EventTXUUID)
	}
}

func TestEncodeCommandByteLayout(t *testing.T) {
	cmd := Command{
		Opcode:     OpcodeSetState,
		Seq:        0x1234,
		R:          0xFF,
		G:          0xB8,
		B:          0x00,
		Brightness: 40,
		Pattern:    PatternPulse,
		Icon:       IconQuestion,
		TTLSec:     0xABCD,
	}

	frame, err := EncodeCommand(cmd)
	if err != nil {
		t.Fatalf("EncodeCommand failed: %v", err)
	}

	want := [CommandFrameSize]byte{
		0x01, // version
		0x01, // opcode SET_STATE
		0x12, // seq high
		0x34, // seq low
		0xFF, // r
		0xB8, // g
		0x00, // b
		0x28, // brightness (40)
		0x04, // pattern PULSE
		0x04, // icon QUESTION
		0xAB, // ttl high
		0xCD, // ttl low
	}
	if !bytes.Equal(frame[:], want[:]) {
		t.Fatalf("frame mismatch: got %x, want %x", frame, want)
	}
}

func TestCommandRoundTripAllOpcodes(t *testing.T) {
	cases := []struct {
		name string
		cmd  Command
	}{
		{
			name: "set_state",
			cmd: Command{
				Opcode:     OpcodeSetState,
				Seq:        1,
				R:          0x00,
				G:          0xE6,
				B:          0x76,
				Brightness: 80,
				Pattern:    PatternSolid,
				Icon:       IconCheck,
				TTLSec:     30,
			},
		},
		{
			name: "clear",
			cmd: Command{
				Opcode: OpcodeClear,
				Seq:    2,
			},
		},
		{
			name: "ping",
			cmd: Command{
				Opcode: OpcodePing,
				Seq:    65535,
			},
		},
		{
			name: "set_brightness",
			cmd: Command{
				Opcode:     OpcodeSetBrightness,
				Seq:        300,
				Brightness: 10,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			frame, err := EncodeCommand(tc.cmd)
			if err != nil {
				t.Fatalf("EncodeCommand(%s) error: %v", tc.name, err)
			}
			got, err := DecodeCommand(frame[:])
			if err != nil {
				t.Fatalf("DecodeCommand(%s) error: %v", tc.name, err)
			}
			if got != tc.cmd {
				t.Fatalf("roundtrip mismatch: got %+v, want %+v", got, tc.cmd)
			}
		})
	}
}

func TestEncodeCommandInvalidFields(t *testing.T) {
	cases := []struct {
		name string
		cmd  Command
		err  error
	}{
		{
			name: "unknown_opcode",
			cmd:  Command{Opcode: Opcode(0x99)},
			err:  ErrUnknownOpcode,
		},
		{
			name: "unknown_pattern",
			cmd:  Command{Opcode: OpcodeSetState, Pattern: Pattern(0x7F)},
			err:  ErrUnknownPattern,
		},
		{
			name: "unknown_icon",
			cmd:  Command{Opcode: OpcodeSetState, Pattern: PatternSolid, Icon: Icon(0x7F)},
			err:  ErrUnknownIcon,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := EncodeCommand(tc.cmd)
			if !errors.Is(err, tc.err) {
				t.Fatalf("expected error %v, got %v", tc.err, err)
			}
		})
	}
}

func TestDecodeCommandErrors(t *testing.T) {
	for _, length := range []int{0, 11, 13} {
		_, err := DecodeCommand(make([]byte, length))
		if !errors.Is(err, ErrInvalidLength) {
			t.Fatalf("len=%d: expected ErrInvalidLength, got %v", length, err)
		}
	}

	for _, ver := range []byte{0x00, 0x02} {
		buf := []byte{ver, byte(OpcodePing), 0, 1, 0, 0, 0, 0, 0, 0, 0, 0}
		_, err := DecodeCommand(buf)
		if !errors.Is(err, ErrUnsupportedVersion) {
			t.Fatalf("ver=0x%02x: expected ErrUnsupportedVersion, got %v", ver, err)
		}
	}

	badOpcode := []byte{VersionV1, 0x55, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0}
	if _, err := DecodeCommand(badOpcode); !errors.Is(err, ErrUnknownOpcode) {
		t.Fatalf("expected ErrUnknownOpcode, got %v", err)
	}

	badPattern := []byte{VersionV1, byte(OpcodeSetState), 0, 1, 0, 0, 0, 0, 0x99, 0, 0, 0}
	if _, err := DecodeCommand(badPattern); !errors.Is(err, ErrUnknownPattern) {
		t.Fatalf("expected ErrUnknownPattern, got %v", err)
	}

	badIcon := []byte{VersionV1, byte(OpcodeSetState), 0, 1, 0, 0, 0, 0, byte(PatternSolid), 0x99, 0, 0}
	if _, err := DecodeCommand(badIcon); !errors.Is(err, ErrUnknownIcon) {
		t.Fatalf("expected ErrUnknownIcon, got %v", err)
	}
}

func TestEncodeAndDecodeEvent(t *testing.T) {
	events := []Event{
		{Type: EventAckCmd, Seq: 0x1234, Status: StatusOK},
		{Type: EventButtonShort, Seq: 0x0000, Status: StatusOK},
		{Type: EventButtonLong, Seq: 0x0000, Status: StatusOK},
		{Type: EventPong, Seq: 0x0009, Status: StatusOK},
		{Type: EventError, Seq: 0x0002, Status: StatusUnknownOpcode},
	}

	for _, ev := range events {
		frame, err := EncodeEvent(ev)
		if err != nil {
			t.Fatalf("EncodeEvent(%+v) error: %v", ev, err)
		}
		if frame[0] != VersionV1 || frame[5] != 0x00 {
			t.Fatalf("unexpected header/reserved bytes: %x", frame)
		}
		got, err := DecodeEvent(frame[:])
		if err != nil {
			t.Fatalf("DecodeEvent(%x) error: %v", frame, err)
		}
		if got != ev {
			t.Fatalf("event roundtrip mismatch: got %+v, want %+v", got, ev)
		}
	}
}

func TestDecodeEventErrors(t *testing.T) {
	for _, length := range []int{0, 5, 7} {
		_, err := DecodeEvent(make([]byte, length))
		if !errors.Is(err, ErrInvalidLength) {
			t.Fatalf("len=%d: expected ErrInvalidLength, got %v", length, err)
		}
	}

	badVer := []byte{0x02, byte(EventAckCmd), 0, 1, 0, 0}
	if _, err := DecodeEvent(badVer); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("expected ErrUnsupportedVersion, got %v", err)
	}

	badType := []byte{VersionV1, 0x01, 0, 1, 0, 0}
	if _, err := DecodeEvent(badType); !errors.Is(err, ErrUnknownEventType) {
		t.Fatalf("expected ErrUnknownEventType, got %v", err)
	}

	if _, err := EncodeEvent(Event{Type: EventType(0x99)}); !errors.Is(err, ErrUnknownEventType) {
		t.Fatalf("expected ErrUnknownEventType on encode")
	}
}

func TestParseHexColor(t *testing.T) {
	valid := []struct {
		in      string
		r, g, b uint8
	}{
		{"#FFB800", 0xFF, 0xB8, 0x00},
		{"#000000", 0x00, 0x00, 0x00},
		{"#ffffff", 0xFF, 0xFF, 0xFF},
		{"#00b8d4", 0x00, 0xB8, 0xD4},
	}
	for _, tc := range valid {
		r, g, b, err := ParseHexColor(tc.in)
		if err != nil {
			t.Fatalf("ParseHexColor(%q) unexpected error: %v", tc.in, err)
		}
		if r != tc.r || g != tc.g || b != tc.b {
			t.Fatalf("ParseHexColor(%q) = (%d,%d,%d), want (%d,%d,%d)", tc.in, r, g, b, tc.r, tc.g, tc.b)
		}
	}

	invalid := []string{"", "FFB800", "#FFF", "#GGGGGG", "#1234567", "#12345Z"}
	for _, in := range invalid {
		if _, _, _, err := ParseHexColor(in); err == nil {
			t.Fatalf("ParseHexColor(%q) expected error, got nil", in)
		}
	}
}

func TestParsePatternAndIcon(t *testing.T) {
	patterns := map[string]Pattern{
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
	for k, want := range patterns {
		got, err := ParsePattern(k)
		if err != nil || got != want {
			t.Fatalf("ParsePattern(%q) = (%v, %v), want (%v, nil)", k, got, err, want)
		}
	}
	if _, err := ParsePattern("rainbow"); !errors.Is(err, ErrUnknownPattern) {
		t.Fatalf("expected ErrUnknownPattern, got %v", err)
	}

	icons := map[string]Icon{
		"full":     IconFull,
		"dot":      IconDot,
		"check":    IconCheck,
		"cross":    IconCross,
		"question": IconQuestion,
		"alert":    IconAlert,
		"mail":     IconMail,
	}
	for k, want := range icons {
		got, err := ParseIcon(k)
		if err != nil || got != want {
			t.Fatalf("ParseIcon(%q) = (%v, %v), want (%v, nil)", k, got, err, want)
		}
	}
	if _, err := ParseIcon("star"); !errors.Is(err, ErrUnknownIcon) {
		t.Fatalf("expected ErrUnknownIcon, got %v", err)
	}
}

func TestEncodeDecodeNewSquarePatterns(t *testing.T) {
	patterns := []Pattern{
		PatternRipple,
		PatternRainbowRipple,
		PatternBoxPulse,
		PatternRainbowBox,
	}
	for _, pat := range patterns {
		cmd := Command{
			Opcode:     OpcodeSetState,
			Seq:        42,
			R:          0x00,
			G:          0xB8,
			B:          0xD4,
			Brightness: 96,
			Pattern:    pat,
			Icon:       IconFull,
			TTLSec:     10,
		}
		frame, err := EncodeCommand(cmd)
		if err != nil {
			t.Fatalf("EncodeCommand(%v) failed: %v", pat, err)
		}
		got, err := DecodeCommand(frame[:])
		if err != nil {
			t.Fatalf("DecodeCommand(%v) failed: %v", pat, err)
		}
		if got != cmd {
			t.Fatalf("roundtrip mismatch for %v: got %+v, want %+v", pat, got, cmd)
		}
	}

	if _, err := EncodeCommand(Command{Opcode: OpcodeSetState, Pattern: Pattern(0x09)}); !errors.Is(err, ErrUnknownPattern) {
		t.Fatalf("expected ErrUnknownPattern for 0x09 on encode, got %v", err)
	}
	outOfRange := []byte{VersionV1, byte(OpcodeSetState), 0, 1, 0, 0, 0, 0, 0x09, 0, 0, 0}
	if _, err := DecodeCommand(outOfRange); !errors.Is(err, ErrUnknownPattern) {
		t.Fatalf("expected ErrUnknownPattern for 0x09 on decode, got %v", err)
	}
}

func TestClampBrightness(t *testing.T) {
	cases := []struct {
		in   uint8
		want uint8
	}{
		{0, 0},
		{1, 1},
		{203, 203},
		{204, 204},
		{205, 204},
		{255, 204},
	}
	for _, tc := range cases {
		if got := ClampBrightness(tc.in); got != tc.want {
			t.Fatalf("ClampBrightness(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}
