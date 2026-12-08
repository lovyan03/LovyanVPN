#!/bin/bash
# Go のソース一式 (cmd/ internal/ go.mod go.sum) のハッシュを 16 桁で出す。
# ビルド時にバイナリへ埋め込み、試験のログにも同じ計算の値を残して、どのソースのバイナリで測ったかを追えるようにする。
REPO="$(cd "$(dirname "$0")/.." && pwd)"
cd "$REPO" || exit 9
find cmd internal go.mod go.sum -type f \( -name '*.go' -o -name go.mod -o -name go.sum \) 2>/dev/null \
  | LC_ALL=C sort | xargs shasum -a 256 | shasum -a 256 | cut -c1-16
