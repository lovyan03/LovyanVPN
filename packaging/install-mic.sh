#!/bin/bash
# LovyanRemoteMic.driver を /Library/Audio/Plug-Ins/HAL/ へ導入する。
# 既存の LovyanVPN 常駐導入 (packaging/install.sh) とは独立して実行できる。
#
#   packaging/install-mic.sh [--dry-run] [--src <driver_path>]
#
# 終了コード: 0 = 成功 / 1 = 失敗 / 2 = 前提・経路検査不通過
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "$HERE/.." && pwd)"
SRC="$REPO/mic-driver/build/LovyanRemoteMic.driver"
HAL_DIR="/Library/Audio/Plug-Ins/HAL"
DST="$HAL_DIR/LovyanRemoteMic.driver"
EXPECTED_ID="com.lovyan03.lovyanvpn.mic"
EXPECTED_EXEC="LovyanRemoteMic"
DRY=0

while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY=1; shift ;;
    --src)
      [ $# -ge 2 ] || { echo "install-mic: --src requires a path" >&2; exit 2; }
      SRC="$2"; shift 2 ;;
    -h|--help)
      echo "usage: packaging/install-mic.sh [--dry-run] [--src <driver_path>]"
      exit 0 ;;
    *)
      echo "install-mic: unknown option: $1" >&2; exit 2 ;;
  esac
done

[ "$(uname -s)" = Darwin ] || { echo "install-mic: macOS 専用" >&2; exit 2; }

check_dir_safe() {
  local p="$1"
  [ -e "$p" ] || { echo "install-mic: 経路が存在しない: $p" >&2; exit 2; }
  [ ! -L "$p" ] || { echo "install-mic: symlink は不可: $p" >&2; exit 2; }
  [ -d "$p" ] || { echo "install-mic: ディレクトリでない: $p" >&2; exit 2; }
  local owner mode
  owner="$(/usr/bin/stat -f '%u' "$p")"
  mode="$(/usr/bin/stat -f '%Lp' "$p")"
  [ "$owner" = "0" ] || { echo "install-mic: root 所有でない: $p (uid=$owner)" >&2; exit 2; }
  local mode_dec=$((8#$mode))
  if [ $((mode_dec & 022)) -ne 0 ]; then
    echo "install-mic: group/other 書込権限がある: $p (mode=$mode)" >&2; exit 2
  fi
  local ls_out acl
  ls_out="$(/bin/ls -lde "$p")" || { echo "install-mic: ACL 確認に失敗: $p" >&2; exit 2; }
  acl="$(printf '%s\n' "$ls_out" | /usr/bin/tail -n +2 | /usr/bin/grep ' allow ' || true)"
  if [ -n "$acl" ]; then
    echo "install-mic: allow ACL が付いている: $p" >&2; exit 2
  fi
}

check_ancestors() {
  for d in "/" "/Library" "/Library/Audio" "/Library/Audio/Plug-Ins" "$HAL_DIR"; do
    check_dir_safe "$d"
  done
}

check_existing_dst() {
  if [ -L "$DST" ]; then
    echo "install-mic: 配置先が symlink のため拒否: $DST" >&2
    exit 2
  fi
  if [ -e "$DST" ]; then
    check_dir_safe "$DST"
  fi
}

check_source_bundle() {
  [ -d "$SRC" ] && [ ! -L "$SRC" ] || { echo "install-mic: ドライバが無い (先に mic-driver/build.sh を実行): $SRC" >&2; exit 2; }
  if [ -n "$(/usr/bin/find "$SRC" -type l 2>/dev/null)" ]; then
    echo "install-mic: ソース bundle 内に symlink を含むため拒否: $SRC" >&2; exit 2
  fi
  [ -f "$SRC/Contents/MacOS/$EXPECTED_EXEC" ] || { echo "install-mic: 実行ファイルが無い: $SRC" >&2; exit 2; }
  [ -f "$SRC/Contents/Info.plist" ] || { echo "install-mic: Info.plist が無い: $SRC" >&2; exit 2; }
  /usr/bin/plutil -lint "$SRC/Contents/Info.plist" >/dev/null || { echo "install-mic: Info.plist 不正" >&2; exit 2; }
  local bid bexec
  bid="$(/usr/bin/plutil -extract CFBundleIdentifier raw -o - "$SRC/Contents/Info.plist" 2>/dev/null || true)"
  bexec="$(/usr/bin/plutil -extract CFBundleExecutable raw -o - "$SRC/Contents/Info.plist" 2>/dev/null || true)"
  [ "$bid" = "$EXPECTED_ID" ] || { echo "install-mic: CFBundleIdentifier 不一致: $bid" >&2; exit 2; }
  [ "$bexec" = "$EXPECTED_EXEC" ] || { echo "install-mic: CFBundleExecutable 不一致: $bexec" >&2; exit 2; }
  /usr/bin/codesign --verify --strict "$SRC" 2>&1 || { echo "install-mic: codesign 検証失敗" >&2; exit 2; }
  local sig
  sig="$(/usr/bin/codesign -dv "$SRC" 2>&1 || true)"
  printf '%s\n' "$sig" | /usr/bin/grep -q "^Identifier=${EXPECTED_ID}$" || { echo "install-mic: 署名 Identifier 不一致" >&2; exit 2; }
}

check_ancestors
check_source_bundle
check_existing_dst

SRC_SHA="$(/usr/bin/shasum -a 256 "$SRC/Contents/MacOS/$EXPECTED_EXEC" | /usr/bin/cut -d' ' -f1)"

if [ "$DRY" = "1" ]; then
  echo "[dry-run] 経路検査 OK: $HAL_DIR"
  echo "[dry-run] 配置元: $SRC (sha256=$SRC_SHA)"
  echo "[dry-run] 配置先: $DST"
  echo "[dry-run] 反映: launchctl kickstart -kp system/com.apple.audio.coreaudiod"
  exit 0
fi

[ "$(id -u)" = "0" ] || { echo "install-mic: root 権限が必要 (sudo packaging/install-mic.sh)" >&2; exit 2; }

# 配置直前の再検査
check_ancestors
check_existing_dst

TMP="$(/usr/bin/mktemp -d "$HAL_DIR/.LovyanRemoteMic.driver.tmp.XXXXXX")"
BAK=""
cleanup() {
  if [ -n "$BAK" ] && [ -d "$BAK" ] && [ ! -e "$DST" ]; then
    /bin/mv "$BAK" "$DST" >/dev/null 2>&1 || true
  fi
  [ -d "$TMP" ] && /bin/rm -rf "$TMP" || true
}
trap cleanup EXIT

/usr/bin/ditto "$SRC" "$TMP"
/bin/chmod -RN "$TMP" >/dev/null 2>&1 || true
/usr/sbin/chown -R root:wheel "$TMP"
/bin/chmod -R go-w "$TMP"
/bin/chmod 755 "$TMP" "$TMP/Contents" "$TMP/Contents/MacOS" "$TMP/Contents/MacOS/$EXPECTED_EXEC"
/bin/chmod 644 "$TMP/Contents/Info.plist"
/usr/bin/codesign --verify --strict "$TMP"
check_dir_safe "$TMP"

TMP_SHA="$(/usr/bin/shasum -a 256 "$TMP/Contents/MacOS/$EXPECTED_EXEC" | /usr/bin/cut -d' ' -f1)"
[ "$SRC_SHA" = "$TMP_SHA" ] || { echo "install-mic: staging ハッシュ不一致" >&2; exit 1; }

if [ -d "$DST" ]; then
  BAK="$(/usr/bin/mktemp -d "$HAL_DIR/.LovyanRemoteMic.driver.bak.XXXXXX")"
  /bin/rm -rf "$BAK"
  /bin/mv "$DST" "$BAK"
fi

/bin/mv "$TMP" "$DST"
DST_SHA="$(/usr/bin/shasum -a 256 "$DST/Contents/MacOS/$EXPECTED_EXEC" | /usr/bin/cut -d' ' -f1)"
if [ "$SRC_SHA" != "$DST_SHA" ]; then
  /bin/rm -rf "$DST"
  echo "install-mic: 配置後ハッシュ不一致のためロールバックしました" >&2
  exit 1
fi

if [ -n "$BAK" ] && [ -d "$BAK" ]; then
  /bin/rm -rf "$BAK"
fi
BAK=""
trap - EXIT

if ! /bin/launchctl kickstart -kp system/com.apple.audio.coreaudiod >/dev/null 2>&1; then
  if ! /usr/bin/killall -9 coreaudiod >/dev/null 2>&1; then
    echo "install-mic: 配置は完了したが coreaudiod の再起動に失敗しました (手動で再起動してください)" >&2
    exit 1
  fi
fi

echo "導入完了: $DST (sha256=$DST_SHA)"
