#!/usr/bin/env bash
# Proof of the crash capture on a real Linux Go core. It tests the capture; it does
# not reproduce the intermittent crash. The job prints only the capture output, and
# all failed checks together at the end.
set -euo pipefail
secret='made-up-secret-value-for-the-proof-4f9c1d'
out="$RUNNER_TEMP/proof-output.txt"
allowed="$RUNNER_TEMP/proof-allowed.txt"
pattern_before="$(cat /proc/sys/kernel/core_pattern)"
make build
set +e
python3 -I scripts/crash-capture/capture.py run --cli bin/zalki -- \
  bash scripts/crash-capture/proof-crash.sh "$secret" > "$out" 2>&1
code=$?
set -e
# The output stays in a private file. Only lines that fit the allowed format are printed
# (and none at all when the made-up secret is in it or the output is too large). The checks
# below read only the lines that fit, never the raw output.
set +e
python3 -I scripts/crash-capture/proof_filter.py "$out" "$secret" "$allowed"
filter=$?
set -e

hex='0x[0-9a-f]+'
failures=()
check() {
  local what=$1
  shift
  if ! "$@"; then failures+=("$what"); fi
}
has() { grep -Eq "$1" "$allowed"; }
lacks() { ! grep -Eq "$1" "$allowed"; }
# Only the signal number that a frame handled may be unavailable: optimized code can hide it.
no_missing_value() { ! sed 's/ handler_signal=unavailable$//' "$allowed" | grep -Eq 'unavailable'; }
secret_absent() { test "$filter" -ne 2; }
only_capture_lines() { test "$filter" -eq 0; }
stack_order() {
  python3 -I - "$allowed" <<'PY'
import re, sys
text = open(sys.argv[1]).read()
try:
    stack = re.search(r"^crash-capture: core 1: gsignal low=(0x[0-9a-f]+) high=(0x[0-9a-f]+) guard=(0x[0-9a-f]+) "
                      r"saved_pc=0x[0-9a-f]+ saved_sp=0x[0-9a-f]+$", text, re.M)
    where = re.search(r"^crash-capture: core 1: pc=0x[0-9a-f]+ sp=(0x[0-9a-f]+)$", text, re.M)
    low, high, guard = (int(value, 16) for value in stack.groups())
    sp = int(where.group(1), 16)
    ok = low < guard < high
except (AttributeError, ValueError):
    ok = False
if not ok:
    sys.exit(1)
print(f"proof: signal stack size {high - low}, guard offset {guard - low}, sp inside the signal stack: {low <= sp < high}")
PY
}
no_core_folder_left() { ! compgen -G "$RUNNER_TEMP/crash-cores.*" > /dev/null; }
pattern_restored() { test "$(cat /proc/sys/kernel/core_pattern)" = "$pattern_before"; }

if [ "$code" -eq 3 ]; then
  failures+=('the zalki command line was gone before the signal was sent')
else
  check 'the exit code of the command changed' test "$code" -eq 1
fi
check 'the made-up secret is in the output' secret_absent
check 'the output has lines that do not fit the allowed format' only_capture_lines
check 'a capture label that says failed, incomplete or not readable' lacks 'failed|incomplete|not readable|not usable'
check 'a value is unavailable' no_missing_value
check 'info line' has '^crash-capture: kernel=[0-9A-Za-z._+~-]+ cpu=".+" flags=[a-z0-9_,]+ core_limit=268435456$'
check 'core counts' has '^crash-capture: cores found=[0-9]+ matching=1 unverified=0 unreadable=0$'
check 'signal, thread and core size' has '^crash-capture: core 1: size=[0-9]+ at_limit=no signal=6 code=-?[0-9]+ thread=[0-9]+ threads=[0-9]+$'
check 'pc and sp' has "^crash-capture: core 1: pc=$hex sp=$hex\$"
check 'signal stack' has "^crash-capture: core 1: gsignal low=$hex high=$hex guard=$hex saved_pc=$hex saved_sp=$hex\$"
check 'a known Go function' has "^crash-capture: core 1: frame [0-9]+ (runtime|main|os|syscall)\\.[A-Za-z_(][^ ]* pc=$hex"
check 'report count' has '^crash-capture: reported=1 inspection=complete$'
check 'signal stack order' stack_order
check 'a core folder is left' no_core_folder_left
check 'the core pattern was not restored' pattern_restored

if [ "${#failures[@]}" -gt 0 ]; then
  printf 'PROOF FAILED, %d checks:\n' "${#failures[@]}" >&2
  printf '  - %s\n' "${failures[@]}" >&2
  exit 1
fi
echo 'proof: ok'
