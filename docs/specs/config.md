# Telltale 設定ファイル仕様書

- **対象ファイル**: `config.toml`（テンプレート: [config.example.toml](../../config.example.toml)）
- **基準日**: 2026-12-11

---

## 1. 設定ファイルの探索順

`telltaled` は以下の優先順位で設定ファイルを読み込む。

1. コマンドライン引数 `--config <path>` で明示されたパス
2. `$XDG_CONFIG_HOME/telltale/config.toml`
3. `$HOME/.config/telltale/config.toml`

設定ファイルが存在しない場合はエラー終了とし、テンプレートの配置を案内する。

---

## 2. セクション別フィールド仕様

### 2.1 `[device]`

| キー | 型 | 既定値 | バリデーション / 説明 |
| :--- | :--- | :--- | :--- |
| `name` | `string` | `"Telltale-Atom"` | BLE スキャン時に照合するペリフェラル名。`mac` 未指定時に必須。 |
| `mac` | `string` | `""` | 対象デバイスの BLE MAC アドレス（例: `"AA:BB:CC:DD:EE:FF"`）。空文字の場合は `name` で検索。 |
| `transport` | `string` | `"ble"` | 使用する通信方式。v1 では `"ble"` のみ許可。 |
| `brightness` | `int` | `96` | 通常時の LED 輝度 (`0`–`255`)。範囲外は設定エラー。ファームウェア側で最大 `204`（80%）にクランプ＋`300mA` 電力制限される。 |
| `lamp_timeout_sec` | `int` | `20` | 通知受信後に LED ランプのみ自動消灯するまでの秒数（`0`–`65535`、`0` で無期限）。消灯後も未読キューとデスクトップ通知閉じ同期（`sync_close`）は維持される。 |

### 2.2 `[ble]`

| キー | 型 | 既定値 | バリデーション / 説明 |
| :--- | :--- | :--- | :--- |
| `require_bonding` | `bool` | `true` | `true` の場合、ペアリング／ボンディング済みデバイスにのみ接続する。 |
| `reconnect_initial_ms` | `int` | `1000` | 再接続バックオフの初期待機時間（ミリ秒、`>= 100`）。 |
| `reconnect_max_ms` | `int` | `30000` | 再接続バックオフの最大待機時間（ミリ秒、`>= reconnect_initial_ms`）。 |
| `heartbeat_sec` | `int` | `30` | `PING` 送信間隔（秒、`>= 0`）。`0` で無効。 |

### 2.3 `[socket]`

| キー | 型 | 既定値 | バリデーション / 説明 |
| :--- | :--- | :--- | :--- |
| `path` | `string` | `""` | Unix ドメインソケットのパス。空文字の場合は `$XDG_RUNTIME_DIR/telltale.sock` を使用し、権限 `0600` で作成する。 |

### 2.4 `[dbus]`

| キー | 型 | 既定値 | バリデーション / 説明 |
| :--- | :--- | :--- | :--- |
| `enabled` | `bool` | `true` | `org.freedesktop.Notifications` の監視を有効化するか。 |
| `ignore_apps` | `[]string` | `[]` | 通知を無視するアプリ名（`app_name` 完全一致）。 |
| `sync_close` | `bool` | `true` | Atom Matrix ボタンでの既読消灯と画面通知の `CloseNotification` / `NotificationClosed` を双方向同期するか。 |

### 2.5 `[quiet_hours]`

| キー | 型 | 既定値 | バリデーション / 説明 |
| :--- | :--- | :--- | :--- |
| `enabled` | `bool` | `false` | 夜間減光・ミュートの有効化。 |
| `start` | `string` | `"23:00"` | 開始時刻（`HH:MM` 24時間表記）。 |
| `end` | `string` | `"07:00"` | 終了時刻（`HH:MM` 24時間表記）。`start > end` の場合は日跨ぎとして扱う。 |
| `mode` | `string` | `"dim"` | `"dim"`（輝度を `brightness` に下げる）または `"mute"`（緊急通知以外を抑制）。 |
| `brightness` | `int` | `10` | `mode = "dim"` 時の輝度 (`0`–`255`)。 |

### 2.6 `[[rules]]`

通知イベントを色・発光パターン・アイコン・優先度へ変換するルール配列。

| キー | 型 | 必須 | バリデーション / 説明 |
| :--- | :--- | :--- | :--- |
| `name` | `string` | 必須 | ログ・デバッグ用の識別名（空不可）。 |
| `source` | `string` | 必須 | `"cli"` または `"dbus"`。 |
| `event` | `string` | 任意 | `source = "cli"` 時に照合するイベント名（例: `"ai.waiting"`）。 |
| `app_regex` | `string` | 任意 | `source = "dbus"` 時に `app_name` へ照合する正規表現（Go `regexp` 構文）。起動時にコンパイル検証する。 |
| `summary_regex` | `string` | 任意 | 通知タイトル／サマリーへ照合する正規表現。 |
| `urgency` | `string` | 任意 | `source = "dbus"` 時の緊急度（`"low"`, `"normal"`, `"critical"`）。 |
| `color` | `string` | 必須 | `#RRGGBB` 形式の 16 進カラーコード。 |
| `pattern` | `string` | 必須 | `"off"`, `"solid"`, `"blink_slow"`, `"blink_fast"`, `"pulse"`, `"ripple"`, `"rainbow_ripple"`, `"box_pulse"`, `"rainbow_box"` のいずれか。 |
| `icon` | `string` | 必須 | `"full"`, `"dot"`, `"check"`, `"cross"`, `"question"`, `"alert"`, `"mail"` のいずれか。 |
| `priority` | `int` | 必須 | 表示優先度（大きいほど優先）。 |
| `ttl_sec` | `int` | 必須 | 通知エントリの自動失効（キュー削除）までの秒数（`>= 0`、`0` は無期限）。LED ランプのみの自動消灯は `device.lamp_timeout_sec` で制御する。 |

---

## 3. マッチングおよび表示優先規約

1. **First-Match 評価**: `[[rules]]` は設定ファイルの上から順に評価し、最初に条件を満たした 1 ルールのみを採用する。より具体的なルール（例: `chat-apps` や `desktop-critical`）を `desktop-default` より上に配置すること。
2. **マッチしない通知**: いずれのルールにも一致しない通知は破棄し、LED 表示を変更しない。
3. **同時通知の優先表示**: アクティブな通知が複数ある場合、`priority` が最も高い通知を LED に表示する。同順位の場合は、より新しく受信した通知を優先する。

---

## 4. 想定 CLI / AI フック連携例（実装予定）

以下の CLI コマンドは Phase 2 の Go 実装で提供予定のインターフェース仕様である（2026-12-09 時点では未実装）。

```bash
# AI がユーザーの入力・承認待ちに入ったとき
telltale notify --event ai.waiting --key current-ai-session

# AI の処理が完了したとき
telltale notify --event ai.done --key current-ai-session

# AI またはビルド処理でエラーが発生したとき
telltale notify --event ai.error --key current-ai-session

# 指定キーまたは全通知を手動消灯するとき
telltale clear --key current-ai-session
telltale clear --all
```
