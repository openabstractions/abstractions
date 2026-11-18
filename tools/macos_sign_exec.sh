#!/bin/sh
# Go's -exec program on macOS (ruling 2026-12-06, section 4): sign the test
# binary the way the product signs a development program, hardened runtime
# and library validation included, then run it. Program proof over XPC
# (identity ID-M6) needs that signature; nothing lowers the requirement.
# Helper programs a test builds sign through this script too:
#   macos_sign_exec.sh --sign-only PROGRAM
set -eu
only=
if [ "${1:-}" = "--sign-only" ]; then only=1; shift; fi
program=$1
codesign --force --sign - --options runtime,library \
    --identifier "org.openabstractions.test.$(basename "$program")" "$program" 2>/dev/null
codesign -dv "$program" 2>&1 | grep -E '^CodeDirectory .*flags=0x[0-9a-f]+\(.*library-validation.*\)' |
    grep -q runtime || { echo "macos_sign_exec: $program lacks runtime,library signing" >&2; exit 1; }
[ -n "$only" ] && exit 0
exec "$@"
