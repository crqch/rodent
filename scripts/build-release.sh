#!/usr/bin/env bash
# Build rodent release archives for supported platforms and write SHA256SUMS.
#
# Usage: scripts/build-release.sh <version> [output-dir]
# Example: scripts/build-release.sh 0.1.0-beta.2 dist
#
# Supported targets are Linux and macOS on amd64/arm64. Windows is not
# supported because rodent uses Unix sockets and flock.
set -euo pipefail

if [ "$#" -lt 1 ] || [ "$#" -gt 2 ]; then
  echo "usage: $0 <version> [output-dir]" >&2
  exit 2
fi

VERSION="$1"
OUT="${2:-dist}"
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

if ! command -v go >/dev/null 2>&1; then
  echo "build-release: go toolchain not found in PATH" >&2
  exit 1
fi

case "$VERSION" in
  v*) echo "build-release: pass the version without a leading 'v' (e.g. 0.1.0-beta.2)" >&2; exit 2 ;;
  *[!0-9A-Za-z.+-]*) echo "build-release: invalid version '$VERSION'" >&2; exit 2 ;;
esac

for required in LICENSE README.md CHANGELOG.md SECURITY.md CONTRIBUTING.md CODE_OF_CONDUCT.md; do
  if [ ! -f "$required" ]; then
    echo "build-release: missing $required" >&2
    exit 1
  fi
done
if [ ! -d experiments ] || [ ! -d docs ]; then
  echo "build-release: missing experiments or docs directory" >&2
  exit 1
fi

rm -rf "$OUT"
mkdir -p "$OUT"

TARGETS=(
  "linux amd64"
  "linux arm64"
  "darwin amd64"
  "darwin arm64"
)

build_one() {
  local goos="$1" goarch="$2" pkg="$3" out="$4" ldflag="$5"
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build \
    -trimpath \
    -ldflags "-s -w -X ${ldflag}=${VERSION}" \
    -o "$out" "$pkg"
}

for target in "${TARGETS[@]}"; do
  read -r goos goarch <<<"$target"
  name="rodent_${VERSION}_${goos}_${goarch}"
  stage="${OUT}/${name}"
  mkdir -p "$stage"

  build_one "$goos" "$goarch" ./cmd/rodent "$stage/rodent" "github.com/crqch/rodent/internal/cli.Version"
  build_one "$goos" "$goarch" ./cmd/rodentd "$stage/rodentd" "github.com/crqch/rodent/internal/daemon.Version"
  build_one "$goos" "$goarch" ./cmd/rodent-harness "$stage/rodent-harness" "main.version"

  cp LICENSE README.md CHANGELOG.md SECURITY.md CONTRIBUTING.md CODE_OF_CONDUCT.md Dockerfile .dockerignore "$stage/"
  cp -R experiments docs .devcontainer "$stage/"
  # Never ship local run artifacts if someone copied them into experiments/.
  rm -rf "$stage/experiments/runs" "$stage/experiments/workspaces"

  tar -C "$OUT" -czf "${OUT}/${name}.tar.gz" "$name"
  rm -rf "$stage"
  echo "built ${OUT}/${name}.tar.gz"
done

(
  cd "$OUT"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum rodent_"${VERSION}"_*.tar.gz > SHA256SUMS
  else
    shasum -a 256 rodent_"${VERSION}"_*.tar.gz > SHA256SUMS
  fi
)

echo "wrote ${OUT}/SHA256SUMS"
