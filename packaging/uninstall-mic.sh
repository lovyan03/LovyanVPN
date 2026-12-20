#!/bin/bash
# LovyanRemoteMic.driver を /Library/Audio/Plug-Ins/HAL/ から撤去する。
#
#   packaging/uninstall-mic.sh [--dry-run]
set -euo pipefail

HAL_DIR="/Library/Audio/Plug-Ins/HAL"
DST="$HAL_DIR/LovyanRemoteMic.driver"
DRY=0

while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY=1; shift ;;
    -h|--help)
      echo "usage: packaging/uninstall-mic.sh [--dry-run]"
      exit 0 ;;
    *)
      echo "uninstall-mic: unknown option: $1" >&2; exit 2 ;;
  esac
done

[ "$(uname -s)" = Darwin ] || { echo "uninstall-mic: macOS 専用" >&2; exit 2; }

check_dir_safe() {
  local p="$1"
  [ -e "$p" ] || { echo "uninstall-mic: 経路が存在しない: $p" >&2; exit 2; }
  [ ! -L "$p" ] || { echo "uninstall-mic: symlink は不可: $p" >&2; exit 2; }
  [ -d "$p" ] || { echo "uninstall-mic: ディレクトリでない: $p" >&2; exit 2; }
  local owner mode
  owner="$(/usr/bin/stat -f '%u' "$p")"
  mode="$(/usr/bin/stat -f '%Lp' "$p")"
  [ "$owner" = "0" ] || { echo "uninstall-mic: root 所有でない: $p (uid=$owner)" >&2; exit 2; }
  local mode_dec=$((8#$mode))
  if [ $((mode_dec & 022)) -ne 0 ]; then
    echo "uninstall-mic: group/other 書込権限がある: $p (mode=$mode)" >&2; exit 2
  fi
  local ls_out acl
  ls_out="$(/bin/ls -lde "$p")" || { echo "uninstall-mic: ACL 確認に失敗: $p" >&2; exit 2; }
  acl="$(printf '%s\n' "$ls_out" | /usr/bin/tail -n +2 | /usr/bin/grep ' allow ' || true)"
  if [ -n "$acl" ]; then
    echo "uninstall-mic: allow ACL が付いている: $p" >&2; exit 2
  fi
}

for d in "/" "/Library" "/Library/Audio" "/Library/Audio/Plug-Ins" "$HAL_DIR"; do
  check_dir_safe "$d"
done

if [ -L "$DST" ]; then
  echo "uninstall-mic: 対象が symlink のため拒否: $DST" >&2
  exit 2
fi

if [ -e "$DST" ]; then
  check_dir_safe "$DST"
else
  echo "未導入: $DST"
  exit 0
fi

if [ "$DRY" = "1" ]; then
  echo "[dry-run] 経路検査 OK: $HAL_DIR"
  echo "[dry-run] 削除対象: $DST"
  echo "[dry-run] 反映: launchctl kickstart -kp system/com.apple.audio.coreaudiod"
  exit 0
fi

[ "$(id -u)" = "0" ] || { echo "uninstall-mic: root 権限が必要 (sudo packaging/uninstall-mic.sh)" >&2; exit 2; }

/bin/rm -rf "$DST"
# 異常終了時の残骸 staging があれば併せて片付ける
for stray in "$HAL_DIR"/.LovyanRemoteMic.driver.tmp.* "$HAL_DIR"/.LovyanRemoteMic.driver.bak.*; do
  if [ -d "$stray" ] && [ ! -L "$stray" ]; then
    /bin/rm -rf "$stray"
  fi
done

if ! /bin/launchctl kickstart -kp system/com.apple.audio.coreaudiod >/dev/null 2>&1; then
  if ! /usr/bin/killall -9 coreaudiod >/dev/null 2>&1; then
    echo "uninstall-mic: 削除は完了したが coreaudiod の再起動に失敗しました (手動で再起動してください)" >&2
    exit 1
  fi
fi

echo "撤去完了: $DST"
