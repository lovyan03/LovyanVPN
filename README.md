# LovyanVPN

macOS 向けの自前 L2 暗号化トンネル VPN です。Noise Protocol + UDP 上で Ethernet フレームを転送し、macOS の `feth` + BPF を使って仮想インターフェースを構成します。

- **L2 トンネル**: Bonjour / 画面共有 / AirPlay など同一 LAN 前提のサービスをそのまま利用できます
- **ログイン前到達性**: LaunchDaemon として常駐し、macOS の再起動後・ログイン前でも接続できます（FileVault 有効機は最初のロック解除後から稼働）
- **メニューバーアプリ**: 接続状態の確認、開始/停止/再起動、接続先やプロファイルの管理、AirPlay 連動に対応しています
- **複数ピア対応**: responder（待ち受け側）は複数の initiator（接続側）からの同時接続を受け付けられます

## 動作要件

- macOS 13 以降（Apple Silicon / Intel）
- Go 1.26 以降（デーモン / CLI のビルド。初回ビルド時に Go モジュール取得のためネットワーク接続が必要）
- Xcode または Command Line Tools（`swiftc`、メニューバーアプリのビルド）
- 常駐サービスの導入・操作には管理者権限（`sudo`）が必要
- `/usr/local` が `root` 所有であり、書き込みを許す ACL が付いていないこと（詳細は [packaging/README.md](packaging/README.md)）

## ディレクトリ構成

| パス | 内容 |
|---|---|
| `cmd/lovyanvpn/` | デーモン・CLI 本体（`lovyanvpn`） |
| `internal/` | Noise トンネル、`feth`/BPF、設定・プロファイル管理、リプレイ防止 |
| `packaging/` | LaunchDaemon 導入・アンインストール・制御 CLI（`lovyanvpnctl`） |
| `app/` | macOS メニューバー常駐アプリ（`LovyanVPN.app`） |
| `scripts/` | ビルドスクリプト |

## クイックスタート（2 台の Mac で接続する）

待ち受ける側の Mac を **responder**、接続を始める側の Mac を **initiator** と呼びます。以下のコマンドはすべてリポジトリのルートディレクトリで実行してください。

### 1. 取得とビルド（両機で実行）

```sh
git clone https://github.com/lovyan03/LovyanVPN.git
cd LovyanVPN
scripts/build.sh
bin/lovyanvpn version
```

`bin/lovyanvpn` が生成されます。

### 2. 鍵生成と初期設定

**responder（待ち受け側）** で鍵ペアと事前共有鍵（PSK）を作成します（既定の出力先は `~/.lovyanvpn`）:

```sh
bin/lovyanvpn keygen -role responder -psk
```

表示された responder の公開鍵を控えておきます（あとから `bin/lovyanvpn pubkey` で再表示できます）。

**initiator（接続側）** で鍵ペアを作成し、表示された initiator の公開鍵も控えておきます:

```sh
bin/lovyanvpn keygen -role initiator
```

responder で生成された `~/.lovyanvpn/psk.key` を安全な経路で initiator の `~/.lovyanvpn/psk.key` にコピーし、権限を `600` にします:

```sh
chmod 600 ~/.lovyanvpn/psk.key
```

双方で相手の公開鍵を登録します（initiator では responder のホスト名または IP とポートも指定します）:

```sh
# responder 側
bin/lovyanvpn setpeer -pub '<initiatorの公開鍵>'
bin/lovyanvpn check

# initiator 側 (例: vpn.example.com:47800。複数指定可)
bin/lovyanvpn setpeer -pub '<responderの公開鍵>' -endpoint vpn.example.com:47800
bin/lovyanvpn check
```

> 既定のトンネル内アドレスは responder が `10.99.1.1/24`、initiator が `10.99.1.2/24`、待ち受けポートは UDP `47800` です（変更したい場合は `bin/lovyanvpn tune -host-cidr ...` を使用）。responder 側のルータで UDP `47800` のポート転送を設定し、macOS ファイアウォールが有効な場合は導入後の `/usr/local/lovyanvpn/bin/lovyanvpn` への着信を許可してください。

### 3. 常駐サービスの導入と起動

導入前に `--dry-run` で処理内容を確認できます（root 不要）:

```sh
# responder 側
packaging/install.sh --role responder --dry-run
sudo packaging/install.sh --role responder

# initiator 側 (複製元の接続先を上書きしたい場合は --endpoint を追加)
packaging/install.sh --role initiator --dry-run
sudo packaging/install.sh --role initiator
```

サービスを起動し、接続を確認します:

```sh
# 先に responder、次に initiator
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl start
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl status
```

接続できたらトンネル内アドレスで疎通を確認します:

```sh
# initiator → responder
ping -c 3 10.99.1.1
```

> `~/.lovyanvpn` は初回導入の複製元であり、導入後の常駐サービスは `/usr/local/lovyanvpn/etc/` のみを参照します。

### 4. メニューバーアプリの導入（任意）

```sh
app/build.sh
cp -R app/build/LovyanVPN.app /Applications/
open /Applications/LovyanVPN.app
```

> **注意**: メニューバーアプリから開始・停止・再起動を行うと、AirPlay 連動のため macOS の AirPlay 設定（`forceAirPlay2NTP`）も切り替わります。CLI（`lovyanvpnctl`）のみで運用する場合は AirPlay 設定は変更されません。詳細は [app/README.md](app/README.md) を参照してください。

## 導入後に設定を直す・うまくいかないとき

- **接続先（initiator）や待ち受けポート（responder）の変更**:
  ```sh
  sudo /usr/local/lovyanvpn/bin/lovyanvpnctl set-endpoints vpn.example.com:47800
  sudo /usr/local/lovyanvpn/bin/lovyanvpnctl restart
  ```
- **初回導入直後に相手の公開鍵・PSK を間違えた場合**: `~/.lovyanvpn` を修正したうえで `sudo packaging/uninstall.sh --purge` → `sudo packaging/install.sh --role <役割>` をやり直してください（`--purge` なしでは `/usr/local/lovyanvpn/etc/` の設定が引き継がれます）。
- **導入が検査で止まる・繋がらない場合**: `/usr/local` の所有者・ACL、macOS ファイアウォールの許可、FileVault の制約、ログ確認（`sudo /usr/local/lovyanvpn/bin/lovyanvpnctl log 200`）の詳細は [packaging/README.md](packaging/README.md) を参照してください。

## 運用・詳細ドキュメント

- 常駐パッケージの詳細、プロファイル管理、複数ピア設定、復旧手順: [packaging/README.md](packaging/README.md)
- メニューバーアプリの使い方・仕様: [app/README.md](app/README.md)

## テスト

root 権限や実機設定に触れずに各テストを実行できます:

```sh
scripts/build.sh
go test -race -count=1 ./...
packaging/test-packaging.sh
app/test.sh
```

## アンインストール

`uninstall.sh` は事前検査に `bin/lovyanvpn` を使います（消している場合は先に `scripts/build.sh` を実行するか `--binary` で指定してください）。

```sh
# サービスとバイナリのみ削除（/usr/local/lovyanvpn/etc と var は残す）
sudo packaging/uninstall.sh

# /usr/local/lovyanvpn の設定・鍵・状態も削除
sudo packaging/uninstall.sh --purge
```

上記では以下は削除されないため、不要であれば手動で片付けてください:
- メニューバーアプリ: アプリから「停止」（AirPlay 設定を戻す）→「ログイン時に開く」をオフ → 終了してから `/Applications/LovyanVPN.app` を削除
- 初回設定の複製元: `~/.lovyanvpn` を削除

## License

MIT License. See [LICENSE](LICENSE).
