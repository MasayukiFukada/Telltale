# Telltale BLE / バイナリ通信プロトコル仕様書 (v1)

- **プロトコルバージョン**: `v1` (`0x01`)
- **基準日**: 2026-12-11

---

## 1. 設計方針

- **固定長・省バイト設計**: BLE 4.x のデフォルト ATT MTU（ペイロード上限 20 バイト）に確実に収まる固定長バイナリフレームを採用し、パケット分割や再構成の複雑さを排除する。
- **トランスポート非依存**: フレーム構造自体はバイト列として完結しており、初期実装の BLE GATT に加えて、将来 USB シリアル等へ載せ替える場合も同一のコマンド体系を再利用できる。
- **エンディアン**: 複数バイト整数はすべて **Big-Endian（ネットワークバイトオーダ）** とする。

---

## 2. BLE GATT プロファイル定義

M5Stack Atom Matrix は BLE Peripheral（GATT Server）として動作し、`telltaled` は BLE Central（GATT Client）として接続する。

| 項目 | UUID | プロパティ / 説明 |
| :--- | :--- | :--- |
| **Telltale Service** | `7e117a1e-0001-4000-8000-00805f9b34fb` | Telltale 独自プライマリサービス |
| **Command RX Characteristic** | `7e117a1e-0002-4000-8000-00805f9b34fb` | `Write`, `Write Without Response`（Host -> Device: 12 バイトフレーム） |
| **Event/Ack TX Characteristic** | `7e117a1e-0003-4000-8000-00805f9b34fb` | `Notify`, `Read`（Device -> Host: 6 バイトフレーム） |

### 接続・セキュリティ要件

- アドバタイズデバイス名: 既定値 `Telltale-Atom`（ファームウェアビルド設定または設定値で変更可能）。
- ボンディング: `require_bonding = true`（既定）時はペアリング／ボンディング済みの暗号化リンク上でのみ GATT キャラクタリスティックへのアクセスを許可する。

---

## 3. Host -> Device コマンドフレーム (12 Bytes)

Command RX Characteristic へ書き込む固定長 12 バイトのフレーム定義。

| Byte Offset | 型 | フィールド名 | 値・仕様 |
| :--- | :--- | :--- | :--- |
| `0` | `uint8` | `version` | `0x01`（固定） |
| `1` | `uint8` | `opcode` | コマンド種別（下表参照） |
| `2..3` | `uint16` | `seq` | ホストが採番するシーケンス番号（Big-Endian） |
| `4` | `uint8` | `r` | 赤成分 (`0`–`255`) |
| `5` | `uint8` | `g` | 緑成分 (`0`–`255`) |
| `6` | `uint8` | `b` | 青成分 (`0`–`255`) |
| `7` | `uint8` | `brightness` | 目標輝度 (`0`–`255`)。ファームウェア側で安全上限 `204`（最大値の 80%）にクランプされ、さらに総電力 `300mA` 上限で制限される。 |
| `8` | `uint8` | `pattern` | 発光パターン ID（下表参照） |
| `9` | `uint8` | `icon_id` | 5×5 アイコン ID（下表参照） |
| `10..11` | `uint16` | `ttl_sec` | デバイス側のフェイルセーフ自動消灯時間（秒、Big-Endian）。`0` は無期限。 |

### 3.1 `opcode` 一覧

| 値 | 名称 | 動作 |
| :--- | :--- | :--- |
| `0x01` | `SET_STATE` | 指定の `r, g, b`, `brightness`, `pattern`, `icon_id`, `ttl_sec` で LED 表示を更新する。`pattern = OFF` の場合は未読あり・ランプ休止中として消灯する。 |
| `0x02` | `CLEAR` | LED を即時消灯し、`pattern = OFF` 状態へ戻す（色・アイコン・TTL フィールドは無視）。 |
| `0x03` | `PING` | 疎通確認（LED 表示は変更せず、`PONG` を返却する）。 |
| `0x04` | `SET_BRIGHTNESS` | 現在の色・パターン・アイコンを維持したまま輝度のみ更新する（Quiet Hours 切替用途）。 |

### 3.2 `pattern` 一覧

| 値 | 名称 | 設定文字列 | 挙動 |
| :--- | :--- | :--- | :--- |
| `0x00` | `OFF` | `off` | 全消灯 |
| `0x01` | `SOLID` | `solid` | 常時点灯 |
| `0x02` | `BLINK_SLOW` | `blink_slow` | 緩やかな点滅（周期約 1.5 秒） |
| `0x03` | `BLINK_FAST` | `blink_fast` | 速い点滅（周期約 0.4 秒） |
| `0x04` | `PULSE` | `pulse` | 滑らかな明滅（呼吸アニメーション） |
| `0x05` | `RIPPLE` | `ripple` | 指定色のスクエア・リップル（中心 1×1 → 中枠 3×3 → 外枠 5×5 の輪っか拡縮） |
| `0x06` | `RAINBOW_RIPPLE` | `rainbow_ripple` | 虹色のスクエア・リップル（色相が時間・層ごとに変化する輪っか拡縮） |
| `0x07` | `BOX_PULSE` | `box_pulse` | 指定色の塗りつぶしスクエア拡縮（1×1 ⇄ 3×3 ⇄ 5×5 の膨張・収縮、全消灯の休止区間あり） |
| `0x08` | `RAINBOW_BOX` | `rainbow_box` | 虹色の塗りつぶしスクエア拡縮（色相が時間・層ごとに変化する膨張・収縮、全消灯の休止区間あり） |

### 3.3 `icon_id` 一覧（5×5 LED マトリクス）

| 値 | 名称 | 設定文字列 | 表現 |
| :--- | :--- | :--- | :--- |
| `0x00` | `FULL` | `full` | 5×5 全ドット点灯 |
| `0x01` | `DOT` | `dot` | 中央 3×3 または中央ドット強調 |
| `0x02` | `CHECK` | `check` | チェックマーク（完了通知向け） |
| `0x03` | `CROSS` | `cross` | バツ印（エラー通知向け） |
| `0x04` | `QUESTION` | `question` | クエスチョンマーク（AI 応答・承認待ち向け） |
| `0x05` | `ALERT` | `alert` | エクスクラメーションマーク（緊急通知向け） |
| `0x06` | `MAIL` | `mail` | 封筒アイコン（チャット・メール通知向け） |

---

## 4. Device -> Host イベントフレーム (6 Bytes)

Event/Ack TX Characteristic から Notify される固定長 6 バイトのフレーム定義。

| Byte Offset | 型 | フィールド名 | 値・仕様 |
| :--- | :--- | :--- | :--- |
| `0` | `uint8` | `version` | `0x01`（固定） |
| `1` | `uint8` | `event_type` | イベント種別（下表参照） |
| `2..3` | `uint16` | `seq` | 応答対象コマンドの `seq`（ボタンイベント時は `0x0000`） |
| `4` | `uint8` | `status_code` | 処理結果コード（下表参照） |
| `5` | `uint8` | `reserved` | `0x00`（将来拡張用予約） |

### 4.1 `event_type` 一覧

| 値 | 名称 | 発生契機 |
| :--- | :--- | :--- |
| `0x81` | `ACK_CMD` | コマンドの受理および適用完了 |
| `0x82` | `BUTTON_SHORT` | 本体ボタン短押し（目安: 50ms〜700ms） |
| `0x83` | `BUTTON_LONG` | 本体ボタン長押し（目安: 800ms 以上） |
| `0x84` | `PONG` | `PING` コマンドへの応答 |
| `0x8F` | `ERROR` | 不正フレーム受信時のエラー通知 |

### 4.2 `status_code` 一覧

| 値 | 名称 | 意味 |
| :--- | :--- | :--- |
| `0x00` | `OK` | 正常処理 |
| `0x01` | `UNSUPPORTED_VERSION` | `version != 0x01` |
| `0x02` | `INVALID_LENGTH` | 受信バイト長が 12 バイト以外 |
| `0x03` | `UNKNOWN_OPCODE` | 未定義の `opcode` |

---

## 5. 通信シーケンス

```mermaid
sequenceDiagram
    participant Host as "telltaled (Go)"
    participant Dev as "Atom Matrix (BLE)"

    Host->>Dev: Connect & Enable Notify (Event/Ack TX)
    Host->>Dev: Write SET_STATE (seq=1, AI Waiting)
    Dev-->>Host: Notify ACK_CMD (seq=1, OK)
    Note over Dev: 5x5 LED pulses amber question icon

    Host->>Dev: Write SET_STATE (seq=2, AI Error, higher priority)
    Dev-->>Host: Notify ACK_CMD (seq=2, OK)
    Note over Dev: 5x5 LED blinks red cross icon

    Note over Dev: User short-presses Atom Matrix button
    Dev-->>Host: Notify BUTTON_SHORT (seq=0, OK)
    Host->>Dev: Write SET_STATE (seq=3, restore AI Waiting)
    Dev-->>Host: Notify ACK_CMD (seq=3, OK)

    Note over Dev: User short-presses button again
    Dev-->>Host: Notify BUTTON_SHORT (seq=0, OK)
    Host->>Dev: Write CLEAR (seq=4)
    Dev-->>Host: Notify ACK_CMD (seq=4, OK)
```

---

## 6. ハードウェア保護・ローカル表示規定

- **WS2812C 熱保護**: Atom Matrix の 5×5 WS2812C マトリクスは高輝度で長時間全灯すると筐体・LED が過熱するため、ファームウェアはホストから受信した `brightness` を必ず `min(brightness, 204)`（最大値の 80%）にクランプし、あわせて FastLED の総電力リミッター（`5V / 300mA` 上限）を適用する。
- **BLE 未接続／切断表示**: ペアリング待機中またはホストとの BLE 接続が切断された状態では、マトリクス外周 16 ドットを赤 1 ドットで時計回りに周回表示（250ms/マス、4 秒/周）し、通知消灯状態（全消灯）と視覚的に区別する。
- **ローカルプレビューモード**: BLE 接続中かつ通知完全待機時（`CLEAR` 後または起動直後）に本体前面ボタンを長押し（800ms 以上）すると、ホストへ `BUTTON_LONG` を送信せずローカルプレビューモードに入る（短押しでプリセット順送り、再長押しまたは新規通知受信で終了）。`SET_STATE(PATTERN_OFF)` によるランプ休止中は未読保持状態のため、短押し／長押しは従来どおりホストへ通知される。BLE 未接続時は従来どおり短押しでプレビューを開始・順送りし、長押しで終了する。

---

## 7. 将来のトランスポート拡張（USB シリアル等）

将来 USB シリアル（UART）接続を追加する場合は、UART のストリーム上でフレーム境界を識別するため、同一の 12 バイト／6 バイトペイロードを COBS（Consistent Overhead Byte Stuffing）または SLIP でフレーミングして送受信する設計を想定している。
