"""Print only the lines of the captured output that fit the allowed format.

usage: proof_filter.py OUTPUT_FILE SECRET ALLOWED_FILE
ALLOWED_FILE gets the lines that fit; it stays empty when the output is too large
or when the made-up secret is in it. The proof checks read only this file.
Exit code: 0 = every line fits, 1 = some lines do not fit or the output is too large
(nothing of the text is printed), 2 = the made-up secret is in the output (nothing is printed).
"""
import os
import re
import sys

LIMIT = 1 << 20
HEX = r"(?:0x[0-9a-f]{1,16}|unavailable)"
NUM = r"(?:-?[0-9]{1,10}|unavailable)"
FUNCTION = r"(?:other|unavailable|[A-Za-z0-9_./*()\[\]$-]{1,200})"
LINES = [
    r'crash-capture: kernel=[0-9A-Za-z._+~-]{1,64} cpu="[A-Za-z0-9 .@+_-]{1,64}" flags=[a-z0-9_,]{1,150} core_limit=(?:[0-9]{1,20}|unlimited|unavailable)',
    r"crash-capture: cores found=[0-9]{1,4} matching=[0-9]{1,4} unverified=[0-9]{1,4} unreadable=[0-9]{1,4}",
    rf"crash-capture: core [0-9]: size=[0-9]{{1,12}} at_limit=(?:yes|no) signal={NUM} code={NUM} thread={NUM} threads={NUM}",
    rf"crash-capture: core [0-9]: pc={HEX} sp={HEX}",
    rf"crash-capture: core [0-9]: gsignal low={HEX} high={HEX} guard={HEX} saved_pc={HEX} saved_sp={HEX}",
    rf"crash-capture: core [0-9]: frame [0-9]{{1,2}} {FUNCTION} pc={HEX}(?: handler_signal={NUM})?",
    r"crash-capture: core [0-9]: not readable",
    r"crash-capture: reported=[0-9] inspection=(?:complete|incomplete)",
    r"crash-capture: (?:setup unavailable|setup failed|info unavailable|command could not start|core limit unavailable"
    r"|core limit not restored|capture failed|cleanup incomplete|report not usable|gdb install failed \((?:os|time|network|apt)\))",
]
GRAMMAR = [re.compile(line) for line in LINES]


def main(path, secret, allowed):
    open(allowed, "w").close()
    if os.path.getsize(path) > LIMIT:
        print(f"output withheld: more than {LIMIT} bytes")
        return 1
    with open(path, "rb") as handle:
        data = handle.read(LIMIT + 1)
    if len(data) > LIMIT:
        print(f"output withheld: more than {LIMIT} bytes")
        return 1
    if secret.encode() in data:
        print("output withheld: the made-up secret is in the captured output")
        return 2
    odd, fits = 0, []
    for line in data.decode("utf-8", "replace").splitlines():
        if len(line) <= 400 and line.isascii() and any(rule.fullmatch(line) for rule in GRAMMAR):
            fits.append(line)
        else:
            odd += 1
    for line in fits:
        print(line)
    with open(allowed, "w") as handle:
        handle.write("".join(line + "\n" for line in fits))
    if odd:
        print(f"{odd} captured lines did not fit the format; their text is not printed")
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(*sys.argv[1:4]))
