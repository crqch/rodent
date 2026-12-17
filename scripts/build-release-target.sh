#!/usr/bin/env bash
# Build one rodent release archive for a specific platform with a prebuilt
# rodent-agent binary. Used by the tag-triggered release workflow (each archive
# is staged on a machine that can build its platform's Rust binary).
#
# Usage: scripts/build-release-target.sh <version> <goos> <goarch> <rodent-agent-bin> [output-dir]
set -euo pipefail

if [ "$#" -lt 4 ] || [ "$#" -gt 5 ]; then
  echo "usage: $0 <version> <goos> <goarch> <rodent-agent-bin> [output-dir]" >&2
  exit 2
fi

VERSION="$1"
GOOS="$2"
GOARCH="$3"
RUST_AGENT_BIN="$4"
OUT="${5:-dist}"
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

if ! command -v go >/dev/null 2>&1; then
  echo "build-release-target: go toolchain not found in PATH" >&2
  exit 1
fi
if [ ! -f "$RUST_AGENT_BIN" ] || [ ! -x "$RUST_AGENT_BIN" ]; then
  echo "build-release-target: rodent-agent binary not found or not executable: $RUST_AGENT_BIN" >&2
  exit 1
fi

case "$VERSION" in
  v*) echo "build-release-target: pass the version without a leading 'v' (e.g. 0.1.0-beta.2)" >&2; exit 2 ;;
  *[!0-9A-Za-z.+-]*) echo "build-release-target: invalid version '$VERSION'" >&2; exit 2 ;;
esac
case "${GOOS}/${GOARCH}" in
  linux/amd64|linux/arm64|darwin/amd64|darwin/arm64) ;;
  *) echo "build-release-target: unsupported target ${GOOS}/${GOARCH}" >&2; exit 2 ;;
esac

for required in LICENSE README.md CHANGELOG.md SECURITY.md CONTRIBUTING.md CODE_OF_CONDUCT.md; do
  if [ ! -f "$required" ]; then
    echo "build-release-target: missing $required" >&2
    exit 1
  fi
done
if [ ! -d experiments ] || [ ! -d docs ]; then
  echo "build-release-target: missing experiments or docs directory" >&2
  exit 1
fi

mkdir -p "$OUT"
name="rodent_${VERSION}_${GOOS}_${GOARCH}"
stage="${OUT}/${name}"
rm -rf "$stage"
mkdir -p "$stage"

build_one() {
  local pkg="$1" out="$2" ldflag="$3"
  CGO_ENABLED=0 GOOS="$GOOS" GOARCH="$GOARCH" go build \
    -trimpath \
    -ldflags "-s -w -X ${ldflag}=${VERSION}" \
    -o "$out" "$pkg"
}

build_one ./cmd/rodent "$stage/rodent" "github.com/crqch/rodent/internal/cli.Version"
build_one ./cmd/rodentd "$stage/rodentd" "github.com/crqch/rodent/internal/daemon.Version"
build_one ./cmd/rodent-harness "$stage/rodent-harness" "main.version"
install -m 755 "$RUST_AGENT_BIN" "$stage/rodent-agent"

cp LICENSE README.md CHANGELOG.md SECURITY.md CONTRIBUTING.md CODE_OF_CONDUCT.md Dockerfile .dockerignore "$stage/"
cp -R experiments docs .devcontainer "$stage/"
# Never ship local run artifacts if someone copied them into experiments/.
rm -rf "$stage/experiments/runs" "$stage/experiments/workspaces"

tar -C "$OUT" -czf "${OUT}/${name}.tar.gz" "$name"
rm -rf "$stage"
echo "built ${OUT}/${name}.tar.gz"
