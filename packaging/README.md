# lovyanvpn の常駐化パッケージ

2 台の Mac (待ち受ける側 = responder、接続を始める側 = initiator) で、lovyanvpn のトンネルを LaunchDaemon として
ログインの前から動かすための一式。

| ファイル | 役割 |
|---|---|
| `install.sh` | 導入 (root)。導入先を検査してから、バイナリ・設定と鍵を置き、検査が通ったら最後に plist を置く。サービスの起動はしない |
| `uninstall.sh` | 取り除き (root)。導入先を検査してから、サービスを止め、plist とバイナリを消す。設定と状態は `--purge` のときだけ消す |
| `lovyanvpnctl` | 日常の操作 (`status` / `start` / `stop` / `restart` / `log`)、設定の書き換え (`set-endpoints` / `set-listen`)、プロファイルの操作 (`profiles` / `switch` / `add-profile` / `remove-profile` / `rename-profile`)。導入後は `/usr/local/lovyanvpn/bin/lovyanvpnctl` |
| `com.lovyan03.lovyanvpn.plist` | LaunchDaemon の定義。両機で同じ (役割は設定から決まる) |
| `test-packaging.sh` | 上のスクリプトを、実機の設定に触れずに確かめる (root 不要) |

## 置き場所

```
/usr/local/lovyanvpn/            root:wheel 755
  bin/lovyanvpn                  バイナリ (リポジトリの bin/lovyanvpn と同じもの)
  bin/lovyanvpnctl
  etc/                        root:wheel 700 — 設定と鍵 (ファイルは 600)。稼働中は読むだけ
    private.key public.key    自機の鍵ペア (マシンごとに 1 つ。全プロファイル共通)
    machine.json              マシン全体で共通の値 (feth の名前 host_if・carrier_if)
    active                    initiator が選ぶプロファイル名を記したファイル (→ 「プロファイル」)
    profiles/                 root:wheel 700 — 接続先ごとのプロファイル (ファイルは 600)
      <名前>.json             プロファイル (相手の公開鍵と事前共有鍵の値を含む)
      <名前>.json.bak         設定を書き換えたときだけ在る: 書き換える直前の内容。事前共有鍵の値を含む (→ 「設定の書き換え」)
    config.json.migrated      移行前の config.json (読まない。移行の記録 → 「プロファイル」の「移行」)
    psk.key                   移行前の事前共有鍵のファイル (読まない。値は profiles/default.json に写してある)
  var/                        root:wheel 700 — 稼働中に書くもの
    init-ts.state             responder: 旧単一ピアの受理時刻
    init-ts.state.<SHA-256>   responder: 相手の静的公開鍵ごとの受理時刻
    status.json               状態 (5 秒ごとに書き直す)
    lovyanvpn.log  lovyanvpn.log.1  記録 (4MB で切り替え、1 世代だけ残す)
    launchd.log               記録のファイルを開く前の起動の失敗と、異常終了の出力 (切り替わらない → 「launchd.log の扱い」)
    serve.lock                同じ var/ を使う実行を 1 つにするためのロック (中身は空)
  pub/                        root:wheel 755 — 誰でも読めるもの (書けるのは root だけ)
    status.json               root:wheel 644 — 状態の抜粋 (利用者のセッションのアプリ用 → 「公開用の状態ファイル」)
  etc.staging/                導入の途中だけ在る (設定と鍵をそろえ、プロファイル方式へ移す置き場所。そろったら etc/ に名前が変わる)
/Library/LaunchDaemons/com.lovyan03.lovyanvpn.plist     root:wheel 644
/var/run/lovyanvpn/              feth の所有記録とロック (再起動で消える)
```

- 設定 (`etc`) と、稼働中に書き換わる状態 (`var`) はディレクトリを分けてある。
- `serve` は起動のたびに、`/` から `etc`・`var` までの全ての要素が「symlink でない実物のディレクトリで、所有者が
  root、グループ・他人が書けない」こと、`etc`・`var` が root の 700 であること、`etc` の中身が全て root の 600 の
  通常ファイルであることを確かめる。満たさなければ始めない (記録は `var/launchd.log`)。
  `etc` の中で通常ファイルでなくてよいのは `profiles` という名前の 1 つだけで、これは root の 700 の実物の
  ディレクトリ (symlink は不可)、その中身は全て root の 600 の通常ファイルであること (下にさらにディレクトリは置けない)。
  利用者が書ける場所に root が状態を書くと、利用者が置いた symlink の先を root の権限で書き換えることになるため。
  `pub` (`-pub` で渡す) も同じ基準で確かめる。違いは、`pub` 自体が 700 でなくてよいこと (755) だけ。
- **権限 (mode) に加えて ACL も調べる。** macOS のアクセス権は mode と ACL の両方で決まり、mode が 700 / 600 でも、
  ACL の項目が「誰でも書ける」「誰でも読める」を許していれば、その利用者は書ける・読める。上の全ての要素と
  `etc` の中身について、**権限を与える ACL の項目 (allow) が 1 つでもあれば始めない** (相手が誰でも、継承だけの
  項目でも同じ)。権限を取り上げるだけの項目 (deny) は通す — macOS が利用者のホームと `~/Library` に標準で付ける
  「everyone deny delete」がこれに当たる。`/`・`/usr`・`/usr/local`・`/Library`・`/Library/LaunchDaemons` には、
  標準では ACL は付かない。確かめ方は `ls -lde <パス>` (ACL があれば、権限の末尾に `+` が付き、次の行に項目が出る)、
  取り除くのは `sudo chmod -N <パス>`。
- `/usr/local` の所有者が root でない機体 (古い Homebrew の構成など) や、`/usr/local` に権限を与える ACL が付いた
  機体には、この配置では導入できない (`install.sh` が、何も変えずに止まる)。

## responder のピア設定

常駐 responder は起動時に `etc/profiles/` の responder プロファイルを全件読み込む。
1 件の既存設定はそのまま動作する。2 件以上にする前に、既存プロファイルを含む各プロファイルに
相手の IPv4 アドレス `peer_ip` を設定する。全件で `host_cidr` と MTU を揃え、相手の IPv4、
公開鍵、PSK はピアごとに異なるものを使う。待ち受けは 1 ポートで、マシン共通の設定が無ければ
全件の `listen` を揃える。`set-listen` はマルチピアでは `machine.json` の `listen` を更新する。

`add-profile`・`remove-profile`・`set-listen` の反映はサービス再起動時。最後のピアは削除できない。
responder の `active` はピアの選択に使わず、`switch` はエラーになる。
initiator は従来どおり `active` の 1 件を使う。`switch` で responder へ切り替えることはできない。

公開状態の `peers` は起動時に読み込んだ各ピアの状態。従来のトップレベル項目は、
名前順で最初の接続中のピアを表す。接続中のピアがいなければ、名前順で先頭のピアを表す。
`profiles` はディスク上のプロファイル名を引き続き表示する。

## 導入

新規導入には、初期設定ディレクトリ (`~/.lovyanvpn/`、`keygen` と `setpeer` を済ませ `check` が通るもの) と
ビルドしたバイナリ `bin/lovyanvpn` を使う。

```sh
scripts/build.sh                                   # bin/lovyanvpn を作る
bin/lovyanvpn version

packaging/install.sh --role responder --dry-run    # 待ち受ける側。行う処理を表示するだけ (root 不要)
sudo packaging/install.sh --role responder         # 待ち受ける側

packaging/install.sh --role initiator --dry-run    # 接続を始める側
sudo packaging/install.sh --role initiator         # 接続を始める側 (接続先を上書きするなら --endpoint 名前:ポート を追加)
```

`install.sh` が行うこと:

0. **導入先の検査 (何も変えない)。** `/` から `/usr/local/lovyanvpn` と `/Library/LaunchDaemons` までの在る要素、
   既にある `bin`・`etc`・`var`・`pub` とその中身・plist が、symlink でなく、root だけが変えられるもので、権限を与える ACL も
   付いていないことを確かめる (`serve` の起動時の検査と同じ基準。バイナリの `pathcheck` で行う)。
   **1 つでも外れていれば、何も作らず・変えず・消さずに終了コード 2 で止まり、理由を表示する。**
1. `/usr/local/lovyanvpn/{bin,etc,var,pub}` を作る (作ったものの ACL は取り除く。`/usr/local` など既存の親の ACL には触れない)。
   `pub` は 755 で、中身は `serve` が起動してから書く (導入の時点では空)。
2. バイナリと `lovyanvpnctl` を置き、置いたものが複製元とハッシュで一致することを確かめる。
3. `~/.lovyanvpn/` (または `--source` で指定したディレクトリ) の `config.json`・`private.key`・`public.key`・`psk.key` を複製する (root 所有・600)。
   複製の前後でハッシュが一致することを確かめる。鍵の値もハッシュも表示しない。複製は `etc.staging/` で行い、
   そろえて (下の 4b まで済ませて) から `etc/` へ名前を変える (`etc/` に半端な設定が残らない)。
4. initiator は、`--endpoint 名前:ポート` を指定すると複製元の接続先を上書きする
   (未指定なら複製元の `config.json` にある接続先をそのまま引き継ぐ。複数指定可)。
   - 4b. 設定を**プロファイル方式へ移す** (下の「プロファイル」の「移行」)。新しい導入では、ここで
     `profiles/default.json` と `active` (中身は `default`) ができる。
5. responder は、`~/.lovyanvpn/init-ts.state` があれば `var/` へ複製する (通常ファイルで、長さが正しい範囲のときだけ)。
   `var/launchd.log` を root の 600 で作っておく。
6. `serve -check` (`etc`・`var`・`pub` の場所の所有・権限・ACL、使用するプロファイルと鍵の読み込み) を通し、
   代表プロファイルの名前・役割・接続先または待ち受け・アドレスを表示する。
   `/` から `pub` までの途中に、他の利用者が通れない (実行権限の無い) ディレクトリがあれば「注意:」の行が出る
   (導入は止めない。その機体では、公開用の状態ファイルを一般の利用者が読めない)。
7. **検査が通ったら、最後に plist を置く。**

- **サービスの起動はしない。** ただし plist を置いたあとは、**起動しないまま再起動しても、起動時に自動で始まる**。
- **途中で失敗した場合 (終了コード 1) は、plist を置いていない** ので、再起動しても始まらない。表示された原因を直して、
  同じコマンドをもう一度実行すれば、続きから入れ直す (バイナリは置き直し、`etc.staging/` の残りは作り直す)。
  鍵が壊れている等で設定が検査を通らない場合は、移行の前の読み込みで止まり、`etc/` にはならない (複製元を直して
  やり直す)。`etc/` まで置いたあとの検査で失敗した場合は、`etc/` の中身を直すか、
  `sudo packaging/uninstall.sh --purge` で取り除いてからやり直す。
- 既に導入済み (plist がある) なら、何も変えずに終了コード 3 で止まる。
- `etc/` に設定が既にある場合 (`uninstall.sh` を `--purge` なしで実行したあと) は、その設定をそのまま使う
  (所有者・権限は変えない。root の 600 でなければ、手順 0 の検査で止まる)。
  - 既にプロファイル方式 (`etc/active` がある) なら、プロファイルも `active` もそのまま使う。この場合 `--role` は
    使わない: 役割はプロファイルごとに持つので、有効なプロファイルの役割と食い違っていても、「注意:」を表示するだけで止めない。
  - 移行前の形 (`etc/config.json` だけがある。`stage1-14` 以前の導入) なら、4b の移行だけを行う (`--role` が
    `config.json` の役割と食い違えば、何も変えずに止まる)。
- `etc/` に `config.json` も `active` も無いのに他のファイルがある場合は、何も変えずに止まる (この導入が置いたものではない)。
- 元の `~/.lovyanvpn/` は変更しない。常駐が動いている間は、同じ feth 名を使う手動の `run` は始まらない
  (feth の所有の検査で止まる)。
- `--dry-run` は root なしで使える。ただし導入済みの機体では、root でないと `etc`・`var` の中身を調べられないので、
  その部分の検査を省いたことを表示する (`sudo` を付ければ全部調べる)。

起動:

```sh
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl start     # 先に responder、次に initiator
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl status
```

## 日常の操作

以下では `/usr/local/lovyanvpn/bin/lovyanvpnctl` を `lovyanvpnctl` と省略して表記する。

| コマンド | 内容 |
|---|---|
| `sudo lovyanvpnctl status` | launchd の状態、トンネルの状態、記録の末尾。終了コード: 0 = 接続中 / 1 = 動いているが通信できない (未接続、または鍵はあるがデータ面が止まっている) / 3 = 動いていない / 4 = 分からない (下の「status の終了コード」) |
| `sudo lovyanvpnctl start` | 始める (`stop` で無効にしてあれば有効に戻す) |
| `sudo lovyanvpnctl stop` | 止める。**`start` するまで、再起動しても始まらない** (無効にしてからジョブを外す) |
| `sudo lovyanvpnctl restart` | 起動し直す |
| `sudo lovyanvpnctl log [行数]` | 記録の末尾 |
| `sudo lovyanvpnctl set-endpoints <一覧>` | 有効なプロファイルが initiator のとき: 接続先を書き換える。**反映は `restart` のあと** (下の「設定の書き換え」) |
| `sudo lovyanvpnctl set-listen <ポート>` | responder の共通の待ち受けポートを書き換える。**反映は `restart` のあと** (同上) |
| `sudo lovyanvpnctl profiles` | プロファイルの一覧と、有効なもの (下の「プロファイル」) |
| `sudo lovyanvpnctl switch <名前>` | initiator の有効なプロファイルを切り替えて、**起動し直す** (1 回で行う) |
| `sudo lovyanvpnctl add-profile <名前> < JSON` | プロファイルを足す (内容は標準入力の JSON) |
| `sudo lovyanvpnctl remove-profile <名前>` | プロファイルを消す (有効なものは消せない) |
| `sudo lovyanvpnctl rename-profile <旧> <新>` | プロファイルの名前を変える (有効なものなら追随する) |

`lovyanvpnctl --dry-run start|stop|restart` は、実行する `launchctl` のコマンドだけを表示する
(`--dry-run set-endpoints …`・`--dry-run set-listen …`・`--dry-run switch …` などは、呼び出すバイナリのコマンドだけを
表示する。値の検査はしない)。

止めると (`stop`・`uninstall.sh`・シャットダウン)、`serve` は SIGTERM を受けて、自分が作った feth を片付けてから終わる。
片付けずに終わった場合 (強制終了・電源断) の残りは、次の起動の最初に回収する (所有者の死亡を確認できたものだけ)。

### プロファイル

initiator は `etc/active` が指す 1 件を使う。responder は起動時に responder プロファイルの集合を読み、
一つの feth と UDP 待ち受けを共有して、ピアごとに独立したセッションを持つ。

- 設定は `etc/profiles/<名前>.json` に置く。相手の公開鍵と PSK を含むため root 所有・600 とする。名前は英小文字・数字・ハイフンで 1〜32 文字、先頭は英小文字か数字とする。
- 自機の鍵ペアと `machine.json` の feth 名はマシン共通。responder は全件で `host_cidr` と MTU を揃える。
- initiator は `active` が無い、指す先が無い、またはそのプロファイルが不正な場合は起動しない。
- responder として起動する集合に initiator のプロファイルが混ざると起動しない。復旧は「始まらない・繋がらないとき」を参照する。

プロファイルの中身 (`add-profile` に渡す JSON と同じ形。知らない項目があれば読まない):

```json
{
  "role": "initiator",
  "peer_public_key": "<相手の公開鍵 (base64)>",
  "psk": "<事前共有鍵 (base64)>",
  "endpoints": ["office.example.com:47800", "192.0.2.7:47800"],
  "host_cidr": "10.99.2.2/24"
}
```

| 項目 | 意味 |
|---|---|
| `role` | `initiator` (接続を始める側) / `responder` (待ち受ける側) |
| `peer_public_key` | 相手の端末の公開鍵 (相手の `pubkey` の出力) |
| `psk` | 事前共有鍵。相手と同じ値 (片方で `keygen -psk` で作ったものを、安全な経路で写す)。**秘密** |
| `endpoints` | initiator だけ (必須): 接続先の一覧。`set-endpoints` と同じ形・同じ上限 (16 件) |
| `listen` | responder だけ (必須): 待ち受け。`:ポート` か `IPv4 のアドレス:ポート` |
| `peer_ip` | 複数ピアの responder で必須: 同じサブネット内の相手の IPv4 アドレス |
| `host_cidr` | トンネル内の自機のアドレス (IPv4 の `アドレス/長さ`) |
| `keepalive_sec` `rekey_sec` `dead_sec` `mtu` | 省ける (省けば既定値 25 / 120 / 5 / 1400)。相手との間で変える必要があるときだけ書く |

名前は本文に書かない (ファイル名が持つ)。自機の鍵・feth の名前は書けない (マシン共通)。

#### 一覧と切り替え

```sh
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl profiles          # 一覧。initiator の有効なものに * が付く
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl switch office     # initiator 専用。office に切り替えて起動し直す
```

- `profiles` は読むだけ。`etc` は root だけが読めるので、root でなければ「読めない」と伝えて終わる (終了コード 4。
  `status` と同じ流儀)。動いているサービスが使っているプロファイルの名前と、在るものの名前の一覧は、公開用の
  状態ファイルの `profile`・`profiles` で、root でなくても読める。
  検査を通らないプロファイルは、一覧に「使えない: 理由」と出る (そのままでは `switch` できない)。
- **initiator の `switch` は、切り替えと再起動を 1 回で行う** (GUI からの管理者の確認を 1 回にするため)。
  - 切り替える前に、切り替え先が `serve` の読み込みと同じ検査を通ることを確かめる。**無い・検査を通らない場合は、
    何も変えず、起動し直しもしない** (終了コード 1。名前の形が規則に合わなければ 2)。
  - `active` を書き換えたあとも、`serve` と同じ検査と読み込みで確かめ、通らなければ `active` を元に戻す。
  - 既にそのプロファイルが有効なら、何も変えず、起動し直しもしない (終了コード 0)。
  - サービスを止めてある (`stop` した・まだ始めていない) ときは、切り替えだけを行い、始めない
    (次の `start` で、切り替えたプロファイルで始まる)。
  - 切り替えたあと、起動し直しに失敗した場合は、終了コード 1 で「切り替えたが、起動し直せない」と出す
    (`active` は切り替え済み。`sudo lovyanvpnctl restart` をやり直す)。
- 終了コード (`switch`): 0 = 切り替えた (動いていれば起動し直した)・既に有効 / 2 = 使い方・名前の形の誤り / 1 = それ以外の失敗。
- `active` が壊れている・無い状態からも、検査を通るプロファイルへの `switch` はできる (復旧の手段)。
- トンネル内のアドレス (`host_cidr`) はプロファイルごと。切り替えると、自機のトンネル内のアドレスも、そのプロファイルの値になる。
- responder の受理時刻は、複数ピアでは `var/init-ts.state.<SHA-256>` に保存する。末尾は相手の静的公開鍵を Base64 から復号した 32 バイトの SHA-256。プロファイル名を変えても保存先は同じ。
- 単一ピアでは該当する鍵別ファイルがあればそれを使い、無ければ `var/init-ts.state` を使う。複数ピア起動時には、読み込めた旧共通ファイルの値も全ピアの下限となる。時計が進みすぎた場合は「復旧手順」を参照する。

#### 足す・消す・名前を変える

```sh
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl add-profile office < office.json   # 内容は標準入力から (事前共有鍵を引数に書かない)
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl remove-profile office
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl rename-profile office work
```

- どれもサービスを再起動しない。追加先は initiator では `switch`、responder では再起動で反映する。
- **`add-profile` は、書く前に全体を検査し、失敗したら何も書かない。** 検査するもの:
  名前の規則 / JSON の形 (知らない項目・同じ項目の重複・`null`・うしろに続く余分な内容は不可。64 KiB まで) / 役割と項目の整合
  (initiator は `endpoints` が必須で `listen` を持たない。responder は `listen` が必須で `endpoints` を持たない) /
  相手の公開鍵と事前共有鍵の形 (base64 の 32 バイト。余分な空白は不可。相手の公開鍵が自機のものと同じなら不可) /
  接続先 (`set-endpoints` と同じ検査。16 件まで・重複不可・IPv6 不可) / 待ち受け / アドレス (IPv4、長さ 1〜30) /
  時間と MTU の範囲。最後に、`serve` の読み込みと同じ検査を通す。
  - **同じ名前が在れば失敗する** (置き換えない)。内容を変えるなら、別の名前で足すか、消してから足す
    (接続先だけなら initiator の `switch` と `set-endpoints`、共通の待ち受けポートだけなら responder の `set-listen`)。
  - 同じ項目を 2 回書いたもの (大文字と小文字だけが違う名前も同じ項目) と、値に `null` を書いたものは断る
    (どちらの値を意図したのか・省いたのかが分からない入力を、片方に決めて採らない。省く項目は、項目ごと書かない)。
    置いてあるプロファイルと `machine.json` の読み込みも同じ基準で、重複や `null` があれば `serve` は始めない
    (このパッケージのコマンドが書くファイルは、どちらも含まない)。
  - 足したプロファイルは、ファイルの中身と `profiles/` の中の名前をディスクへ送ってから「足した」と答える
    (送れなければ、置いたものを取り除いて失敗する)。
  - プロファイルは 32 件まで。
  - 入力の事前共有鍵は、画面にも記録にも出ない (エラー文にも入らない)。入力に使ったファイル (上の例の `office.json`) は
    事前共有鍵を含むので、足し終えたら消す。
  - 終了コード: 0 = 足した / 2 = 使い方・名前や入力の形の誤り / 1 = それ以外 (同じ名前が在る・設定ディレクトリが検査を通らない等)。
- **`remove-profile`**: initiator の有効なプロファイルと、正常な responder 集合の最後のピアは消せない。無い名前は失敗する。
  - **稼働中の responder でピアを失効させるときは、`sudo lovyanvpnctl remove-profile <名前>` の成功後、直ちに `sudo lovyanvpnctl restart` を実行する。** 再起動までは旧セッションも新規接続の受け付けも続く。最後のピアを緊急に遮断する場合は `stop` し、設定を入れ替えてから起動する。
  書き換える前の内容 (`<名前>.json.bak`) があれば、一緒に消す。
  - **`remove-profile` は、事前共有鍵の完全な消去ではない。** 消すのは `profiles/<名前>.json` とその bak だけ。
    移行で作られたプロファイル (`default`。名前を変えたあとも同じ) の事前共有鍵は、移行前のファイル `etc/psk.key` にも
    残っている (移行は `psk.key` を消さない。古い版へ戻すときのため)。その事前共有鍵を使い終えたのなら、古い版へ戻す
    予定が無いことを確かめたうえで、`sudo rm /usr/local/lovyanvpn/etc/psk.key` で消す (`serve` は `psk.key` を読まない)。
    `add-profile` の入力に使ったファイルや、止まった書き換えの一時ファイル (`*.tmp`) が残っていれば、それも同じ。
    ファイルを消しても、ディスク上の領域が上書きされるわけではない。相手との事前共有鍵そのものを無効にしたい場合は、
    相手の側でも、その事前共有鍵のプロファイルを消す (または、新しい事前共有鍵のプロファイルに入れ替える)。
- **`rename-profile`: 新しい名前の規則と重複を検査する。** 有効なプロファイルなら、`active` も新しい名前に追随する
  (内容は同じなので、再起動は要らない)。どこで止まっても・電源が落ちても、`active` は「在って読めるプロファイル」を
  指したままになる順序で行う: 新しい名前を置く → その中身と `profiles/` をディスクへ送る → `active` を新しい名前に
  置き換えて `etc` をディスクへ送る → 古い名前を消す。ディスクへ送れなければ先へ進まない (新しい名前を送れなければ、
  何も変えずに失敗する。`active` を送れなければ、古い名前を消さずに失敗し、同じ内容のプロファイルが 2 つの名前で残る。
  その場合は、原因を取り除いてから、有効でない方の名前を `remove-profile` で消す)。
  動いているサービスの状態の表示 (`profile`) は、再起動するまで古い名前のまま。
- `active` が在るのに読めない (中身が正しくない) 間は、`remove-profile`・`rename-profile` が失敗する
  ことがある。initiator では有効な先を `switch` で決める。responder では `switch` が使えないため、停止中に互換用の `active` の内容を確認する。

#### stage1-20 へ戻すとき

`peer_ip` をプロファイルに追加したり `machine.json` に `listen` を書いたりすると、stage1-20 は未知の項目として設定を拒否する。変更前に `etc` の保護されたバックアップを取り、戻す場合は stage1-20 が読める設定と有効な `active` を復元する。複数ピア運用中の鍵別の受理時刻は stage1-20 が読まないため、旧共通ファイルに戻ると再送拒否の下限が古くなり得る。切り戻し前に保存済みの受理時刻と対象の鍵を確認する。

#### 移行 (`stage1-14` 以前の設定から)

`stage1-14` までは、設定を `etc/config.json` (と、事前共有鍵の `etc/psk.key`) の 1 組で持っていた。`install.sh` が、
これをプロファイル方式へ移す (バイナリの `migrate-profiles`。手で行うものは無い)。

- `config.json` の値を、そのまま写す: feth の名前は `machine.json` へ、それ以外 (役割・相手の公開鍵・接続先・待ち受け・
  アドレス・時間・MTU) は `profiles/default.json` へ。事前共有鍵は、`psk.key` の値を `profiles/default.json` へ写す。
  `active` は `default` にする。
- `config.json` は **`config.json.migrated` として残す** (以後は読まない)。`psk.key`・鍵のファイル・以前の
  `config.json.bak` には触れない (`psk.key` も以後は読まない。古い版へ戻すときのために残してある)。
- **移す前とあとで、`serve` と同じ読み込みが通り、読み込まれる設定 (鍵・相手・事前共有鍵・接続先・待ち受け・アドレス・
  時間・インターフェース) が同じであることを確かめる。** 通らなければ、作ったものを消して `config.json` を元の名前に
  戻し (移行前の形に戻る)、`install.sh` は plist を置かずに止まる。
- 移す前の設定がもともと検査を通らない場合 (鍵が壊れている等) は、何も変えない。
- **途中で止まった場合 (プロセスの終了・電源断) も、読めるのは「移行前の形」か「そろったプロファイル方式」のどちらかで、
  もう一度 `install.sh` を実行すれば最後まで進む。** そのための順序:
  1. `machine.json` と `profiles/default.json` を置く。どちらも、一時ファイルに全部を書いて中身をディスクへ送ってから、
     名前の変更でその名前にする (書きかけの内容が、読まれる名前で見えることは無い)。
  2. `profiles/` と `etc` をディスクへ送る。送れなければ先へ進まない (移行前の形に戻して失敗する)。
  3. `active` を置く (1 と同じく一時ファイルから。置いたあと `etc` をディスクへ送る)。`active` が現れるのはここが最初で、
     そのとき、指す先は 2 でディスクにある。
  4. 移したあとの読み込みを確かめる (上の項目)。
  5. `config.json` を `config.json.migrated` に名前を変える (移行が済んだ記録。最後に行う)。
- 止まったあとの再実行は、残っているものから続きを決める:
  - `active` が無い (3 より前に止まった): 残り (`machine.json`・`profiles/default.json`・一時ファイル `*.tmp`) を消して、
    1 から作り直す。
  - `active` と `config.json` の両方が在り、2 つが同じ設定 (3 と 5 の間で止まった): ディスクへ送り直して確かめ、
    5 だけを行う。
  - `active` が空か、`default` の先頭の一部だけ (`active` を直接書いていた、公開前の版の残り): `active` を消して、1 から作り直す。
  - それ以外 (2 つが食い違う・`active` の指す先が無い・`profiles/` に `default` 以外がある) は、この移行の残りではない
    別の設定とみなし、どちらが今の設定かを黙って決めずに、何も変えずに止まる。
- `stage1-15` の `serve` は、移行前の形のままでは始まらない (`設定が移行前の形 …` と記録に出して終わる)。
  更新は、必ず `uninstall.sh` → `install.sh` の手順で行う (「更新とアンインストール」)。
- 旧リリースに戻す場合は、そのリリースの配置と手順を使う。現在のプロファイル形式で変更した内容は
  旧形式の `config.json` には反映されない。

### 設定の書き換え (`set-endpoints` / `set-listen`)

接続先 (initiator) と待ち受けのポート (responder) は、プロファイルを手で編集せずに書き換えられる。
initiator の `set-endpoints` は `active` が指すプロファイルを更新する。`set-listen` は、複数ピア、マシン共通の `listen` を既に設定済み、または単一ピアで `active` がそのピアを指さない場合に `machine.json` を更新する。それ以外の単一 responder ではプロファイルを更新する。プロファイルを書き換える場合のバックアップは `profiles/<名前>.json.bak`。マシン共通値は `machine.json` を原子的に置き換える。

のちの GUI の設定編集も、このコマンドを通す。

```sh
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl set-endpoints home.example.com:47800,192.0.2.7:47800   # initiator
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl set-listen 47800                                       # responder
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl restart                                                # 反映する
```

- **反映は再起動後。** 設定コマンドはサービスを再起動しない (コマンドの出力にもそう出る)。
  動いている `serve` は起動時に読んだ値のまま動き続け、公開用の状態ファイルの `endpoints`・`listen` も、`restart` する
  までは前の値のまま (公開用の値は「いま動いているサービスが使っている値」)。responder のポートを変えたら、
  initiator の接続先のポートも合わせて変える (片方だけ変えると繋がらない)。
- **値は厳密に検査し、形の違うものは直さずに断る** (終了コード 2。何も変えない)。
  - `set-endpoints`: カンマ区切りの `ホスト:ポート`。1 件以上 **16 件以下**で、重複は不可 (名前の大文字・小文字の違いだけのものも重複)。
    書いた順に、設定の `endpoints` になる (全部を置き換える。追加ではない)。空白、空の要素 (末尾のカンマなど)、余分な文字は不可。
    - ホストは DNS 名か IPv4 のアドレス。DNS 名は、全体で 253 文字以内、`.` で区切った各部分が 1〜63 文字の英数字と `-`
      (`-` で始まらない・終わらない)。末尾の `.`、`_`、日本語などの文字は不可。`1.2.3` や `256.1.1.1` のような
      アドレスの書き損じ (最後の部分が数字だけの名前) も不可。
    - **IPv6 のアドレスは不可** (`[::1]:47800` など)。このトンネルの UDP は IPv4 だけなので、書けても繋がらない。
    - ポートは 1〜65535 の 10 進の整数 (先頭の 0、符号、サービス名は不可)。
    - 名前が実際に引けるか・相手がそこに居るかは調べない (形の検査だけ)。
    - **上限: 16 件まで、1 件は 259 文字まで。** 1 件の上限は、DNS 名の最大長 253 文字 + `:` + ポートの最大 5 桁
      (形の正しい要素は、これを超えない)。件数は、2 台の間の 1 対 1 で実際に使う候補 (DDNS 名・LAN のアドレスなどの 2〜4 件) に
      4 倍の余裕を取った値。一覧は公開用の状態ファイルにそのまま出て、`serve` は接続のたびに一覧を順に名前解決するので、
      際限なくは受けない。最大の一覧でも、引数は 4,159 バイト、公開用の状態ファイルは 5 KiB ほど (アプリが読む上限 1 MiB の
      1/200 程度)。のちの GUI の設定編集も、同じ上限を使う。
  - `set-listen`: 1〜65535 の 10 進の整数だけ (`:47800` のような書き方も不可)。差し替えるのはポートだけで、
    設定の `listen` に束縛するアドレスが書いてあれば (既定は空 = 全て)、アドレスの部分はそのまま保つ。
  - 値は 1 つの引数で渡す (2 つ以上の引数は使い方の誤り)。
- **役割が合わなければ、何も変えずに失敗する** (終了コード 1): responder の `set-endpoints`、
  initiator のときの `set-listen`。
- **書き換えるのは該当の 1 項目だけ。** ほかの項目 (役割・相手の公開鍵・鍵のファイル名・インターフェース・時間など) は
  読んだ値のまま書き戻す。相手の公開鍵と事前共有鍵の値も読んだまま書き戻し、画面には出さない。鍵のファイルと `active` には書かない。
  プロファイル を手で編集して字下げなどを変えてあった場合、書き方は標準の形に戻る (値は変わらない)。
- **プロファイルの更新では、書く前後に `serve` の設定検査を通す。**
  1. 書く前: `etc` までの経路と `etc` の中身 (root だけが変えられる・600・ACL なし) を確かめ、書き換えたあとの内容が
     `serve` の読み込み (設定の値と鍵の検証) を通ることを確かめる。通らなければ何も変えない。もともと `serve` が
     始められない設定 (鍵が欠けている等) は、先にそれを直すまで書き換えられない。
  2. 今の プロファイル の内容を、`etc` の中の一時ファイルに書いておく (root の 600。bak にはまだ触れない)。
  3. 新しい内容を、新しいファイルに書いてから置き換える (root の 600。書きかけが プロファイル として見えることは無い)。
  4. 置いたものを、もう一度 `serve` と同じ検査と読み込みで確かめる。
  5. 通ったら、2 の一時ファイルを `etc/profiles/<名前>.json.bak` に置く (残すのは直前の 1 世代で、次に**成功した**書き換えで置き換わる)。
- **失敗した書き換えは bak を変えない。** bak に触れるのは、書き換えが最後まで通った 5 だけ。
  bak は常に「最後に成功した書き換えの、直前の内容」で、失敗した試行が戻し先を消すことは無い。
  失敗したときに何が変わっているかは、メッセージに出る (どれも終了コード 1):
  - 「何も変えていない」: 3 の置き換えより前に止まった。プロファイル も bak も、元のファイルのまま。
  - 「<名前>.json は元の内容に戻した」: 4 の検査か 5 の置き換えに失敗し、プロファイル に元の内容を置き直した
    (内容は 1 バイトも違わない。ファイルとしては置き直している)。bak は変えていない。
    戻したのは プロファイル の内容で、4 の検査が `etc` のほかの問題 (余計なファイルなど) で落ちた場合、その問題は残る。
  - 「元の内容に戻せない」: 置き直しにも失敗した。プロファイル は元の内容ではない。元の内容は、メッセージに出る
    `etc/profiles/<名前>.json.bak.*.tmp` (2 の一時ファイル) に残してある。bak は変えていない。
    原因を取り除いてから、その一時ファイルの内容を プロファイル に戻し、一時ファイルを消す。
- 3 と 5 の間で電源が落ちた場合、プロファイル は新しい内容、bak は前の世代のままで、変更前の内容は
  `etc/profiles/<名前>.json.bak.*.tmp` に残る (`serve` の起動は妨げない)。
- 既に同じ値なら、何も書かない (bak も前のまま。終了コード 0)。
- 同じ設定の書き換えを 2 つ同時には行わない (あとから来た方が、何も変えずに失敗する)。
- 終了コード: 0 = 書き換えた、または既に同じ値 / 2 = 使い方・値の形の誤り (何も変えていない) /
  1 = それ以外の失敗 (役割が合わない・検査を通らない・書けない。メッセージに、変えたかどうかが出る)。
- 元に戻すには、前の値でもう一度実行する。bak から手で戻す場合は、root の 600 のまま置き換えて
  (`sudo cp -p /usr/local/lovyanvpn/etc/profiles/<名前>.json.bak /usr/local/lovyanvpn/etc/profiles/<名前>.json`)、`serve … -check` を通してから `restart` する。
- **bak は事前共有鍵を含む。** bak は、書き換える前のプロファイルの内容そのままなので、相手の公開鍵と事前共有鍵の値が
  入っている (2 の一時ファイル `*.bak.*.tmp` も同じ)。プロファイルと同じ場所 (root の 700 の `etc/profiles/`) に root の 600 で
  置かれ、`serve` と設定のコマンドは、起動・実行のたびに、プロファイルと同じ基準 (所有者・600・ACL なし) で検査する。
  **鍵のファイルと同じに扱う**: 権限を広げない、`etc` の外へ写さない、退避・共有・添付するファイルに含めない。
  事前共有鍵を入れ替えたあと、前の事前共有鍵を残したくなければ、bak も消す (`sudo rm`。bak が無くても動作に影響しない)。
- `uninstall.sh` は、`--purge` を付けなければ bak も残す (`etc/` ごと残す)。
- プロファイルを消す (`remove-profile`) と、その bak も消える。名前を変える (`rename-profile`) と、bak も新しい名前に移る。
- 移行前の `etc/config.json.bak` (`stage1-14` までの書き換えの bak) が残っていても、読まない・触れない (不要なら手で消す)。

### status の終了コード

`lovyanvpnctl status` の 0 と 1 は、次の 3 つがそろった場合だけ返る。

1. launchd の上でサービスが実際に動いている (`launchctl print` の `state = running` と `pid`)。
2. 状態 JSON を書いたプロセス (`pid`) が、その動いているプロセスと同じ。
3. 状態 JSON が新しい (`updated_at` が「間隔の 3 回分 + 5 秒」以内。今より 5 秒を超えて先の時刻も、新しいとは読まない)。

状態 JSON は「最後に書いた内容」なので、それだけを見ると、止めた直後や、手で起動した別の実行が残した新しい内容を
「動いている」と読んでしまう。そろわない場合:

| 状況 | 終了コード |
|---|---|
| launchd では動いていない (状態 JSON が新しくても) | 3 (注意の行が出る) |
| launchd で動いている pid と、状態 JSON の pid が違う (起動し直した直後、始められずに再起動を繰り返している) | 4 (注意の行が出る) |
| 動いているが、状態 JSON の更新が止まっている | 3 |
| 状態 JSON が無い・読めない・root でない | 4 |

0 は「このプロセスが動いていて、使える鍵世代を持っていて、データ面 (`dataplane.state`) が `ok`」ことまでを表す。
鍵世代があっても、データ面が `ok` でなければ 1 を返し、「接続中だが通信できない」と出す (下の「データ面の見方」)。
0 は、相手が今も応答していることの確証ではない (相手が黙って落ちた場合は、生存確認が切れるまで `established` のまま)。
疎通は `ping` で確かめる。
`lovyanvpn status -var …` を直接呼んだ場合は、状態 JSON だけで答える (`-launchd running:PID` / `-launchd notrunning` を
付けると、同じ突き合わせをする)。

### 状態 JSON (`var/status.json`)

`serve` が 5 秒ごとに、新しいファイルを書いてから置き換える (読み手に書きかけは見えない)。root だけが読める。
`lovyanvpnctl status` はこれを整形して出す (`lovyanvpn status -var /usr/local/lovyanvpn/var -json` でそのまま出る)。鍵の値は入らない。

| 項目 | 意味 |
|---|---|
| `schema` | 形式の版 (今は 2。`state` に `cleanup_failed` を足したときに上げた。版の違う状態は、ツールが「読めない」と答える) |
| `version` `src` `pid` `role` | 動いているバイナリと役割 |
| `state` | `running` / `stopped` (片付けて終了した) / `cleanup_failed` (終了したが、feth の片付けに失敗した。次の起動の最初に回収を試みる) |
| `cleanup_error` | `cleanup_failed` のときの理由 (それ以外では無い) |
| `started_at` `updated_at` `interval_sec` `uptime_sec` | `running` なのに `updated_at` が「間隔の 3 回分 + 5 秒」より古ければ、プロセスは動いていない |
| `established` | 使える鍵世代があるか。鍵の交換は UDP だけで進むので、これが `true` でも、`dataplane.state` が `ok` でなければフレームは運ばれていない |
| `dataplane.state` | データ面 (搬送側の feth + BPF の読み書き): `ok` / `recovering` (BPF がインターフェースから外れた。付け直しの途中) / `error` (読み取りが別の理由で失敗し続けている、または書き込みが失敗し続けている = `write_state` が `error`) / `failed` (回復をあきらめた。この実行は終了する) |
| `dataplane.device` `carrier_ifindex` `attached_at` | 今の BPF デバイスと、最後に結び付けたときの搬送側の ifindex・時刻 |
| `dataplane.read_error_count` `write_error_count` | 起動してからの、搬送側の読み取り・書き込み (注入) の失敗の回数 |
| `dataplane.write_state` `write_fail_run` `write_degraded_count` | 書き込みの側の今の状態: `ok` / `error` (続けて 5 回失敗した。次に書き込みが通るまで `error`)、今続けて失敗している回数、`error` に入った回数。`write_state` が `error` の間は `dataplane.state` も `error` (`stage1-10` 以前が書いた内容には無い) |
| `dataplane.reattach_count` `reattach_fail_count` | BPF の付け直しに成功した回数・失敗した回数 |
| `dataplane.last_error` `last_error_at` `fail_reason` | 最後の失敗 (読み取り・書き込み・付け直しのどれかを先頭に付ける) と時刻、`failed` のときのあきらめた理由 |
| `peer` | 相手の最新アドレス (まだ無ければ空) |
| `session_age_sec` | 今の鍵世代ができてからの秒数 (無ければ `null`)。スリープ中は進まない |
| `handshakes_ok` | 成立したハンドシェイクの数 |
| `wake_count` | スリープからの復帰を検出した回数 |
| `host_if` `carrier_if` `overlay` | feth の名前と、トンネル内の自機のアドレス |
| `init_ts.applicable` | responder なら `true`。initiator は `false` で、以下の項目は無い |
| `init_ts.state` | 受理時刻のファイルの今の状態: `none` (無い) / `ok` / `corrupt` (在るが使えない) / `unreadable` (在るが読めない) |
| `init_ts.load_state` | 起動時の状態 (同じ 4 種類) |
| `init_ts.floor_ns` `floor_time` | これ以下の時刻の開始は受け付けない値 (相手の時計。`floor_ns` は 10 進の文字列) |
| `init_ts.last_save` `last_save_at` `last_save_error` | 最後の保存: `none` (起動してからまだ) / `ok` / `error` と、その時刻・理由 |
| `init_ts.save_ok_count` `save_error_count` | 起動してからの保存の成功・失敗の回数 |
| `log.write_error_count` `log.rotate_error_count` | 起動してから、記録 (`lovyanvpn.log`) の行を書けなかった回数・ファイルの切り替えに失敗した回数。0 でなければ劣化 (下の「記録の劣化の見方」) |
| `log.last_error` `log.last_error_at` | 最後の失敗の理由と時刻 (失敗が無ければ無い) |
| `stats` | 記録の stats 行と同じ数え上げ (調査用) |

### 公開用の状態ファイル (`pub/status.json`)

`var/` は root だけが読めるので、利用者のセッションで動くアプリ (メニューバーの常駐アプリなど) は状態 JSON を読めない。
そのため `serve` は、状態 JSON を書くたびに、**同じ内容からの抜粋**を `/usr/local/lovyanvpn/pub/status.json` にも書く
(plist が `-pub /usr/local/lovyanvpn/pub` を渡す。`-pub` を付けない実行は書かない)。

- 誰でも読める (`pub/` は root の 755、ファイルは root の 644)。書けるのは root だけ。`sudo` なしで
  `cat /usr/local/lovyanvpn/pub/status.json` が通れば、アプリからも読める。
- 書き方は状態 JSON と同じ: 新しいファイルを書いてから置き換える (読み手に書きかけは見えない)。間隔も同じ (5 秒)。
- 終了時の扱いも同じ: 片付けて終われば `stopped`、片付けに失敗すれば `cleanup_failed` を最後に書く。強制終了・電源断では、
  最後に書いた `running` が残る。最後の書き込みが失敗した場合も、前の内容が残る (下の「鮮度の目安」)。
- **アプリ専用の読み口。** `lovyanvpnctl status` と `lovyanvpn status` は、従来どおり `var/status.json` だけを読む
  (このファイルの有無・内容で、表示も終了コードも変わらない)。形式の版は状態 JSON と別に数える (今は 1)。
  版は「既にある項目の意味を変えたとき」に上げ、項目を足しただけでは上げない (`endpoints`・`listen` を足した `stage1-14` も、
  `profile`・`profiles` を足した `stage1-15` も 1 のまま)。読み手は、知らない項目を読み飛ばし、項目が無い場合 (古い版が書いた内容) にも備える。
- `serve` は起動のたびに、`pub` までの要素と `pub` 自体が「symlink でなく、root だけが書けて、権限を与える ACL が無い」
  ことを確かめ、満たさなければ始めない (`etc`・`var` と同じ。`pub` が無い場合も始めない — `install.sh` が作る)。
  `pub` は `etc`・`var` と別のディレクトリにする。
- 起動したあとで書けなくなっても、トンネルは止めない (記録に `公開用の状態ファイルを書けない` と出るのは最初の 3 回だけ)。
- **内容が 64 KiB を超える場合は書かない** (同じく記録に `公開用の状態ファイルを書けない … 内容が大きすぎる` と出て、
  トンネルは続ける。前の内容が残って古くなるので、アプリは下の「鮮度の目安」で状態不明として扱う)。アプリは 1 MiB を
  超えるファイルを読まないので、それより十分小さい値で書き手が止める。大きさが変わる項目は `endpoints` と `profiles` で、
  `set-endpoints` が受ける最大の一覧でも 5 KiB ほど、`add-profile` が受ける最大 (32 件 × 32 文字) の名前の一覧でも
  1.5 KiB ほどなので、ここで止まるのは、プロファイルを手で編集して接続先を大量に書いた場合などだけ
  (`serve` の読み込み自体は、件数で断らない)。

**入っている項目はこれで全部** (許可リスト。状態 JSON に項目が増えても、ここには自動では増えない):

| 項目 | 意味 |
|---|---|
| `schema` | この公開用の形式の版 (今は 1。状態 JSON の `schema` とは別) |
| `version` `src` `pid` `role` | 動いているバイナリと役割 |
| `state` | `running` / `stopped` / `cleanup_failed` (状態 JSON と同じ値。失敗の理由の文は入らない) |
| `updated_at` `interval_sec` | この内容を書いた時刻と、書く間隔 (秒) |
| `established` | 使える鍵世代があるか |
| `peer` | 相手の最新アドレス (まだ無ければ空) |
| `handshakes_ok` `session_age_sec` | 鍵世代の通し番号と、今の鍵世代ができてからの秒数 (無ければ `null`) |
| `wake_count` | スリープからの復帰を検出した回数 |
| `dataplane.state` `dataplane.write_state` | データ面の状態 (状態 JSON と同じ値) |
| `dataplane.read_error_count` `write_error_count` `reattach_count` `reattach_fail_count` | 読み取り・書き込みの失敗、BPF の付け直しの成功・失敗の回数 |
| `endpoints` | **initiator だけ**: 設定の接続先の一覧 (設定に書いてある `ホスト:ポート` の文字列の配列。名前を引いた結果ではない)。responder には項目ごと無い (`stage1-14` から) |
| `listen` | **responder だけ**: 設定の待ち受け (設定に書いてある文字列。既定は `:47800`)。initiator には項目ごと無い (`stage1-14` から) |
| `mtu` `effective_mtu` | 起動時に読んだ設定 MTU と、現在適用中の実効 MTU (`stage1-22` から) |
| `profile` | initiator の有効な名前、または responder の代表ピア名 |
| `peers` | responder のピア一覧。名前、確立状態、エンドポイント、セッション経過、ハンドシェイク数、復帰回数、送信元照合での破棄数 |
| `profiles` | 在るプロファイルの名前の一覧 (名前の順の、文字列の配列)。書くたびに調べ直す (`stage1-15` から) |

`endpoints`・`listen`・`mtu` は、動いている `serve` が**起動時に読んだ値**。`lovyanvpnctl set-endpoints`・`set-listen`・`set-mtu` で設定を
書き換えても、`restart` するまではここに現れない (「設定の書き換え」)。どれも秘密ではない値として公開している
(相手の宛先は通信すれば経路上で見え、待ち受けのポートは外から調べられる)。設定のほかの項目は公開しない。

`profile` は initiator では起動時に選んだ名前。responder では名前順で最初の接続中のピアを表し、全ピア未接続なら名前順の先頭を表す。`profiles` はディスク上の一覧なので、次の書き込みで追加・削除・改名を反映する。稼働中の `peers` のメンバーは再起動で更新される。名前変更の直後に `profile` が `profiles` に無いことがある。プロファイルの鍵と内側アドレスは公開しない。

入れていないもの: 受理時刻 (`init_ts` の全部。floor を含む)、失敗の理由の文 (`cleanup_error`・`dataplane.last_error`・
`fail_reason`・`log.last_error`)、BPF デバイスと ifindex、feth の名前とトンネル内のアドレス、記録の失敗の回数、`stats`、
起動時刻、設定のうち上の 2 つ以外 (相手の公開鍵・鍵のファイル名・時間の設定など)。鍵・事前共有鍵に関わる値は、
状態 JSON にも入っていない。詳細が要るときは `sudo lovyanvpnctl status` を使う。

**鮮度の目安。** このファイルは「最後に公開側へ書けた内容」で、分かるのは、書いた時点 (`updated_at`) の状態だけ。
このファイルから「今、動いている」「今、止まっている」のどちらも確定はできない。

- **新しい `running`** (`updated_at` が今から「`interval_sec` の 3 回分 + 5 秒」以内。既定の間隔 5 秒なら 20 秒):
  「最後の観測の時点 (`updated_at`) では動いていた」ことを表す。そのあとに止まったことは否定しない
  (止めた直後、強制終了の直後、同じ `pub` を指して手で起動した別の実行が書いたもの、でもこの内容になる)。
- **次のどれかなら「公開状態を確認できない (状態不明)」** として扱う。**「止まっている」ではない**:
  - **古い** — `running` なのに `updated_at` が上の範囲より前。プロセスが居なくなった (強制終了・電源断) 場合のほか、
    **トンネルは動いているのに、公開側の書き込みだけが失敗している** 場合も同じ見え方になる (`serve` は、公開用を
    書けなくてもトンネルを止めない。主の状態 JSON とは別々に書くので、片方だけが古くなることがある)。
  - **先の時刻** — `updated_at` が今より 5 秒を超えて先 (時計が戻された)。新しいとは読まない。
  - **ファイルが無い** — 導入されていない、`serve` がまだトンネルを立ち上げていない (始められずに再起動を繰り返している
    場合を含む) のほか、**起動してから最初の公開側の書き込みが失敗している**、**動いている間に消された** 場合も無い。
    どちらもトンネルは動いていることがある。
  - **読めない** — JSON として読めない、`schema` が知らない版。
- `stopped`・`cleanup_failed` は、止まった時点に書いた内容がそのまま残る (`uninstall.sh` も、`--purge` を付けなければ
  消さない)。これも「その時点で止まった」ことで、そのあと始め直したのに公開側を書けていない場合は残ったままになる。
  逆に、終了時の最後の書き込みが失敗すれば、止まっていても `running` が残る (やがて「古い」になる)。
- **読み手 (アプリ) への注意。** この情報だけで「停止済み」と断定しない。状態不明は状態不明として表示する。
  このファイルの内容を理由に、再起動・開始・停止などの操作を自動で実行しない。
- このファイルだけでは、launchd の上でサービスが実際に動いているかの突き合わせ (「status の終了コード」の 1・2) も
  できない。確かな判定が要るときは `sudo lovyanvpnctl status` を使う (launchd の状態と、主の状態 JSON を突き合わせる)。
- `established` が `true` でも、`dataplane.state` が `ok` でなければ通信できていない (「データ面の見方」)。

### 受理時刻の劣化の見方

受理時刻のファイルは、再起動のあとに「過去に受理された開始メッセージの再送」を計算の前に落とすためのもの。
使えなくても接続は続く (認証は Noise が行う)。落ちるのは再送に対する追加の守りだけ。次の状態は劣化として扱う:

- `init_ts.state` が `corrupt` か `unreadable` — ファイルを使えていない。`lovyanvpnctl status` に「劣化」と出る。
  次に開始を受理したときに保存できれば `ok` に戻る。ディレクトリが置かれている等、置き換えられない場合は戻らないので、
  下の復旧手順で初期化する。
- `init_ts.last_save` が `error`、または `save_error_count` が増え続ける — 保存できていない (記録に理由が出るのは
  最初の 5 回だけなので、続いているかはこの数で見る)。
- `load_state` が `none` なのは、初回の起動と初期化のあとだけ。それ以外で `none` なら、ファイルが消えている。

### データ面の見方

鍵の交換 (UDP) と、フレームの読み書き (搬送側の feth に結び付けた BPF) は別の経路なので、片方だけが止まりうる。
再起動の直後に、BPF の読み取りだけが `device not configured` (ENXIO) で止まり、「接続中」なのに何も通らなかったことがある。
ENXIO は「BPF がインターフェースから外れた」ことを表し、開いたままの BPF は元に戻らない。`serve` は次のようにする。

- 外れたら、搬送側・ホスト側の feth の様子 (在るか・ifindex・フラグ・MAC・`ifconfig` の出力) を、結び付けたときの値と並べて
  記録に出し (`データ面: …` の行)、BPF を開き直して結び付け直す。試みるのは 6 回まで (すぐ・0.2・0.5・1・2・4 秒後。合計約 8 秒)。
  付け直したあと 10 秒読めていれば、回数は数え直す。
- 付け直せた: `dataplane.state` は `ok` に戻り、`reattach_count` が増える。`lovyanvpnctl status` の「データ面」に回数が出る。
  **0 でなければ、外れた原因を記録の `データ面:` の行で確かめる** (ifindex が変わっていれば、feth が同じ名前で作り直されている)。
- feth が無くなっている、または 6 回試みても戻らない: `serve` は片付けて終了コード 1 で終わる (`データ面の回復をあきらめて終了する`)。
  launchd が起動し直し、起動の手順で feth の対を作り直す。最後の状態 JSON は `state=stopped`・`dataplane.state=failed`。
- 書き込みだけが失敗し続ける場合 (読み取りはエラーにならない。例: インターフェースが up でないと、BPF への書き込みは
  `network is down` になる): 相手から届いたフレームをホスト側へ渡せていない。書き込みが続けて 5 回失敗すると
  `dataplane.write_state` と `dataplane.state` が `error` になり、`lovyanvpnctl status` は「接続中だが通信できない —
  … 書き込みに失敗し続けている」(終了コード 1) と出す。読み取りが通っても解けず、**書き込みが 1 回通ると `ok` に戻る**。
  書き込みは相手からフレームが届いたときにしか起きないので、何も届かない間は、直っていても `error` のまま
  (相手側から `ping` を 1 発送れば確かめられる)。この場合は付け直しも終了もしないので、記録の `データ面:` の行と
  `ifconfig feth…` で原因を確かめる。直らなければ `sudo lovyanvpnctl restart` で feth の対を作り直す。
- **feth を消す主体として分かっているもの: ZeroTier。** ZeroTier は、起動後に最初の tap を作るとき、名前が `feth0`〜`feth9999` の
  インターフェースを、自分のものかどうかを確かめずにすべて破棄する (前回の残りの掃除。1 回の起動につき 1 回)。再起動の直後は
  `serve` のほうが先に feth を作るので、約 1 秒後に対ごと消される。記録に `feth… =無い` と出ていれば、これに当たる。
  `serve` は終了して launchd が起動し直すので、十数秒後には作り直した feth で繋がる (ZeroTier の掃除は済んでいる)。
  ZeroTier を起動し直したときにも同じことが起きる。番号が 10000 以上の名前 (`feth10000` 以降) は ZeroTier の掃除の対象外。
- 付け直しの途中 (`recovering`) は、`lovyanvpnctl status` が「接続中だが通信できない」(終了コード 1) と出す。

### 記録の劣化の見方

- `log.write_error_count` が 0 でない — 記録の行を書けていない (ディスクがいっぱい・ファイルを開けない等)。
  記録に抜けがある。最初の 3 回は、理由が `var/launchd.log` にも出る。`lovyanvpnctl status` に「劣化」と出る。
- `log.rotate_error_count` が 0 でない — `lovyanvpn.log` を `lovyanvpn.log.1` に切り替えられなかった
  (`lovyanvpn.log.1` の名前にディレクトリがある等)。記録は止めずに今のファイルへ書き続けるので、4MB を超えて大きくなる。
  切り替えは 1 分おきにやり直す。`log.last_error` の理由を取り除けば、次のやり直しで切り替わる。
- どちらも、トンネルは止めない (接続には影響しない)。数は起動のたびに 0 から数え直す。

### launchd.log の扱い

`var/launchd.log` は、launchd が `serve` の標準出力・標準エラーを追記するファイル。`serve` は記録を自分で
`lovyanvpn.log` に書くので、ここに出るのは次のものだけ:

- 記録のファイルを開く前の失敗 (場所の検査で止まった・同じ `var/` を使う実行が既に動いている・root でない等)。
- 記録を書けなかったときの最初の 3 回の知らせ。
- 異常終了 (Go のランタイムが出す panic の内容など)。

**このファイルは大きさで切り替わらない。** 正常に動いている間は増えないが、始められない状態のまま置くと、launchd が
15 秒おきに起動し直すたびに 1〜2 行 (200 バイト前後) 増える (1 日で約 1MB)。

```sh
sudo ls -l /usr/local/lovyanvpn/var/launchd.log           # 大きさ
sudo tail -n 20 /usr/local/lovyanvpn/var/launchd.log      # 理由 (同じ行の繰り返しなら、それが始められない原因)
```

- `lovyanvpnctl status` は、このファイルが空でなければ末尾 5 行を出し、1MB を超えていれば注意を出す。
- 空にする手順 (原因を直してから。launchd がファイルを開いたままなので、止めてから空にする):

```sh
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl stop
sudo cp -p /usr/local/lovyanvpn/var/launchd.log /usr/local/lovyanvpn/var/launchd.log.old    # 残したい場合だけ
sudo sh -c ': > /usr/local/lovyanvpn/var/launchd.log'
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl start
```

- 原因をすぐに直せないときは、`sudo lovyanvpnctl stop` で止めておく (止めている間は増えない)。

## 検収

導入後、両機で次を確かめる。記録は `sudo lovyanvpnctl log 200` で取れる。

### 1. 起動と接続

```sh
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl start      # responder、initiator の順
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl status     # 両機: 「接続中」。responder は 受理時刻 state=ok・最後の保存 成功
ping -c 3 10.99.1.1                             # initiator から responder (トンネル内のアドレス)
ping -c 3 10.99.1.2                             # responder から initiator
```

responder で macOS のファイアウォールが有効な場合、新しい置き場所のバイナリへの着信が保留されることがある。
`status` が「未接続」のままなら、ファイアウォールの設定で
`/usr/local/lovyanvpn/bin/lovyanvpn` への着信を許可する。ログイン画面のままでは許可の操作ができないので、検収 2 の前に済ませる。

### 2. ログインの前の到達

```sh
# responder を再起動し、ログインせずにログイン画面のままにする。initiator から:
ping -c 5 10.99.1.1
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl status     # initiator: 「接続中」、鍵世代が進んでいる
# 画面共有などの目的のアプリで responder (10.99.1.1) へ繋ぐ
# responder にログインしてから、ログインより前に起動していたことを記録で確かめる:
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl log 50     # 「serve 開始」「tunnel up」「handshake 完了」の時刻
```

- 逆向き (initiator を再起動してログイン画面のまま、responder から `ping -c 5 10.99.1.2`) も行う。
- **FileVault が有効な機体は、再起動の直後の最初のロック解除までは macOS が起動していない** (その画面はログイン画面に
  見えるが、ディスクの解除の前)。この間は LaunchDaemon も動かないので、到達できない。ログインの前の到達を確かめる
  のは、ログアウトした状態のログイン画面か、`sudo fdesetup authrestart` で再起動した場合。この制約は運用にも
  そのまま当てはまる (停電からの復帰などでは、誰かが 1 度ロックを解除するまで繋がらない)。

### 3. スリープからの復帰

```sh
# initiator を 1 分以上スリープさせて (ふたを閉じる、または pmset sleepnow)、復帰させる。initiator で:
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl status                 # 「復帰の検出」の回数が増え、「接続中」
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl log 100 | grep -E 'wake detected|handshake'
```

- `wake detected drift=…s` の行と、その直後の `handshake 完了 … 理由=スリープからの復帰` の行の時刻の差が、
  復帰から再接続までの時間。回線が戻るまでの間は、再送間隔 (1 秒 × 3 回、以後 5 秒) で開始を送り続ける。
- responder 側のスリープ、両方同時のスリープ、短いスリープの繰り返しも見る。responder は検出して記録するだけで、
  再接続は initiator から始まる。
- `wake detected` が出ずに再接続が遅い場合は、その機体でスリープ中に時計がどう進んだかが前提と違う。記録を残して確認する。

### 4. 状態の保存と、止めたときの片付け

```sh
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl restart                # responder
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl log 30 | grep init_ts  # 「init_ts state=loaded」
sudo ls -l /usr/local/lovyanvpn/var                            # 受理時刻ファイルが root の 600
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl stop
ifconfig feth1100; ifconfig feth1200                        # どちらも「does not exist」
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl start
```

## 復旧手順

### 受理時刻が先へ進みすぎた (相手の時計が正しいのに繋がらない)

initiator の時計が大きく進んだ状態で 1 度でも繋がると、responder はその時刻を覚え、initiator の時計が正しい値に
戻ったあとの開始メッセージを、時刻がその値を超えるまで拒否する。responder の起動の記録に
「注意: この端末の時計より … 進んでいる」と出て、stats の `hs_rej_replay` が増え続ける。

responder のファイルを消して起動し直すだけでは直らない: initiator が動いたままだと、進んだ時刻の続きを送り続け、
responder は受理して同じ値をまた覚える。必ず次の順で行う。

```sh
# 1. 両端を止める (stop は、start するまで自動でも再起動でも始まらない状態にする)
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl stop          # initiator
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl stop          # responder

# 2. 両端の時計を確かめる (正しくなるまで先へ進まない)
date -u
sntp time.apple.com                                # ずれ (秒) が出る

# 3. 下記の規則で state_file を確定し、responder 側でそのファイルを退避する
sudo mv "$state_file" "$state_file.bad-$(date +%Y%m%d-%H%M%S)"

# 4. 両端を始める (responder が先)
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl start         # responder
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl start         # initiator

# 5. 確かめる
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl status        # responder: 接続中、受理時刻 state=ok、floor が今の時刻の付近
```

- `state_file` には上のプロファイル節の規則で選んだ絶対パスを指定する。複数ピアでは対象ピアの鍵別ファイルを選ぶ。旧共通ファイルの下限が原因なら、鍵別ファイルだけを退避しても変わらない。共通ファイルの退避は全ピアの下限に影響するため、全ピアの時計と既存の鍵別ファイルを確認してから行う。
- initiator を止めて始め直すことが要る (動いたままのプロセスは、進んだ時刻の続きを使う)。
- 初期化してから最初に開始を受理するまでの間は、過去に受理された開始メッセージの再送を入口で落とせない
  (再送で鍵は得られない。計算の負荷への守りが一時的に無くなるだけ)。この操作は、信頼できる回線 (同じ LAN など) で行う。
- 退避したファイル (`$state_file.bad-…`) は、原因を調べ終わったら消す。
- `init_ts.state` が `corrupt`・`unreadable` のまま戻らない場合も、同じ手順で初期化する
  (手順 3 で、対象のファイル名のものがディレクトリ等なら、それを退避する)。

### 相手・鍵を入れ替えるとき

相手の公開鍵と PSK はプロファイルにある。初期設定用の `setpeer`・`tune` は常駐用の `etc/` を更新しない。

1. 当事者の initiator と responder を止め、旧設定を root だけが読める場所へ退避する。
2. initiator では新しいプロファイルを `add-profile` し、`switch` で選ぶ。旧プロファイルが不要なら削除する。
3. responder では、停止中に対象プロファイルを新しい鍵の内容に入れ替える。最後のピアを削除する操作や、同じ `peer_ip` を持つ新旧プロファイルを一緒に置く操作は ctl が拒否する。この場合は、root 所有・600 の置換用ファイルを用意して対象の JSON を置き換える。
4. responder の受理時刻は保存先を上の規則で確認する。新しい静的公開鍵には別の鍵別ファイルが割り当たるため、旧ピアの鍵別ファイルを一律に退避しない。同じ公開鍵の再利用や旧共通ファイルの下限で接続できない場合は、時計を確認して「受理時刻が先へ進みすぎた」の手順を対象のファイルに適用する。
5. 両端で `sudo /usr/local/lovyanvpn/bin/lovyanvpn serve -etc /usr/local/lovyanvpn/etc -var /usr/local/lovyanvpn/var -check` を実行し、成功後に responder、initiator の順で `start` する。

### 始まらない・繋がらないとき

1. `sudo lovyanvpnctl status` — launchd の `state` と `last exit code`、状態、記録の末尾を見る。
2. 記録に「始めない: …」があれば、それが理由。よくあるもの:
   - responder 集合への initiator の混在 — `lovyanvpnctl profiles` と起動ログで該当名を特定する。停止中に該当する initiator プロファイルを `remove-profile` する。ctl が断る場合は root で対象の JSON を `etc/profiles/` の外の保護された場所へ退避する。残した responder 集合を `serve -check` で検証してから起動する。
   - 場所の所有・権限・ACL (`… の所有者が管理者でない` / `… が広すぎる` / `… の ACL の … 番目の項目が権限を与えている`)
     — 上の「置き場所」の条件に直す (ACL は `ls -lde` で確かめ、`sudo chmod -N` で取り除く)。
   - `同じ状態ディレクトリを使う実行が既に動いている` — 手で起動した `serve` が残っている (`ps ax | grep lovyanvpn`)。
   - 経路の重なり (`トンネルのサブネット宛ての経路が既にある`) — 他の VPN が同じ範囲や広い範囲 (/1 など) の経路を
     配っている。launchd が 15 秒おきに起動し直すので、重なりが無くなれば始まる。理由の行に、当たった経路の
     `destination` `gateway` `interface` `flags` が出る。
     - トンネルが止まっている間に、トンネル内のアドレスへ何かが通信を試みると、macOS は既定経路を複製したホスト経路
       (`flags` に `WASCLONED`。ゲートウェイと出口が既定経路と同じ) を作る。これは競合と見なさず、
       `経路: … 既定経路の複製にすぎないホスト経路がある (競合と見なさない)` と記録して始める。
     - この複製は `netstat -rn` には出ない (`-a` を付けても出ない)。確かめるには `route -n get 10.99.1.1` を使う。
     - 複製の下に別の経路が隠れていることがある (既定経路と同じ出口を使う狭い静的経路の、全宛先が複製済みの場合。
       `route -n get` は複製しか返さない)。そこで、経路表 (`netstat -rn` に出る内容) に見える経路も検査し、サブネットと
       重なるものがあれば `経路表の 10.99.1.2/31 → destination=…` の形で理由に出して始めない。その経路を
       `sudo route -n delete -net <範囲>` 等で取り除くか、配っている VPN を止める。
   - `経路表を読めない (複製の下に隠れた経路が無いことを確かめられない)` — 経路表の読み取りに失敗した。重なりが無いことを
     確かめられないので始めない (launchd が 15 秒おきに起動し直す)。続くなら、理由の行の続きを確かめる。
     - 始めたあとの記録に `経路: 注意: 複製経路があった … が、feth を上げたあとも … へ向いている` と出た場合は、その宛先が
       トンネルを通っていない。`sudo route -n delete -host <宛先>` で複製を消す。
   - `同名のインターフェースが既にある` / `他の実行の所有記録が残っている` — 手動の `run` など、別の実行が動いている。
3. `var/lovyanvpn.log` に何も出ていなければ `var/launchd.log` を見る (記録のファイルを開く前の失敗)。

## 同じ状態へ書くプロセスは 1 つ

受理時刻のファイル・状態 JSON・記録は、同じ `var/` へ書くプロセスが 1 つだけであることを前提にしている
(受理時刻は「読んで、大きいときだけ書く」をプロセスの中の排他で守り、状態 JSON の最後の内容は、定期の書き込みが
終わったことを待ってから書く)。この前提は **`var/serve.lock` のロック (flock)** で守る。

- `serve` (と試験用の `vserve`) は、記録のファイルを開く前にロックを取り、最後の状態 JSON を書き終えてプロセスが
  終わるまで持ち続ける。取れなければ、記録にも状態にも触れずに「同じ状態ディレクトリを使う実行が既に動いている」
  と出して終わる (終了コード 1。launchd から起動された場合は `var/launchd.log` に出る)。
- ロックは `var/` ごと。feth の名前 (`host_if`・`carrier_if`) を変えた設定の実行でも、同じ `var/` を指せば止まる。
- プロセスが強制終了しても、ロックはプロセスと一緒に外れる (ファイルは残るが、次の起動の妨げにならない)。
- `-check` は何も書かないので、ロックを取らない (動いている間でも使える)。
- 手動の `run` (設定ディレクトリの中に受理時刻を書く) は、このロックの対象外。常駐と同じ feth 名を使う
  `run` は、従来どおり feth の所有の検査で止まる。

## 更新とアンインストール

バイナリの更新 (設定と状態は残る):

```sh
scripts/build.sh                               # bin/lovyanvpn を作り直す
sudo packaging/uninstall.sh                    # 止めて、plist とバイナリを取り除く
sudo packaging/install.sh --role <役割>        # etc/ に残した設定をそのまま使う (移行前の形なら、プロファイル方式へ移す)
sudo /usr/local/lovyanvpn/bin/lovyanvpnctl start
```

`uninstall.sh` は、`--purge` を付けなければ、鍵・プロファイル (`etc/profiles/`)・有効なプロファイルの名前 (`etc/active`) を
そのまま残す。**`stage1-14` 以前からの更新では、`install.sh` が設定をプロファイル方式へ移す** (「プロファイル」の「移行」。
`install.sh` の出力に `プロファイル方式へ移した` と、移したあとの `profile=default` ほかの要点が出る)。
移せなければ plist を置かずに止まり、設定は移行前の形のまま残る。`uninstall.sh` も `stage1-15` 以降のバイナリで
実行する (検査が `etc/profiles/` を知っている必要がある)。

`stage1-12` 以前からの更新では、`install.sh` が `pub/` を作り、`-pub` を渡す新しい plist を置く (手で作るものは無い)。
`stage1-13` からの更新は、バイナリと `lovyanvpnctl` が置き換わるだけ (設定・plist の形は同じ)。公開用の状態ファイルに
`endpoints`・`listen` が加わる (形式の版は 1 のまま。`stage1-13` 向けの読み手は、そのまま読める)。

アンインストール:

```sh
packaging/uninstall.sh --dry-run --purge       # 行う処理を表示するだけ
sudo packaging/uninstall.sh                    # 設定 (鍵) と状態は /usr/local/lovyanvpn に残す
sudo packaging/uninstall.sh --purge            # 設定 (鍵) と状態 (pub/ を含む) も消す。鍵は戻せない
```

- `uninstall.sh` も、止める・消すより前に `install.sh` と同じ導入先の検査を行う。導入先やその途中の要素が symlink
  だったり、他の利用者が (mode か ACL で) 書けたりする場合は、**サービスも止めず・何も消さずに終了コード 2 で止まる**
  (root の権限で、検査を通らない経路の先を消さないため)。表示された理由を確かめて、手で直すか取り除く。
- 検査には `bin/lovyanvpn` を使う。別の場所にあるなら `--binary` で指定する。
- `uninstall.sh` の終了コード 0 は「plist とバイナリ (と、`--purge` なら設定と状態) を取り除いた」ことを表す。
  feth の回収に失敗した場合は、その旨を表示して削除を続ける (残った feth と所有記録は、再起動すれば消える)。
- `lovyanvpnctl stop` で無効にした状態は、launchd の側に残る。入れ直したあとは `lovyanvpnctl start` で有効に戻る。
- `~/.lovyanvpn/` (複製元) は、どちらのスクリプトも消さない。

## 確かめ方 (実機に触れない)

```sh
scripts/build.sh
packaging/test-packaging.sh        # 一時ディレクトリへ導入・取り除きを行い、配置・権限・中身・dry-run と、
                                   # 不正な導入先 (symlink・ACL) の拒否、途中で失敗したあとの再実行、
                                   # 公開用の状態ファイルの権限 (644) と項目 (許可リスト)、設定の書き換え
                                   # (値の検査・役割違い・該当の項目だけ・600・bak)、プロファイル方式への移行
                                   # (新規・更新・途中で止まった形)、lovyanvpnctl のプロファイルの操作 (launchctl は
                                   # 代役。切り替えを断ったときに起動し直さないこと) を確かめる
go test -race -count=1 ./...       # serve の検査 (ACL を含む)・状態 JSON・公開用の状態ファイル・ロック・停止・設定の書き換え
                                   # (元に戻す場合を含む)・プロファイル (移行と元に戻す場合・active の異常・切り替え・
                                   # 足す・消す・名前を変える) は cmd/lovyanvpn/ の各テスト
```
