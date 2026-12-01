#!/bin/sh
# Runs the packaged zalki binary of this machine's architecture: its version
# and its --help. Usage: sh scripts/package-smoke.sh DIST_DIRECTORY [VERSION]
# Without VERSION it is read from the archive name. Only macOS can run the
# packaged darwin binary; on any other system the check says so and stops.
set -eu

if [ "$#" -lt 1 ] || [ "$#" -gt 2 ]; then
  echo 'Usage: sh scripts/package-smoke.sh DIST_DIRECTORY [EXPECTED_VERSION]' >&2
  exit 2
fi
if [ "$(uname -s)" != Darwin ]; then
  echo 'Native macOS package smoke check skipped: this is not macOS.'
  exit 0
fi
release_dir=$(CDPATH='' cd "$1" && pwd)
release_version=${2:-}
case "$(uname -m)" in
  arm64) native_arch=arm64 ;;
  x86_64) native_arch=amd64 ;;
  *) echo 'Unsupported macOS test architecture' >&2; exit 1 ;;
esac
set -- "$release_dir"/zalki_*_darwin_"$native_arch".tar.gz
if [ "$#" -ne 1 ] || [ ! -f "$1" ]; then
  echo "Expected exactly one packaged darwin $native_arch archive" >&2
  exit 1
fi
archive=$1
archive_version=${archive##*/}
archive_version=${archive_version#zalki_}
archive_version=${archive_version%_darwin_"$native_arch".tar.gz}
if [ -n "$release_version" ] && [ "$release_version" != "$archive_version" ]; then
  echo 'Packaged archive version does not match the release version' >&2
  exit 1
fi
release_version=$archive_version

task_tmp=$(mktemp -d "${TMPDIR:-/tmp}/zalki-smoke.XXXXXX")
trap 'rm -rf "$task_tmp"' EXIT HUP INT TERM
tar -xzf "$archive" -C "$task_tmp" zalki
actual_version=$(ZALKI_LOG_LEVEL=off "$task_tmp/zalki" version)
case "$actual_version" in
  "$release_version"|"$release_version"+*) ;;
  *) echo 'Packaged binary reports the wrong version' >&2; exit 1 ;;
esac
ZALKI_LOG_LEVEL=off "$task_tmp/zalki" --help > "$task_tmp/help"
grep -Fq 'Local messaging' "$task_tmp/help"
echo "Native macOS $native_arch package smoke check passed."
