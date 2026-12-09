#!/bin/bash
# packaging/ のスクリプトを、実機の設定に触れずに確かめる (root 不要)。
#
#   packaging/test-packaging.sh
#
# install.sh / uninstall.sh は --destroot で一時ディレクトリの下へ導入し、鍵はその場で作った試験用のものを使う。
# 実際の /usr/local・/Library/LaunchDaemons・~/.lovyanvpn・launchctl には触れない。
# 一時ディレクトリは ~/Library/Caches の下に作る (serve の場所の検査は、誰でも書ける /tmp の下を通さない)。
# 呼び出し側のロケールにかかわらず、C と ja_JP.UTF-8 の両方で通す (変数の直後の全角文字の扱いが違うため)。
# 終了コード: 0 = 全部合格 / 1 = 不合格あり / 2 = 準備できない

set -u

HERE="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "$HERE/.." && pwd)"
BIN="$REPO/bin/lovyanvpn"
[ -x "$BIN" ] || { echo "バイナリが無い (先に scripts/build.sh)"; exit 2; }
CACHE="${PACKAGING_TEST_CACHE:-$HOME/Library/Caches}"
[ -d "$CACHE" ] || { echo "$CACHE が無い"; exit 2; }
WORK="$(/usr/bin/mktemp -d "$CACHE/lovyanvpn-packaging-test.XXXXXX")" || exit 2
WORK="$(cd "$WORK" && pwd -P)"
trap 'chmod -R u+rwx "$WORK" 2>/dev/null; rm -rf "$WORK"' EXIT

OK=0 NG=0
ok() { OK=$((OK + 1)); echo "ok   $1"; }
ng() { NG=$((NG + 1)); echo "FAIL $1"; [ $# -ge 2 ] && printf '%s\n' "$2" | sed 's/^/     | /'; }
# expect 名前 期待する終了コード 出力に含まれるべき文字列 コマンド...
expect() {
  local name="$1" want="$2" needle="$3"; shift 3
  OUT="$("$@" 2>&1)"; local rc=$?
  ALL="$ALL
$OUT"
  if [ $rc != "$want" ]; then ng "$name (終了コード $rc、期待 $want)" "$OUT"; return 1; fi
  if [ -n "$needle" ] && ! printf '%s' "$OUT" | /usr/bin/grep -qF -- "$needle"; then ng "$name (出力に「${needle}」が無い)" "$OUT"; return 1; fi
  ok "$name"
}
mode() { /usr/bin/stat -f %Lp "$1"; }
# snap は、ディレクトリの下の全ての名前・種類・権限・大きさ・更新時刻・symlink の先を出す (何も変えていないことの比較用)。
snap() { (cd "$1" && /usr/bin/find . -exec /usr/bin/stat -f '%N %HT %Lp %z %m %Y' {} + | LC_ALL=C sort); }
# unchanged 名前 前の snap ディレクトリ...
unchanged() {
  local name="$1" before="$2" after=""; shift 2
  local d; for d in "$@"; do after="$after$(snap "$d")"; done
  if [ "$before" = "$after" ]; then ok "$name"; else ng "$name" "$(diff <(printf '%s\n' "$before") <(printf '%s\n' "$after"))"; fi
}
ALL=""

# 試験用の鍵と設定 (その場で作る。実運用の鍵は使わない)
mkcfg() { # 役割ごとの設定ディレクトリを $WORK/src-<role> に作る
  "$BIN" keygen -dir "$WORK/src-responder" -role responder -psk >/dev/null || exit 2
  "$BIN" keygen -dir "$WORK/src-initiator" -role initiator >/dev/null || exit 2
  cp "$WORK/src-responder/psk.key" "$WORK/src-initiator/psk.key"
  "$BIN" setpeer -dir "$WORK/src-responder" -pub "$("$BIN" pubkey -dir "$WORK/src-initiator")" >/dev/null || exit 2
  "$BIN" setpeer -dir "$WORK/src-initiator" -pub "$("$BIN" pubkey -dir "$WORK/src-responder")" -endpoint 192.0.2.7:47800 >/dev/null || exit 2
}
mkcfg

# 公開用の状態ファイルの項目 (許可リスト)。これ以外の項目が増えたら不合格にする (README の表と同じ並び)。
# 役割ごとに、設定からの 1 項目が加わる: responder は listen、initiator は endpoints。
# プロファイルの名前 (profile = 使っているもの、profiles = 在るものの一覧) は、役割によらず出る。
PUB_KEYS_RESPONDER="dataplane effective_mtu established handshakes_ok interval_sec listen mtu peer peers pid profile profiles role schema session_age_sec src state updated_at version wake_count"
PUB_KEYS_INITIATOR="dataplane effective_mtu endpoints established handshakes_ok interval_sec mtu peer pid profile profiles role schema session_age_sec src state updated_at version wake_count"
PUB_PEER_KEYS="drop_overlay_source established handshakes_ok name peer session_age_sec wake_count"
PUB_DP_KEYS="read_error_count reattach_count reattach_fail_count state write_error_count write_state"
# keys 字下げ ファイル: その字下げの行にある項目名を、並べ替えて 1 行で出す (serve は 2 文字ずつ字下げして書く)。
keys() { /usr/bin/sed -n "s/^$1\"\([a-z_]*\)\":.*/\1/p" "$2" | LC_ALL=C sort | tr '\n' ' ' | sed 's/ $//'; }
jget() { /usr/bin/plutil -extract "$1" raw -o - "$2" 2>/dev/null; }

# pubstatus 導入先 役割 設定の項目の値: 導入したバイナリを仮想版 (vserve) で動かし、公開用の状態ファイルの権限と項目を確かめる。
# responder の待ち受けは 127.0.0.1 の空きポートに変える (実際のポートを使わない。相手は居ないので、未接続のまま確かめる)。
# initiator は、呼ぶ前に接続先を 127.0.0.1 の使っていないポートへ変えておく (実際の接続先へは送らない)。
# 「設定の項目の値」は、responder なら listen、initiator なら endpoints をカンマで繋いだもの。
pubstatus() {
  local P="$1" role="$2" conf="$3" F="$1/pub/status.json" pid n bad="" want got
  if [ "$role" = responder ]; then
    # 有効なプロファイルの待ち受けを、手で書き換える (set-listen はポート 0 を受けない)
    /usr/bin/sed -i '' 's/"listen": ":47800"/"listen": "127.0.0.1:0"/' "$P/etc/profiles/default.json" && chmod 600 "$P/etc/profiles/default.json" \
      && /usr/bin/grep -q '"listen": "127.0.0.1:0"' "$P/etc/profiles/default.json" || { ng "pub: 待ち受けを変えられない"; return 1; }
    want="$PUB_KEYS_RESPONDER"
  else
    want="$PUB_KEYS_INITIATOR"
  fi
  "$P/bin/lovyanvpn" vserve -etc "$P/etc" -var "$P/var" -pub "$P/pub" -status-interval 200ms >"$WORK/vserve.out" 2>&1 &
  pid=$!
  n=0
  while [ $n -lt 50 ] && [ "$(jget state "$F")" != running ]; do sleep 0.1; n=$((n + 1)); done
  if [ "$(jget state "$F")" != running ]; then
    kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null
    ng "pub: 公開用の状態ファイルが書かれない" "$(cat "$WORK/vserve.out"; cat "$P/var/lovyanvpn.log" 2>/dev/null; ls -la "$P/pub")"
    return 1
  fi
  ok "pub: vserve が公開用の状態ファイルを書く"
  [ -f "$F" ] && [ ! -L "$F" ] && [ "$(mode "$F")" = 644 ] && [ "$(/usr/bin/stat -f %u "$F")" = "$(id -u)" ] \
    && ok "pub: 通常ファイル・644・所有者は管理者" || ng "pub: 権限か所有者が違う" "$(ls -la "$P/pub")"
  [ "$(mode "$P/pub")" = 755 ] && [ "$(mode "$P/var")" = 700 ] && [ "$(mode "$P/var/status.json")" = 600 ] \
    && ok "pub: 主の状態 JSON は 600・var は 700 のまま" || ng "pub: 主の側の権限が変わった" "$(ls -la "$P/var" "$P/pub")"
  [ "$(keys '  ' "$F")" = "$want" ] && ok "pub: 項目は許可リストのとおり (${role})" || ng "pub: 項目が許可リストと違う (${role})" "$(keys '  ' "$F")"
  # 設定からの項目: 役割に合う 1 つだけが、設定の文字列のまま出る (もう片方は項目ごと無い)
  if [ "$role" = responder ]; then
    [ "$(keys '      ' "$F")" = "$PUB_PEER_KEYS" ] && ok "pub: peers の項目は許可リストのとおり" || ng "pub: peers の項目が許可リストと違う"
    got="$(jget listen "$F")"
    jget endpoints "$F" >/dev/null && got="$got (endpoints もある)"
  else
    got="$(jget endpoints.0 "$F"),$(jget endpoints.1 "$F")"
    jget endpoints.2 "$F" >/dev/null && got="$got (3 つ目がある)"
    jget listen "$F" >/dev/null && got="$got (listen もある)"
  fi
  [ "$got" = "$conf" ] && ok "pub: 設定の項目 (${role}) は設定の値のまま" || ng "pub: 設定の項目が違う (期待 ${conf})" "$got"
  [ "$(keys '    ' "$F")" = "$PUB_DP_KEYS" ] && ok "pub: dataplane の項目は許可リストのとおり" || ng "pub: dataplane の項目が許可リストと違う" "$(keys '    ' "$F")"
  [ "$(jget schema "$F")" = 1 ] || bad="$bad schema"
  [ "$(jget role "$F")" = "$role" ] || bad="$bad role"
  [ "$(jget profile "$F")" = default ] && [ "$(jget profiles.0 "$F")" = default ] && ! jget profiles.1 "$F" >/dev/null || bad="$bad profile"
  [ "$(jget pid "$F")" = "$pid" ] || bad="$bad pid"
  [ "$(jget version "$F")" = "$("$P/bin/lovyanvpn" version | cut -d' ' -f1)" ] || bad="$bad version"
  [ "$(jget established "$F")" = false ] || bad="$bad established"
  [ "$(jget dataplane.state "$F")" = ok ] || bad="$bad dataplane.state"
  case "$(jget updated_at "$F")" in 20[0-9][0-9]-[0-9][0-9]-[0-9][0-9]T*) ;; *) bad="$bad updated_at" ;; esac
  # 主と同じ内容から作る: 版・pid は主の状態 JSON (schema 2 のまま) と同じ
  [ "$(jget schema "$P/var/status.json")" = 2 ] && [ "$(jget pid "$P/var/status.json")" = "$pid" ] || bad="$bad 主の状態JSON"
  [ -z "$bad" ] && ok "pub: 値 (版・役割・プロファイル・pid・状態・更新時刻)" || ng "pub: 値が違う:$bad" "$(cat "$F")"
  # 入れないもの: 受理時刻・インターフェース名・トンネル内のアドレス・失敗の理由・stats・場所
  if /usr/bin/grep -qE 'init_ts|floor|host_if|carrier_if|"overlay"|[[:blank:]]"stats"[[:blank:]]*:|hs_ok=|bpf_rx=|udp_tx=|roam=|encrypt_ns=|tx_thread_cpu_ns=|last_error|cleanup_error|fail_reason|device|path|10\.99\.|feth|psk|peer_public_key|host_cidr' "$F" \
     || /usr/bin/grep -qF -- "$(cat "$P/etc/psk.key")" "$F"; then
    ng "pub: 入れない項目・値が入っている" "$(cat "$F")"
  else
    ok "pub: 受理時刻・インターフェース・失敗の理由・stats は入っていない"
  fi
  local before; before="$(jget updated_at "$F")"
  sleep 0.5
  [ "$(jget updated_at "$F")" != "$before" ] && ok "pub: 更新時刻が進む (主と同じ間隔で書き直す)" || ng "pub: 更新時刻が進まない" "$(cat "$F")"
  kill -TERM "$pid"; wait "$pid"; n=$?
  [ "$n" = 0 ] && [ "$(jget state "$F")" = stopped ] && [ "$(jget state "$P/var/status.json")" = stopped ] && [ "$(mode "$F")" = 644 ] \
    && ok "pub: 停止すると、主と同じく stopped を書く (644 のまま)" || ng "pub: 停止後の状態が違う (終了コード $n)" "$(cat "$F")"
  [ "$(ls -A "$P/pub")" = status.json ] && ok "pub: 一時ファイルが残らない" || ng "pub: 公開ディレクトリに余計なもの" "$(ls -la "$P/pub")"
}

# setconf 導入先 役割 複製元: 導入したバイナリの設定コマンド (lovyanvpnctl set-endpoints / set-listen が呼ぶもの) を確かめる。
# 対象は有効なプロファイル (etc/profiles/default.json)。断る場合は何も変えない。書き換えは該当の項目だけで、鍵はそのまま、
# プロファイルとその bak (default.json.bak) は 600。
ETC_FILES="active config.json.migrated machine.json private.key profiles psk.key public.key"
PROF_FILES="default.json default.json.bak"
setconf() {
  local P="$1" role="$2" S="$3" T="$1/bin/lovyanvpn" E="$1/etc" PF="$1/etc/profiles/default.json" cmd other good othergood line before v bad="" f
  if [ "$role" = initiator ]; then
    cmd=set-endpoints other=set-listen good="127.0.0.1:47901,localhost:47902" othergood=47811 line="endpoints=$good"
  else
    cmd=set-listen other=set-endpoints good=47811 othergood="127.0.0.1:47901" line="listen=127.0.0.1:47811"
  fi
  before="$(snap "$E")"
  if [ "$role" = initiator ]; then
    for v in "" "," "a.example" "a.example:0" "a.example:65536" "a.example:047800" " a.example:1" "a.example:1 " "a.example:1," "a.example:1, b.example:2" \
             "a.example:1,a.example:1" "a.example:1,A.EXAMPLE:1" "[::1]:47800" "a_b.example:1" "1.2.3:1" "a.example:1;id"; do
      expect "setconf: 形の違う接続先「${v}」を断る" 2 "何も変えていない" "$T" "$cmd" -etc "$E" -- "$v"
    done
    # 上限: 16 件まで・1 件は 259 文字まで (超えたら、他の形の誤りと同じく何も変えない)
    v="h1.example:1"; for f in 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17; do v="$v,h$f.example:1"; done
    expect "setconf: 接続先 17 件を断る" 2 "多すぎる" "$T" "$cmd" -etc "$E" -- "$v"
    v="$(printf 'a%.0s' 1 2 3 4 5 6 7 8 9 10)"; v="$v$v$v$v$v$v"; v="$v$v$v$v$v"
    expect "setconf: 300 文字の接続先を断る" 2 "長すぎる" "$T" "$cmd" -etc "$E" -- "$v:1"
  else
    for v in "" 0 65536 047811 +47811 " 47811" "47811 " :47811 47811,47812 abc 1.5; do
      expect "setconf: 形の違うポート「${v}」を断る" 2 "何も変えていない" "$T" "$cmd" -etc "$E" -- "$v"
    done
  fi
  expect "setconf: 値が無い" 2 "usage" "$T" "$cmd" -etc "$E"
  expect "setconf: 余分な引数" 2 "usage" "$T" "$cmd" -etc "$E" "$good" extra
  expect "setconf: 役割が合わない (${role} に ${other})" 1 "役割" "$T" "$other" -etc "$E" "$othergood"
  chmod 755 "$E"
  expect "setconf: 設定ディレクトリが 755 なら断る" 1 "何も変えていない" "$T" "$cmd" -etc "$E" "$good"
  chmod 700 "$E"
  unchanged "setconf: 断った場合は何も変えていない (${role})" "$before" "$E"
  [ ! -e "$PF.bak" ] && ok "setconf: 断った場合は bak を作らない" || ng "setconf: 断ったのに bak がある" "$(ls -la "$E/profiles")"

  cp "$PF" "$WORK/config.before"
  expect "setconf: ${cmd} で書き換える" 0 "反映は再起動後" "$T" "$cmd" -etc "$E" "$good"
  printf '%s' "$OUT" | /usr/bin/grep -qF "自動では再起動しない" && printf '%s' "$OUT" | /usr/bin/grep -qF "$PF.bak" \
    && ok "setconf: 出力に、再起動しないことと bak の場所がある" || ng "setconf: 出力が足りない" "$OUT"
  expect "setconf: 書き換えたあとの値" 0 "$line" "$T" check -etc "$E"
  cmp -s "$WORK/config.before" "$PF.bak" && ok "setconf: bak は書き換える前の内容" || ng "setconf: bak の中身が違う" "$(ls -la "$E/profiles")"
  # 変わったのは該当の項目の行だけ (他の項目の行は、前の内容にそのままある)
  if [ "$role" = initiator ]; then f='^  "endpoints"|^    "|^  \],?$'; else f='^  "listen"'; fi
  [ "$(/usr/bin/grep -vE "$f" "$WORK/config.before")" = "$(/usr/bin/grep -vE "$f" "$PF")" ] \
    && ok "setconf: 該当の項目のほかは変わっていない (相手の公開鍵・事前共有鍵の行も同じ)" || ng "setconf: 他の項目が変わった" "(差分は鍵の値を含むので出さない)"
  for f in "$PF" "$PF.bak" "$E/active" "$E/machine.json"; do
    [ -f "$f" ] && [ ! -L "$f" ] && [ "$(mode "$f")" = 600 ] && [ "$(/usr/bin/stat -f %u "$f")" = "$(id -u)" ] || bad="$bad $(basename "$f")"
  done
  [ "$(cat "$E/active")" = default ] || bad="$bad active(中身)"
  for f in private.key public.key psk.key; do
    cmp -s "$S/$f" "$E/$f" && [ "$(mode "$E/$f")" = 600 ] || bad="$bad $f"
  done
  [ "$(mode "$E")" = 700 ] && [ "$(mode "$E/profiles")" = 700 ] || bad="$bad etc"
  [ "$(ls -A "$E" | LC_ALL=C sort | tr '\n' ' ' | sed 's/ $//')" = "$ETC_FILES" ] || bad="$bad 余計なファイル"
  [ "$(ls -A "$E/profiles" | LC_ALL=C sort | tr '\n' ' ' | sed 's/ $//')" = "$PROF_FILES" ] || bad="$bad 余計なファイル(profiles)"
  [ -z "$bad" ] && ok "setconf: 権限 (600)・所有者・鍵と active は元のまま・一時ファイルなし" || ng "setconf: 配置が違う:$bad" "$(ls -laR "$E")"
  expect "setconf: 書き換えたあとの設定を vserve -check が通す" 0 "check=ok role=$role" "$T" vserve -etc "$E" -var "$P/var" -pub "$P/pub" -check
  before="$(snap "$E")"
  expect "setconf: 同じ値をもう一度 → 何も変えない" 0 "何も変えていない" "$T" "$cmd" -etc "$E" "$good"
  unchanged "setconf: 同じ値では bak も書き直さない" "$before" "$E"
  rm -f "$WORK/config.before"
}

# same_conf 名前 移行前の形の設定ディレクトリ 導入先: 移す前 (check -dir) とあと (check -etc = 有効なプロファイル) で、
# 読み込まれる設定の要点 (役割・公開鍵・相手・事前共有鍵の有無・待ち受け・接続先・アドレス・インターフェース・MTU・MAC・時間)
# が同じことを確かめる。違ってよい行は、場所 (dir=)・プロファイルの名前 (profile=) だけ。
same_conf() {
  local a b
  a="$("$BIN" check -dir "$2" | /usr/bin/grep -vE '^(dir|profile)=')"
  b="$("$3/bin/lovyanvpn" check -etc "$3/etc" | /usr/bin/grep -vE '^(dir|profile)=')"
  if [ -n "$a" ] && [ "$a" = "$b" ] && printf '%s' "$b" | /usr/bin/grep -q '^check=ok$' && [ "$(printf '%s\n' "$b" | wc -l)" -ge 15 ]; then
    ok "$1"
  else
    ng "$1" "$(diff <(printf '%s\n' "$a") <(printf '%s\n' "$b"))"
  fi
}

# profctl 導入先 ロケール: lovyanvpnctl のプロファイルのコマンドを、導入先に向けた写しで通す。
# 写しは、lovyanvpnctl の PREFIX・LAUNCHCTL・ADMIN_UID の 3 行だけを書き換えたもの (導入先 = 一時ディレクトリ、launchctl =
# 呼ばれた引数を記録するだけの代役、管理者 = 実行した利用者)。実際の launchctl と /usr/local には触れない。
# 代役: $ST/loaded が在れば「ロード済み」と答え、$ST/failkick が在れば kickstart が失敗する。呼ばれた引数は $ST/calls。
profctl() {
  local P="$1" E="$1/etc" T="$1/bin/lovyanvpn" ST="$WORK/stub-$2" CTL="$WORK/lovyanvpnctl-$2" before good json v rc
  mkdir "$ST"
  cat > "$ST/launchctl" <<STUB
#!/bin/bash
printf '%s\n' "\$*" >> "$ST/calls"
case "\$1" in
  print) [ -e "$ST/loaded" ] ;;
  kickstart) [ ! -e "$ST/failkick" ] ;;
  *) exit 0 ;;
esac
STUB
  : > "$ST/calls"
  chmod 755 "$ST/launchctl"
  /usr/bin/sed -e "s|^PREFIX=.*|PREFIX=$P|" -e "s|^LAUNCHCTL=.*|LAUNCHCTL=$ST/launchctl|" -e "s|^ADMIN_UID=.*|ADMIN_UID=$(id -u)|" "$HERE/lovyanvpnctl" > "$CTL"
  chmod 755 "$CTL"
  [ "$(diff "$HERE/lovyanvpnctl" "$CTL" | /usr/bin/grep -c '^>')" = 3 ] || { ng "profctl: lovyanvpnctl の写しを作れない (書き換える 3 行が見つからない)"; return 1; }
  calls() { /usr/bin/grep -c -- "$1" "$ST/calls"; true; }   # 代役が呼ばれた回数 (引数に $1 を含む行の数)
  # addp 名前 JSON: 内容を標準入力から渡す (事前共有鍵を引数に書かない)
  addp() { printf '%s' "$2" | "$CTL" add-profile "$1"; }
  local PEER PSK
  PEER="$(cat "$WORK/src-responder/public.key")" PSK="$(cat "$WORK/src-responder/psk.key")"
  good="{\"role\":\"initiator\",\"peer_public_key\":\"$PEER\",\"psk\":\"$PSK\",\"endpoints\":[\"127.0.0.1:47901\",\"peer.example:47800\"],\"host_cidr\":\"10.99.2.2/24\"}"

  expect "profctl: profiles (一覧と有効なもの)" 0 "有効: default" "$CTL" profiles
  printf '%s' "$OUT" | /usr/bin/grep -qE '^\* default +role=initiator endpoints=' && ok "profctl: 一覧に役割と接続先が出る" || ng "profctl: 一覧の形が違う" "$OUT"

  # --- add-profile の異常系: どれも何も書かない
  before="$(snap "$E")"
  for v in Bad "a b" "-a" "a_b" "a.b" "../x" "a/b" "" "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" "default.json"; do
    expect "profctl: add-profile 名前「${v}」を断る" 2 "規則に合わない" addp "$v" "$good"
  done
  expect "profctl: add-profile 同じ名前が既にある" 1 "既にある" addp default "$good"
  expect "profctl: add-profile 入力が空" 2 "形式が正しくない" addp office ""
  expect "profctl: add-profile JSON でない" 2 "形式が正しくない" addp office "{broken"
  expect "profctl: add-profile 知らない項目" 2 "形式が正しくない" addp office "${good%\}},\"extra\":1}"
  expect "profctl: add-profile うしろに余分な内容" 2 "余分な内容" addp office "$good {}"
  expect "profctl: add-profile 役割が正しくない" 2 "role は" addp office "${good/initiator/hub}"
  expect "profctl: add-profile initiator に待ち受け" 2 "待ち受け (listen) を持たない" addp office "${good%\}},\"listen\":\":47800\"}"
  expect "profctl: add-profile initiator に接続先が無い" 2 "接続先 (endpoints) が 1 つ以上要る" addp office "{\"role\":\"initiator\",\"peer_public_key\":\"$PEER\",\"psk\":\"$PSK\",\"host_cidr\":\"10.99.2.2/24\"}"
  expect "profctl: add-profile responder に待ち受けが無い" 2 "待ち受け (listen) が要る" addp office "{\"role\":\"responder\",\"peer_public_key\":\"$PEER\",\"psk\":\"$PSK\",\"host_cidr\":\"10.99.2.1/24\"}"
  expect "profctl: add-profile responder に接続先" 2 "接続先 (endpoints) を持たない" addp office "{\"role\":\"responder\",\"peer_public_key\":\"$PEER\",\"psk\":\"$PSK\",\"listen\":\":47801\",\"endpoints\":[\"a.example:1\"],\"host_cidr\":\"10.99.2.1/24\"}"
  expect "profctl: add-profile 待ち受けの形" 2 "listen" addp office "{\"role\":\"responder\",\"peer_public_key\":\"$PEER\",\"psk\":\"$PSK\",\"listen\":\"47801\",\"host_cidr\":\"10.99.2.1/24\"}"
  expect "profctl: add-profile 相手の公開鍵の形" 2 "peer_public_key" addp office "${good/$PEER/not-a-key}"
  expect "profctl: add-profile 相手の公開鍵が無い" 2 "peer_public_key が無い" addp office "${good/$PEER/}"
  expect "profctl: add-profile 相手の公開鍵が自機のもの" 1 "自機の公開鍵と同じ" addp office "${good/$PEER/$(cat "$E/public.key")}"
  expect "profctl: add-profile 事前共有鍵の形 (短い)" 2 "psk" addp office "${good/$PSK/AAAA}"
  expect "profctl: add-profile 事前共有鍵の形 (余分な空白)" 2 "psk" addp office "${good/$PSK/ $PSK}"
  expect "profctl: add-profile 事前共有鍵が無い" 2 "psk が無い" addp office "${good/$PSK/}"
  expect "profctl: add-profile 接続先の形" 2 "接続先" addp office "${good/peer.example:47800/peer_x.example:47800}"
  expect "profctl: add-profile 接続先の重複" 2 "重複" addp office "${good/peer.example:47800/127.0.0.1:47901}"
  v="\"h1.example:1\""; for rc in 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17; do v="$v,\"h$rc.example:1\""; done
  expect "profctl: add-profile 接続先 17 件" 2 "多すぎる" addp office "{\"role\":\"initiator\",\"peer_public_key\":\"$PEER\",\"psk\":\"$PSK\",\"endpoints\":[$v],\"host_cidr\":\"10.99.2.2/24\"}"
  for v in "10.99.2.2" "10.99.2.2/33" "10.99.2.2/31" "fd00::1/64" "10.99.2/24" "010.99.2.2/24" ""; do
    expect "profctl: add-profile アドレス「${v}」を断る" 2 "host_cidr" addp office "${good/10.99.2.2\/24/$v}"
  done
  expect "profctl: add-profile MTU が範囲外" 2 "mtu" addp office "${good%\}},\"mtu\":9000}"
  unchanged "profctl: add-profile を断った場合は何も変えていない" "$before" "$E"

  # --- add-profile → 一覧 → 切り替え
  expect "profctl: add-profile office" 0 "プロファイルを足した: office" addp office "$good"
  [ "$(mode "$E/profiles/office.json")" = 600 ] && [ "$(cat "$E/active")" = default ] && [ "$(ls -A "$E/profiles" | LC_ALL=C sort | tr '\n' ' ')" = "default.json default.json.bak office.json " ] \
    && ok "profctl: 足したプロファイルは 600・有効なプロファイルはそのまま・一時ファイルなし" || ng "profctl: 足したあとの配置が違う" "$(ls -la "$E/profiles")"
  expect "profctl: profiles に足したものが出る" 0 "office" "$CTL" profiles
  printf '%s' "$OUT" | /usr/bin/grep -qE '^  office +role=initiator endpoints=127.0.0.1:47901,peer.example:47800 host_cidr=10.99.2.2/24$' && ok "profctl: 一覧の office の行" || ng "profctl: 一覧の office の行が違う" "$OUT"
  # 切り替えの原子性: 無い・検査を通らないプロファイルへは切り替わらず、起動し直しもしない
  touch "$ST/loaded"; : > "$ST/calls"
  (umask 077; printf '{"role":"initiator"}\n' > "$E/profiles/broken.json")
  before="$(snap "$E")"
  expect "profctl: switch 無い名前 → 切り替えない" 1 "が無い" "$CTL" switch nope
  expect "profctl: switch 検査を通らないプロファイル → 切り替えない" 1 "切り替え先が検査を通らない" "$CTL" switch broken
  expect "profctl: switch 名前の形が違う → 切り替えない" 2 "規則に合わない" "$CTL" switch ../default
  unchanged "profctl: 切り替えを断った場合は何も変えていない (active もそのまま)" "$before" "$E"
  [ "$(calls kickstart)" = 0 ] && [ "$(calls bootstrap)" = 0 ] && ok "profctl: 切り替えを断った場合は起動し直さない" || ng "profctl: 断ったのに launchctl を呼んだ" "$(cat "$ST/calls")"
  expect "profctl: switch office → 切り替えて起動し直す" 0 "起動し直した" "$CTL" switch office
  [ "$(cat "$E/active")" = office ] && [ "$(mode "$E/active")" = 600 ] && [ "$(calls 'kickstart -k system/com.lovyan03.lovyanvpn')" = 1 ] \
    && ok "profctl: active が office になり、kickstart -k を 1 回呼んだ" || ng "profctl: 切り替えのあとの状態が違う" "$(cat "$E/active"; cat "$ST/calls")"
  expect "profctl: 切り替えたあとの設定を vserve -check が通す" 0 "check=ok role=initiator profile=office" "$T" vserve -etc "$E" -var "$P/var" -pub "$P/pub" -check
  : > "$ST/calls"
  expect "profctl: switch office をもう一度 → 何も変えず、起動し直さない" 0 "既に有効" "$CTL" switch office
  [ "$(calls kickstart)" = 0 ] && ok "profctl: 既に有効なら kickstart を呼ばない" || ng "profctl: 既に有効なのに起動し直した" "$(cat "$ST/calls")"
  # set-* は有効なプロファイルに働く (default には触れない)
  before="$(snap "$E/profiles" | /usr/bin/grep 'default')"
  expect "profctl: set-endpoints は有効なプロファイル (office) を書き換える" 0 "有効なプロファイル office" "$CTL" set-endpoints 127.0.0.1:47902
  expect "profctl: 書き換えた値が有効なプロファイルに入る" 0 "endpoints=127.0.0.1:47902" "$T" check -etc "$E"
  [ "$(snap "$E/profiles" | /usr/bin/grep 'default')" = "$before" ] && [ -f "$E/profiles/office.json.bak" ] && /usr/bin/grep -q peer.example "$E/profiles/office.json.bak" \
    && ok "profctl: default とその bak には触れず、office.json.bak に前の内容が残る" || ng "profctl: set-endpoints の対象が違う" "$(ls -la "$E/profiles")"
  expect "profctl: set-listen は、有効なプロファイルの役割 (initiator) に合わないので断る" 1 "役割" "$CTL" set-listen 47811
  # remove / rename の規則
  before="$(snap "$E")"
  expect "profctl: remove-profile 有効なものは消せない" 1 "有効なので消せない" "$CTL" remove-profile office
  expect "profctl: remove-profile 無い名前" 1 "が無い" "$CTL" remove-profile nope
  expect "profctl: remove-profile 名前の形" 2 "規則に合わない" "$CTL" remove-profile ../office
  expect "profctl: rename-profile 新しい名前が既にある" 1 "既にある" "$CTL" rename-profile office default
  expect "profctl: rename-profile 新しい名前の形" 2 "規則に合わない" "$CTL" rename-profile office Work
  expect "profctl: rename-profile 古い名前が無い" 1 "が無い" "$CTL" rename-profile nope work
  expect "profctl: rename-profile 同じ名前" 2 "同じ" "$CTL" rename-profile office office
  unchanged "profctl: remove / rename を断った場合は何も変えていない" "$before" "$E"
  : > "$ST/calls"
  expect "profctl: rename-profile 有効なもの → active も追随する" 0 "active も新しい名前にした" "$CTL" rename-profile office work
  [ "$(cat "$E/active")" = work ] && [ ! -e "$E/profiles/office.json" ] && [ ! -e "$E/profiles/office.json.bak" ] && [ -f "$E/profiles/work.json" ] && [ -f "$E/profiles/work.json.bak" ] \
    && [ "$(mode "$E/profiles/work.json")" = 600 ] && [ "$(calls .)" = 0 ] \
    && ok "profctl: 名前を変えたあと: active = work・古い名前は無い・bak も移る・launchctl は呼ばない" || ng "profctl: 名前を変えたあとの状態が違う" "$(cat "$E/active"; ls -la "$E/profiles"; cat "$ST/calls")"
  expect "profctl: 名前を変えたあとの設定を vserve -check が通す" 0 "check=ok role=initiator profile=work" "$T" vserve -etc "$E" -var "$P/var" -pub "$P/pub" -check
  expect "profctl: rename-profile 有効でないもの → active はそのまま" 0 "名前を変えた: broken → broken2" "$CTL" rename-profile broken broken2
  [ "$(cat "$E/active")" = work ] && [ -f "$E/profiles/broken2.json" ] && ok "profctl: 有効でないものの名前の変更は active に触れない" || ng "profctl: active が変わった" "$(cat "$E/active")"
  expect "profctl: profiles は、検査を通らないプロファイルを「使えない」と出す" 0 "使えない" "$CTL" profiles
  # サービスを止めてある (ロードされていない) ときの切り替え: 切り替えるだけで、始めない
  rm -f "$ST/loaded"; : > "$ST/calls"
  expect "profctl: switch default (サービスは止めてある) → 切り替えるだけ" 0 "始めない" "$CTL" switch default
  [ "$(cat "$E/active")" = default ] && [ "$(calls kickstart)" = 0 ] && [ "$(calls bootstrap)" = 0 ] && [ "$(calls enable)" = 0 ] \
    && ok "profctl: 止めてあるサービスを、切り替えで始めない" || ng "profctl: 止めてあるのに launchctl で始めた" "$(cat "$ST/calls")"
  # 起動し直しに失敗: 切り替えは済んでいて、そのことを伝える (終了コード 1)
  touch "$ST/loaded" "$ST/failkick"
  expect "profctl: switch work → 起動し直せない" 1 "切り替えたが、サービスを起動し直せない" "$CTL" switch work
  [ "$(cat "$E/active")" = work ] && ok "profctl: 起動し直せなくても、切り替え自体は済んでいる (メッセージのとおり)" || ng "profctl: active が違う" "$(cat "$E/active")"
  rm -f "$ST/failkick"
  expect "profctl: switch default に戻す" 0 "起動し直した" "$CTL" switch default
  expect "profctl: remove-profile work (有効でなくなったので消せる)" 0 "プロファイルを消した: work" "$CTL" remove-profile work
  expect "profctl: remove-profile broken2" 0 "プロファイルを消した" "$CTL" remove-profile broken2
  [ "$(ls -A "$E/profiles" | LC_ALL=C sort | tr '\n' ' ')" = "default.json default.json.bak " ] && [ "$(cat "$E/active")" = default ] \
    && ok "profctl: 消したプロファイルは bak ごと無くなり、default だけが残る" || ng "profctl: 消したあとの配置が違う" "$(ls -la "$E/profiles")"
  expect "profctl: 最後の状態を vserve -check が通す" 0 "check=ok role=initiator profile=default" "$T" vserve -etc "$E" -var "$P/var" -pub "$P/pub" -check
  rm -rf "$ST" "$CTL"
}

suite() {
  local loc="$1" R="$WORK/root-$1-r" I="$WORK/root-$1-i" D="$WORK/root-$1-dry"
  mkdir "$R" "$I" "$D"
  echo "--- ロケール $loc"
  export LC_ALL="$loc"

  # --- 使い方の誤り
  expect "install: --role なし" 2 "--role" "$HERE/install.sh" --destroot "$R" --source "$WORK/src-responder"
  expect "install: --destroot に --source なし" 2 "--source" "$HERE/install.sh" --role responder --destroot "$R"
  expect "install: root でない (実際の導入先)" 2 "root で実行する" "$HERE/install.sh" --role responder --source "$WORK/src-responder"
  expect "install: role の食い違い" 2 "食い違う" "$HERE/install.sh" --role initiator --destroot "$R" --source "$WORK/src-responder"
  expect "install: 複製元が無い" 2 "無い" "$HERE/install.sh" --role responder --destroot "$R" --source "$WORK/none"
  ln -s "$WORK/src-responder" "$WORK/src-link-$loc"
  expect "install: 複製元が symlink" 2 "symlink" "$HERE/install.sh" --role responder --destroot "$R" --source "$WORK/src-link-$loc"
  if [ -z "$(ls -A "$R")" ]; then ok "install: 止まった場合は何も作らない"; else ng "install: 止まったのに何か作った" "$(ls -AR "$R")"; fi

  # --- dry-run: 何も作らない
  expect "install: --dry-run (responder)" 0 "dry-run: 何も変えていない" "$HERE/install.sh" --role responder --dry-run --destroot "$D" --source "$WORK/src-responder"
  if [ -z "$(ls -A "$D")" ]; then ok "install: --dry-run は何も作らない"; else ng "install: --dry-run が何か作った" "$(ls -AR "$D")"; fi
  expect "uninstall: --dry-run" 0 "dry-run: 何も変えていない" "$HERE/uninstall.sh" --dry-run --purge --destroot "$D"

  # --- responder の導入
  printf 'ownvpn-init-ts v1 12345\n' > "$WORK/src-responder/init-ts.state"
  expect "install: responder" 0 "check=ok role=responder" "$HERE/install.sh" --role responder --destroot "$R" --source "$WORK/src-responder"
  local P="$R/usr/local/lovyanvpn" f bad=""
  [ "$(mode "$P/etc")" = 700 ] && [ "$(mode "$P/var")" = 700 ] && [ "$(mode "$P/bin")" = 755 ] || bad="$bad ディレクトリの権限"
  # 公開用の状態ファイルの置き場所: 導入先から pub までを他の利用者が通れて (755)、書けない。導入の時点では空
  [ "$(mode "$P")" = 755 ] && [ -d "$P/pub" ] && [ ! -L "$P/pub" ] && [ "$(mode "$P/pub")" = 755 ] && [ -z "$(ls -A "$P/pub")" ] || bad="$bad pub"
  for f in private.key public.key psk.key; do
    [ -f "$P/etc/$f" ] && [ ! -L "$P/etc/$f" ] && [ "$(mode "$P/etc/$f")" = 600 ] || bad="$bad etc/$f"
    cmp -s "$WORK/src-responder/$f" "$P/etc/$f" || bad="$bad etc/$f(中身)"
  done
  # 設定はプロファイル方式で置かれる: 複製元の config.json は config.json.migrated として残り、有効なプロファイルは default
  for f in config.json.migrated machine.json active profiles/default.json; do
    [ -f "$P/etc/$f" ] && [ ! -L "$P/etc/$f" ] && [ "$(mode "$P/etc/$f")" = 600 ] || bad="$bad etc/$f"
  done
  cmp -s "$WORK/src-responder/config.json" "$P/etc/config.json.migrated" || bad="$bad etc/config.json.migrated(中身)"
  [ ! -e "$P/etc/config.json" ] && [ "$(cat "$P/etc/active")" = default ] && [ "$(mode "$P/etc/profiles")" = 700 ] && [ "$(ls -A "$P/etc/profiles")" = default.json ] || bad="$bad プロファイルの配置"
  [ "$(jget psk "$P/etc/profiles/default.json")" = "$(cat "$WORK/src-responder/psk.key")" ] || bad="$bad プロファイルの事前共有鍵"
  [ "$(mode "$P/var/init-ts.state")" = 600 ] && cmp -s "$WORK/src-responder/init-ts.state" "$P/var/init-ts.state" || bad="$bad var/init-ts.state"
  [ ! -e "$P/etc/init-ts.state" ] || bad="$bad etc/に受理時刻"
  [ -x "$P/bin/lovyanvpn" ] && cmp -s "$BIN" "$P/bin/lovyanvpn" && [ -x "$P/bin/lovyanvpnctl" ] || bad="$bad bin"
  [ "$(mode "$R/Library/LaunchDaemons/com.lovyan03.lovyanvpn.plist")" = 644 ] || bad="$bad plist"
  if [ -z "$bad" ]; then ok "install: responder の配置・権限・中身 (プロファイル方式)"; else ng "install: responder の配置が違う:$bad" "$(ls -lR "$R")"; fi
  printf '%s' "$OUT" | /usr/bin/grep -qF "profile=default" && printf '%s' "$OUT" | /usr/bin/grep -qF "プロファイル方式へ移した" \
    && ok "install: 出力に、移行と有効なプロファイルがある" || ng "install: 出力に移行の行が無い" "$OUT"
  # 移す前 (複製元) とあと (有効なプロファイル) で、読み込まれる設定が同じ
  same_conf "install: 新規導入で、複製元と同じ設定が読み込まれる" "$WORK/src-responder" "$P"
  expect "導入したものを vserve -check が通す" 0 "check=ok" "$P/bin/lovyanvpn" vserve -etc "$P/etc" -var "$P/var" -check
  expect "導入したものを vserve -check が通す (-pub つき)" 0 "pub=$P/pub" "$P/bin/lovyanvpn" vserve -etc "$P/etc" -var "$P/var" -pub "$P/pub" -check
  [ -z "$(ls -A "$P/pub")" ] && ok "-check は公開ディレクトリに何も書かない" || ng "-check が公開ディレクトリに書いた" "$(ls -la "$P/pub")"
  chmod 775 "$P/pub"
  expect "公開ディレクトリをグループが書けたら vserve -check が拒否する" 2 "書ける" "$P/bin/lovyanvpn" vserve -etc "$P/etc" -var "$P/var" -pub "$P/pub" -check
  chmod 755 "$P/pub"
  expect "公開ディレクトリが状態ディレクトリと同じなら vserve -check が拒否する" 2 "別にする" "$P/bin/lovyanvpn" vserve -etc "$P/etc" -var "$P/var" -pub "$P/var" -check
  pubstatus "$P" responder 127.0.0.1:0
  setconf "$P" responder "$WORK/src-responder"
  expect "install: 2 回目は何も変えずに止まる" 3 "既に導入済み" "$HERE/install.sh" --role responder --destroot "$R" --source "$WORK/src-responder"

  # --- 取り除き (設定と状態は残す) → 入れ直し (残した設定を使う)
  expect "uninstall: 設定を残す" 0 "残した" "$HERE/uninstall.sh" --destroot "$R"
  if [ ! -e "$P/bin" ] && [ ! -e "$R/Library/LaunchDaemons/com.lovyan03.lovyanvpn.plist" ] && [ -f "$P/etc/private.key" ] && [ -f "$P/var/init-ts.state" ] && [ -f "$P/pub/status.json" ]; then
    ok "uninstall: plist とバイナリだけ消え、設定と状態 (公開用の状態ファイルを含む) は残る"
    [ -f "$P/etc/profiles/default.json.bak" ] && [ -f "$P/etc/profiles/default.json" ] && [ "$(cat "$P/etc/active")" = default ] && [ -f "$P/etc/machine.json" ] \
      && ok "uninstall: プロファイル (profiles/)・active・書き換える前の内容 (.bak) も残る" || ng "uninstall: プロファイルか active が消えた" "$(ls -laR "$P/etc")"
  else
    ng "uninstall: 残り方が違う" "$(ls -lR "$R")"
  fi
  before="$(snap "$P/etc")"
  expect "install: 残した設定で入れ直す (複製元が無くてもよい)" 0 "プロファイル方式) をそのまま使う" "$HERE/install.sh" --role responder --destroot "$R" --source "$WORK/none"
  unchanged "install: 入れ直しで、設定ディレクトリ (鍵・プロファイル・active) は何も変わらない" "$before" "$P/etc"
  expect "uninstall: もう一度 (役割の違う --role での入れ直しの前)" 0 "残した" "$HERE/uninstall.sh" --destroot "$R"
  expect "install: プロファイル方式の設定では、--role の食い違いは注意だけ" 0 "役割は responder (--role initiator と違う)" "$HERE/install.sh" --role initiator --destroot "$R" --source "$WORK/none"
  unchanged "install: --role が違っても、設定ディレクトリは何も変わらない" "$before" "$P/etc"
  cmp -s "$WORK/src-responder/private.key" "$P/etc/private.key" && ok "install: 入れ直しで鍵が変わらない" || ng "install: 入れ直しで鍵が変わった"
  expect "install: 入れ直しても、書き換えた待ち受けはそのまま (bak があっても検査を通る)" 0 "listen=127.0.0.1:47811" "$P/bin/lovyanvpn" check -etc "$P/etc"
  expect "uninstall: --purge" 0 "消した" "$HERE/uninstall.sh" --purge --destroot "$R"
  if [ ! -e "$R/usr/local/lovyanvpn" ]; then ok "uninstall: --purge で全部消える"; else ng "uninstall: --purge で残った" "$(ls -lR "$R")"; fi
  expect "uninstall: もう無い状態でも 0" 0 "取り除いた" "$HERE/uninstall.sh" --purge --destroot "$R"
  [ -f "$WORK/src-responder/private.key" ] && ok "複製元は消えていない" || ng "複製元が消えた"

  # --- initiator の導入: --endpoint 指定で接続先が 2 つになる
  expect "install: initiator (--endpoint 指定)" 0 "check=ok role=initiator" "$HERE/install.sh" --role initiator --destroot "$I" --source "$WORK/src-initiator" --endpoint vpn.example.com:47800 --endpoint backup.example.com:47800
  P="$I/usr/local/lovyanvpn"
  expect "initiator の接続先 (主・従の順)" 0 "endpoints=vpn.example.com:47800,backup.example.com:47800" "$P/bin/lovyanvpn" check -etc "$P/etc"
  cmp -s "$WORK/src-initiator/private.key" "$P/etc/private.key" && cmp -s "$WORK/src-initiator/psk.key" "$P/etc/psk.key" && [ ! -e "$P/var/init-ts.state" ] \
    && ok "initiator: 鍵は複製元と同じ・受理時刻は持たない" || ng "initiator: 鍵か受理時刻が違う" "$(ls -lR "$I")"
  [ -z "$(ls "$P/etc" | /usr/bin/grep -v -E '^(config\.json\.migrated|machine\.json|active|profiles|private\.key|public\.key|psk\.key)$')" ] && [ "$(ls -A "$P/etc/profiles")" = default.json ] && ok "initiator: etc に余計なファイルが無い" || ng "initiator: etc に余計なファイル" "$(ls -l "$P/etc")"
  setconf "$P" initiator "$WORK/src-initiator"
  /usr/bin/grep -q 'vpn.example.com:47800' "$P/etc/profiles/default.json.bak" && ! /usr/bin/grep -q 'vpn.example.com' "$P/etc/profiles/default.json" \
    && ok "setconf: 前の接続先は bak にだけ残る" || ng "setconf: 前の接続先の残り方が違う" "$(ls -la "$P/etc/profiles")"
  pubstatus "$P" initiator "127.0.0.1:47901,localhost:47902"
  profctl "$P" "$1"
  expect "uninstall: initiator --purge" 0 "消した" "$HERE/uninstall.sh" --purge --destroot "$I"
  [ ! -e "$P/etc" ] && ok "uninstall: --purge でプロファイルと bak ごと消える" || ng "uninstall: --purge で etc が残った" "$(ls -la "$P/etc")"
  # --- initiator の導入 (--endpoint 省略時は複製元の接続先を引き継ぐ)
  expect "install: initiator (--endpoint 省略)" 0 "複製元の設定にある接続先をそのまま使う" "$HERE/install.sh" --role initiator --destroot "$I" --source "$WORK/src-initiator"
  expect "initiator の接続先 (複製元の値を引き継ぐ)" 0 "endpoints=192.0.2.7:47800" "$P/bin/lovyanvpn" check -etc "$P/etc"
  expect "uninstall: initiator (引き継ぎ確認後) --purge" 0 "消した" "$HERE/uninstall.sh" --purge --destroot "$I"
  # --- initiator の導入: 複製元の接続先が空で --endpoint 省略 → 何も書かずに止まる
  local ESRC="$WORK/src-initiator-noep-$1" EROOT="$WORK/root-$1-noep"
  mkdir -p "$EROOT"
  "$BIN" keygen -dir "$ESRC" -role initiator >/dev/null || exit 2
  cp "$WORK/src-responder/psk.key" "$ESRC/psk.key"
  "$BIN" setpeer -dir "$ESRC" -pub "$("$BIN" pubkey -dir "$WORK/src-responder")" >/dev/null || exit 2
  before="$(snap "$EROOT")"
  expect "install: initiator 接続先空で --endpoint 省略 (--dry-run) → 止まる" 2 "接続先が設定されていない" "$HERE/install.sh" --role initiator --dry-run --destroot "$EROOT" --source "$ESRC"
  expect "install: initiator 接続先空で --endpoint 省略 → 止まる" 2 "接続先が設定されていない" "$HERE/install.sh" --role initiator --destroot "$EROOT" --source "$ESRC"
  unchanged "install: 接続先空で止まったときは何も書かない" "$before" "$EROOT"
  rm -rf "$ESRC" "$EROOT"

  # --- 導入先が不正: 何も書かずに止まる (install)・何も消さずに止まる (uninstall)
  # 導入先の一部が symlink で、その先は条件を満たす別のディレクトリ (検査が無ければ、そこへ鍵を複製してしまう配置)
  local X="$WORK/root-$1-x" O="$WORK/outside-$1" what before
  for what in etc var pub prefix; do
    mkdir -p "$X/usr/local" "$X/Library/LaunchDaemons" "$O"; chmod 700 "$O"
    case "$what" in
      prefix) mkdir "$O/bin" "$O/etc" "$O/var"; chmod 700 "$O/etc" "$O/var"; ln -s "$O" "$X/usr/local/lovyanvpn" ;;
      *)      mkdir "$X/usr/local/lovyanvpn"; ln -s "$O" "$X/usr/local/lovyanvpn/$what" ;;
    esac
    before="$(snap "$X")$(snap "$O")"
    expect "install: ${what} が symlink → 止まる" 2 "検査を通らない" "$HERE/install.sh" --role responder --destroot "$X" --source "$WORK/src-responder"
    unchanged "install: ${what} が symlink → 何も書いていない (symlink の先にも plist にも)" "$before" "$X" "$O"
    expect "uninstall: ${what} が symlink → 止まる" 2 "検査を通らない" "$HERE/uninstall.sh" --purge --destroot "$X"
    unchanged "uninstall: ${what} が symlink → 何も消していない" "$before" "$X" "$O"
    rm -rf "$X" "$O"
  done
  # 途中の要素に、書き込みを許す ACL が付いている (mode は 755 のまま)
  mkdir -p "$X/usr/local"
  chmod +a "everyone allow add_file,add_subdirectory,delete_child" "$X/usr/local"
  before="$(snap "$X")"
  expect "install: 途中の要素に書き込みを許す ACL → 止まる" 2 "ACL" "$HERE/install.sh" --role responder --destroot "$X" --source "$WORK/src-responder"
  unchanged "install: 途中の要素に ACL → 何も書いていない" "$before" "$X"
  chmod -N "$X/usr/local"
  # etc に、config.json でも active でもないものだけがある (この導入が置いたものではない)
  mkdir -p "$X/usr/local/lovyanvpn/etc"; chmod 700 "$X/usr/local/lovyanvpn/etc"
  (umask 077; echo stray > "$X/usr/local/lovyanvpn/etc/private.key")
  before="$(snap "$X")"
  expect "install: etc に半端な中身 → 止まる" 2 "config.json も active も無いのに" "$HERE/install.sh" --role responder --destroot "$X" --source "$WORK/src-responder"
  unchanged "install: etc に半端な中身 → 何も変えていない" "$before" "$X"
  rm -rf "$X"; mkdir "$X"

  # --- 途中で失敗 → 原因を直して、もう一度実行
  local S="$WORK/src-broken-$1" PX="$X/usr/local/lovyanvpn" PL="$X/Library/LaunchDaemons/com.lovyan03.lovyanvpn.plist"
  cp -R "$WORK/src-responder" "$S"; chmod 000 "$S/psk.key"   # 複製の途中 (4 つ目) で読めない
  expect "install: 設定の複製の途中で失敗" 1 "plist は置いていない" "$HERE/install.sh" --role responder --destroot "$X" --source "$S"
  if [ ! -e "$PL" ] && [ ! -e "$PX/etc" ] && [ -d "$PX/etc.staging" ] && [ -x "$PX/bin/lovyanvpn" ]; then
    ok "install: 途中で失敗 → plist なし・etc なし (半端な設定は etc.staging の中)"
  else
    ng "install: 途中で失敗したあとの残り方が違う" "$(ls -lR "$X")"
  fi
  chmod 600 "$S/psk.key"
  expect "install: 原因を直して再実行 → 続きから入れ直す" 0 "続きから入れ直す" "$HERE/install.sh" --role responder --destroot "$X" --source "$S"
  if [ -f "$PL" ] && [ ! -e "$PX/etc.staging" ] && cmp -s "$S/psk.key" "$PX/etc/psk.key" && [ "$(mode "$PX/etc/psk.key")" = 600 ]; then
    ok "install: 再実行で導入が完了 (plist あり・etc.staging なし・鍵は複製元と同じ)"
  else
    ng "install: 再実行のあとの配置が違う" "$(ls -lR "$X")"
  fi
  expect "再実行で導入したものを vserve -check が通す" 0 "check=ok" "$PX/bin/lovyanvpn" vserve -etc "$PX/etc" -var "$PX/var" -check
  expect "uninstall: 再実行で導入したものを --purge" 0 "消した" "$HERE/uninstall.sh" --purge --destroot "$X"

  # --- 設定の検査で失敗 (鍵が壊れている) → plist を置かない。もう一度実行しても、直るまで置かない。
  # 鍵が壊れた設定は、プロファイル方式へ移す前の読み込みで止まり、etc/ にもならない (etc.staging の中に残る)
  printf 'broken\n' > "$S/private.key"
  expect "install: 設定の検査で失敗" 1 "plist は置いていないので、再起動しても始まらない" "$HERE/install.sh" --role responder --destroot "$X" --source "$S"
  [ ! -e "$PL" ] && [ ! -e "$PX/etc" ] && [ -f "$PX/etc.staging/config.json" ] && [ ! -e "$PX/etc.staging/active" ] && [ ! -e "$PX/etc.staging/profiles" ] \
    && ok "install: 検査で失敗 → plist なし・etc なし (移行前の形のまま etc.staging に残る)" || ng "install: 検査で失敗したあとの残り方が違う" "$(ls -lR "$X")"
  expect "install: 直さずに再実行 → 同じ理由で失敗 (導入済みと見なさない)" 1 "plist は置いていない" "$HERE/install.sh" --role responder --destroot "$X" --source "$S"
  [ ! -e "$PL" ] && ok "install: 再実行でも plist なし" || ng "install: 失敗したのに plist がある"
  expect "uninstall: 途中の導入を --purge" 0 "消した" "$HERE/uninstall.sh" --purge --destroot "$X"
  [ ! -e "$X/usr/local/lovyanvpn" ] && ok "uninstall: 途中の導入が全部消える" || ng "uninstall: 途中の導入が残った" "$(ls -lR "$X")"
  chmod -R u+rw "$S"; rm -rf "$S"

  # --- 親から継承する ACL があっても、導入したものには ACL が残らない
  mkdir -p "$X/usr/local"
  chmod +a "everyone deny delete,file_inherit,directory_inherit" "$X/usr/local"   # 取り上げるだけの項目 (検査は通る)
  expect "install: 親に継承する ACL (deny) がある" 0 "check=ok role=responder" "$HERE/install.sh" --role responder --destroot "$X" --source "$WORK/src-responder"
  local acl; acl="$(/bin/ls -leR "$PX" "$PL" | /usr/bin/grep -E '^ [0-9]+: ')"
  [ -z "$acl" ] && ok "install: 導入したものに ACL が残っていない" || ng "install: 導入したものに ACL が残った" "$(/bin/ls -leR "$PX" "$PL")"
  [ "$(mode "$PX/var/launchd.log")" = 600 ] && ok "install: launchd.log を 600 で作ってある" || ng "install: launchd.log が無い、または 600 でない" "$(ls -l "$PX/var")"
  # 導入のあとで鍵に読み取りを許す ACL が付いたら、serve は始めない
  chmod +a "everyone allow read" "$PX/etc/private.key"
  expect "鍵に ACL が付いたら vserve -check が拒否する" 2 "ACL" "$PX/bin/lovyanvpn" vserve -etc "$PX/etc" -var "$PX/var" -check
  chmod -N "$PX/etc/private.key"
  expect "uninstall: --purge (ACL の試験のあと)" 0 "消した" "$HERE/uninstall.sh" --purge --destroot "$X"
  chmod -N "$X/usr/local"
  expect "uninstall: 検査用のバイナリが無い → 止まる" 2 "検査に使うバイナリ" "$HERE/uninstall.sh" --destroot "$X" --binary "$WORK/none"
  rm -rf "$X"

  # --- 更新: 移行前の形 (stage1-14 以前の導入。etc に config.json と鍵、書き換える前の config.json.bak) → プロファイル方式へ
  local L="$WORK/legacy-$1"
  mkdir -p "$PX/etc" "$PX/var" "$L"; chmod 700 "$PX/etc" "$PX/var" "$L"
  for f in config.json private.key public.key psk.key; do /usr/bin/install -m 600 "$WORK/src-responder/$f" "$PX/etc/$f"; done
  # 実機と同じく、feth の名前と待ち受け・時間を既定と違う値にしておく (移したあとも同じ値で読まれること)
  /usr/bin/sed -i '' -e 's/"host_if": "feth1100"/"host_if": "feth11100"/' -e 's/"carrier_if": "feth1200"/"carrier_if": "feth11200"/' \
    -e 's/"listen": ":47800"/"listen": ":47855"/' -e 's/"rekey_sec": 120/"rekey_sec": 77/' -e 's/"mtu": 1400/"mtu": 1380/' "$PX/etc/config.json"
  chmod 600 "$PX/etc/config.json"; /usr/bin/install -m 600 "$PX/etc/config.json" "$PX/etc/config.json.bak"
  for f in config.json private.key public.key psk.key; do /usr/bin/install -m 600 "$PX/etc/$f" "$L/$f"; done   # 移す前の写し (比較用)
  # 鍵が壊れていれば、移さない (移行前の形のまま。何も変えていない)
  cp "$PX/etc/private.key" "$WORK/key.keep"; printf 'broken\n' > "$PX/etc/private.key"
  before="$(snap "$PX/etc")"
  expect "install (更新): 移行前の設定が検査を通らない → 止まる" 1 "プロファイル方式へ移せない" "$HERE/install.sh" --role responder --destroot "$X" --source "$WORK/none"
  unchanged "install (更新): 移せない場合、設定ディレクトリは移行前の形のまま" "$before" "$PX/etc"
  [ ! -e "$PL" ] && ok "install (更新): 移せない場合、plist を置かない" || ng "install (更新): 移せないのに plist がある"
  expect "移行前の形の設定を vserve -check は通さない (理由つき)" 2 "移行前の形" "$PX/bin/lovyanvpn" vserve -etc "$PX/etc" -var "$PX/var" -check
  /usr/bin/install -m 600 "$WORK/key.keep" "$PX/etc/private.key"; rm -f "$WORK/key.keep"
  expect "install (更新): --role が移行前の設定と食い違う → 止まる" 2 "食い違う" "$HERE/install.sh" --role initiator --destroot "$X" --source "$WORK/none"
  expect "install (更新): 移行前の形 → プロファイル方式へ移す" 0 "プロファイル方式へ移した" "$HERE/install.sh" --role responder --destroot "$X" --source "$WORK/none"
  bad=""
  cmp -s "$L/config.json" "$PX/etc/config.json.migrated" && [ ! -e "$PX/etc/config.json" ] || bad="$bad config.json.migrated"
  for f in private.key public.key psk.key; do cmp -s "$L/$f" "$PX/etc/$f" || bad="$bad $f"; done
  cmp -s "$L/config.json" "$PX/etc/config.json.bak" || bad="$bad config.json.bak"   # 以前の書き換えの bak は、触れずに残る
  [ "$(cat "$PX/etc/active")" = default ] && [ "$(mode "$PX/etc/profiles")" = 700 ] && [ "$(mode "$PX/etc/profiles/default.json")" = 600 ] \
    && [ "$(mode "$PX/etc/active")" = 600 ] && [ "$(mode "$PX/etc/machine.json")" = 600 ] || bad="$bad 配置"
  [ "$(jget host_if "$PX/etc/machine.json")" = feth11100 ] && [ "$(jget carrier_if "$PX/etc/machine.json")" = feth11200 ] || bad="$bad machine.json"
  [ "$(jget psk "$PX/etc/profiles/default.json")" = "$(cat "$L/psk.key")" ] || bad="$bad 事前共有鍵"
  [ -z "$bad" ] && ok "install (更新): 鍵はそのまま・config.json は config.json.migrated に・プロファイルと active と machine.json ができる" \
    || ng "install (更新): 移したあとの配置が違う:$bad" "$(ls -laR "$PX/etc")"
  same_conf "install (更新): 移す前とあとで、読み込まれる設定が同じ" "$L" "$PX"
  expect "install (更新): 移したあとの設定を vserve -check が通す" 0 "check=ok role=responder profile=default" "$PX/bin/lovyanvpn" vserve -etc "$PX/etc" -var "$PX/var" -check
  # 移行の続き: active を置いたあと・名前の変更の前に止まった形 (config.json と active の両方がある) を作る
  expect "uninstall (更新のあと)" 0 "残した" "$HERE/uninstall.sh" --destroot "$X"
  mv "$PX/etc/config.json.migrated" "$PX/etc/config.json"
  expect "install (更新): 移行が途中で止まった形 → 続きを行う" 0 "前回の移行の続きを行った" "$HERE/install.sh" --role responder --destroot "$X" --source "$WORK/none"
  [ ! -e "$PX/etc/config.json" ] && cmp -s "$L/config.json" "$PX/etc/config.json.migrated" && ok "install (更新): 続きのあと、config.json は config.json.migrated に" || ng "install (更新): 続きのあとの配置が違う" "$(ls -la "$PX/etc")"
  # 両方があって中身が食い違う (config.json を別の内容に戻した) → 移さずに止まる
  expect "uninstall (続きのあと)" 0 "残した" "$HERE/uninstall.sh" --destroot "$X"
  /usr/bin/sed 's/"listen": ":47855"/"listen": ":47856"/' "$PX/etc/config.json.migrated" > "$PX/etc/config.json"; chmod 600 "$PX/etc/config.json"; rm -f "$PX/etc/config.json.migrated"
  before="$(snap "$PX/etc")"
  expect "install (更新): config.json と active が食い違う → 止まる" 1 "同じ設定でない" "$HERE/install.sh" --role responder --destroot "$X" --source "$WORK/none"
  unchanged "install (更新): 食い違う場合は何も変えていない" "$before" "$PX/etc"
  expect "uninstall: 更新の試験のあと --purge" 0 "消した" "$HERE/uninstall.sh" --purge --destroot "$X"
  rm -rf "$X" "$L"

  # --- lovyanvpnctl
  expect "lovyanvpnctl: launchd の状態の読み取り (動いている)" 0 "running:143" "$HERE/lovyanvpnctl" service-state <<'PRINT'
system/com.lovyan03.lovyanvpn = {
	active count = 1
	path = /Library/LaunchDaemons/com.lovyan03.lovyanvpn.plist
	type = LaunchDaemon
	state = running

	program = /usr/local/lovyanvpn/bin/lovyanvpn
	endpoints = {
		state = not this one
		pid = 999
	}
	runs = 1
	pid = 143
	immediate reason = speculative
}
PRINT
  expect "lovyanvpnctl: launchd の状態の読み取り (再起動待ち)" 0 "notrunning" "$HERE/lovyanvpnctl" service-state <<'PRINT'
system/com.lovyan03.lovyanvpn = {
	state = spawn scheduled
	runs = 7
	last exit code = 2
}
PRINT
  expect "lovyanvpnctl: launchd の状態の読み取り (出力なし)" 0 "notrunning" "$HERE/lovyanvpnctl" service-state </dev/null
  expect "lovyanvpnctl: 引数なし" 2 "使い方" "$HERE/lovyanvpnctl"
  expect "lovyanvpnctl: start は root が要る" 2 "root で実行する" "$HERE/lovyanvpnctl" start
  expect "lovyanvpnctl: --dry-run start" 0 "launchctl bootstrap system /Library/LaunchDaemons/com.lovyan03.lovyanvpn.plist" "$HERE/lovyanvpnctl" --dry-run start
  expect "lovyanvpnctl: --dry-run stop (無効にしてから外す)" 0 "launchctl bootout system/com.lovyan03.lovyanvpn" "$HERE/lovyanvpnctl" --dry-run stop
  printf '%s' "$OUT" | /usr/bin/grep -q "launchctl disable system/com.lovyan03.lovyanvpn" && ok "lovyanvpnctl: stop は disable も行う" || ng "lovyanvpnctl: stop に disable が無い" "$OUT"
  expect "lovyanvpnctl: --dry-run restart" 0 "kickstart -k" "$HERE/lovyanvpnctl" --dry-run restart
  # 設定コマンド: 値を 1 つの引数のままバイナリへ渡す (-- のあと)。値が無い・多いときは使い方の誤り。root が要る
  expect "lovyanvpnctl: --dry-run set-endpoints" 0 "/usr/local/lovyanvpn/bin/lovyanvpn set-endpoints -etc /usr/local/lovyanvpn/etc -- a.example:47800,192.0.2.7:47800" \
    "$HERE/lovyanvpnctl" --dry-run set-endpoints a.example:47800,192.0.2.7:47800
  expect "lovyanvpnctl: --dry-run set-listen" 0 "/usr/local/lovyanvpn/bin/lovyanvpn set-listen -etc /usr/local/lovyanvpn/etc -- 47800" "$HERE/lovyanvpnctl" --dry-run set-listen 47800
  expect "lovyanvpnctl: --dry-run set-mtu" 0 "/usr/local/lovyanvpn/bin/lovyanvpn set-mtu -etc /usr/local/lovyanvpn/etc -- 1200" "$HERE/lovyanvpnctl" --dry-run set-mtu 1200
  expect "lovyanvpnctl: set-endpoints は root が要る" 2 "root で実行する" "$HERE/lovyanvpnctl" set-endpoints a.example:47800
  expect "lovyanvpnctl: set-listen は root が要る" 2 "root で実行する" "$HERE/lovyanvpnctl" set-listen 47800
  expect "lovyanvpnctl: set-mtu は root が要る" 2 "root で実行する" "$HERE/lovyanvpnctl" set-mtu 1200
  expect "lovyanvpnctl: set-endpoints に値が無い" 2 "使い方" "$HERE/lovyanvpnctl" set-endpoints
  expect "lovyanvpnctl: set-mtu に値が無い" 2 "使い方" "$HERE/lovyanvpnctl" --dry-run set-mtu
  expect "lovyanvpnctl: set-endpoints に余分な引数" 2 "使い方" "$HERE/lovyanvpnctl" --dry-run set-endpoints a.example:47800 b.example:47800
  expect "lovyanvpnctl: set-listen に余分な引数" 2 "使い方" "$HERE/lovyanvpnctl" --dry-run set-listen 47800 47801
  expect "lovyanvpnctl: set-mtu に余分な引数" 2 "使い方" "$HERE/lovyanvpnctl" --dry-run set-mtu 1200 1400
  # プロファイルのコマンド: 名前を 1 つの引数のままバイナリへ渡す。変えるものは root が要る。profiles は、root でなければ読めないと伝える
  expect "lovyanvpnctl: --dry-run switch (切り替えてから起動し直す)" 0 "/usr/local/lovyanvpn/bin/lovyanvpn switch -etc /usr/local/lovyanvpn/etc -- office" "$HERE/lovyanvpnctl" --dry-run switch office
  printf '%s' "$OUT" | /usr/bin/grep -qF "/bin/launchctl kickstart -k system/com.lovyan03.lovyanvpn" && ok "lovyanvpnctl: switch は、切り替えに続けて起動し直す" || ng "lovyanvpnctl: switch に再起動が無い" "$OUT"
  expect "lovyanvpnctl: --dry-run add-profile" 0 "/usr/local/lovyanvpn/bin/lovyanvpn add-profile -etc /usr/local/lovyanvpn/etc -- office" "$HERE/lovyanvpnctl" --dry-run add-profile office
  expect "lovyanvpnctl: --dry-run remove-profile" 0 "/usr/local/lovyanvpn/bin/lovyanvpn remove-profile -etc /usr/local/lovyanvpn/etc -- office" "$HERE/lovyanvpnctl" --dry-run remove-profile office
  expect "lovyanvpnctl: --dry-run rename-profile" 0 "/usr/local/lovyanvpn/bin/lovyanvpn rename-profile -etc /usr/local/lovyanvpn/etc -- office work" "$HERE/lovyanvpnctl" --dry-run rename-profile office work
  for f in "switch office" "add-profile office" "remove-profile office" "rename-profile office work"; do
    expect "lovyanvpnctl: ${f%% *} は root が要る" 2 "root で実行する" "$HERE/lovyanvpnctl" $f </dev/null
  done
  expect "lovyanvpnctl: profiles は、root でなければ読めないと伝える" 4 "root でないので読めない" "$HERE/lovyanvpnctl" profiles
  expect "lovyanvpnctl: switch に名前が無い" 2 "使い方" "$HERE/lovyanvpnctl" --dry-run switch
  expect "lovyanvpnctl: switch に余分な引数" 2 "使い方" "$HERE/lovyanvpnctl" --dry-run switch a b
  expect "lovyanvpnctl: rename-profile に名前が 1 つ" 2 "使い方" "$HERE/lovyanvpnctl" --dry-run rename-profile a
  expect "lovyanvpnctl: profiles に余分な引数" 2 "使い方" "$HERE/lovyanvpnctl" profiles x
  rmdir "$R" "$I" "$D" 2>/dev/null
}

for loc in C ja_JP.UTF-8; do suite "$loc"; done
unset LC_ALL

# plist: 形式と、指す先
/usr/bin/plutil -lint "$HERE/com.lovyan03.lovyanvpn.plist" >/dev/null && ok "plist: 形式" || ng "plist: 形式が正しくない"
args="$(/usr/bin/plutil -extract ProgramArguments json -o - "$HERE/com.lovyan03.lovyanvpn.plist")"
[ "$args" = '["\/usr\/local\/lovyanvpn\/bin\/lovyanvpn","serve","-etc","\/usr\/local\/lovyanvpn\/etc","-var","\/usr\/local\/lovyanvpn\/var","-pub","\/usr\/local\/lovyanvpn\/pub"]' ] \
  && ok "plist: serve を、etc・var・pub を分けて指す" || ng "plist: ProgramArguments が違う" "$args"
for k in RunAtLoad KeepAlive; do
  [ "$(/usr/bin/plutil -extract $k raw -o - "$HERE/com.lovyan03.lovyanvpn.plist")" = true ] && ok "plist: $k" || ng "plist: $k が true でない"
done
/usr/bin/grep -q UserName "$HERE/com.lovyan03.lovyanvpn.plist" && ng "plist: UserName がある (root で動かす)" || ok "plist: root で動く (UserName なし)"

# どの出力にも、試験用の秘密鍵・事前共有鍵の値が現れない
leak=""
for f in "$WORK/src-responder/private.key" "$WORK/src-responder/psk.key" "$WORK/src-initiator/private.key"; do
  printf '%s' "$ALL" | /usr/bin/grep -qF -- "$(cat "$f")" && leak="$leak $(basename "$f")"
done
[ -z "$leak" ] && ok "出力に鍵の値が現れない" || ng "出力に鍵の値が現れた:$leak"

echo
echo "結果: ok=$OK FAIL=$NG"
[ "$NG" = 0 ]
