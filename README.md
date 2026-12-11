# Telltale

PC 上のイベント（AI エージェントの応答・承認待ち、Linux デスクトップ通知、各種 CLI スクリプト）を、**M5Stack Atom Matrix** の 5×5 フルカラー RGB LED で可視化する汎用通知ランプシステム。

- **基準日**: 2026-12-11
- **現在のステータス**: **Phase 1〜3 実装済み** — Go デーモン（`telltaled`: BlueZ BLE GATT + D-Bus 監視 + Unix IPC）、CLI（`telltale`）、Atom Matrix ファームウェアすべて実装完了。

---

## 主な特徴

- **Wi-Fi を塞がない BLE 無線通信**: Bluetooth Low Energy (BLE GATT) 経由で通知を送信し、PC の Wi-Fi をインターネット接続に専念させられる。
- **宣言的なルール設定 (`config.toml`)**: 通知ソース・イベント名・アプリ名（正規表現）・緊急度に応じて、発光色（`#RRGGBB`）、アニメーション（点灯 / 点滅 / 呼吸 / スクエアリップル / 塗りつぶし拡縮・各虹色版）、5×5 アイコン、優先度、自動消灯時間（`ttl_sec` / 未読維持のままランプのみ消灯する `device.lamp_timeout_sec` 既定 20 秒）を柔軟に指定できる。
- **Linux デスクトップ通知の非破壊監視**: D-Bus (`org.freedesktop.Notifications`) を `BecomeMonitor` で読み取り専用購読するため、既存の通知デーモン（GNOME, KDE, dunst, mako 等）を置き換えずに連携できる。
- **本体ボタンによる既読消灯 (ACK) とローカルプレビュー**: Atom Matrix 前面ボタンの短押しで現在表示中の通知を消去（未読があれば次優先度を表示）、長押しで全通知をクリアする設計（ランプ自動消灯後も有効）。BLE 接続中かつ完全待機時（未読なし）の長押しではローカルプレビューモードに入り、短押しでパターン見本を切り替えられる。

---

## システム構成図

```mermaid
flowchart LR
    AI["AI Tool / Shell Hook"] -->|"telltale CLI"| SOCK["Unix Socket (0600)"]
    OS["Linux Desktop Notifications"] -->|"D-Bus BecomeMonitor"| MON["dbus-monitor"]
    SOCK --> DAEMON["telltaled (Go Daemon)"]
    MON --> DAEMON
    CFG["config.toml"] --> DAEMON
    DAEMON -->|"BLE GATT (12B Command)"| ATOM["M5Stack Atom Matrix"]
    ATOM -->|"BLE GATT Notify (Button ACK)"| DAEMON
```

---

## ドキュメントマップ

| ドキュメント | 内容 |
| :--- | :--- |
| [docs/specs/architecture.md](docs/specs/architecture.md) | 全体構成、VSA + Functional Core 境界、状態遷移、セキュリティ境界 |
| [docs/specs/protocol.md](docs/specs/protocol.md) | BLE GATT UUID、12B/6B 固定長バイナリプロトコル v1、アイコン・保護規定 |
| [docs/specs/config.md](docs/specs/config.md) | `config.toml` の探索順、全キー仕様、ルール評価順、CLI 連携例（予定） |
| [docs/adr/0001-tech-stack-and-transport.md](docs/adr/0001-tech-stack-and-transport.md) | 技術選定・通信方式（BLE / Go / `mise` / NimBLE）の決定経緯と不採用案 |
| [config.example.toml](config.example.toml) | AI 通知およびデスクトップ通知向けの設定テンプレート |

---

## 動作要件（予定含む）

- **ハードウェア**:
  - M5Stack Atom Matrix (ESP32-PICO-D4, WS2812C 5×5 LED, 内蔵ボタン)
  - USB 電源ケーブル（Atom Matrix はバッテリー非内蔵のため常時給電が必要）
  - Linux PC 上の Bluetooth アダプタ（BLE 4.x 以上対応）
- **ソフトウェア**:
  - Linux (BlueZ + D-Bus)
  - `mise`（[mise.toml](mise.toml) で Go ツールチェインおよびタスクを管理）
  - Go 1.27 系（Phase 2 のデーモン／CLI ビルドに使用）
  - PlatformIO CLI (`pio`)（Phase 3 の Atom Matrix ファームウェアビルド・書込に使用予定）

---

## Atom Matrix 初回 USB 接続の注意点（トラブルシューティング）

運用時は BLE 接続＋有線 USB 給電で使用できるが、**初回ファームウェア書き込み時には PC と Atom Matrix を USB データ接続する必要**がある。PC に接続しても認識されない場合は以下を確認すること。

1. **USB ケーブルの種別（データ線・USB-C 相性）**:
   - **充電専用ケーブル**（電源線のみで D+/D- データ線がないケーブル）ではシリアルデバイスとして認識されない。必ずデータ通信対応ケーブルを使用する。
   - **USB-C to USB-C ケーブル**はデバイス側の CC 抵抗仕様との相性で給電・認識しないケースがあるため、**USB-A to USB-C のデータ対応ケーブル**を推奨する。
2. **認識確認コマンド**:
   ```bash
   mise run devices
   ```
   正常にデータ接続されていれば、`/dev/ttyUSB0` や `/dev/ttyACM0`（または `lsusb` 上の FTDI / CP210x / CH9102 / ESP32 USB-JTAG 相当デバイス）が表示される。
3. **Linux のシリアルポート権限**:
   - ディストリビューションに応じて、ユーザーを `uucp`（Arch Linux 等）または `dialout`（Ubuntu / Debian 等）グループに追加し、再ログインすると一般ユーザーで書き込み可能になる。

---

## 現在のタスク確認 (`mise`)

現在利用可能な `mise` タスクは以下の通り。

```bash
# タスク一覧を表示
mise tasks

# USB シリアルデバイスおよび Bluetooth コントローラを確認
mise run devices

# ドキュメントおよび設定テンプレートの整合性（ファイル存在）を確認
mise run docs-check
# Go テスト・静的解析・ビルド
mise run test
mise run vet
mise run build

# Atom Matrix ファームウェアのビルド・書き込み・シリアルモニタ
mise run fw-build
mise run fw-upload
mise run fw-monitor
```

> [!TIP]
> まずは単体で試す場合は以下のクイックスタートで起動・通知テストができます。

## クイックスタート（Linux 実機 BLE 運用）

```bash
# 1. CLI / デーモンをビルド (bin/telltale, bin/telltaled)
mise run build

# 2. 設定ファイルを配置（必要に応じて編集）
mkdir -p ~/.config/telltale
cp config.example.toml ~/.config/telltale/config.toml

# 3. 事前に Atom Matrix とペアリング・ボンディング（require_bonding = true 既定時）
#    bluetoothctl で "Telltale-Atom" をスキャンし、pair / trust を実行しておく
bluetoothctl

# 4. デーモン起動
./bin/telltaled

# 5. 別ターミナルから AI 待ち通知・確認・消灯テスト
./bin/telltale notify --event ai.waiting --key test1
./bin/telltale status
./bin/telltale clear --key test1
```

### `systemd --user` 常駐サービス化

```bash
install -Dm755 bin/telltaled ~/.local/bin/telltaled
install -Dm755 bin/telltale ~/.local/bin/telltale
install -Dm644 packaging/telltaled.service.example ~/.config/systemd/user/telltaled.service
systemctl --user daemon-reload
systemctl --user enable --now telltaled.service
```

---

## ロードマップ

- **Phase 1（完了）**: 要件整理、アーキテクチャ・プロトコル・設定仕様書・ADR・`README.md`・`mise.toml` 整備
- **Phase 2a（完了）**: Go コア実装（`shared/protocol`, `rule-eval`, `notify` IPC, `telltale` CLI / `telltaled --dry-run`）
- **Phase 3（完了）**: M5Stack Atom Matrix ファームウェア実装（PlatformIO + NimBLE-Arduino 2.x + FastLED、`300mA` 電力キャップ＋輝度上限 `204` / 既定 `96`）
- **Phase 2b / 4（完了）**: PC 側 D-Bus 監視（`BecomeMonitor`）・BlueZ BLE クライアント統合、`packaging/telltaled.service.example` 整備
