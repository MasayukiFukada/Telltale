#pragma once

#include <stddef.h>
#include <stdint.h>

namespace telltale {

static constexpr const char* SERVICE_UUID = "7e117a1e-0001-4000-8000-00805f9b34fb";
static constexpr const char* CMD_RX_UUID  = "7e117a1e-0002-4000-8000-00805f9b34fb";
static constexpr const char* EVT_TX_UUID  = "7e117a1e-0003-4000-8000-00805f9b34fb";

static constexpr uint8_t VERSION_V1          = 0x01;
static constexpr size_t  CMD_FRAME_SIZE      = 12;
static constexpr size_t  EVT_FRAME_SIZE      = 6;
static constexpr uint8_t MAX_SAFE_BRIGHTNESS = 204;  // 80% of 255
static constexpr uint8_t DEFAULT_BRIGHTNESS  = 96;
static constexpr uint16_t MAX_POWER_MV       = 5000;
static constexpr uint16_t MAX_POWER_MA       = 300;  // 1.5W thermal protection cap

enum Opcode : uint8_t {
    OPCODE_SET_STATE      = 0x01,
    OPCODE_CLEAR          = 0x02,
    OPCODE_PING           = 0x03,
    OPCODE_SET_BRIGHTNESS = 0x04,
};

enum Pattern : uint8_t {
    PATTERN_OFF            = 0x00,
    PATTERN_SOLID          = 0x01,
    PATTERN_BLINK_SLOW     = 0x02,
    PATTERN_BLINK_FAST     = 0x03,
    PATTERN_PULSE          = 0x04,
    PATTERN_RIPPLE         = 0x05,
    PATTERN_RAINBOW_RIPPLE = 0x06,
    PATTERN_BOX_PULSE      = 0x07,
    PATTERN_RAINBOW_BOX    = 0x08,
    PATTERN_MAX            = PATTERN_RAINBOW_BOX,
};

enum Icon : uint8_t {
    ICON_FULL     = 0x00,
    ICON_DOT      = 0x01,
    ICON_CHECK    = 0x02,
    ICON_CROSS    = 0x03,
    ICON_QUESTION = 0x04,
    ICON_ALERT    = 0x05,
    ICON_MAIL     = 0x06,
    ICON_COUNT    = 7,
};

enum EventType : uint8_t {
    EVENT_ACK_CMD      = 0x81,
    EVENT_BUTTON_SHORT = 0x82,
    EVENT_BUTTON_LONG  = 0x83,
    EVENT_PONG         = 0x84,
    EVENT_ERROR        = 0x8F,
};

enum StatusCode : uint8_t {
    STATUS_OK                  = 0x00,
    STATUS_UNSUPPORTED_VERSION = 0x01,
    STATUS_INVALID_LENGTH      = 0x02,
    STATUS_UNKNOWN_OPCODE      = 0x03,
};

struct CommandFrame {
    uint8_t  opcode;
    uint16_t seq;
    uint8_t  r;
    uint8_t  g;
    uint8_t  b;
    uint8_t  brightness;
    uint8_t  pattern;
    uint8_t  icon_id;
    uint16_t ttl_sec;
};

inline uint8_t clampBrightness(uint8_t b) {
    return (b > MAX_SAFE_BRIGHTNESS) ? MAX_SAFE_BRIGHTNESS : b;
}

inline bool isValidOpcode(uint8_t op) {
    return op >= OPCODE_SET_STATE && op <= OPCODE_SET_BRIGHTNESS;
}

inline bool decodeCommandFrame(const uint8_t* buf, size_t len, CommandFrame& out, uint8_t& errStatus) {
    if (len != CMD_FRAME_SIZE) {
        errStatus = STATUS_INVALID_LENGTH;
        return false;
    }
    if (buf[0] != VERSION_V1) {
        errStatus = STATUS_UNSUPPORTED_VERSION;
        return false;
    }
    if (!isValidOpcode(buf[1])) {
        errStatus = STATUS_UNKNOWN_OPCODE;
        return false;
    }

    out.opcode     = buf[1];
    out.seq        = (static_cast<uint16_t>(buf[2]) << 8) | static_cast<uint16_t>(buf[3]);
    out.r          = buf[4];
    out.g          = buf[5];
    out.b          = buf[6];
    out.brightness = clampBrightness(buf[7]);
    out.pattern    = (buf[8] <= PATTERN_MAX) ? buf[8] : static_cast<uint8_t>(PATTERN_SOLID);
    out.icon_id    = (buf[9] < ICON_COUNT) ? buf[9] : static_cast<uint8_t>(ICON_FULL);
    out.ttl_sec    = (static_cast<uint16_t>(buf[10]) << 8) | static_cast<uint16_t>(buf[11]);
    errStatus      = STATUS_OK;
    return true;
}

inline void encodeEventFrame(uint8_t eventType, uint16_t seq, uint8_t status, uint8_t out[EVT_FRAME_SIZE]) {
    out[0] = VERSION_V1;
    out[1] = eventType;
    out[2] = static_cast<uint8_t>((seq >> 8) & 0xFF);
    out[3] = static_cast<uint8_t>(seq & 0xFF);
    out[4] = status;
    out[5] = 0x00;
}

// 5x5 row-major LED bitmaps for Atom Matrix (index 0 = top-left, 24 = bottom-right)
static constexpr uint8_t ICON_BITMAPS[ICON_COUNT][25] = {
    // 0: FULL
    {
        1, 1, 1, 1, 1,
        1, 1, 1, 1, 1,
        1, 1, 1, 1, 1,
        1, 1, 1, 1, 1,
        1, 1, 1, 1, 1,
    },
    // 1: DOT (center 3x3)
    {
        0, 0, 0, 0, 0,
        0, 1, 1, 1, 0,
        0, 1, 1, 1, 0,
        0, 1, 1, 1, 0,
        0, 0, 0, 0, 0,
    },
    // 2: CHECK
    {
        0, 0, 0, 0, 0,
        0, 0, 0, 0, 1,
        0, 0, 0, 1, 0,
        1, 0, 1, 0, 0,
        0, 1, 0, 0, 0,
    },
    // 3: CROSS
    {
        1, 0, 0, 0, 1,
        0, 1, 0, 1, 0,
        0, 0, 1, 0, 0,
        0, 1, 0, 1, 0,
        1, 0, 0, 0, 1,
    },
    // 4: QUESTION
    {
        0, 1, 1, 1, 0,
        1, 0, 0, 0, 1,
        0, 0, 1, 1, 0,
        0, 0, 0, 0, 0,
        0, 0, 1, 0, 0,
    },
    // 5: ALERT
    {
        0, 0, 1, 0, 0,
        0, 0, 1, 0, 0,
        0, 0, 1, 0, 0,
        0, 0, 0, 0, 0,
        0, 0, 1, 0, 0,
    },
    // 6: MAIL
    {
        1, 1, 1, 1, 1,
        1, 1, 0, 1, 1,
        1, 0, 1, 0, 1,
        1, 0, 0, 0, 1,
        1, 1, 1, 1, 1,
    },
};

}  // namespace telltale
