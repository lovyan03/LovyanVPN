# LovyanVPN

macOS 向けの自前 L2 暗号化トンネル VPN です。Noise Protocol + UDP 上で Ethernet フレームを転送し、macOS の `feth` + BPF を使って仮想インターフェースを構成します。

- **L2 トンネル**: Bonjour / 画面共有 / AirPlay など同一 LAN 前提のサービスをそのまま利用できます
- **ログイン前到達性**: LaunchDaemon として常駐し、macOS の再起動後・ログイン前でも接続できます（FileVault 有効機は最初のロック解除後から稼働）
- **メニューバーアプリ**: 接続状態の確認、開始/停止/再起動、接続先やプロファイルの管理、任意の AirPlay 連動（既定オフ）に対応しています
- **複数ピア対応**: responder（待ち受け側）は複数の initiator（接続側）からの同時接続を受け付けられます

セキュリティモデルや信頼境界の詳細は [SECURITY.md](SECURITY.md) を参照してください。

## 動作要件

- macOS 13 以降（Apple Silicon / Intel）
- Go 1.26 以降（デーモン / CLI のビルド。初回ビルド時に Go モジュール取得のためネットワーク接続が必要）
- Xcode または Command Line Tools（`swiftc`、メニューバーアプリのビルド。Apple Developer 登録は不要、ad-hoc 署名で動作）
- 常駐サービスの導入・操作には管理者権限（`sudo`）が必要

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

### 0. 導入前の確認（鍵を作る前に両機で確認）

鍵交換のあとに環境制約で止まらないよう、先に次の 2 点を確認してください:

1. **導入先 `/usr/local` の所有者・ACL**:
   ```sh
   ls -lde /usr/local /Library/LaunchDaemons
   ```
   所有者が `root` であり、グループ・他人の書き込み権限がなく、**権限を付与する ACL（`allow` 項目）が付いていないこと**が必要です（`allow` ACL が 1 つでもあると `install.sh` が終了コード 2 で拒否します）。
2. **トンネル内サブネットの競合**:
   既定のトンネル内アドレスは `10.99.1.0/24`（responder: `10.99.1.1/24`、initiator: `10.99.1.2/24`）です。利用中の LAN や他 VPN と重なる場合は、後述の `bin/lovyanvpn tune -host-cidr ...` で変更してください。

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

responder で生成された `~/.lovyanvpn/psk.key` を **安全な経路（AirDrop・`scp`・暗号化媒体など。平文メールやチャットは避ける）** で initiator の `~/.lovyanvpn/psk.key` にコピーし、権限を `600` にします:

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

### 3. ネットワーク準備（responder 側）

- 待ち受けポートの既定は **UDP `47800`** です。外部回線から接続する場合は、responder 側のルータで UDP `47800` を responder の Mac へポート転送してください。
- macOS ファイアウォールが有効な場合は、次の手順で導入される `/usr/local/lovyanvpn/bin/lovyanvpn` への着信を許可してください。

### 4. 常駐サービスの導入と起動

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

### 5. 初回設定ディレクトリ `~/.lovyanvpn` の後始末

導入後の常駐サービスは `/usr/local/lovyanvpn/etc/` のみを参照します。`~/.lovyanvpn` には秘密鍵と PSK が一般ユーザー権限で残っているため、**初回疎通と鍵設定の確認が完了したら**、安全な場所へ退避するか削除してください:

```sh
rm -rf ~/.lovyanvpn
```

### 6. メニューバーアプリの導入（任意）

```sh
app/build.sh
cp -R app/build/LovyanVPN.app /Applications/
open /Applications/LovyanVPN.app
```

AirPlay 連動（`forceAirPlay2NTP` の自動切替）は**既定オフ**です。トンネル越しに AirPlay を使う場合のみ、アプリ内のチェックボックスからオンにしてください。詳細は [app/README.md](app/README.md) を参照してください。

### 7. リモートマイク連携（任意・既定オフ）

接続元 Mac（initiator）のマイク音声をトンネル越しに接続先 Mac（responder）の仮想マイクデバイス（`LovyanVPN Remote Mic`）へ転送できます。既定オフで、明示的に開始・待機したときのみ動作します。

1. **接続先（responder）で仮想マイクドライバを導入**:
   ```sh
   mic-driver/build.sh
   packaging/install-mic.sh --dry-run
   sudo packaging/install-mic.sh
   ```
   導入後、接続先の「システム設定 → サウンド → 入力」や利用アプリのマイク選択に **LovyanVPN Remote Mic** が表示されます（出力側はシステム既定出力にならないよう設定されています）。
2. **両機のメニューバーアプリで共有鍵を登録**:
   - 一方の `LovyanVPN.app` の「リモートマイク → 設定…」で「生成」を押し（クリップボードにコピーされます）、安全な経路でもう一方の Mac へ渡して「貼付…」から保存します（`~/Library/Application Support/LovyanVPN/remote-mic.key` に `0600` で保存）。
3. **送受信の開始・透過的な自動連動**:
   - **手動運用**: 接続先（responder）で「受信待機」、接続元（initiator）で「送信」を押します。
   - **自動連動（任意）**: 接続先の設定で「VPN 接続中は自動で受信待機」をオンにし、接続元で「自動待機」（またはメニューバー右クリック →「自動連動待機をオン」）を有効にすると、接続先でアプリが `LovyanVPN Remote Mic` を開いたときだけ自動で録音・送信し、閉じると自動でマイクを解放して待機へ戻ります（macOS 14.2 以降）。
   - **クイック操作**: メニューバーの右クリックメニューから開始・停止・ミュート・自動待機を切り替えられます。接続元の設定でショートカットを有効化すると、`⌃⌥M`（送信開始/停止）・`⌃⌥⇧M`（ミュート）も利用できます。
   - 受信側が終了・出力消失したり、VPN 切断・スリープ・画面ロック・連続 30 分上限が発生すると、送信側の録音・自動待機は自動停止してマイクを解放します（自動再開しません）。
   - `LovyanVPN.app` を ad-hoc 署名で再ビルドした場合、macOS のマイクアクセス許可の再承認が必要になることがあります。
4. **ドライバの撤去**:
   ```sh
   sudo packaging/uninstall-mic.sh
   ```

## 導入後に設定を直す・症状別の切り分け

- **接続先（initiator）や待ち受けポート（responder）の変更**:
  ```sh
  sudo /usr/local/lovyanvpn/bin/lovyanvpnctl set-endpoints vpn.example.com:47800
  sudo /usr/local/lovyanvpn/bin/lovyanvpnctl restart
  ```
- **初回導入直後に相手の公開鍵・PSK を間違えた場合**: `~/.lovyanvpn` を修正したうえで `sudo packaging/uninstall.sh --purge` → `sudo packaging/install.sh --role <役割>` をやり直してください（`--purge` なしでは `/usr/local/lovyanvpn/etc/` の設定が引き継がれます）。
- **症状別の切り分け**:
  - `install.sh` が終了コード 2 で止まる → 出力のパスに対し `ls -lde <パス>` で所有者・`allow` ACL を確認してください。
  - `status` が「未接続」のまま → **responder 側**で `sudo /usr/local/lovyanvpn/bin/lovyanvpnctl log 100` を確認してください。
    - 接続試行の時刻・送信元と一致する「開始メッセージの検証値が合わない」／「どのピアにも一致しない開始メッセージ」が出ていれば、PSK または公開鍵の不一致が有力候補です（認証前パケットのため第三者からの着信でも記録され、起動後 5 回でログ出力は打ち切られます）。
    - ログが無いだけでは未着と断定できません（5 回上限に達している場合もあります）。着信自体が無い場合は、ルータのポート転送または macOS ファイアウォールを確認してください。
  - 始まらない・経路が重なる → `sudo /usr/local/lovyanvpn/bin/lovyanvpnctl log 100` および `/usr/local/lovyanvpn/var/launchd.log` を確認してください。詳細は [packaging/README.md](packaging/README.md) を参照してください。

## 運用・詳細ドキュメント

- セキュリティモデル・信頼境界: [SECURITY.md](SECURITY.md)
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

メニューバーアプリで AirPlay 連動（`forceAirPlay2NTP`）を使っていた場合は、**`uninstall.sh` を実行する前**にアプリで連動をオンにして「停止」（またはオフ状態で表示される「設定を削除する…」）を実行し、設定が戻ったことを確認してから以下を実行してください。

`uninstall.sh` は事前検査に `bin/lovyanvpn` を使います（消している場合は先に `scripts/build.sh` を実行するか `--binary` で指定してください）。

```sh
# サービスとバイナリのみ削除（/usr/local/lovyanvpn/etc と var は残す）
sudo packaging/uninstall.sh

# /usr/local/lovyanvpn の設定・鍵・状態も削除
sudo packaging/uninstall.sh --purge
```

上記では以下は削除されないため、不要であれば手動で片付けてください:
- メニューバーアプリ: 「ログイン時に開く」をオフ → アプリを終了してから `/Applications/LovyanVPN.app` を削除
- 初回設定の複製元（まだ残している場合）: `~/.lovyanvpn` を削除

## License

MIT License. See [LICENSE](LICENSE).
