#!/bin/bash
# lovyanvpn の常駐サービスを取り除く。root で実行する (sudo)。
#
#   sudo packaging/uninstall.sh            サービスを止め、plist とバイナリを取り除く。設定と状態は残す
#   sudo packaging/uninstall.sh --purge    設定 (鍵を含む) と状態 (受理時刻・記録・公開用の状態ファイル) も消す
#   packaging/uninstall.sh --dry-run       何もせず、行う処理だけを表示する (root 不要)
#
# 行うこと (上から順):
#   0. 導入先の検査 (何も変えない): install.sh と同じ検査 (/ から導入先までの要素、bin・etc・var・pub とその中身、plist が、
#      symlink でなく、root だけが変えられるもので、権限を与える ACL も付いていない)。1 つでも外れていれば、
#      サービスも止めず・何も消さずに終了コード 2 で止まる (root の権限で、検査を通らない経路の先を消さない)
#   1. サービスが動いていれば止める (launchctl bootout。serve は SIGTERM で feth を片付けて終わる)
#   2. 残った feth と所有記録があれば回収する (所有者の死亡を確認できたものだけ)
#   3. /Library/LaunchDaemons/com.lovyan03.lovyanvpn.plist と /usr/local/lovyanvpn/bin を取り除く
#   4. --purge のときだけ、/usr/local/lovyanvpn/etc と var と pub (と、途中で止まった導入の残り etc.staging) を消す
# --purge を付けなければ、設定 (鍵・プロファイル etc/profiles/・有効なプロファイルの名前 etc/active) と状態は
# /usr/local/lovyanvpn に残り、次の install.sh がそのまま使う。
# --purge で消した鍵は戻せない (この端末の秘密鍵は他に写しが無い)。
#
# オプション: --purge / --dry-run / --binary FILE (検査に使うバイナリ。既定は このスクリプトの ../bin/lovyanvpn) /
#             --destroot DIR (試験用: DIR の下を対象にする。launchctl と回収は行わない)
# 終了コード: 0 = 取り除いた (もともと無い場合も) / 2 = 使い方の誤り・root でない・導入先が検査を通らない (何も変えて
#             いない) / 1 = 途中で失敗した
# 書き方の決まり: 変数の直後に日本語や全角記号を続けるときは ${名前} と書く。

set -u

HERE="$(cd "$(dirname "$0")" && pwd)"
LABEL=com.lovyan03.lovyanvpn
PURGE=0 DRY=0 DESTROOT="" BINARY="$HERE/../bin/lovyanvpn"

say()  { printf '%s\n' "$*"; }
fail() { printf 'uninstall: %s\n' "$*" >&2; exit "${RC:-1}"; }

while [ $# -gt 0 ]; do
  case "$1" in
    --purge)    PURGE=1; shift ;;
    --dry-run)  DRY=1; shift ;;
    --destroot) [ $# -ge 2 ] || { RC=2 fail "--destroot に値が要る"; }; DESTROOT="$2"; shift 2 ;;
    --binary)   [ $# -ge 2 ] || { RC=2 fail "--binary に値が要る"; }; BINARY="$2"; shift 2 ;;
    *) RC=2 fail "知らない引数: $1 (使い方はこのファイルの冒頭を参照)" ;;
  esac
done
if [ -n "$DESTROOT" ]; then
  case "$DESTROOT" in /*) ;; *) RC=2 fail "--destroot は絶対パスで指定する" ;; esac
  [ -d "$DESTROOT" ] || { RC=2 fail "--destroot ${DESTROOT} が無い"; }
fi
[ "$(uname -s)" = Darwin ] || { RC=2 fail "macOS 専用"; }
if [ "$DRY" = 0 ] && [ -z "$DESTROOT" ] && [ "$(id -u)" != 0 ]; then
  RC=2 fail "root で実行する (sudo packaging/uninstall.sh)。処理の内容だけ見るなら --dry-run"
fi

PREFIX="${DESTROOT}/usr/local/lovyanvpn"
BIN_DIR="$PREFIX/bin" ETC="$PREFIX/etc" VAR="$PREFIX/var" PUB="$PREFIX/pub"
DAEMON_DIR="${DESTROOT}/Library/LaunchDaemons"
PLIST="$DAEMON_DIR/$LABEL.plist"
TOOL="$BIN_DIR/lovyanvpn"
STAGE="$PREFIX/etc.staging"
ADMIN_UID=0
[ -z "$DESTROOT" ] || ADMIN_UID="$(id -u)"   # 試験用: 管理者 = 実行した利用者
FAILED=0

run() {
  if [ "$DRY" = 1 ]; then say "  [dry-run] $*"; return 0; fi
  "$@" || { say "  失敗: $*"; FAILED=1; return 1; }
}

loaded() { /bin/launchctl print "system/$LABEL" >/dev/null 2>&1; }

# 導入先の検査 (install.sh と同じ)。止める・消すより前に行い、通らなければ何もしない。
# 下の手順は、root の権限で $TOOL を実行し、固定した名前のファイルとディレクトリを消す。導入先やその途中の要素が
# symlink だったり、他の利用者が (mode か ACL で) 書けたりすると、別の場所のものを実行・削除することになる。
[ -f "$BINARY" ] && [ ! -L "$BINARY" ] && [ -x "$BINARY" ] || { RC=2 fail "検査に使うバイナリ ${BINARY} が無い (scripts/build.sh で作るか、--binary で指定する)。何も変えていない"; }
"$BINARY" pathcheck 2>&1 | /usr/bin/grep -qE 'usage: lovyanvpn(-stage1)? pathcheck' || { RC=2 fail "バイナリ ${BINARY} に pathcheck が無い。何も変えていない"; }
# 設定ディレクトリの検査 (etc=) は、プロファイルのディレクトリ (etc/profiles) を知っている版だけが持つ
"$BINARY" pathcheck 2>&1 | /usr/bin/grep -q 'files|etc|entries' || { RC=2 fail "バイナリ ${BINARY} の pathcheck が etc= を知らない。何も変えていない"; }
SPECS=("chain=$PREFIX" "chain=$DAEMON_DIR" "dir=$PREFIX" "dir=$BIN_DIR" "private=$ETC" "private=$VAR" "private=$STAGE"
       "dir=$PUB" "entries=$PUB" "entries=$BIN_DIR" "file=$TOOL" "file=$BIN_DIR/lovyanvpnctl" "file=$PLIST")
if [ -n "$DESTROOT" ] || [ "$(id -u)" = 0 ]; then
  SPECS+=("etc=$ETC" "etc=$STAGE" "entries=$VAR")
else
  say "(root でないので、etc と var の中身は調べていない。--dry-run は何も変えない)"
fi
out="$("$BINARY" pathcheck -owner "$ADMIN_UID" "${SPECS[@]}" 2>&1)" || {
  printf '%s\n' "$out" | sed 's/^/  /' >&2
  RC=2 fail "導入先が検査を通らない (上の行が理由)。サービスも止めていない・何も消していない。中身を確かめて、手で直すか取り除く"
}
say "0. 導入先の検査: 通った"

say "1. サービスの停止"
if [ -n "$DESTROOT" ]; then
  say "  (--destroot: launchctl は使わない)"
elif loaded; then
  run /bin/launchctl bootout "system/$LABEL"
  if [ "$DRY" = 0 ]; then
    n=0
    while loaded && [ $n -lt 30 ]; do sleep 1; n=$((n + 1)); done
    if loaded; then RC=1 fail "サービスが止まらない。何も取り除いていない (launchctl print system/${LABEL} で状態を見る)"; fi
    say "  止めた"
  fi
else
  say "  動いていない (ロードされていない)"
fi

say "2. 残った feth と所有記録の回収"
if [ -n "$DESTROOT" ]; then
  say "  (--destroot: 行わない)"
elif [ -x "$TOOL" ]; then
  # feth の名前: プロファイル方式なら machine.json、移行前の形なら config.json にある
  IFCONF="$ETC/machine.json"; [ -e "$IFCONF" ] || IFCONF="$ETC/config.json"
  host_if="$(/usr/bin/plutil -extract host_if raw -o - "$IFCONF" 2>/dev/null)" || host_if=feth1100
  carrier_if="$(/usr/bin/plutil -extract carrier_if raw -o - "$IFCONF" 2>/dev/null)" || carrier_if=feth1200
  if [ "$DRY" = 1 ]; then
    say "  [dry-run] $TOOL reclaim -host-if $host_if -carrier-if $carrier_if"
  elif "$TOOL" reclaim -host-if "$host_if" -carrier-if "$carrier_if" | sed 's/^/  /'; [ "${PIPESTATUS[0]}" != 0 ]; then
    say "  回収しなかったものがある (上の行が理由)。再起動すれば feth も所有記録も消える"
  fi
else
  say "  バイナリが無いので行わない (残っていても、再起動すれば feth も所有記録も消える)"
fi

say "3. plist とバイナリ"
for f in "$PLIST" "$TOOL" "$BIN_DIR/lovyanvpnctl"; do
  if [ -e "$f" ] || [ -L "$f" ]; then run /bin/rm -f "$f"; else say "  無い: ${f}"; fi
done
if [ -d "$BIN_DIR" ]; then run /bin/rmdir "$BIN_DIR"; fi

say "4. 設定と状態"
if [ "$PURGE" = 1 ]; then
  # 消すのは、名前を固定したディレクトリだけ (変数が空でも / や /usr/local を指さない書き方にする)。
  # どれも、最初の検査で「symlink でない、管理者のディレクトリ」と確かめてある。
  for d in "${DESTROOT}/usr/local/lovyanvpn/etc" "${DESTROOT}/usr/local/lovyanvpn/var" "${DESTROOT}/usr/local/lovyanvpn/pub" "${DESTROOT}/usr/local/lovyanvpn/etc.staging"; do
    if [ -d "$d" ] && [ ! -L "$d" ]; then
      run /bin/rm -rf "$d"
    elif [ -e "$d" ] || [ -L "$d" ]; then
      say "  消さない (ディレクトリでない): ${d}"; FAILED=1
    else
      say "  無い: ${d}"
    fi
  done
  if [ -d "$PREFIX" ]; then run /bin/rmdir "$PREFIX"; fi
  [ "$DRY" = 1 ] || say "  設定 (鍵を含む) と状態を消した"
else
  for d in "$ETC" "$VAR" "$PUB" "$STAGE"; do
    if [ -d "$d" ]; then say "  残した: ${d}"; fi
  done
  say "  (消すなら --purge。鍵は戻せない)"
fi

say ""
if [ "$DRY" = 1 ]; then say "dry-run: 何も変えていない。"; exit 0; fi
if [ "$FAILED" = 1 ]; then RC=1 fail "取り除けなかったものがある (上の「失敗」の行)"; fi
say "取り除いた。"
exit 0
