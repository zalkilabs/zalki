"""Read one core of the zalki command line inside GDB and write typed fields.

capture.py starts GDB with this file. The file path of the output comes from
DIAGNOSTIC_JSON. This script writes numbers, addresses and function names only;
capture.py checks every field again and prints nothing else.
"""
import json
import os

import gdb

UNAVAILABLE = "unavailable"
MAX_FRAMES = 32


def read(get, convert):
    try:
        return convert(get())
    except (gdb.error, ValueError, TypeError, OverflowError, RuntimeError):
        return UNAVAILABLE


def address(value):
    value = int(value)
    if value < 0 or value >= 2**64:
        return UNAVAILABLE
    return hex(value)


def small_int(value):
    value = int(value)
    return value if -(2**31) <= value < 2**31 else UNAVAILABLE


def name(value):
    return value if isinstance(value, str) and 0 < len(value) <= 191 else UNAVAILABLE


def function_for_pc(value):
    block = gdb.block_for_pc(int(value))
    while block is not None:
        if block.function is not None:
            return name(block.function.name)
        block = block.superblock
    return UNAVAILABLE


def signal_stack(lwp):
    """The saved gsignal fields of the Go thread with this LWP."""
    empty = {key: UNAVAILABLE for key in ("lo", "hi", "guard", "sched_pc", "sched_sp")}
    try:
        current = gdb.parse_and_eval("'runtime.allm'")
        for _ in range(512):
            if not int(current):
                break
            thread = current.dereference()
            if int(thread["procid"]) == lwp and int(thread["gsignal"]):
                signal = thread["gsignal"].dereference()
                return {
                    "lo": read(lambda: signal["stack"]["lo"], address),
                    "hi": read(lambda: signal["stack"]["hi"], address),
                    "guard": read(lambda: signal["stackguard0"], address),
                    "sched_pc": read(lambda: signal["sched"]["pc"], address),
                    "sched_sp": read(lambda: signal["sched"]["sp"], address),
                }
            current = thread["alllink"]
    except (gdb.error, ValueError, TypeError, RuntimeError):
        pass
    return empty


def frames_of(first):
    frames = []
    frame = first
    while frame is not None and len(frames) < MAX_FRAMES:
        function = read(frame.name, name)
        item = {"function": function, "pc": read(frame.pc, address)}
        if function in ("runtime.sigtrampgo", "runtime.sighandler"):
            item["handler_signal"] = read(lambda: frame.read_var("sig"), small_int)
        frames.append(item)
        try:
            frame = frame.older()
        except gdb.error:
            break
    return frames


selected = gdb.selected_thread()
if selected is None:
    raise RuntimeError("no core thread")
lwp = int(selected.ptid[1])
newest = gdb.newest_frame()
report = {
    "signal": read(lambda: gdb.parse_and_eval("$_siginfo.si_signo"), small_int),
    "code": read(lambda: gdb.parse_and_eval("$_siginfo.si_code"), small_int),
    "thread": lwp,
    "threads": len(gdb.selected_inferior().threads()),
    "pc": read(newest.pc, address),
    "sp": read(lambda: newest.read_register("sp"), address),
    "gsignal": signal_stack(lwp),
    "frames": frames_of(newest),
}
with open(os.environ["DIAGNOSTIC_JSON"], "x", encoding="ascii") as output:
    json.dump(report, output)
