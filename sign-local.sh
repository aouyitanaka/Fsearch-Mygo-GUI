#!/usr/bin/env bash
# Re-sign the LOCAL app bundles in build/ with a self-signed certificate so
# macOS TCC keys Full Disk Access to a stable identity across rebuilds.
#
# The published DMGs are built and ad-hoc signed by `go tool mygo build`
# BEFORE this runs, so they stay ad-hoc and open on any Mac. Only the .app
# directories are re-signed here, for running on this machine.
#
# Override the certificate with LOCAL_SIGN_IDENTITY=<name>. On a machine that
# has no such identity, this script is a no-op: the ad-hoc build is still
# valid, it just won't keep its TCC grant across a rebuild.
set -euo pipefail

root="$(cd "$(dirname "$0")" && pwd)"
cd "$root"

if [[ "$(uname -s)" != "Darwin" ]]; then
  echo "Local signing is macOS-only; leaving apps ad-hoc." >&2
  exit 0
fi

for cmd in codesign security; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "missing command: $cmd" >&2
    exit 1
  fi
done

identity="${LOCAL_SIGN_IDENTITY:-PingPlace}"

# A missing certificate must not break the build: the DMG for publishing is
# ad-hoc anyway, and an ad-hoc app still runs (it just loses its TCC grant on
# the next rebuild).
if ! security find-identity -v -p codesigning 2>/dev/null | grep -q "\"$identity\""; then
  echo "==> No local signing identity '$identity' found; leaving apps ad-hoc."
  exit 0
fi

for variant in darwin-arm64 darwin-universal; do
  app="$root/build/$variant/Fsearch-Mygo-GUI.app"
  if [[ ! -d "$app" ]]; then
    echo "missing: $app" >&2
    exit 1
  fi
  bin="$app/Contents/Resources/fsearch"

  echo "==> Signing $variant app with '$identity'"
  # Sign from the inside out. The daemon runs Contents/Resources/fsearch,
  # so that binary needs the stable identity too; codesign --deep does NOT
  # reach bare Mach-O files under Contents/Resources. The outer app must be
  # signed last so its CodeResources seals the already-signed nested binary.
  codesign --force --sign "$identity" "$bin"
  codesign --force --deep --sign "$identity" "$app"

  codesign --verify --deep --strict "$app"
  printf '    app:      '
  codesign -dvv "$app" 2>&1 | grep -m1 '^Authority='
  printf '    fsearch:  '
  codesign -dvv "$bin" 2>&1 | grep -m1 '^Authority='
done
