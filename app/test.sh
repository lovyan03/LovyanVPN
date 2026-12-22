#!/bin/bash
# LovyanVPN アプリの試験 (sudo 不要。実物のデーモン・lovyanvpnctl・鍵・管理者の確認は使わない)。
#
#   app/test.sh
#
# 1. 公開用の状態ファイルの解釈と、設定の読み取り・検査、lovyanvpnctl の実行 (代役)、root で実行する前の検査、プロファイルの一覧と
#    切り替えの反映待ち、AirPlay 連動のコマンドと設定値の読み取りの試験 (Tests/main.swift。固定のデータと固定の時刻。defaults・killall は代役)
#    続けて、画面の状態 (Sources/App/AppModel.swift) の連続操作の試験 (Tests/Model/main.swift。適用→再編集→適用、反映待ちの解消、
#    プロファイルの切り替え・追加・削除・名前の変更、AirPlay 連動の開始・停止・同期。
#    AppModel と Core は製品のソースそのもの。状態は一時ディレクトリのファイル、lovyanvpnctl は代役で、画面は出さない)
# 2. build/LovyanVPN.app の構造 (Info.plist の Bundle ID・LSUIElement、実行ファイル、署名)。無ければ先に build.sh で作る
# 3. 作った実行ファイルが、状態ファイルを読んで解釈できること、異常な時刻・数値で落ちないこと (--dump。画面は出さない)
# 4. 作った実行ファイルが、設定の欄 (接続先・待ち受けポート) を出すこと、設定の適用の検査と引数の組み立て (--dump。実行はしない)
# 5. 作った実行ファイルが、プロファイルの欄と AirPlay 連動の欄を出すこと、プロファイルの名前の検査、root で実行する固定のコマンド
#    (--dump / --show-scripts。実行はしない。AirPlay の設定値は、一時ディレクトリのファイルを読ませる)
# 6. 作った実行ファイルが、パネルのタブの構成 (3 つのタブと、各欄の所属) を出すこと、「状態」「設定」「ログ」の各タブが
#    ウィンドウの既定の高さに収まり、スクロールしないこと (--dump-layout。製品のビューを、画面に出さずに並べて測る)。
#    パネルが独立したウィンドウであること、ウィンドウの開閉・最小化を画面の状態へ伝えていること (ソースの照合)
# 終了コード: 0 = 全部合格 / 1 = 不合格あり / 2 = 準備できない
# 書き方の決まり: 変数の直後に日本語や全角記号を続けるときは ${名前} と書く。
set -u

HERE="$(cd "$(dirname "$0")" && pwd)"
cd "$HERE" || exit 9
SWIFTC="$(/usr/bin/xcrun --find swiftc 2>/dev/null)" || { echo "swiftc が無い"; exit 2; }
SDK="$(/usr/bin/xcrun --sdk macosx --show-sdk-path 2>/dev/null)" || { echo "macOS の SDK が無い"; exit 2; }
/bin/mkdir -p build || exit 2
WORK="$(/usr/bin/mktemp -d "${TMPDIR:-/tmp}/lovyanvpn-app-test.XXXXXX")" || exit 2
trap 'rm -rf "$WORK"' EXIT

OK=0 NG=0
ok() { OK=$((OK + 1)); echo "ok   $1"; }
ng() { NG=$((NG + 1)); echo "FAIL $1"; [ $# -ge 2 ] && printf '%s\n' "$2" | sed 's/^/     | /'; }

echo "--- 1. 解釈と lovyanvpnctl の実行 (代役)"
"$SWIFTC" -swift-version 5 -sdk "$SDK" Sources/Core/*.swift Tests/main.swift -o build/core-tests
R=$?; [ $R = 0 ] || { echo "試験をコンパイルできない (exit=$R)"; exit 1; }
build/core-tests
R=$?; if [ $R = 0 ]; then ok "解釈と実行の試験 (上の結果の行)"; else ng "解釈と実行の試験 (exit=$R)"; fi

echo "--- 1b. 画面の状態の連続操作 (AppModel と代役)"
"$SWIFTC" -swift-version 5 -sdk "$SDK" Sources/Core/*.swift Sources/App/AppModel.swift Tests/Model/main.swift -o build/model-tests
R=$?; [ $R = 0 ] || { echo "連続操作の試験をコンパイルできない (exit=$R)"; exit 1; }
build/model-tests
R=$?; if [ $R = 0 ]; then ok "連続操作の試験 (上の結果の行)"; else ng "連続操作の試験 (exit=$R)"; fi

echo "--- 2. LovyanVPN.app の構造"
APP="$HERE/build/LovyanVPN.app"
# ソースより古い成果物を試験しないよう、無い場合と、ソースのほうが新しい場合は作り直す
if [ ! -x "$APP/Contents/MacOS/LovyanVPN" ] || [ -n "$(/usr/bin/find Sources Info.plist build.sh -newer "$APP/Contents/MacOS/LovyanVPN" -type f 2>/dev/null)" ]; then
  ./build.sh || { echo "LovyanVPN.app を作れない"; exit 1; }
fi
PL="$APP/Contents/Info.plist" EXE="$APP/Contents/MacOS/LovyanVPN"
pget() { /usr/bin/plutil -extract "$1" raw -o - "$PL" 2>/dev/null; }
/usr/bin/plutil -lint "$PL" >/dev/null && ok "Info.plist: 形式" || ng "Info.plist: 形式が正しくない"
[ "$(pget CFBundleIdentifier)" = com.lovyan03.lovyanvpn ] && ok "Info.plist: Bundle ID は com.lovyan03.lovyanvpn" || ng "Info.plist: Bundle ID が違う" "$(pget CFBundleIdentifier)"
[ "$(pget CFBundleName)" = LovyanVPN ] && [ "$(pget CFBundleDisplayName)" = LovyanVPN ] && ok "Info.plist: 表示名は LovyanVPN" || ng "Info.plist: 表示名が違う"
[ "$(pget CFBundleShortVersionString)" = 3.4 ] && [ "$(pget CFBundleVersion)" = 3 ] && ok "Info.plist: 版は 3.4 (ビルド 3)" || ng "Info.plist: 版が違う"
[ "$(pget LSUIElement)" = true ] && ok "Info.plist: LSUIElement (Dock に出ない)" || ng "Info.plist: LSUIElement が true でない" "$(pget LSUIElement)"
[ "$(pget CFBundlePackageType)" = APPL ] && [ "$(pget CFBundleExecutable)" = LovyanVPN ] && ok "Info.plist: 種類と実行ファイルの名前" || ng "Info.plist: 種類か実行ファイルの名前が違う"
[ -f "$EXE" ] && [ ! -L "$EXE" ] && [ -x "$EXE" ] && ok "実行ファイルがある" || ng "実行ファイルが無い、または実行できない" "$(ls -l "$APP/Contents/MacOS")"
archs="$(/usr/bin/lipo -archs "$EXE" 2>/dev/null | tr ' ' '\n' | LC_ALL=C sort | tr '\n' ' ' | sed 's/ $//')"
[ "$archs" = "arm64 x86_64" ] && ok "実行ファイル: arm64 と x86_64" || ng "実行ファイルの対応機種が違う" "$archs"
/usr/bin/codesign --verify --strict --deep "$APP" 2>"$WORK/cs.err" && ok "署名: 検証が通る" || ng "署名: 検証が通らない" "$(cat "$WORK/cs.err")"
sig="$(/usr/bin/codesign -dv "$APP" 2>&1)"
printf '%s' "$sig" | /usr/bin/grep -q '^Identifier=com.lovyan03.lovyanvpn$' && ok "署名: 識別子は com.lovyan03.lovyanvpn" || ng "署名: 識別子が違う" "$sig"
printf '%s' "$sig" | /usr/bin/grep -q '^Signature=adhoc$' && ok "署名: ad-hoc" || ng "署名: ad-hoc でない" "$sig"
# 中身は、決めたものだけ (余計な実行ファイルや資源を入れていない)
list="$(cd "$APP" && /usr/bin/find . -type f | LC_ALL=C sort | tr '\n' ' ' | sed 's/ $//')"
[ "$list" = "./Contents/Info.plist ./Contents/MacOS/LovyanVPN ./Contents/PkgInfo ./Contents/_CodeSignature/CodeResources" ] && ok ".app の中身は決めた 4 つだけ" || ng ".app の中身が違う" "$list"

echo "--- 3. 作った実行ファイルでの読み取り (--dump)"
# dump 名前 期待する health ファイル
dump() {
  local out; out="$("$EXE" --dump --status-path "$3" 2>&1)"; local rc=$?
  if [ $rc = 0 ] && printf '%s\n' "$out" | /usr/bin/grep -qx "health=$2"; then ok "$1 → $2"; else ng "$1 (終了コード $rc、期待 health=$2)" "$out"; fi
}
mk() { # mk ファイル state 何秒前
  cat > "$1" <<JSON
{"schema": 1, "version": "stage1-13", "src": "0000000000000000", "pid": 1, "role": "initiator", "state": "$2",
 "updated_at": "$(/bin/date -u -v "-${3}S" +%Y-%m-%dT%H:%M:%SZ)", "interval_sec": 5, "established": true, "peer": "192.0.2.7:47800",
 "session_age_sec": 10, "handshakes_ok": 1, "wake_count": 0,
 "dataplane": {"state": "ok", "write_state": "ok", "read_error_count": 0, "write_error_count": 0, "reattach_count": 0, "reattach_fail_count": 0}}
JSON
}
mk "$WORK/fresh.json" running 2;    dump "新鮮な running" connected "$WORK/fresh.json"
mk "$WORK/stale.json" running 120;  dump "古い running" unknown "$WORK/stale.json"
mk "$WORK/stopped.json" stopped 2;  dump "新鮮な stopped" stopped "$WORK/stopped.json"
dump "欠落" unknown "$WORK/none.json"
printf '{"schema": 1, "state": "runn' > "$WORK/broken.json"; dump "壊れた JSON" unknown "$WORK/broken.json"
printf '{"schema": 2, "state": "running"}' > "$WORK/schema.json"; dump "schema 不一致" unknown "$WORK/schema.json"
# 異常な時刻・数値でも、状態を誤認せず、落ちない (どれも、書き換える前の内容は「新鮮な running」= connected)
edit() { /usr/bin/sed "$2" "$WORK/fresh.json" > "$1"; }   # edit ファイル sed の置き換え
mk "$WORK/fresh.json" running 2
edit "$WORK/junk-time.json" 's/Z", "interval_sec"/Zjunk", "interval_sec"/';  dump "更新時刻の末尾に余分な文字" unknown "$WORK/junk-time.json"
edit "$WORK/feb30.json" 's/"updated_at": "[^"]*"/"updated_at": "2026-02-30T00:00:00Z"/';  dump "更新時刻が 2 月 30 日" unknown "$WORK/feb30.json"
edit "$WORK/h24.json" 's/T[0-9:]*Z", "interval_sec"/T24:00:00Z", "interval_sec"/';  dump "更新時刻が 24 時" unknown "$WORK/h24.json"
edit "$WORK/big-interval.json" 's/"updated_at": "[^"]*", "interval_sec": 5/"updated_at": "2000-01-01T00:00:00Z", "interval_sec": 1e308/'
dump "interval_sec=1e308 で 2000 年の running" unknown "$WORK/big-interval.json"
edit "$WORK/max-age.json" 's/"session_age_sec": 10/"session_age_sec": 9223372036854775807/';  dump "session_age_sec=Int64 の最大 (落ちない)" connected "$WORK/max-age.json"
edit "$WORK/over-age.json" 's/"session_age_sec": 10/"session_age_sec": 1e30/';  dump "session_age_sec=1e30 (落ちない)" unknown "$WORK/over-age.json"
for f in junk-time feb30 h24 big-interval max-age over-age; do
  /usr/bin/cmp -s "$WORK/$f.json" "$WORK/fresh.json" && ng "準備: $f.json が書き換わっていない"
done


echo "--- 4. 設定の欄と、設定の適用 (--dump。実行はしない)"
# has 名前 ファイル 期待する行 (完全一致)…
has() {
  local name="$1" file="$2"; shift 2
  local out; out="$("$EXE" --dump --status-path "$file" 2>&1)"; local rc=$? miss=""
  for line in "$@"; do printf '%s\n' "$out" | /usr/bin/grep -qxF -- "$line" || miss="${miss}無い行: ${line}"$'\n'; done
  if [ $rc = 0 ] && [ -z "$miss" ]; then ok "$name"; else ng "$name (終了コード $rc)" "${miss}${out}"; fi
}
mk "$WORK/fresh.json" running 2
edit "$WORK/ini.json" 's/"wake_count": 0,/"wake_count": 0, "endpoints": ["vpn.example.net:47800", "192.0.2.10:47801"],/'
has "initiator: 接続先の一覧を出す" "$WORK/ini.json" "health=connected" "設定.接続先 1=vpn.example.net:47800" "設定.接続先 2=192.0.2.10:47801" "設定.編集=set-endpoints"
edit "$WORK/res.json" 's/"role": "initiator"/"role": "responder"/; s/"wake_count": 0,/"wake_count": 0, "listen": ":47800",/'
has "responder: 待ち受けポートを出す" "$WORK/res.json" "health=connected" "設定.待ち受けポート=47800" "設定.編集=set-listen"
out="$("$EXE" --dump --status-path "$WORK/fresh.json" 2>&1)"
if printf '%s\n' "$out" | /usr/bin/grep -q '^設定\.表示できない=.*endpoints.*無い.*古い可能性' && printf '%s\n' "$out" | /usr/bin/grep -qx 'health=connected' && ! printf '%s\n' "$out" | /usr/bin/grep -q '^設定\.接続先'; then
  ok "設定の項目が無い (古いサービス): 無いと出し、状態は接続中のまま"; else ng "設定の項目が無い場合の表示" "$out"; fi
edit "$WORK/badtype.json" 's/"wake_count": 0,/"wake_count": 0, "endpoints": "vpn.example.net:47800",/'
out="$("$EXE" --dump --status-path "$WORK/badtype.json" 2>&1)"
if printf '%s\n' "$out" | /usr/bin/grep -q '^設定\.表示できない=.*読めない' && printf '%s\n' "$out" | /usr/bin/grep -qx 'health=connected'; then
  ok "設定の項目の型違い: 読めないと出し、状態は接続中のまま"; else ng "設定の項目の型違いの表示" "$out"; fi
out="$("$EXE" --dump --status-path "$WORK/none.json" 2>&1)"
if printf '%s\n' "$out" | /usr/bin/grep -qx '設定.編集=不可' && printf '%s\n' "$out" | /usr/bin/grep -q '^設定\.表示できない='; then ok "状態ファイルが無い: 設定は表示も編集もできない"; else ng "状態ファイルが無い場合の設定" "$out"; fi
for f in ini res badtype; do /usr/bin/cmp -s "$WORK/$f.json" "$WORK/fresh.json" && ng "準備: $f.json が書き換わっていない"; done
# 設定の適用: 検査と、実行する引数 (新しいアクション)。ここでは実行しない
chk() { "$EXE" --dump --status-path "$WORK/ini.json" "$@" 2>&1; }
out="$(chk --check-endpoints 'vpn.example.net:47800,192.0.2.10:47801')"
if printf '%s\n' "$out" | /usr/bin/grep -qxF '接続先.検査=通った' && printf '%s\n' "$out" | /usr/bin/grep -qxF '接続先.実行する引数=set-endpoints vpn.example.net:47800,192.0.2.10:47801' && printf '%s\n' "$out" | /usr/bin/grep -qxF '接続先.許可リスト=通る'; then
  ok "set-endpoints: 検査を通った値から、固定の語と値 1 つを組み立てる"; else ng "set-endpoints の組み立て" "$out"; fi
out="$(chk --check-listen 47801)"
if printf '%s\n' "$out" | /usr/bin/grep -qxF '待ち受けポート.検査=通った' && printf '%s\n' "$out" | /usr/bin/grep -qxF '待ち受けポート.実行する引数=set-listen 47801' && printf '%s\n' "$out" | /usr/bin/grep -qxF '待ち受けポート.許可リスト=通る'; then
  ok "set-listen: 検査を通った値から、固定の語とポートを組み立てる"; else ng "set-listen の組み立て" "$out"; fi
# rej 名前 引数の名前 値 : 弾いて、理由を出し、実行する引数を出さない
rej() {
  local out; out="$(chk "$2" "$3")"
  if printf '%s\n' "$out" | /usr/bin/grep -q '\.検査=弾いた$' && printf '%s\n' "$out" | /usr/bin/grep -q '\.理由=' && ! printf '%s\n' "$out" | /usr/bin/grep -q '実行する引数'; then ok "$1 → 弾く (理由を出し、実行する引数は作らない)"; else ng "$1" "$out"; fi
}
rej "接続先: 空" --check-endpoints ''
rej "接続先: ポートなし" --check-endpoints 'vpn.example.net'
rej "接続先: ポート 0" --check-endpoints 'vpn.example.net:0'
rej "接続先: ポート 65536" --check-endpoints 'vpn.example.net:65536'
rej "接続先: 重複" --check-endpoints 'vpn.example.net:47800,VPN.example.net:47800'
rej "接続先: 空白" --check-endpoints 'vpn.example.net:47800, 192.0.2.10:47800'
rej "接続先: シェルの記号" --check-endpoints 'vpn.example.net:47800;id'
rej "接続先: IPv6" --check-endpoints '[::1]:47800'
rej "接続先: 17 件" --check-endpoints "$(i=1; while [ $i -le 17 ]; do printf 'h%d.example:47800' $i; [ $i -lt 17 ] && printf ','; i=$((i + 1)); done)"
rej "待ち受けポート: 0" --check-listen 0
rej "待ち受けポート: 65536" --check-listen 65536
rej "待ち受けポート: アドレスつき" --check-listen ':47800'
rej "待ち受けポート: 先頭の 0" --check-listen 047800

echo "--- 5. プロファイルの欄・AirPlay 連動の欄・固定のコマンド (--dump / --show-scripts。実行はしない)"
NOAP="$WORK/no-airplay.plist"   # 無いファイル = 設定なし (実物の /Library/Preferences は読ませない)
# hasp 名前 状態ファイル AirPlay のファイル 期待する行 (完全一致)…
hasp() {
  local name="$1" file="$2" ap="$3"; shift 3
  local out; out="$("$EXE" --dump --status-path "$file" --airplay-plist "$ap" 2>&1)"; local rc=$? miss=""
  for line in "$@"; do printf '%s\n' "$out" | /usr/bin/grep -qxF -- "$line" || miss="${miss}無い行: ${line}"$'\n'; done
  if [ $rc = 0 ] && [ -z "$miss" ]; then ok "$name"; else ng "$name (終了コード $rc)" "${miss}${out}"; fi
}
mk "$WORK/fresh.json" running 2
edit "$WORK/prof.json" 's/"wake_count": 0,/"wake_count": 0, "profile": "default", "profiles": ["default", "office"],/'
hasp "プロファイル: 一覧と有効なもの" "$WORK/prof.json" "$NOAP" "health=connected" "プロファイル.動作中=default" "プロファイル.default=有効 切り替え=不可 削除=不可" "プロファイル.office=- 切り替え=可 削除=可"
mk "$WORK/fresh.json" stopped 2
edit "$WORK/prof-stopped.json" 's/"wake_count": 0,/"wake_count": 0, "profile": "default", "profiles": ["default", "office"],/'
hasp "プロファイル: 停止の記録では、有効と断定しない" "$WORK/prof-stopped.json" "$NOAP" "health=stopped" "プロファイル.default=最後に読めた時点で有効 切り替え=可 削除=不可" "プロファイル.office=- 切り替え=可 削除=可"
mk "$WORK/fresh.json" running 2
edit "$WORK/prof-renamed.json" 's/"wake_count": 0,/"wake_count": 0, "profile": "old", "profiles": ["default", "office"],/'
hasp "プロファイル: 動いているものが一覧に無い → 削除を出さない" "$WORK/prof-renamed.json" "$NOAP" "プロファイル.default=- 切り替え=可 削除=不可" "プロファイル.office=- 切り替え=可 削除=不可"
edit "$WORK/prof-bad.json" 's/"wake_count": 0,/"wake_count": 0, "profile": 5, "profiles": "x",/'
out="$("$EXE" --dump --status-path "$WORK/prof-bad.json" --airplay-plist "$NOAP" 2>&1)"
if printf '%s\n' "$out" | /usr/bin/grep -qx 'health=connected' && printf '%s\n' "$out" | /usr/bin/grep -q '^プロファイル\.補足=.*読めない' && printf '%s\n' "$out" | /usr/bin/grep -qx 'プロファイル.動作中=(不明)'; then
  ok "プロファイルの項目の型違い: 読めないと出し、状態は接続中のまま"; else ng "プロファイルの項目の型違いの表示" "$out"; fi
out="$("$EXE" --dump --status-path "$WORK/fresh.json" --airplay-plist "$NOAP" 2>&1)"
if printf '%s\n' "$out" | /usr/bin/grep -qx 'health=connected' && printf '%s\n' "$out" | /usr/bin/grep -q '^プロファイル\.補足=.*stage1-15 以降'; then
  ok "プロファイルの項目が無い (古いサービス): 無いと出し、状態は接続中のまま"; else ng "プロファイルの項目が無い場合の表示" "$out"; fi
for f in prof prof-renamed prof-bad; do /usr/bin/cmp -s "$WORK/$f.json" "$WORK/fresh.json" && ng "準備: $f.json が書き換わっていない"; done
# プロファイルの名前の検査と、切り替えで実行する引数
out="$("$EXE" --dump --status-path "$WORK/prof.json" --airplay-plist "$NOAP" --check-profile-name office 2>&1)"
if printf '%s\n' "$out" | /usr/bin/grep -qxF 'プロファイルの名前.検査=通った' && printf '%s\n' "$out" | /usr/bin/grep -qxF 'プロファイルの名前.実行する引数=switch office' && printf '%s\n' "$out" | /usr/bin/grep -qxF 'プロファイルの名前.許可リスト=通る'; then
  ok "switch: 検査を通った名前から、固定の語と名前 1 つを組み立てる"; else ng "switch の組み立て" "$out"; fi
for bad in '' 'Office' 'a b' '-a' 'a;id' '../x' 'a.b' "$(printf 'a%.0s' 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21 22 23 24 25 26 27 28 29 30 31 32 33)"; do
  out="$("$EXE" --dump --status-path "$WORK/prof.json" --airplay-plist "$NOAP" --check-profile-name "$bad" 2>&1)"
  if printf '%s\n' "$out" | /usr/bin/grep -qxF 'プロファイルの名前.検査=弾いた' && printf '%s\n' "$out" | /usr/bin/grep -q '^プロファイルの名前\.理由=' && ! printf '%s\n' "$out" | /usr/bin/grep -q '実行する引数=switch'; then
    ok "プロファイルの名前 \"${bad}\" → 弾く (実行する引数は作らない)"; else ng "プロファイルの名前 \"${bad}\"" "$out"; fi
done
# AirPlay 連動の欄: 設定値のファイルと、トンネルの状態の組み合わせ
plist_on() { printf '<?xml version="1.0" encoding="UTF-8"?>\n<plist version="1.0"><dict><key>forceAirPlay2NTP</key><%s/></dict></plist>\n' "$2" > "$1"; }
plist_on "$WORK/ap-on.plist" true
/usr/bin/plutil -lint "$WORK/ap-on.plist" >/dev/null || ng "準備: ap-on.plist の形式"
/bin/cp "$WORK/ap-on.plist" "$WORK/ap-bin.plist" && /usr/bin/plutil -convert binary1 "$WORK/ap-bin.plist" || ng "準備: ap-bin.plist"
printf 'garbage' > "$WORK/ap-bad.plist"
hasp "AirPlay: 動いていて設定オン → 一致" "$WORK/prof.json" "$WORK/ap-on.plist" "AirPlay.設定=on" "AirPlay.同期=なし"
hasp "AirPlay: バイナリ形式の設定ファイルも読む" "$WORK/prof.json" "$WORK/ap-bin.plist" "AirPlay.設定=on" "AirPlay.同期=なし"
hasp "AirPlay: 動いているのに設定なし → オンにする同期" "$WORK/prof.json" "$NOAP" "AirPlay.設定=off" "AirPlay.同期=on"
hasp "AirPlay: 停止の記録で設定オン → 削除する同期" "$WORK/prof-stopped.json" "$WORK/ap-on.plist" "AirPlay.設定=on" "AirPlay.同期=off"
hasp "AirPlay: 停止の記録で設定なし → 一致" "$WORK/prof-stopped.json" "$NOAP" "AirPlay.設定=off" "AirPlay.同期=なし"
# 古い停止の記録では、設定がオンでも、削除する向きを出さない (そのあとの開始を公開側へ書けていない場合も、記録は残る)
mk "$WORK/fresh.json" stopped 86400
edit "$WORK/prof-stopped-old.json" 's/"wake_count": 0,/"wake_count": 0, "profile": "default", "profiles": ["default", "office"],/'
hasp "AirPlay: 1 日前の停止の記録で設定オン → 削除する同期を出さない" "$WORK/prof-stopped-old.json" "$WORK/ap-on.plist" "health=stopped" "AirPlay.設定=on" "AirPlay.同期=なし"
out="$("$EXE" --dump --status-path "$WORK/prof-stopped-old.json" --airplay-plist "$WORK/ap-on.plist" 2>&1)"
printf '%s\n' "$out" | /usr/bin/grep -q '^AirPlay\.連動=.*現在は確認できない' && ok "AirPlay: 1 日前の停止の記録で設定オン → 「現在は確認できない」と出す" || ng "AirPlay: 古い停止の記録の表示" "$out"
mk "$WORK/fresh.json" stopped 30
edit "$WORK/prof-stopped-30.json" 's/"wake_count": 0,/"wake_count": 0, "profile": "default", "profiles": ["default", "office"],/'
hasp "AirPlay: 30 秒前の停止の記録 (新しいと見なす 20 秒を過ぎた) で設定オン → 削除する同期を出さない" "$WORK/prof-stopped-30.json" "$WORK/ap-on.plist" "health=stopped" "AirPlay.同期=なし"
mk "$WORK/fresh.json" running 2
hasp "AirPlay: 状態を確認できない → ずれを判定しない" "$WORK/stale.json" "$WORK/ap-on.plist" "health=unknown" "AirPlay.設定=on" "AirPlay.同期=なし"
hasp "AirPlay: 設定のファイルを読めない → 確認できない" "$WORK/prof.json" "$WORK/ap-bad.plist" "AirPlay.設定=unknown" "AirPlay.同期=なし"
# root で実行する固定のコマンド (実行ファイルが出すものを、ここに書いた期待と突き合わせる)
KILLS=""
for h in cfprefsd AirPlayXPCHelper audiomxd; do KILLS="${KILLS}o=\$('/usr/bin/killall' '$h' 2>&1) || case \"\$o\" in *'No matching processes'*) ;; *) echo \"\$o\"; apf restart ;; esac; "; done
D1="'/Library/Preferences/com.apple.airplay'" D2="'/var/root/Library/Preferences/com.apple.airplay'" DEF="'/usr/bin/defaults'" KEY="'forceAirPlay2NTP'"
APF='apf() { echo "@@lovyanvpn-airplay=failed:$1"; exit 0; }; '
ON="${APF}${DEF} write ${D1} ${KEY} -int 1 2>&1 || apf write; ${DEF} write ${D2} ${KEY} -int 1 2>&1 || apf write; ${KILLS}[ \"\$(${DEF} read ${D1} ${KEY} 2>/dev/null)\" = 1 ] || apf verify; [ \"\$(${DEF} read ${D2} ${KEY} 2>/dev/null)\" = 1 ] || apf verify; echo \"@@lovyanvpn-airplay=on\""
# オフ: 「項目が無い」は、無いと確認できたとき (apk が 0) だけ。defaults read の失敗を「無い」と読まない
APK='apk() { if [ -e "$1.plist" ]; then o=$('"'/usr/bin/plutil'"' -convert xml1 -o - "$1.plist" 2>&1) || { echo "$o"; apf read; }; case "$o" in *'"'<plist version=\"1.0\">'?'<dict'"'*) ;; *) echo "$1.plist: not a dictionary plist"; apf read ;; esac; fi; o=$('"'/usr/bin/defaults'"' export "$1" - 2>&1) || { echo "$o"; apf read; }; case "$o" in *'"'<plist'*'</plist>'"'*) ;; *) echo "$o"; apf read ;; esac; case "$o" in *'"'<key>forceAirPlay2NTP</key>'"'*) return 1 ;; esac; return 0; }; '
OFF="${APF}${APK}apk ${D1} || { ${DEF} delete ${D1} ${KEY} 2>&1 || apf delete; }; apk ${D2} || { ${DEF} delete ${D2} ${KEY} 2>&1 || apf delete; }; ${KILLS}apk ${D1} || apf verify; apk ${D2} || apf verify; echo \"@@lovyanvpn-airplay=off\""
CTLQ="'/usr/local/lovyanvpn/bin/lovyanvpnctl'"
want="start=${CTLQ} 'start' 2>&1 || exit \$?; ${ON}
stop=${CTLQ} 'stop' 2>&1 || exit \$?; ${OFF}
restart=${CTLQ} 'restart' 2>&1 || exit \$?; ${ON}
sync-on=${ON}
sync-off=${OFF}"
out="$("$EXE" --show-scripts 2>&1)"; rc=$?
if [ $rc = 0 ] && [ "$out" = "$want" ]; then ok "固定のコマンド: 開始・停止・再起動・同期が、決めた文字列そのもの (絶対パスの lovyanvpnctl・defaults・killall)"; else ng "固定のコマンドが違う (終了コード $rc)" "$(printf '%s\n--- 期待 ---\n%s' "$out" "$want")"; fi
# 固定のコマンドは、シェルとして読める形 (実行はしない: -n は構文だけを確かめる)
printf '%s\n' "$out" | /usr/bin/sed 's/^[a-z-]*=//' > "$WORK/scripts.sh"
/bin/sh -n "$WORK/scripts.sh" 2>"$WORK/sh.err" && ok "固定のコマンド: シェルの構文として正しい" || ng "固定のコマンドの構文" "$(cat "$WORK/sh.err")"

echo "--- 6. パネルのタブの構成と高さ (--dump-layout。画面は出さず、製品のビューを並べて測る)"
LAY_LIMIT=660   # ウィンドウの中身の、既定の高さ (Core の panelDefaultHeight)
# lay 状態ファイル AirPlay のファイル : --dump-layout の出力 (lovyanvpnctl は実行しない。代役として /usr/bin/true を渡す)
lay() { "$EXE" --dump-layout --status-path "$1" --airplay-plist "$2" --test-ctl /usr/bin/true 2>&1; }
# hval 出力 名前 : 「高さ.名前=値」の値
hval() { printf '%s\n' "$1" | /usr/bin/sed -n "s/^高さ\.$2=\([0-9][0-9]*\)\$/\1/p"; }
# fits 試験の名前 出力 高さの名前 : 値があり、既定の高さ以下
fits() {
  local v; v="$(hval "$2" "$3")"
  [ -n "$v" ] && [ "$v" -gt "$LAY_MAX" ] && LAY_MAX="$v"
  if [ -n "$v" ] && [ "$v" -gt 100 ] && [ "$v" -le "$LAY_LIMIT" ]; then ok "$1 (${v}pt ≦ ${LAY_LIMIT}pt)"; else ng "$1 (高さ.$3=${v:-無い}、既定の高さ ${LAY_LIMIT}pt)" "$2"; fi
}
mk "$WORK/fresh.json" running 2
edit "$WORK/lay-ini.json" 's/"wake_count": 0,/"wake_count": 0, "endpoints": ["vpn.example.net:47800", "192.0.2.10:47801"], "profile": "default", "profiles": ["default", "office", "home"],/'
edit "$WORK/lay-res.json" 's/"role": "initiator"/"role": "responder"/; s/"wake_count": 0,/"wake_count": 0, "listen": ":47800", "profile": "default", "profiles": ["default", "office", "home"],/'
out="$(lay "$WORK/lay-ini.json" "$WORK/ap-on.plist")"; rc=$?
want_tabs="タブ.status=状態
タブ.status.欄=health,controls,airPlay,remoteMic,profiles
タブ.settings=設定
タブ.settings.欄=settings,loginItem,appFooter
タブ.log=ログ
タブ.log.欄=log"
got_tabs="$(printf '%s\n' "$out" | /usr/bin/grep '^タブ\.')"
if [ $rc = 0 ] && [ "$got_tabs" = "$want_tabs" ]; then ok "タブ: 3 つ (状態・設定・ログ) で、各欄が決めたタブに属する"; else ng "タブの構成が違う (終了コード $rc)" "$(printf '%s\n--- 期待 ---\n%s' "$out" "$want_tabs")"; fi
[ "$(printf '%s\n' "$out" | /usr/bin/grep -c '^タブ\.[a-z]*=')" = 3 ] && ok "タブ: ちょうど 3 つ" || ng "タブの数が 3 でない" "$out"
printf '%s\n' "$out" | /usr/bin/grep -qx '既定のタブ=status' && ok "タブ: 開いたときの既定は「状態」" || ng "既定のタブが違う" "$out"
printf '%s\n' "$out" | /usr/bin/grep -qx '幅=400' && ok "パネルの幅は従来どおり 400pt" || ng "パネルの幅が違う" "$out"
printf '%s\n' "$out" | /usr/bin/grep -qx "高さ.既定=${LAY_LIMIT}" && ok "ウィンドウの中身の既定の高さは ${LAY_LIMIT}pt" || ng "ウィンドウの中身の既定の高さが違う" "$out"
# 画面が辿る表は 1 つだけ: ビューが、欄を表から並べていること (欄を直接書き並べる形に戻していない)
if /usr/bin/grep -q 'panelSections(tab)' Sources/App/PanelView.swift && /usr/bin/grep -q 'ForEach(PanelTab.allCases' Sources/App/PanelView.swift; then ok "ビューは、タブと欄を Core の表 (Layout.swift) から並べる"; else ng "ビューが、Core の表を辿っていない"; fi
# 見ていない失敗の結果 (V31R-1): 見出しの印は Core の判定を使い、画面に出ているタブを、開閉とタブの切り替えで画面の状態へ伝える
if /usr/bin/grep -q 'panelTabAttention(tab, airPlayMismatch: model.airPlayLinkEnabled && model.airPlay.mismatch, unseen: model.unseen)' Sources/App/PanelView.swift && /usr/bin/grep -q 'model.unseen.carriedNote(tab)' Sources/App/PanelView.swift; then ok "ビューは、見出しの印と、見ていない失敗の文を、画面の状態 (unseen) から出す"; else ng "ビューが、見ていない失敗の印・文を出していない"; fi
# パネルは独立したウィンドウ (v3.2): ポップオーバーを使わず、大きさを変えられる通常のウィンドウを、既定の大きさで作る
AD=Sources/App/AppDelegate.swift
# 注釈 (// 以降) を除いたソース。注釈に残った語で、照合が通らないようにする
/usr/bin/sed 's|//.*$||' "$AD" > "$WORK/ad.swift"; ADC="$WORK/ad.swift"
if ! /usr/bin/grep -rq 'NSPopover' Sources && /usr/bin/grep -q 'NSWindow(contentRect:' "$ADC" && /usr/bin/grep -q 'let style: NSWindow.StyleMask = \[.titled, .closable, .miniaturizable, .resizable\]' "$ADC"; then
  ok "パネルは、閉じる・最小化・大きさの変更ができる通常のウィンドウ (ポップオーバーを使わない)"
else ng "パネルが、通常のウィンドウになっていない"; fi
if /usr/bin/grep -q 'NSSize(width: panelWidth, height: panelDefaultContentHeight(available: available))' "$ADC" && /usr/bin/grep -q 'NSWindow.contentRect(forFrameRect: \$0.visibleFrame, styleMask: style).height' "$ADC" \
   && /usr/bin/grep -q 'w.setContentSize(size)' "$ADC" && /usr/bin/grep -q 'host.sizingOptions = \[\]' "$ADC"; then
  ok "ウィンドウの中身の大きさは、Core の既定 (幅 400pt・既定の高さ、画面に収まらなければ収まる高さ) で決める"
else ng "ウィンドウの大きさを、Core の既定から決めていない"; fi
if ! /usr/bin/grep -q 'panelHeightLimit\|maxHeight: Self' Sources/App/*.swift Sources/Core/*.swift && /usr/bin/grep -q 'ViewThatFits(in: .vertical)' Sources/App/PanelView.swift \
   && /usr/bin/grep -A12 'ViewThatFits(in: .vertical)' Sources/App/PanelView.swift | /usr/bin/grep -qxF '        .frame(minWidth: CGFloat(panelWidth), maxWidth: .infinity, maxHeight: .infinity, alignment: .top)' \
   && [ "$(/usr/bin/grep -c 'maxHeight' Sources/App/PanelView.swift)" = 2 ]; then
  ok "ポップオーバー用の高さの上限は無い (スクロールに切り替わるのは、ウィンドウの高さに収まらないときだけ)"
else ng "ポップオーバー用の高さの上限が残っている"; fi
# 閉じても常駐する: ウィンドウを捨てず、最後のウィンドウを閉じてもアプリを終えない。メニューバーの項目で開く (前面に出す・最小化から戻す)
if /usr/bin/grep -q 'w.isReleasedWhenClosed = false' "$ADC" && /usr/bin/grep -q 'func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { false }' "$ADC" \
   && /usr/bin/grep -q 'item.button?.action = #selector(openPanel(_:))' "$ADC" && /usr/bin/grep -A14 'func openPanel' "$ADC" | /usr/bin/grep -q 'window.makeKeyAndOrderFront(sender)' \
   && /usr/bin/grep -A14 'func openPanel' "$ADC" | /usr/bin/grep -q 'if window.isMiniaturized { window.deminiaturize(sender) }' && /usr/bin/grep -A14 'func openPanel' "$ADC" | /usr/bin/grep -q 'let window = self.window ?? makeWindow()'; then
  ok "ウィンドウを閉じてもアプリは終わらず、メニューバーの項目で開く (既に開いていれば前面に出す・最小化していれば戻す)"
else ng "ウィンドウを閉じたあとの常駐・開き直しの配線が違う"; fi
[ "$(/usr/bin/grep -c 'setActivationPolicy(.accessory)' Sources/App/main.swift)" = 1 ] && ! /usr/bin/grep -q 'setActivationPolicy(.regular)' Sources/App/*.swift && ok "Dock に出さないまま (ウィンドウを開いても、アプリの種類を変えない)" || ng "アプリの種類 (Dock に出さない) が変わっている"
# 見ているタブ (viewing) の配線: 表示されていて最小化されていない間だけ、選んでいるタブ (判定は Core の panelViewing)
SYNC='model.setViewing(panelViewing(shown: window.isVisible, miniaturized: window.isMiniaturized, tab: panel.tab))'
if /usr/bin/grep -A3 'private func syncViewing' "$ADC" | /usr/bin/grep -qF "$SYNC" && [ "$(/usr/bin/grep -c 'setViewing' "$ADC")" = 3 ]; then
  ok "見ているタブは、ウィンドウの表示・最小化の状態と選んでいるタブから、Core の判定で決める"
else ng "見ているタブを、ウィンドウの状態から決めていない"; fi
if /usr/bin/grep -q 'w.delegate = self' "$ADC" && /usr/bin/grep -A2 'func windowWillClose' "$ADC" | /usr/bin/grep -q 'model.setViewing(nil)'; then ok "ウィンドウを閉じたら、見ているタブを無しにする"; else ng "ウィンドウを閉じたことを、画面の状態へ伝えていない"; fi
/usr/bin/grep -A14 'func openPanel' "$ADC" | /usr/bin/grep -A1 'window.makeKeyAndOrderFront(sender)' | /usr/bin/grep -q 'syncViewing()' && ok "ウィンドウを開いた (前面に出した) あとに、見ているタブを伝える" || ng "ウィンドウを開いたことを、画面の状態へ伝えていない"
/usr/bin/grep -q 'func windowDidMiniaturize(_ notification: Notification) { syncViewing() }' "$ADC" && ok "最小化したら、見ているタブを伝え直す (無しになる)" || ng "最小化を、画面の状態へ伝えていない"
/usr/bin/grep -q 'func windowDidDeminiaturize(_ notification: Notification) { syncViewing() }' "$ADC" && ok "最小化から戻したら、見ているタブを伝え直す" || ng "最小化から戻したことを、画面の状態へ伝えていない"
if /usr/bin/grep -A3 'panel.\$tab.sink' "$ADC" | /usr/bin/grep -qF 'self.model.setViewing(panelViewing(shown: window.isVisible, miniaturized: window.isMiniaturized, tab: tab))'; then ok "タブの切り替えを、ウィンドウの状態と合わせて伝える"; else ng "タブの切り替えを、画面の状態へ伝えていない"; fi
/usr/bin/grep -A8 'func openPanel' "$ADC" | /usr/bin/grep -A1 'if !window.isVisible && !window.isMiniaturized && !NSApp.isHidden' | /usr/bin/grep -q 'panel.tab = panelTabOnOpen(current: panel.tab, editingSettings: model.draftKind != nil)' && ok "開くタブを選び直すのは、閉じていたウィンドウを開くときだけ" || ng "開くタブの選び直しの条件が違う"
# 実際のパネル (ウィンドウに入れるビューそのもの) を既定の大きさに置くと、タブの中身がスクロールに切り替わらない
# (スクロール = 中にできたスクロールの数。「ログ」の 1 は、記録を出す領域)
for t in status:0 settings:0 log:1; do
  printf '%s\n' "$out" | /usr/bin/grep -qx "既定の大きさ.${t%:*}=400x${LAY_LIMIT} スクロール=${t#*:}" && ok "既定の大きさ (${t%:*}): 400x${LAY_LIMIT}pt で、タブの中身はスクロールしない (スクロールの数 ${t#*:})" || ng "既定の大きさ (${t%:*}) で、スクロールの数が ${t#*:} でない" "$out"
done
# 既定の高さが、3 つのタブの最悪の条件 (この試験で測る全ての「高さ.*」の最大) を上回る。最大は、下の fits で条件ごとに確かめ、ここで記録する
LAY_MAX=0
# 高さ: どのタブも、通常の内容と、入力・編集の欄を開いた状態で、ウィンドウの既定の高さに収まる (スクロールが要らない)
fits "高さ: 「状態」(initiator・接続中・AirPlay 一致)" "$out" status
fits "高さ: 「状態」プロファイルの追加の入力中" "$out" "status.プロファイルの追加の入力中"
fits "高さ: 「状態」プロファイルの名前の変更の入力中" "$out" "status.プロファイルの名前の変更の入力中"
fits "高さ: 「設定」(接続先 2 件)" "$out" settings
fits "高さ: 「設定」接続先の編集中" "$out" "settings.編集中"
fits "高さ: 「設定」接続先の編集中 (上限の 16 件。欄の中でスクロール)" "$out" "settings.編集中.接続先16件"
fits "高さ: 「ログ」(記録の領域は固定の高さ。パネル全体はスクロールしない)" "$out" log
out="$(lay "$WORK/lay-ini.json" "$NOAP")"
fits "高さ: 「状態」AirPlay 連動が不一致 (同期のボタンが出る)" "$out" status
fits "高さ: 「状態」不一致 + プロファイルの追加の入力中" "$out" "status.プロファイルの追加の入力中"
out="$(lay "$WORK/lay-res.json" "$WORK/ap-on.plist")"
fits "高さ: 「状態」(responder)" "$out" status
fits "高さ: 「設定」(待ち受けポート)" "$out" settings
fits "高さ: 「設定」待ち受けポートの編集中" "$out" "settings.編集中"
mk "$WORK/fresh.json" stopped 2
edit "$WORK/lay-stopped.json" 's/"wake_count": 0,/"wake_count": 0, "endpoints": ["vpn.example.net:47800", "192.0.2.10:47801"], "profile": "default", "profiles": ["default", "office", "home"],/'
out="$(lay "$WORK/lay-stopped.json" "$WORK/ap-on.plist")"
fits "高さ: 「状態」停止の記録 + AirPlay 連動が不一致 (補足と同期のボタンが出る、最も高い通常の状態)" "$out" status
fits "高さ: 「状態」停止の記録 + 不一致 + プロファイルの追加の入力中" "$out" "status.プロファイルの追加の入力中"
fits "高さ: 「設定」停止の記録 (最後に読めた設定)" "$out" settings
# 収まらない内容 (プロファイル 16 件) では、既定の大きさのウィンドウで、タブの中身のスクロールに切り替わる (ほかのタブは変わらない)
edit "$WORK/lay-many.json" 's/"wake_count": 0,/"wake_count": 0, "profile": "default", "profiles": ["default", "p2", "p3", "p4", "p5", "p6", "p7", "p8", "p9", "p10", "p11", "p12", "p13", "p14", "p15", "p16"],/'
out="$(lay "$WORK/lay-many.json" "$WORK/ap-on.plist")"
v="$(hval "$out" status)"
if [ -n "$v" ] && [ "$v" -gt "$LAY_LIMIT" ] && printf '%s\n' "$out" | /usr/bin/grep -qx "既定の大きさ.status=400x${LAY_LIMIT} スクロール=1" && printf '%s\n' "$out" | /usr/bin/grep -qx "既定の大きさ.settings=400x${LAY_LIMIT} スクロール=0"; then
  ok "収まらない内容 (プロファイル 16 件、並べると ${v}pt): 既定の大きさでは、「状態」の中身だけがスクロールに切り替わる"; else ng "収まらない内容での、スクロールへの切り替え" "$out"; fi
out="$(lay "$WORK/none.json" "$NOAP")"
fits "高さ: 「状態」状態ファイルが無い" "$out" status
fits "高さ: 「設定」状態ファイルが無い" "$out" settings
mk "$WORK/fresh.json" running 2
# 上で測った全ての条件の最大 (これまでの実測の最悪は「状態」583pt・「設定」519pt・「ログ」481pt) が、既定の高さを下回る
if [ "$LAY_MAX" -ge 583 ] && [ "$LAY_MAX" -lt "$LAY_LIMIT" ]; then ok "既定の高さ ${LAY_LIMIT}pt は、測った全ての条件の最大 ${LAY_MAX}pt を上回る (余り $((LAY_LIMIT - LAY_MAX))pt)"; else ng "既定の高さ ${LAY_LIMIT}pt と、測った最大 ${LAY_MAX}pt の関係が違う (最大は 583pt 以上、既定の高さ未満のはず)"; fi

echo
echo "結果: ok=$OK FAIL=$NG"
[ "$NG" = 0 ]
