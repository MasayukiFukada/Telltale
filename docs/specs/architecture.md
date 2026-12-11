# Telltale アーキテクチャ仕様書

- **対象読者**: 本プロジェクトの開発者・コントリビュータ・将来のメンテナ
- **ステータス**: Accepted / Implemented
- **基準日**: 2026-12-11

---

## 1. システム概要

Telltale は、PC 上の通知（AI エージェントの応答待ち・タスク完了・Linux デスクトップ通知など）を集約し、設定ファイルに基づく色・発光パターン・アイコンへ変換して **M5Stack Atom Matrix** の 5×5 RGB LED マトリクスで表示する汎用通知ランプシステムである。

システムは以下の 3 コンポーネントで構成される。

| コンポーネント | 役割 | 実行環境 / スタック |
| :--- | :--- | :--- |
| **`telltaled`** | 常駐デーモン。CLI ソケットおよび D-Bus から通知を受信し、ルール評価・優先度キュー管理・BLE GATT 送信と自動再接続を担う。 | Linux (`systemd --user`) / Go |
| **`telltale`** | 軽量 CLI クライアント。AI ツールのフックやシェルスクリプトから Unix ドメインソケット経由で `telltaled` へ通知・消灯指示を送る。 | Linux / Go |
| **Atom Matrix Firmware** | BLE GATT サーバーとしてコマンドを受信し、5×5 LED を駆動する。本体ボタン押下（短押し／長押し）をホストへ通知する。 | M5Stack Atom Matrix (ESP32) / PlatformIO + NimBLE-Arduino + FastLED |

---

## 2. 全体データフロー

```mermaid
flowchart LR
    CLI["telltale CLI / AI Hook"] -->|"Unix Socket (0600)"| IN_SOCK["notify (Unix Socket Server)"]
    DBUS["Linux Desktop Notifications"] -->|"D-Bus BecomeMonitor (Read-Only)"| IN_DBUS["dbus-monitor"]
    CFG["config.toml"] --> RULE["rule-eval (Pure Core & Queue)"]
    IN_SOCK -->|"Normalized Event"| RULE
    IN_DBUS -->|"Normalized Event"| RULE
    RULE -->|"v1 Binary Frame (12B)"| BLE["ble-transport (BlueZ GATT Client)"]
    BLE -->|"BLE GATT Write"| FW["Atom Matrix Firmware"]
    FW -->|"5x5 RGB LED"| LED["WS2812C Matrix"]
    BTN["Atom Matrix Button"] -->|"Short / Long Press"| FW
    FW -->|"BLE GATT Notify (6B Event)"| BLE
    BLE -->|"ACK / Clear Signal"| RULE
```

---

## 3. ディレクトリ構成

コードベースは **Vertical Slice Architecture (VSA)** および **Functional Core / Imperative Shell** に従い、機能ごとのスライスと副作用のない純粋ロジックを分離している。

```text
Telltale/
├── cmd/
│   ├── telltaled/                 # デーモン起動エントリポイント（配線のみ）
│   └── telltale/                  # CLI クライアントエントリポイント
├── internal/
│   ├── features/
│   │   ├── notify/                # Unix ドメインソケット受信・コマンド受理スライス
│   │   ├── dbus-monitor/          # org.freedesktop.Notifications 購読スライス
│   │   ├── rule-eval/             # 設定読込・ルールマッチング・優先度キュー（純粋コア中心）
│   │   └── ble-transport/         # BlueZ BLE GATT クライアント・再接続制御
│   └── shared/
│       └── protocol/              # v1 バイナリフレームのエンコード／デコード（純粋関数）
├── firmware/                      # PlatformIO プロジェクト (Atom Matrix C++)
├── packaging/                     # systemd --user ユニットサンプル
├── docs/
│   ├── specs/                     # 正式仕様書
│   ├── adr/                       # 意思決定記録 (ADR)
│   └── tmp/                       # 一時検討メモ (.gitignore 対象)
├── config.example.toml
└── mise.toml
```

### 境界と不変条件（Invariants）

1. **スライス間の直接参照禁止**: `internal/features/*` 内の各スライスは他のスライスを直接 `import` しない。連携は正規化イベント型または共有プロトコルパッケージ（`internal/shared/protocol`）およびオーケストレータ（`cmd/telltaled`）を介して行う。
2. **純粋コアの維持**: `rule-eval` のマッチング・優先度並び替え・TTL 判定、および `shared/protocol` のフレーム変換には I/O や現在時刻取得（`time.Now()`）を直接記述せず、引数として受け取ることで実機なしの単体テストを可能にする。
3. **トランスポート非依存性**: `telltaled` のコアは 12 バイト／6 バイトの抽象化されたトランスポートインターフェースに対してコマンドを発行し、BLE GATT 固有処理は `ble-transport` 内に閉じ込める。

---

## 4. 通知状態遷移と優先度キュー仕様

### 4.1 状態遷移

```mermaid
stateDiagram-v2
    [*] --> Disconnected: デーモン起動
    Disconnected --> Idle: BLE 接続完了 (表示クリア)
    Idle --> Active: 新規通知を受信 (キュー=1)
    Active --> Stacked: 追加通知を受信 (キュー>=2)
    Stacked --> Stacked: ボタン短押し (最上位を消去) / TTL 失効 (残>=2)
    Stacked --> Active: ボタン短押し / TTL 失効 (残=1)
    Active --> Idle: ボタン短押し / TTL 失効 (残=0) / CLI clear
    Stacked --> Idle: ボタン長押し (全クリア) / CLI clear-all
    Active --> Disconnected: BLE 切断検知
    Stacked --> Disconnected: BLE 切断検知
    Idle --> Disconnected: BLE 切断検知
```

### 4.2 優先度キューと表示ルール

- **キューの並び順**: 有効な通知は `priority` の降順で保持し、同じ `priority` の場合は後から到着した通知を優先する。
- **重複イベントの更新**: 同一の通知キー（例: 同一 `source` + 同一 `event` または同一通知 ID）が再送された場合、キューを増殖させず既存エントリを更新する。
- **TTL 自動失効**: `ttl_sec > 0` が設定された通知は、到着時刻（または更新時刻）から `ttl_sec` 秒経過後に自動消去される。`ttl_sec = 0` は手動クリアまたはボタン押下まで維持する。
- **ランプ自動消灯 (`lamp_timeout_sec`)**: `device.lamp_timeout_sec > 0`（既定 `20` 秒、`0` で無期限）の場合、最上位通知の更新から指定秒数経過後に未読キューと `sync_close` 状態を保持したまま `SET_STATE(PATTERN_OFF)` を送信して LED ランプのみ休止する。
- **ボタン操作**:
  - **短押し (`BUTTON_SHORT`)**: 現在表示中（最優先）の通知 1 件のみを既読消去し、次点の通知があれば直ちに送信・表示する（`lamp_timeout_sec` によるランプ休止中も有効）。`dbus.sync_close = true` の場合、D-Bus 由来の通知であれば画面上のデスクトップ通知へ `CloseNotification(id)` を送信する。
  - **長押し (`BUTTON_LONG`)**: キュー内の全通知を一括消去し、`Idle`（消灯）へ遷移する（ランプ休止中も有効）。保持している D-Bus 通知 ID に対しても `CloseNotification` を送信する。BLE 接続中かつ未読なしの完全待機時は、ホストへ通知せずローカルプレビューモードに入る。
- **画面側からの消去同期**: `dbus.sync_close = true` 時、デスクトップ側で通知が閉じられた（`NotificationClosed` シグナル）場合も対応するキューエントリを消去してランプを同期する。
- **切断時のローカル表示**: BLE 接続が失われた場合、Atom Matrix はホストからの指示待ちを中断し、マトリクス外周 16 ドットを赤 1 ドットで時計回りに周回表示（250ms/マス、4 秒/周）して切断状態をローカル表示する。再接続後、`telltaled` は現在の最上位通知（または消灯状態）を再同期する。

---

## 5. セキュリティ境界

| 境界 | 脅威モデル | 対策 |
| :--- | :--- | :--- |
| **BLE 無線通信** | 電波到達範囲内の第三者端末による不正点灯・妨害 | `require_bonding = true` を既定とし、OS（BlueZ）側でペアリング・ボンディング済みの端末とのみ通信する。 |
| **Unix ドメインソケット** | ローカルの他ユーザー・無関係プロセスからの不正コマンド投入 | ソケットは `$XDG_RUNTIME_DIR/telltale.sock` に作成し、パーミッションを `0600` に制限する。 |
| **D-Bus 通知監視** | 他アプリの機密通知本文の漏洩や通知デーモンへの干渉 | `org.freedesktop.DBus.Monitoring.BecomeMonitor` による読み取り専用監視のみを行い、通知の配送自体には介在しない。通知本文（Body）は永続化せず、メモリ上でルール照合のみに使う。 |
| **入力バリデーション** | 異常長文字列、不正 UTF-8、ReDoS によるデーモン停止 | ソケット入力の最大ペイロード長（例: 4 KiB）とフィールド長を境界で制限し、Go 標準 `regexp`（RE2 エンジン・線形時間保証）を使用する。 |
| **ハードウェア保護** | 高輝度連続点灯による WS2812C LED の過熱・焼損 | ホスト側設定に関わらず、ファームウェア側で輝度値を上限 `204 / 255`（80%）に強制クランプし、FastLED の総電力リミッター（`5V / 300mA`）を適用する。 |

---

## 6. オブザーバビリティ

- `telltaled` は Go 標準の `log/slog` を用いて構造化ログを標準出力へ出力し、`systemd --user` の `journald` で一元管理する。
- 主な記録対象:
  - BLE 接続／切断、再接続バックオフ間隔、ボンディング状態
  - 受信イベントのソース種別（`cli` / `dbus`）、マッチしたルール名（機密性の高い通知本文はログ出力しない）
  - 送信フレームの `seq` とデバイスからの `ACK_CMD` / `BUTTON_SHORT` / `BUTTON_LONG` / `ERROR` 受信結果

---

## 7. スコープ外（Non-Goals）

初期設計において、以下は明確にスコープ外とする。

- Windows / macOS のデスクトップ通知およびネイティブ BLE スタックへの初期対応
- Web 管理画面や GUI 設定ツール
- クラウド経由のリモート通知やスマートフォン連携
- バッテリー駆動を前提とした ESP32 Deep Sleep 制御（常時 USB 給電を前提とする）
- ルール設定への任意スクリプト言語（Lua / JS 等）の組み込み
