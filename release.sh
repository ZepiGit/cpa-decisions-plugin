#!/usr/bin/env bash
# Run with bash release.sh on Linux with Go, zip, Zig and MinGW-w64.
set -euo pipefail
cd "$(dirname "$0")"
id=openrouter-decisions
version=$(awk '$1 == "const" && $2 == "version" {gsub(/"/, "", $4); print $4}' main.go)
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p dist
out=$PWD/dist
cp LICENSE "$work/"
{
  cat "$(go env GOROOT)/LICENSE"
  for dep in github.com/router-for-me/CLIProxyAPI/v8 github.com/MoeForge/moego golang.org/x/image gopkg.in/yaml.v3; do
    printf '\n%s\n' "$dep"
    cat "$(go list -m -f '{{.Dir}}' "$dep")/LICENSE"
  done
} > "$work/THIRD_PARTY_LICENSES"
flags=(-trimpath -buildvcs=false -ldflags='-s -w')
package() {
  local os=$1 arch=$2 cc=$3 lib=$id.$4 adapter=systemone${5:-}
  local archive=${id}_${version}_${os}_${arch}.zip
  echo "Building $archive"
  GOOS=$os GOARCH=$arch CGO_ENABLED=1 CC="$cc" go build "${flags[@]}" -buildmode=c-shared -o "$work/$lib" .
  GOOS=$os GOARCH=$arch CGO_ENABLED=0 go build "${flags[@]}" -o "$work/$adapter" ./cmd/systemone
  (cd "$work" && zip -qX "$archive" "$lib" "$adapter" LICENSE THIRD_PARTY_LICENSES)
  mv "$work/$archive" "$out/"
  (cd "$out" && sha256sum "$archive") >> "$work/checksums.txt"
}
package linux amd64 'zig cc -target x86_64-linux-gnu.2.28' so
package linux arm64 'zig cc -target aarch64-linux-gnu.2.28' so
package windows amd64 x86_64-w64-mingw32-gcc dll .exe
mv "$work/checksums.txt" "$out/"
