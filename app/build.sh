#!/bin/bash
# LovyanVPN.app を作る (sudo 不要)。Xcode のプロジェクトは使わず、swiftc と Info.plist で組み立てる
# (Xcode か Command Line Tools の swiftc があればよい)。
#
#   app/build.sh
#
# 成果物: app/build/LovyanVPN.app (arm64 と x86_64 の両方で動く。署名は ad-hoc = この機体で作ったことを示すだけの署名)
# 終了コード: 0 = 作れた / 1 = 失敗 / 2 = 準備できない
# 書き方の決まり: 変数の直後に日本語や全角記号を続けるときは ${名前} と書く。
set -u

HERE="$(cd "$(dirname "$0")" && pwd)"
cd "$HERE" || exit 9
[ "$(uname -s)" = Darwin ] || { echo "macOS 専用"; exit 2; }
SWIFTC="$(/usr/bin/xcrun --find swiftc 2>/dev/null)" || { echo "swiftc が無い (Xcode か Command Line Tools を入れる: xcode-select --install)"; exit 2; }
SDK="$(/usr/bin/xcrun --sdk macosx --show-sdk-path 2>/dev/null)" || { echo "macOS の SDK が無い"; exit 2; }

MIN=13.0   # SMAppService (ログイン時に開く) が macOS 13 から
APP="$HERE/build/LovyanVPN.app"
OBJ="$HERE/build/obj"

fail() { echo "build: $*" >&2; exit 1; }

# 前の成果物は作り直す (名前を固定した、この build/ の下だけ)
if [ -d "$HERE/build/LovyanVPN.app" ]; then /bin/rm -rf "$HERE/build/LovyanVPN.app" || fail "前の LovyanVPN.app を消せない"; fi
/bin/mkdir -p "$APP/Contents/MacOS" "$OBJ" || fail "build/ を作れない"

for arch in arm64 x86_64; do
  "$SWIFTC" -swift-version 5 -O -sdk "$SDK" -target "${arch}-apple-macos${MIN}" -module-name LovyanVPN \
    Sources/Core/*.swift Sources/App/*.swift -o "$OBJ/LovyanVPN-$arch"
  R=$?; echo "swiftc ${arch} exit=$R"; [ $R = 0 ] || fail "コンパイルに失敗 (${arch})"
done
/usr/bin/lipo -create "$OBJ/LovyanVPN-arm64" "$OBJ/LovyanVPN-x86_64" -output "$APP/Contents/MacOS/LovyanVPN" || fail "lipo に失敗"
/bin/cp Info.plist "$APP/Contents/Info.plist" || fail "Info.plist を置けない"
/usr/bin/plutil -lint "$APP/Contents/Info.plist" >/dev/null || fail "Info.plist の形式が正しくない"
printf 'APPL????' > "$APP/Contents/PkgInfo"

# ad-hoc 署名 (-s -)。Apple シリコンは、署名の無い実行ファイルを起動しない
/usr/bin/codesign --force --sign - --identifier com.lovyan03.lovyanvpn "$APP" || fail "署名に失敗"
/usr/bin/codesign --verify --strict "$APP" || fail "署名の検証に失敗"

echo "作った: build/LovyanVPN.app  ($(/usr/bin/lipo -archs "$APP/Contents/MacOS/LovyanVPN"))  sha256=$(/usr/bin/shasum -a 256 "$APP/Contents/MacOS/LovyanVPN" | cut -d' ' -f1)"
exit 0
