#!/bin/bash
# bin/ のバイナリを作り直す (sudo 不要)。バイナリにはソースのハッシュを埋め込む。
#   scripts/build.sh
set -u
REPO="$(cd "$(dirname "$0")/.." && pwd)"
cd "$REPO" || exit 9
GO="$(command -v go || true)"
for c in /opt/homebrew/bin/go /usr/local/go/bin/go /usr/local/bin/go; do
  [ -z "$GO" ] && [ -x "$c" ] && GO="$c"
done
[ -n "$GO" ] || { echo "go が無い"; exit 2; }
SRC="$(scripts/src-hash.sh)"
RC=0
# -buildvcs=false: git の版・未コミットの有無をバイナリに埋めない。埋めると、同じソースでもコミットの前後や
# git の無い複製とでバイナリのハッシュが変わり、ソースのハッシュ (src=) とバイナリの対応を他の場所で再現できない。
"$GO" build -trimpath -buildvcs=false -ldflags "-X main.srcHash=$SRC" -o bin/lovyanvpn ./cmd/lovyanvpn
R=$?; echo "build lovyanvpn exit=$R src=$SRC"; [ $R = 0 ] || RC=1
if [ $R = 0 ] && [ -x bin/lovyanvpn ]; then
  echo "$(bin/lovyanvpn version)  sha256=$(shasum -a 256 bin/lovyanvpn | cut -d' ' -f1)  bin/lovyanvpn"
fi
exit $RC
