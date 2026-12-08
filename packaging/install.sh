#!/bin/bash
# lovyanvpn の常駐サービスを導入する。root で実行する (sudo)。
#
#   sudo packaging/install.sh --role responder     (待ち受ける側)
#   sudo packaging/install.sh --role initiator     (接続を始める側)
#   packaging/install.sh --role responder --dry-run   (何もせず、行う処理だけを表示する。root 不要)
#
# 行うこと (上から順):
#   0. 導入先の検査 (何も変えない): / から /usr/local/lovyanvpn と /Library/LaunchDaemons までの在る要素、既にある
#      bin・etc・var・pub とその中身・plist が、symlink でなく、root だけが変えられるもので、権限を与える ACL も付いて
#      いないことを確かめる。1 つでも外れていれば、何も作らず・変えず・消さずに終了コード 2 で止まる
#   1. /usr/local/lovyanvpn/{bin,etc,var,pub} を作る (root 所有。etc と var は 700、pub は 755。ACL は取り除く)。
#      pub は、serve が状態の抜粋を誰でも読める形 (644) で置く場所 (利用者のセッションのアプリ用)
#   2. バイナリ (bin/lovyanvpn) を /usr/local/lovyanvpn/bin/lovyanvpn として、lovyanvpnctl を bin/lovyanvpnctl として置く
#      (置いたものが複製元とハッシュで一致することを確かめる)
#   3. 既存の設定ディレクトリ (既定は sudo を呼んだ利用者の ~/.lovyanvpn) から、設定と鍵を複製する
#      (root 所有・600。複製の前後でハッシュが一致することを確かめる。鍵の値もハッシュも表示しない)。
#      複製は etc.staging/ で行い、そろえて (4b の移行まで済ませて) から etc/ へ名前を変える (etc/ に半端な設定を残さない)
#   4. initiator のときは、--endpoint が指定されていれば接続先を上書きする (未指定なら複製元の接続先を引き継ぐ)
#   4b. 設定をプロファイル方式へ移す: config.json の値を etc/machine.json (feth の名前) と etc/profiles/default.json
#      (それ以外。事前共有鍵の値を含む) へそのまま写し、etc/active を default にして、config.json は
#      config.json.migrated として残す。移す前とあとで serve と同じ読み込みが通り、同じ設定であることを確かめる。
#      確かめに通らなければ、移行前の形に戻して止まる (バイナリの migrate-profiles が行う)
#   5. responder のときは、受理時刻のファイル (init-ts.state) があれば var/ へ複製する
#   6. serve と同じ検査 (場所の所有・権限・ACL、設定と鍵の読み込み) を通す
#   7. 検査が通ったら、最後に /Library/LaunchDaemons/com.lovyan03.lovyanvpn.plist を置く
# サービスの起動はしない (導入後に lovyanvpnctl start)。ただし plist を置いたあとは、再起動すると自動で起動する。
# plist を最後に置くのは、途中で失敗した導入が、再起動で自動的に起動する対象にならないようにするため。
# 途中で失敗したら (終了コード 1)、原因を直してもう一度実行すれば続きから入れ直す (plist が無ければ導入済みと見なさない)。
# 元の設定ディレクトリには手を付けない (消さない・書き換えない)。
#
# 既に導入済み (plist がある) なら、何も変えずに終了コード 3 で止まる。
# etc/ に設定が既にある (uninstall.sh を --purge なしで実行したあと等) なら、その設定をそのまま使う (上書きしない)。
#   - 既にプロファイル方式 (etc/active がある) なら、プロファイルも active もそのまま (--role は使わない。有効な
#     プロファイルの役割と食い違えば、注意として表示するだけ: 役割はプロファイルごとに持つので、切り替えで変わりうる)
#   - 移行前の形 (etc/config.json だけがある = stage1-14 以前の導入の更新) なら、上の 4b の移行だけを行う
#
# オプション:
#   --role responder|initiator   必須。複製元 (または、etc に残っている移行前) の設定の role と食い違えば止まる
#   --source DIR                 複製元の設定ディレクトリ
#   --binary FILE                置くバイナリ (既定は このスクリプトの ../bin/lovyanvpn)
#   --endpoint 名前:ポート       initiator の接続先 (複数指定可。指定すると複製元の接続先を置き換える)
#   --dry-run                    何も変えず、行う処理を表示する
#   --destroot DIR               試験用: / の代わりに DIR の下へ導入する (root 不要。管理者 = 実行した利用者として
#                                検査し、所有者の変更をしない)。--source の指定が要る
#
# 終了コード: 0 = 導入した (または --dry-run で最後まで確かめた) / 2 = 使い方の誤り・前提を満たさない・導入先が
#             検査を通らない (何も変えていない) / 3 = 既に導入済み (何も変えていない) /
#             1 = 途中で失敗した (plist は置いていない。メッセージに理由を出す)
# 書き方の決まり: 変数の直後に日本語や全角記号を続けるときは ${名前} と書く。

set -u

HERE="$(cd "$(dirname "$0")" && pwd)"
LABEL=com.lovyan03.lovyanvpn
CONFIG_FILES="config.json private.key public.key psk.key"
STATE_FILE=init-ts.state
STATE_MAX=39   # 受理時刻のファイルの最大の長さ (internal/initts の maxLen)

ROLE="" SOURCE="" BINARY="$HERE/../bin/lovyanvpn" DRY=0 DESTROOT=""
ENDPOINTS=()

say()  { printf '%s\n' "$*"; }
fail() { printf 'install: %s\n' "$*" >&2; exit "${RC:-1}"; }
usage() { RC=2 fail "$1 (使い方はこのファイルの冒頭を参照)"; }

while [ $# -gt 0 ]; do
  case "$1" in
    --role)     [ $# -ge 2 ] || usage "--role に値が要る"; ROLE="$2"; shift 2 ;;
    --source)   [ $# -ge 2 ] || usage "--source に値が要る"; SOURCE="$2"; shift 2 ;;
    --binary)   [ $# -ge 2 ] || usage "--binary に値が要る"; BINARY="$2"; shift 2 ;;
    --endpoint) [ $# -ge 2 ] || usage "--endpoint に値が要る"; ENDPOINTS+=("$2"); shift 2 ;;
    --destroot) [ $# -ge 2 ] || usage "--destroot に値が要る"; DESTROOT="$2"; shift 2 ;;
    --dry-run)  DRY=1; shift ;;
    *) usage "知らない引数: $1" ;;
  esac
done
case "$ROLE" in responder|initiator) ;; *) usage "--role responder か --role initiator を指定する" ;; esac
if [ -n "$DESTROOT" ]; then
  case "$DESTROOT" in /*) ;; *) usage "--destroot は絶対パスで指定する" ;; esac
  [ -d "$DESTROOT" ] || usage "--destroot ${DESTROOT} が無い"
  [ -n "$SOURCE" ] || usage "--destroot には --source の指定が要る (実際の設定ディレクトリを既定で使わない)"
fi

PREFIX="${DESTROOT}/usr/local/lovyanvpn"
BIN_DIR="$PREFIX/bin" ETC="$PREFIX/etc" VAR="$PREFIX/var"
PUB="$PREFIX/pub"             # 公開用の状態ファイルの置き場所 (755。中のファイルは serve が 644 で書く)
DAEMON_DIR="${DESTROOT}/Library/LaunchDaemons"
PLIST="$DAEMON_DIR/$LABEL.plist"
TOOL="$BIN_DIR/lovyanvpn"
STAGE="$PREFIX/etc.staging"   # 設定と鍵をそろえる間の置き場所 (そろったら etc へ名前を変える)
SERVE=serve
OWN="-o root -g wheel"
ADMIN_UID=0
if [ -n "$DESTROOT" ]; then SERVE=vserve; OWN=""; ADMIN_UID="$(id -u)"; fi   # 試験用: 管理者 = 実行した利用者

# run は、状態を変えるコマンドを実行する (--dry-run では表示だけ)。失敗したら止まる。
run() {
  if [ "$DRY" = 1 ]; then say "  [dry-run] $*"; return 0; fi
  "$@" || { RC=1 fail "失敗: $* (導入は途中。plist は置いていないので、再起動しても始まらない。原因を直して、もう一度実行する)"; }
}
# put は、ファイルを 1 つ置く (put 権限 複製元 複製先): 複製し、ACL を取り除き、複製元と中身が同じことを確かめる。
put() {
  run /usr/bin/install $OWN -m "$1" "$2" "$3"
  run /bin/chmod -N "$3"
  [ "$DRY" = 1 ] || same "$2" "$3" || { RC=1 fail "$3 の中身が複製元 $2 と一致しない (導入は途中。plist は置いていない)"; }
}
# same は 2 つのファイルの中身が同じかどうか (ハッシュで比べる。値もハッシュも表示しない)。
same() { [ "$(shasum -a 256 < "$1" | cut -d' ' -f1)" = "$(shasum -a 256 < "$2" | cut -d' ' -f1)" ]; }

# ---------------------------------------------------------------- 前提の確認 (何も変えない)

[ "$(uname -s)" = Darwin ] || { RC=2 fail "macOS 専用"; }
if [ "$DRY" = 0 ] && [ -z "$DESTROOT" ] && [ "$(id -u)" != 0 ]; then
  RC=2 fail "root で実行する (sudo packaging/install.sh --role ${ROLE})。処理の内容だけ見るなら --dry-run"
fi

if [ -z "$SOURCE" ]; then
  owner="${SUDO_USER:-$(id -un)}"
  home="$(/usr/bin/dscl . -read "/Users/$owner" NFSHomeDirectory 2>/dev/null | awk '{print $2}')"
  [ -n "$home" ] || { RC=2 fail "利用者 ${owner} のホームを調べられない。--source で設定ディレクトリを指定する"; }
  SOURCE="$home/.lovyanvpn"
fi

say "役割:       ${ROLE}"
say "複製元:     ${SOURCE}"
say "導入先:     ${PREFIX}"
say "plist:      ${PLIST}"

# バイナリ
[ -f "$BINARY" ] && [ ! -L "$BINARY" ] && [ -x "$BINARY" ] || { RC=2 fail "バイナリ ${BINARY} が無い (先に scripts/build.sh)"; }
BIN_VERSION="$("$BINARY" version 2>/dev/null)" || { RC=2 fail "バイナリ ${BINARY} が version に答えない"; }
BIN_SHA="$(shasum -a 256 "$BINARY" | cut -d' ' -f1)"
say "バイナリ:   ${BIN_VERSION} sha256=${BIN_SHA}"
"$BINARY" serve 2>&1 | /usr/bin/grep -qE 'usage: lovyanvpn(-stage1)? serve' || { RC=2 fail "バイナリ ${BINARY} に serve が無い"; }
"$BINARY" pathcheck 2>&1 | /usr/bin/grep -qE 'usage: lovyanvpn(-stage1)? pathcheck' || { RC=2 fail "バイナリ ${BINARY} に pathcheck が無い"; }
# plist は serve に -pub を渡す。-pub を知らないバイナリを置くと、serve は使い方の誤りで終わり続けて始まらない
"$BINARY" serve 2>&1 | /usr/bin/grep -q -- '-pub DIR' || { RC=2 fail "バイナリ ${BINARY} の serve に -pub が無い"; }
# lovyanvpnctl の set-endpoints / set-listen は、バイナリの同名のサブコマンドを呼ぶ
"$BINARY" set-listen 2>&1 | /usr/bin/grep -qE 'usage: lovyanvpn(-stage1)? set-listen' || { RC=2 fail "バイナリ ${BINARY} に set-listen が無い"; }
# 設定はプロファイル方式で置く (移行はバイナリの migrate-profiles)。serve も、プロファイル方式の設定だけを読む
"$BINARY" migrate-profiles 2>&1 | /usr/bin/grep -qE 'usage: lovyanvpn(-stage1)? migrate-profiles' || { RC=2 fail "バイナリ ${BINARY} に migrate-profiles が無い"; }
for f in "$HERE/lovyanvpnctl" "$HERE/$LABEL.plist"; do
  [ -f "$f" ] || { RC=2 fail "$f が無い"; }
done
/usr/bin/plutil -lint "$HERE/$LABEL.plist" >/dev/null || { RC=2 fail "plist の形式が正しくない"; }

# 導入先の検査。最初の書き込み・所有者や権限の変更・削除より前に、導入先の経路の全ての要素を調べる。
# 既にある導入先が symlink だったり、途中の要素を他の利用者が (mode か ACL で) 書けたりすると、root の権限で
# その先へ鍵を複製することになる。1 つでも外れていれば、ここで何も変えずに止まる。
# 判定はバイナリの pathcheck (serve が起動のたびに行う検査と同じ関数) で行う。
if [ -z "$DESTROOT" ]; then
  for d in /usr/local "$DAEMON_DIR"; do
    [ -d "$d" ] && [ ! -L "$d" ] || { RC=2 fail "$d が実物のディレクトリでない。この機体では、この配置で導入できない"; }
  done
fi
SPECS=("chain=$PREFIX" "chain=$DAEMON_DIR" "dir=$PREFIX" "dir=$BIN_DIR" "private=$ETC" "private=$VAR" "private=$STAGE"
       "dir=$PUB" "entries=$PUB" "entries=$BIN_DIR" "file=$TOOL" "file=$BIN_DIR/lovyanvpnctl" "file=$PLIST")
if [ -n "$DESTROOT" ] || [ "$(id -u)" = 0 ]; then
  SPECS+=("etc=$ETC" "etc=$STAGE" "entries=$VAR")
else
  say "(root でないので、etc と var の中身は調べていない。--dry-run は何も変えない)"
fi
out="$("$BINARY" pathcheck -owner "$ADMIN_UID" "${SPECS[@]}" 2>&1)" || {
  printf '%s\n' "$out" | sed 's/^/  /' >&2
  RC=2 fail "導入先が検査を通らない (上の行が理由)。何も変えていない。管理者 (root) だけが変えられる状態に直すか、不正な残りを取り除いてからやり直す"
}
say "導入先:     検査を通った (途中の要素・既にあるものは、管理者だけが変えられる)"

# 既に導入済みなら、何も変えない。導入済み = plist がある (plist は、検査が通ったあと最後に置く)
if [ -e "$PLIST" ]; then
  say ""
  say "既に導入済み (${PLIST} がある)。何も変えていない。"
  say "入れ直すなら、先に packaging/uninstall.sh (設定と状態は --purge を付けなければ残る)。"
  exit 3
fi
if [ -e "$TOOL" ]; then
  say "注意:       ${TOOL} はあるが plist が無い (前回の導入が途中で止まった)。続きから入れ直す"
fi

# 設定: etc/ に既にあればそれを使う。無ければ複製元を調べる
# KEEP_ETC: 0 = 複製元から作る / 1 = etc にある移行前の形 (config.json) を使い、プロファイル方式へ移す /
#           2 = etc にあるプロファイル方式の設定を、そのまま使う
KEEP_ETC=0 CONF=""
if [ -e "$ETC/active" ]; then
  KEEP_ETC=2
  say "設定:       ${ETC} に既にある設定 (プロファイル方式) をそのまま使う (複製しない)"
  # 有効なプロファイルの名前 (規則に合うものだけをパスに使う)。役割は、食い違っても止めない (注意だけ)
  ACTIVE_NAME="$(/bin/cat "$ETC/active" 2>/dev/null)"
  if [[ "$ACTIVE_NAME" =~ ^[a-z0-9][a-z0-9-]{0,31}$ ]]; then
    ACTIVE_ROLE="$(/usr/bin/plutil -extract role raw -o - "$ETC/profiles/$ACTIVE_NAME.json" 2>/dev/null)" || ACTIVE_ROLE=""
    say "            有効なプロファイル: ${ACTIVE_NAME} (役割 ${ACTIVE_ROLE:-不明})"
    if [ -n "$ACTIVE_ROLE" ] && [ "$ACTIVE_ROLE" != "$ROLE" ]; then
      say "注意:       有効なプロファイルの役割は ${ACTIVE_ROLE} (--role ${ROLE} と違う)。設定はそのまま使う。機体を確かめる"
    fi
  else
    say "注意:       ${ETC}/active の中身を読めない、または名前の規則に合わない (最後の検査で止まる)"
  fi
  if [ -e "$ETC/config.json" ]; then
    say "注意:       ${ETC} に active と config.json の両方がある (前回の移行が途中で止まった)。同じ設定なら、移行の続きを行う"
  fi
elif [ "$ROLE" = responder ] && [ ! -e "$ETC/config.json" ] && [ -f "$ETC/machine.json" ] && [ -d "$ETC/profiles" ]; then
  KEEP_ETC=2
  say "設定:       responder のプロファイル一式をそのまま使う (active は不要)"
elif [ -e "$ETC/config.json" ]; then
  KEEP_ETC=1
  say "設定:       ${ETC} に既にある設定 (移行前の形) を使い、プロファイル方式へ移す (複製しない)"
  CONF="$ETC/config.json"
else
  # etc/ に config.json も active も無いのに他のものがある: この導入が置いたものではない (設定はそろえてから etc/ にする)
  if [ -d "$ETC" ] && [ -n "$(/bin/ls -A "$ETC" 2>/dev/null)" ]; then
    RC=2 fail "$ETC に config.json も active も無いのに、他のファイルがある。何も変えていない。中身を確かめて取り除いてからやり直す"
  fi
  [ -d "$SOURCE" ] && [ ! -L "$SOURCE" ] || { RC=2 fail "複製元 ${SOURCE} が無い (symlink も不可)"; }
  for f in $CONFIG_FILES; do
    [ -f "$SOURCE/$f" ] && [ ! -L "$SOURCE/$f" ] || { RC=2 fail "複製元に ${f} が無い、または通常ファイルでない"; }
  done
  CONF="$SOURCE/config.json"
fi
# 設定の role (鍵のファイルは読まない。config.json に鍵の値は入っていない)。プロファイル方式の設定では確かめない (上の注意)
if [ -n "$CONF" ]; then
  CONF_ROLE="$(/usr/bin/plutil -extract role raw -o - "$CONF" 2>/dev/null)" || { RC=2 fail "$CONF から role を読めない"; }
  [ "$CONF_ROLE" = "$ROLE" ] || { RC=2 fail "設定の role は ${CONF_ROLE} (--role ${ROLE} と食い違う)。機体と役割を確かめる"; }
  if [ "$KEEP_ETC" = 0 ] && [ "$ROLE" = initiator ] && [ "${#ENDPOINTS[@]}" -eq 0 ]; then
    /usr/bin/plutil -extract endpoints.0 raw -o - "$CONF" >/dev/null 2>&1 \
      || { RC=2 fail "initiator の接続先が設定されていない (事前に setpeer -endpoint で設定するか、--endpoint ホスト:ポート を指定する)。何も変えていない"; }
  fi
fi

# ---------------------------------------------------------------- 導入

say ""
say "1. ディレクトリ"
if [ -n "$DESTROOT" ]; then run /bin/mkdir -p "${DESTROOT}/usr/local" "$DAEMON_DIR"; fi
run /usr/bin/install -d $OWN -m 755 "$PREFIX" "$BIN_DIR" "$PUB"
run /usr/bin/install -d $OWN -m 700 "$VAR"
[ "$KEEP_ETC" != 0 ] && run /usr/bin/install -d $OWN -m 700 "$ETC"
# 自分が作った (または検査を通った自分の) ディレクトリの ACL を取り除く。/usr/local など既存の親には触れない
for d in "$PREFIX" "$BIN_DIR" "$VAR" "$PUB"; do run /bin/chmod -N "$d"; done
[ "$KEEP_ETC" != 0 ] && run /bin/chmod -N "$ETC"

say "2. バイナリ"
put 755 "$BINARY" "$TOOL"
put 755 "$HERE/lovyanvpnctl" "$BIN_DIR/lovyanvpnctl"
if [ "$DRY" = 1 ]; then
  say "  [dry-run] 置いたバイナリの sha256 が複製元 (${BIN_SHA}) と一致することを確かめる"
else
  [ "$(shasum -a 256 "$TOOL" | cut -d' ' -f1)" = "$BIN_SHA" ] || { RC=1 fail "$TOOL の sha256 が複製元と一致しない (導入は途中。plist は置いていない)"; }
  say "  ${TOOL}: 複製元と sha256 が一致"
fi

say "3. 設定と鍵"
if [ "$KEEP_ETC" != 0 ]; then
  say "  既にある設定を使う (鍵は変更なし。所有者・権限・ACL は最初の検査で確かめてある)"
else
  # 前回の途中の残りは捨てて、作り直す (名前を固定した、検査を通った自分のディレクトリだけ)
  if [ -d "${DESTROOT}/usr/local/lovyanvpn/etc.staging" ]; then run /bin/rm -rf "${DESTROOT}/usr/local/lovyanvpn/etc.staging"; fi
  run /usr/bin/install -d $OWN -m 700 "$STAGE"
  run /bin/chmod -N "$STAGE"
  for f in $CONFIG_FILES; do
    put 600 "$SOURCE/$f" "$STAGE/$f"
    if [ "$DRY" = 1 ]; then
      say "  [dry-run] ${f}: 複製元と複製先のハッシュが一致することを確かめる"
    else
      say "  ${f}: 複製した (ハッシュ一致)"
    fi
  done
fi

if [ "$ROLE" = initiator ]; then
  say "4. 接続先 (initiator)"
  if [ "$KEEP_ETC" != 0 ]; then
    say "  既にある設定の接続先をそのまま使う (変更なし)"
  elif [ "${#ENDPOINTS[@]}" -gt 0 ]; then
    args=()
    for e in "${ENDPOINTS[@]}"; do args+=(-endpoint "$e"); done
    if [ "$DRY" = 1 ]; then
      say "  [dry-run] $TOOL setpeer -dir $STAGE ${args[*]}"
    else
      "$TOOL" setpeer -dir "$STAGE" "${args[@]}" >/dev/null || { RC=1 fail "接続先を設定できない (導入は途中。plist は置いていない。原因を直して、もう一度実行する)"; }
    fi
    run /bin/chmod 600 "$STAGE/config.json"
    run /bin/chmod -N "$STAGE/config.json"
    say "  接続先 (指定値): ${ENDPOINTS[*]}"
    say "  (この設定のため、config.json は複製元と違う内容になる。鍵のファイルは複製元と同じ)"
  else
    say "  複製元の設定にある接続先をそのまま使う"
  fi
else
  say "4. 接続先: responder は持たない (待ち受けるポートは設定の listen)"
fi
# migrate は、設定ディレクトリ ($1) をプロファイル方式へ移す (バイナリの migrate-profiles。確かめに通らなければ、
# バイナリが移行前の形に戻してから失敗を返す)。鍵・事前共有鍵の値は表示されない。
migrate() {
  if [ "$DRY" = 1 ]; then say "  [dry-run] $TOOL migrate-profiles -etc $1"; return 0; fi
  local out
  out="$("$TOOL" migrate-profiles -etc "$1" 2>&1)" || {
    printf '%s\n' "$out" | sed 's/^/  /'
    RC=1 fail "設定をプロファイル方式へ移せない (上の行が理由)。導入は途中。plist は置いていないので、再起動しても始まらない。原因を直して、もう一度実行する"
  }
  printf '%s\n' "$out" | sed 's/^/  /'
}
say "4b. プロファイル方式への移行"
case "$KEEP_ETC" in
  0)
    migrate "$STAGE"
    # そろった設定を、名前の変更 1 回で etc/ にする (空の etc/ があれば先に取り除く)
    if [ -d "$ETC" ]; then run /bin/rmdir "$ETC"; fi
    run /bin/mv "$STAGE" "$ETC"
    say "  設定と鍵を ${ETC} に置いた (有効なプロファイル = default)"
    ;;
  1) migrate "$ETC" ;;
  2)
    if [ -e "$ETC/config.json" ]; then migrate "$ETC"; else say "  既にプロファイル方式 (変更なし)"; fi
    ;;
esac

say "5. 受理時刻 (responder)"
if [ "$ROLE" != responder ]; then
  say "  initiator は持たない"
elif [ -e "$VAR/$STATE_FILE" ] || [ -L "$VAR/$STATE_FILE" ]; then
  say "  ${VAR}/${STATE_FILE} が既にある。そのまま使う"
elif [ -f "$SOURCE/$STATE_FILE" ] && [ ! -L "$SOURCE/$STATE_FILE" ] && [ "$(/usr/bin/stat -f %z "$SOURCE/$STATE_FILE")" -le "$STATE_MAX" ]; then
  put 600 "$SOURCE/$STATE_FILE" "$VAR/$STATE_FILE"
  say "  複製元の値を引き継ぐ (中身の形式は serve が起動時に確かめ、正しくなければ使わない)"
elif [ -e "$SOURCE/$STATE_FILE" ] || [ -L "$SOURCE/$STATE_FILE" ]; then
  say "  複製元の ${STATE_FILE} は通常ファイルでないか長すぎるので、複製しない (時刻の状態なしで始まる)"
else
  say "  複製元に無い (時刻の状態なしで始まる)"
fi
# launchd が出力を書くファイル (記録のファイルを開く前の失敗の行き先) を、先に root の 600 で作っておく
if [ ! -e "$VAR/launchd.log" ]; then
  run /usr/bin/install $OWN -m 600 /dev/null "$VAR/launchd.log"
  run /bin/chmod -N "$VAR/launchd.log"
fi

say "6. 検査 (serve が起動時に行うのと同じ: 場所の所有・権限・ACL、設定と鍵の読み込み)"
if [ "$DRY" = 1 ]; then
  say "  [dry-run] $TOOL $SERVE -etc $ETC -var $VAR -pub $PUB -check"
else
  out="$("$TOOL" "$SERVE" -etc "$ETC" -var "$VAR" -pub "$PUB" -check 2>&1)" || {
    say "  $out"
    RC=1 fail "導入したものが検査を通らない (上の行が理由)。plist は置いていないので、再起動しても始まらない。原因を直して、もう一度実行する (設定を作り直すなら、先に packaging/uninstall.sh --purge)"
  }
  say "  ${out#* }"
  # 鍵以外の要点 (公開鍵・役割・アドレス)。秘密鍵と事前共有鍵の値は出ない
  "$TOOL" check -etc "$ETC" | /usr/bin/grep -E '^(profile|role|listen|endpoints|host_cidr|host_if|carrier_if|psk|check)=' | sed 's/^/  /'
fi

say "7. LaunchDaemon (検査が通ったので、最後に置く)"
put 644 "$HERE/$LABEL.plist" "$PLIST"

say ""
if [ "$DRY" = 1 ]; then
  say "dry-run: 何も変えていない。"
  exit 0
fi
say "導入した。サービスはまだ起動していない。"
say "  起動:  sudo ${PREFIX#$DESTROOT}/bin/lovyanvpnctl start"
say "  状態:  sudo ${PREFIX#$DESTROOT}/bin/lovyanvpnctl status"
say "注意: plist を置いたので、起動しないまま再起動しても、起動時に自動で始まる。"
if [ "$KEEP_ETC" = 0 ]; then
  say "警告: 複製元 ${SOURCE} には秘密鍵と事前共有鍵 (PSK) が一般利用者権限のまま残っている。"
  say "      初回疎通と鍵設定の確認が終わったら、復旧用に安全な場所へ保管するか、rm -rf '${SOURCE}' で削除する (手順は README.md)。"
fi
exit 0
