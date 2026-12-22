#!/bin/bash
# LovyanRemoteMic.driver をビルドする (sudo 不要)。
#
#   mic-driver/build.sh
#
# 成果物: mic-driver/build/LovyanRemoteMic.driver (arm64 + x86_64 universal)
# 署名: 環境変数 CODESIGN_IDENTITY が未指定なら ad-hoc (-)。
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
cd "$HERE"
[ "$(uname -s)" = Darwin ] || { echo "macOS 専用" >&2; exit 2; }

CLANG="$(/usr/bin/xcrun --find clang 2>/dev/null)" || { echo "clang が無い" >&2; exit 2; }
SDK="$(/usr/bin/xcrun --sdk macosx --show-sdk-path 2>/dev/null)" || { echo "macOS SDK が無い" >&2; exit 2; }

/bin/mkdir -p "$HERE/build"
OUT="$HERE/build/LovyanRemoteMic.driver"
SIGN_ID="${CODESIGN_IDENTITY:--}"
STAGE="$(/usr/bin/mktemp -d "$HERE/build/.LovyanRemoteMic.stage.XXXXXX")"
cleanup() { [ -d "$STAGE" ] && /bin/rm -rf "$STAGE" || true; }
trap cleanup EXIT

BUNDLE="$STAGE/LovyanRemoteMic.driver"
/bin/mkdir -p "$BUNDLE/Contents/MacOS"

"$CLANG" -Wall -Wextra -Werror -O2 -bundle \
  -arch arm64 -arch x86_64 \
  -mmacosx-version-min=13.0 \
  -isysroot "$SDK" \
  -framework CoreAudio -framework CoreFoundation \
  "$HERE/LovyanRemoteMic.c" \
  -o "$BUNDLE/Contents/MacOS/LovyanRemoteMic"

/bin/cp "$HERE/Info.plist" "$BUNDLE/Contents/Info.plist"
/usr/bin/plutil -lint "$BUNDLE/Contents/Info.plist" >/dev/null
/usr/bin/codesign --force --sign "$SIGN_ID" --identifier com.lovyan03.lovyanvpn.mic "$BUNDLE"
/usr/bin/codesign --verify --strict "$BUNDLE"

if [ -d "$OUT" ]; then
  /bin/rm -rf "$OUT"
fi
/bin/mv "$BUNDLE" "$OUT"
/bin/rm -rf "$STAGE"
trap - EXIT

echo "作った: mic-driver/build/LovyanRemoteMic.driver  ($(/usr/bin/lipo -archs "$OUT/Contents/MacOS/LovyanRemoteMic"))  sha256=$(/usr/bin/shasum -a 256 "$OUT/Contents/MacOS/LovyanRemoteMic" | cut -d' ' -f1)"
