#!/usr/bin/env bash
# A controlled crash of the zalki command line for the capture proof: SIGABRT with
# GOTRACEBACK=crash, in a private folder, with a made-up secret in its environment.
# Everything the program prints, and every message of bash itself (it reports a
# program that dies from a signal), goes to private files. The script exits with 1,
# like a failed test run, or with 3 when the command line was gone before the signal.
set -u
secret=$1
work="$(mktemp -d "$RUNNER_TEMP/proof-crash.XXXXXXXX")"
exec 2>> "$work/script-stderr"
mkfifo "$work/stdin"
GOTRACEBACK=crash PROOF_SECRET="$secret" bin/zalki --state "$work/state" mcp \
  < "$work/stdin" > "$work/stdout" 2> "$work/stderr" &
pid=$!
exec 3> "$work/stdin"
sleep 3
kill -0 "$pid" || exit 3
kill -ABRT "$pid"
wait "$pid"
rm -rf "$work"
exit 1
