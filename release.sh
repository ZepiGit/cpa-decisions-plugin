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
# Zig ships only libSystem for macOS. Describe the other system libraries Go
# imports so the linker can record them without an Apple SDK.
stub() {
  local file=$work/sdk/$1 install=$2 symbols
  symbols=$(grep -rhF "\"$install\"" "$(go env GOROOT)/src/crypto/x509/internal/macos" "$(go env GOROOT)/src/internal/syscall/unix" |
    awk '$1 == "//go:cgo_import_dynamic" {print "_" $3}' | sort -u | paste -sd, -)
  [[ -n $symbols ]]
  mkdir -p "${file%/*}"
  cat > "$file" <<EOF
--- !tapi-tbd
tbd-version: 4
targets: [ x86_64-macos, arm64-macos ]
install-name: '$install'
exports:
  - targets: [ x86_64-macos, arm64-macos ]
    symbols: [ $symbols ]
...
EOF
}
stub libresolv.tbd /usr/lib/libresolv.9.dylib
for framework in CoreFoundation Security; do
  stub "$framework.framework/$framework.tbd" "/System/Library/Frameworks/$framework.framework/Versions/A/$framework"
done
sdk="-L$work/sdk -F$work/sdk"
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
package darwin amd64 "zig cc -target x86_64-macos.12.0 $sdk" dylib
package darwin arm64 "zig cc -target aarch64-macos.12.0 $sdk" dylib
package windows amd64 x86_64-w64-mingw32-gcc dll .exe
package windows arm64 'zig cc -target aarch64-windows-gnu' dll .exe
mv "$work/checksums.txt" "$out/"
