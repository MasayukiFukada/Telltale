#include <Arduino.h>
#include <FastLED.h>
#include <NimBLEDevice.h>

#include "protocol_v1.h"

namespace {

constexpr uint8_t LED_PIN = 27;
constexpr uint8_t BTN_PIN = 39;
constexpr uint8_t NUM_LEDS = 25;
constexpr uint32_t DEBOUNCE_MS = 20;
constexpr uint32_t LONG_PRESS_MS = 800;
constexpr uint32_t LED_REFRESH_MS = 20;
constexpr uint32_t DISCONNECTED_STEP_MS = 250;
constexpr size_t RX_QUEUE_CAP = 8;

constexpr uint8_t PERIMETER_INDICES[16] = {
    0, 1, 2, 3, 4,
    9, 14, 19, 24,
    23, 22, 21, 20,
    15, 10, 5,
};

struct RawRxPacket {
    uint8_t data[32];
    size_t  len;
};

struct RenderState {
    bool     active = false;
    bool     hasPending = false;
    uint8_t  r = 0;
    uint8_t  g = 0;
    uint8_t  b = 0;
    uint8_t  brightness = telltale::DEFAULT_BRIGHTNESS;
    uint8_t  pattern = telltale::PATTERN_OFF;
    uint8_t  iconId = telltale::ICON_FULL;
    uint16_t ttlSec = 0;
    uint32_t updatedAtMs = 0;
};

CRGB g_leds[NUM_LEDS];
portMUX_TYPE g_mux = portMUX_INITIALIZER_UNLOCKED;

RawRxPacket g_rxQueue[RX_QUEUE_CAP];
size_t g_rxHead = 0;
size_t g_rxTail = 0;
size_t g_rxCount = 0;

volatile bool g_bleConnected = false;
volatile bool g_connectEventPending = false;
volatile bool g_disconnectEventPending = false;

NimBLECharacteristic* g_evtTxChar = nullptr;
RenderState g_renderState;
uint8_t g_previewIndex = 0;

struct PreviewPreset {
    uint8_t r;
    uint8_t g;
    uint8_t b;
    uint8_t pattern;
    uint8_t icon;
};

constexpr PreviewPreset PREVIEW_PRESETS[] = {
    {0x00, 0xB8, 0xD4, telltale::PATTERN_RIPPLE,         telltale::ICON_FULL},     // ripple (cyan)
    {0xFF, 0xFF, 0xFF, telltale::PATTERN_RAINBOW_RIPPLE, telltale::ICON_FULL},     // rainbow_ripple
    {0xFF, 0xB8, 0x00, telltale::PATTERN_BOX_PULSE,      telltale::ICON_FULL},     // box_pulse (amber)
    {0xFF, 0xFF, 0xFF, telltale::PATTERN_RAINBOW_BOX,    telltale::ICON_FULL},     // rainbow_box
    {0xFF, 0xB8, 0x00, telltale::PATTERN_PULSE,          telltale::ICON_QUESTION}, // ai.waiting
    {0xFF, 0x2A, 0x2A, telltale::PATTERN_BLINK_FAST,     telltale::ICON_CROSS},    // ai.error
    {0x00, 0xE6, 0x76, telltale::PATTERN_SOLID,          telltale::ICON_CHECK},    // ai.done
    {0x00, 0xB8, 0xD4, telltale::PATTERN_BLINK_SLOW,     telltale::ICON_MAIL},     // chat-apps
    {0xFF, 0x00, 0xAA, telltale::PATTERN_BLINK_FAST,     telltale::ICON_ALERT},    // desktop-critical
};
constexpr size_t PREVIEW_COUNT = sizeof(PREVIEW_PRESETS) / sizeof(PREVIEW_PRESETS[0]);

class ServerCallbacks : public NimBLEServerCallbacks {
    void onConnect(NimBLEServer* /*pServer*/, NimBLEConnInfo& /*connInfo*/) override {
        portENTER_CRITICAL(&g_mux);
        g_bleConnected = true;
        g_connectEventPending = true;
        portEXIT_CRITICAL(&g_mux);
    }

    void onDisconnect(NimBLEServer* /*pServer*/, NimBLEConnInfo& /*connInfo*/, int /*reason*/) override {
        portENTER_CRITICAL(&g_mux);
        g_bleConnected = false;
        g_disconnectEventPending = true;
        portEXIT_CRITICAL(&g_mux);
        NimBLEDevice::startAdvertising();
    }
};

class RxCallbacks : public NimBLECharacteristicCallbacks {
    void onWrite(NimBLECharacteristic* pCharacteristic, NimBLEConnInfo& /*connInfo*/) override {
        NimBLEAttValue val = pCharacteristic->getValue();
        portENTER_CRITICAL(&g_mux);
        if (g_rxCount < RX_QUEUE_CAP) {
            RawRxPacket& pkt = g_rxQueue[g_rxTail];
            size_t copyLen = val.size();
            if (copyLen > sizeof(pkt.data)) {
                copyLen = sizeof(pkt.data);
            }
            if (copyLen > 0) {
                memcpy(pkt.data, val.data(), copyLen);
            }
            pkt.len = copyLen;
            g_rxTail = (g_rxTail + 1) % RX_QUEUE_CAP;
            g_rxCount++;
        }
        portEXIT_CRITICAL(&g_mux);
    }
};

void sendEventNotify(uint8_t eventType, uint16_t seq, uint8_t status) {
    if (!g_bleConnected || g_evtTxChar == nullptr) {
        return;
    }
    uint8_t frame[telltale::EVT_FRAME_SIZE];
    telltale::encodeEventFrame(eventType, seq, status, frame);
    g_evtTxChar->setValue(frame, sizeof(frame));
    g_evtTxChar->notify();
}

void drawIconFrame(uint8_t r, uint8_t g, uint8_t b, uint8_t iconId, uint8_t scale, uint8_t brightness) {
    FastLED.setBrightness(brightness);
    uint8_t safeIcon = (iconId < telltale::ICON_COUNT) ? iconId : static_cast<uint8_t>(telltale::ICON_FULL);
    CRGB color(r, g, b);
    color.nscale8_video(scale);

    for (uint8_t i = 0; i < NUM_LEDS; i++) {
        g_leds[i] = telltale::ICON_BITMAPS[safeIcon][i] ? color : CRGB::Black;
    }
    FastLED.show();
}

void clearMatrix() {
    fill_solid(g_leds, NUM_LEDS, CRGB::Black);
    FastLED.show();
}

void runBootSelfTest() {
    struct BootStep {
        uint8_t r, g, b, icon;
    };
    const BootStep steps[] = {
        {0xFF, 0xB8, 0x00, telltale::ICON_QUESTION},
        {0x00, 0xE6, 0x76, telltale::ICON_CHECK},
        {0x00, 0xB8, 0xD4, telltale::ICON_MAIL},
    };
    for (const auto& s : steps) {
        drawIconFrame(s.r, s.g, s.b, s.icon, 255, telltale::DEFAULT_BRIGHTNESS);
        delay(300);
    }
    clearMatrix();
}

uint8_t computePatternScale(uint8_t pattern, uint32_t nowMs) {
    switch (pattern) {
        case telltale::PATTERN_OFF:
            return 0;
        case telltale::PATTERN_SOLID:
            return 255;
        case telltale::PATTERN_BLINK_SLOW:
            return ((nowMs % 1500) < 750) ? 255 : 0;
        case telltale::PATTERN_BLINK_FAST:
            return ((nowMs % 400) < 200) ? 255 : 0;
        case telltale::PATTERN_PULSE: {
            uint8_t phase = static_cast<uint8_t>((nowMs / 8) & 0xFF);
            uint8_t wave = sin8(phase);
            return static_cast<uint8_t>(32 + ((static_cast<uint16_t>(wave) * 223) / 255));
        }
        default:
            return 255;
    }
}

uint8_t squareRingOfIndex(uint8_t idx) {
    uint8_t x = idx % 5;
    uint8_t y = idx / 5;
    uint8_t dx = (x >= 2) ? (x - 2) : (2 - x);
    uint8_t dy = (y >= 2) ? (y - 2) : (2 - y);
    return (dx > dy) ? dx : dy;
}

void renderSquareRings(const uint8_t ringScales[3], uint8_t r, uint8_t g, uint8_t b,
                       bool rainbow, uint8_t hueStep, uint8_t brightness, uint32_t nowMs) {
    FastLED.setBrightness(brightness);
    uint8_t baseHue = static_cast<uint8_t>((nowMs / 20) & 0xFF);
    for (uint8_t i = 0; i < NUM_LEDS; i++) {
        uint8_t ring = squareRingOfIndex(i);
        uint8_t layerScale = ringScales[ring];
        if (layerScale == 0) {
            g_leds[i] = CRGB::Black;
        } else if (rainbow) {
            g_leds[i] = CHSV(static_cast<uint8_t>(baseHue + ring * hueStep), 255, layerScale);
        } else {
            CRGB c(r, g, b);
            c.nscale8(layerScale);
            g_leds[i] = c;
        }
    }
    FastLED.show();
}

void drawSquareRippleFrame(uint8_t r, uint8_t g, uint8_t b, bool rainbow, uint8_t brightness, uint32_t nowMs) {
    uint8_t phase = static_cast<uint8_t>((nowMs / 8) & 0xFF);
    uint8_t wave = sin8(phase);
    int16_t pos = (static_cast<int16_t>(wave) * 200) / 255;

    uint8_t ringScales[3] = {0, 0, 0};
    for (uint8_t ring = 0; ring < 3; ring++) {
        int16_t ringPos = static_cast<int16_t>(ring) * 100;
        int16_t diff = pos - ringPos;
        int16_t dist = (diff >= 0) ? diff : -diff;
        if (dist < 110) {
            uint8_t raw = static_cast<uint8_t>(((110 - dist) * 255) / 110);
            ringScales[ring] = static_cast<uint8_t>((static_cast<uint16_t>(raw) * raw) / 255);
        }
    }
    renderSquareRings(ringScales, r, g, b, rainbow, 36, brightness, nowMs);
}

uint8_t computeSmoothLayerScale(int16_t value, int16_t start, int16_t end) {
    if (value <= start) {
        return 0;
    }
    if (value >= end) {
        return 255;
    }
    uint8_t raw = static_cast<uint8_t>(((value - start) * 255) / (end - start));
    return static_cast<uint8_t>((static_cast<uint16_t>(raw) * raw) / 255);
}

void drawBoxPulseFrame(uint8_t r, uint8_t g, uint8_t b, bool rainbow, uint8_t brightness, uint32_t nowMs) {
    uint8_t phase = static_cast<uint8_t>((nowMs / 8) & 0xFF);
    uint8_t wave = sin8(phase);

    uint8_t ringScales[3] = {
        computeSmoothLayerScale(wave, 40, 100),
        computeSmoothLayerScale(wave, 100, 170),
        computeSmoothLayerScale(wave, 170, 240),
    };

    renderSquareRings(ringScales, r, g, b, rainbow, 28, brightness, nowMs);
}

void drawPatternFrame(uint8_t r, uint8_t g, uint8_t b, uint8_t pattern, uint8_t iconId, uint8_t brightness, uint32_t nowMs) {
    switch (pattern) {
        case telltale::PATTERN_RIPPLE:
            drawSquareRippleFrame(r, g, b, false, brightness, nowMs);
            return;
        case telltale::PATTERN_RAINBOW_RIPPLE:
            drawSquareRippleFrame(r, g, b, true, brightness, nowMs);
            return;
        case telltale::PATTERN_BOX_PULSE:
            drawBoxPulseFrame(r, g, b, false, brightness, nowMs);
            return;
        case telltale::PATTERN_RAINBOW_BOX:
            drawBoxPulseFrame(r, g, b, true, brightness, nowMs);
            return;
        default: {
            uint8_t scale = computePatternScale(pattern, nowMs);
            drawIconFrame(r, g, b, iconId, scale, brightness);
            return;
        }
    }
}

void applyCommand(const telltale::CommandFrame& cmd, uint32_t nowMs) {
    switch (cmd.opcode) {
        case telltale::OPCODE_SET_STATE:
            g_previewIndex = 0;
            g_renderState.hasPending = true;
            g_renderState.active = (cmd.pattern != telltale::PATTERN_OFF);
            g_renderState.pattern = cmd.pattern;
            if (cmd.brightness > 0) {
                g_renderState.brightness = cmd.brightness;
            }
            if (g_renderState.active) {
                g_renderState.r = cmd.r;
                g_renderState.g = cmd.g;
                g_renderState.b = cmd.b;
                g_renderState.iconId = cmd.icon_id;
                g_renderState.ttlSec = cmd.ttl_sec;
                g_renderState.updatedAtMs = nowMs;
            } else {
                g_renderState.ttlSec = 0;
            }
            sendEventNotify(telltale::EVENT_ACK_CMD, cmd.seq, telltale::STATUS_OK);
            break;

        case telltale::OPCODE_CLEAR:
            g_previewIndex = 0;
            g_renderState.hasPending = false;
            g_renderState.active = false;
            g_renderState.pattern = telltale::PATTERN_OFF;
            g_renderState.ttlSec = 0;
            sendEventNotify(telltale::EVENT_ACK_CMD, cmd.seq, telltale::STATUS_OK);
            break;

        case telltale::OPCODE_PING:
            sendEventNotify(telltale::EVENT_PONG, cmd.seq, telltale::STATUS_OK);
            break;

        case telltale::OPCODE_SET_BRIGHTNESS:
            g_renderState.brightness = cmd.brightness;
            sendEventNotify(telltale::EVENT_ACK_CMD, cmd.seq, telltale::STATUS_OK);
            break;

        default:
            sendEventNotify(telltale::EVENT_ERROR, cmd.seq, telltale::STATUS_UNKNOWN_OPCODE);
            break;
    }
}

void processPendingBleEvents(uint32_t nowMs) {
    bool connectedEvt = false;
    bool disconnectedEvt = false;
    portENTER_CRITICAL(&g_mux);
    connectedEvt = g_connectEventPending;
    g_connectEventPending = false;
    disconnectedEvt = g_disconnectEventPending;
    g_disconnectEventPending = false;
    portEXIT_CRITICAL(&g_mux);

    if (connectedEvt) {
        g_previewIndex = 0;
        g_renderState.hasPending = false;
        g_renderState.active = false;
        g_renderState.pattern = telltale::PATTERN_OFF;
        Serial.println("[BLE] Connected");
    }
    if (disconnectedEvt) {
        g_previewIndex = 0;
        g_renderState.hasPending = false;
        g_renderState.active = false;
        g_renderState.pattern = telltale::PATTERN_OFF;
        Serial.println("[BLE] Disconnected, advertising restarted");
    }

    while (true) {
        RawRxPacket pkt{};
        bool hasPkt = false;
        portENTER_CRITICAL(&g_mux);
        if (g_rxCount > 0) {
            pkt = g_rxQueue[g_rxHead];
            g_rxHead = (g_rxHead + 1) % RX_QUEUE_CAP;
            g_rxCount--;
            hasPkt = true;
        }
        portEXIT_CRITICAL(&g_mux);

        if (!hasPkt) {
            break;
        }

        telltale::CommandFrame cmd{};
        uint8_t errStatus = telltale::STATUS_OK;
        if (!telltale::decodeCommandFrame(pkt.data, pkt.len, cmd, errStatus)) {
            uint16_t errSeq = (pkt.len >= 4)
                ? ((static_cast<uint16_t>(pkt.data[2]) << 8) | static_cast<uint16_t>(pkt.data[3]))
                : 0;
            sendEventNotify(telltale::EVENT_ERROR, errSeq, errStatus);
            continue;
        }
        applyCommand(cmd, nowMs);
    }
}

void handleButton(uint32_t nowMs) {
    static bool lastRaw = false;
    static bool stablePressed = false;
    static bool longFired = false;
    static uint32_t lastChangeMs = 0;
    static uint32_t pressStartMs = 0;

    bool raw = (digitalRead(BTN_PIN) == LOW);
    if (raw != lastRaw) {
        lastRaw = raw;
        lastChangeMs = nowMs;
    }

    if ((nowMs - lastChangeMs) >= DEBOUNCE_MS && raw != stablePressed) {
        stablePressed = raw;
        if (stablePressed) {
            pressStartMs = nowMs;
            longFired = false;
        } else if (!longFired) {
            if (g_bleConnected) {
                if (g_previewIndex > 0) {
                    g_previewIndex = (g_previewIndex + 1) % (PREVIEW_COUNT + 1);
                } else if (g_renderState.active || g_renderState.hasPending) {
                    sendEventNotify(telltale::EVENT_BUTTON_SHORT, 0, telltale::STATUS_OK);
                }
            } else {
                g_previewIndex = (g_previewIndex + 1) % (PREVIEW_COUNT + 1);
            }
            Serial.printf("[BTN] short press (ble=%d preview=%u)\n", g_bleConnected ? 1 : 0, g_previewIndex);
        }
    }

    if (stablePressed && !longFired && (nowMs - pressStartMs) >= LONG_PRESS_MS) {
        longFired = true;
        if (g_bleConnected) {
            if (g_renderState.active || g_renderState.hasPending) {
                sendEventNotify(telltale::EVENT_BUTTON_LONG, 0, telltale::STATUS_OK);
            } else if (g_previewIndex > 0) {
                g_previewIndex = 0;
            } else {
                g_previewIndex = 1;
            }
        } else {
            g_previewIndex = 0;
        }
        Serial.printf("[BTN] long press (ble=%d preview=%u)\n", g_bleConnected ? 1 : 0, g_previewIndex);
    }
}

void updateLeds(uint32_t nowMs) {
    if (g_bleConnected) {
        if (g_renderState.active && g_renderState.ttlSec > 0) {
            uint32_t ttlMs = static_cast<uint32_t>(g_renderState.ttlSec) * 1000UL;
            if ((nowMs - g_renderState.updatedAtMs) >= ttlMs) {
                g_renderState.active = false;
                g_renderState.hasPending = false;
                g_renderState.pattern = telltale::PATTERN_OFF;
            }
        }

        if (!g_renderState.active || g_renderState.pattern == telltale::PATTERN_OFF) {
            if (g_previewIndex > 0 && g_previewIndex <= PREVIEW_COUNT) {
                const PreviewPreset& p = PREVIEW_PRESETS[g_previewIndex - 1];
                uint8_t previewBrightness = (g_renderState.brightness > 0) ? g_renderState.brightness : telltale::DEFAULT_BRIGHTNESS;
                drawPatternFrame(p.r, p.g, p.b, p.pattern, p.icon, previewBrightness, nowMs);
                return;
            }
            clearMatrix();
            return;
        }
        g_previewIndex = 0;
        drawPatternFrame(g_renderState.r, g_renderState.g, g_renderState.b,
                         g_renderState.pattern, g_renderState.iconId, g_renderState.brightness, nowMs);
        return;
    }

    // Disconnected mode: local preview cycle if selected, otherwise slow red corner dot
    if (g_previewIndex > 0 && g_previewIndex <= PREVIEW_COUNT) {
        const PreviewPreset& p = PREVIEW_PRESETS[g_previewIndex - 1];
        drawPatternFrame(p.r, p.g, p.b, p.pattern, p.icon, telltale::DEFAULT_BRIGHTNESS, nowMs);
        return;
    }

    fill_solid(g_leds, NUM_LEDS, CRGB::Black);
    FastLED.setBrightness(telltale::DEFAULT_BRIGHTNESS);
    uint8_t step = static_cast<uint8_t>((nowMs / DISCONNECTED_STEP_MS) % 16);
    g_leds[PERIMETER_INDICES[step]] = CRGB(180, 0, 0);
    FastLED.show();
}

}  // namespace

void setup() {
    Serial.begin(115200);
    pinMode(BTN_PIN, INPUT);

    FastLED.addLeds<WS2812B, LED_PIN, GRB>(g_leds, NUM_LEDS);
    FastLED.setMaxPowerInVoltsAndMilliamps(telltale::MAX_POWER_MV / 1000, telltale::MAX_POWER_MA);
    FastLED.setBrightness(telltale::DEFAULT_BRIGHTNESS);
    clearMatrix();

    runBootSelfTest();

    NimBLEDevice::init("Telltale-Atom");
#if TELLTALE_REQUIRE_BONDING
    NimBLEDevice::setSecurityAuth(true, false, true);
    NimBLEDevice::setSecurityIOCap(BLE_HS_IO_NO_INPUT_OUTPUT);
#endif

    NimBLEServer* server = NimBLEDevice::createServer();
    server->setCallbacks(new ServerCallbacks());

    NimBLEService* service = server->createService(telltale::SERVICE_UUID);

    uint32_t rxProps = NIMBLE_PROPERTY::WRITE | NIMBLE_PROPERTY::WRITE_NR;
#if TELLTALE_REQUIRE_BONDING
    rxProps |= NIMBLE_PROPERTY::WRITE_ENC;
#endif
    NimBLECharacteristic* cmdRxChar = service->createCharacteristic(telltale::CMD_RX_UUID, rxProps);
    cmdRxChar->setCallbacks(new RxCallbacks());

    uint32_t txProps = NIMBLE_PROPERTY::NOTIFY | NIMBLE_PROPERTY::READ;
#if TELLTALE_REQUIRE_BONDING
    txProps |= NIMBLE_PROPERTY::READ_ENC;
#endif
    g_evtTxChar = service->createCharacteristic(telltale::EVT_TX_UUID, txProps);

    service->start();

    NimBLEAdvertising* adv = NimBLEDevice::getAdvertising();
    adv->addServiceUUID(telltale::SERVICE_UUID);
    adv->setName("Telltale-Atom");
    adv->enableScanResponse(true);
    NimBLEDevice::startAdvertising();

    Serial.println("[Telltale] Atom Matrix BLE GATT ready");
    Serial.flush();
}

void loop() {
    static uint32_t lastLedUpdateMs = 0;
    uint32_t nowMs = millis();
    processPendingBleEvents(nowMs);
    handleButton(nowMs);
    if ((nowMs - lastLedUpdateMs) >= LED_REFRESH_MS) {
        lastLedUpdateMs = nowMs;
        updateLeds(nowMs);
    }
    delay(5);
}
