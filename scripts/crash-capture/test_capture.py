import contextlib
import io
import json
import os
import resource
import signal
import stat
import struct
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

import capture

HERE = os.path.dirname(os.path.abspath(__file__))
SECRET = "ghs_MADE_UP_SECRET_VALUE_0123456789"
START = 0x400000
BUILD_ID = b"made-up-go-build-id/AAAA/BBBB"
FUNCTIONS = ["runtime.abort", "runtime.sigtrampgo", "runtime.dieFromSignal", "main.main",
             "github.com/zalkilabs/zalki/internal/bus.(*Store).Update"]


def slurp(path, mode="r"):
    with open(path, mode) as handle:
        return handle.read()


def spit(path, data, mode="w"):
    with open(path, mode) as handle:
        handle.write(data)


def pad(data):
    return data + b"\x00" * (-len(data) % 4)


def go_image(build_id, gnu_id=None):
    """The first bytes of a Go executable: ELF header, one PT_NOTE with the build id notes (None leaves a note out)."""
    note = b""
    if build_id is not None:
        note += struct.pack("<III", 4, len(build_id), 4) + b"Go\x00\x00" + pad(build_id)
    if gnu_id is not None:
        note += struct.pack("<III", 4, len(gnu_id), 3) + b"GNU\x00" + pad(gnu_id)
    header = b"\x7fELF\x02\x01\x01" + b"\x00" * 9 + struct.pack("<HHIQQQIHHHHHH", 2, 62, 1, 0, 64, 0, 0, 64, 56, 1, 64, 0, 0)
    head = struct.pack("<IIQQQQQQ", 4, 4, 120, 0, 0, len(note), len(note), 4)
    return header + head + note


def write_cli(path, build_id=BUILD_ID, names=FUNCTIONS, gnu_id=None):
    image = bytearray(go_image(build_id, gnu_id).ljust(4096, b"\x00"))
    strings = b"\x00" + b"\x00".join(name.encode() for name in names) + b"\x00"
    symbols, at = b"\x00" * 24, 1
    for name in names:
        symbols += struct.pack("<IBBHQQ", at, 0x12, 0, 1, 0, 0)
        at += len(name) + 1
    symtab_at = len(image)
    strtab_at = symtab_at + len(symbols)
    table_at = strtab_at + len(strings)
    sections = b"\x00" * 64
    sections += struct.pack("<IIQQQQIIQQ", 0, 2, 0, 0, symtab_at, len(symbols), 2, 1, 8, 24)
    sections += struct.pack("<IIQQQQIIQQ", 0, 3, 0, 0, strtab_at, len(strings), 0, 0, 1, 0)
    struct.pack_into("<Q", image, 40, table_at)
    struct.pack_into("<HHH", image, 58, 64, 3, 0)
    with open(path, "wb") as handle:
        handle.write(bytes(image) + symbols + strings + sections)
    os.chmod(path, 0o755)


def write_core(path, exe, build_id=BUILD_ID, environment=SECRET, with_page=True, gnu_id=None):
    """A made-up core: one NT_FILE note naming exe, the first page of the executable, and an environment block."""
    rows = struct.pack("<QQ", 1, 4096) + struct.pack("<QQQ", START, START + 4096, 0) + exe.encode() + b"\x00"
    note = struct.pack("<III", 5, len(rows), 0x46494C45) + pad(b"CORE\x00") + pad(rows)
    pages = [(START, go_image(build_id, gnu_id).ljust(4096, b"\x00"))] if with_page else []
    pages.append((0x7F0000000000, ("HOME=/home/runner\x00GITHUB_TOKEN=" + environment + "\x00").encode().ljust(4096, b"\x00")))
    count = 1 + len(pages)
    data_at = 64 + 56 * count + len(note)
    heads = struct.pack("<IIQQQQQQ", 4, 0, 64 + 56 * count, 0, 0, len(note), len(note), 4)
    body = b""
    for address, page in pages:
        heads += struct.pack("<IIQQQQQQ", 1, 4, data_at + len(body), address, 0, len(page), len(page), 4096)
        body += page
    header = b"\x7fELF\x02\x01\x01" + b"\x00" * 9 + struct.pack("<HHIQQQIHHHHHH", 4, 62, 1, 0, 64, 0, 0, 64, 56, count, 0, 0, 0)
    with open(path, "wb") as handle:
        handle.write(header + heads + note + body)


def good_report(**changes):
    report = {"signal": 5, "code": 128, "thread": 2869, "threads": 9, "pc": "0x5ae07731e1d5", "sp": "0x5ae077330af0",
              "gsignal": {"lo": "0xc000100000", "hi": "0xc000108000", "guard": "0xc000100390",
                          "sched_pc": "0x4a1b2c", "sched_sp": "0xc000107f00"},
              "frames": [{"function": "runtime.abort", "pc": "0x4a1b2c"},
                         {"function": "runtime.sigtrampgo", "pc": "0x4a1b3d", "handler_signal": 2},
                         {"function": "main.main", "pc": "0x4b0000"}]}
    report.update(changes)
    return report


class Fake(capture.System):
    """A machine without root: the core pattern is a string, GDB is a script of the test."""

    def __init__(self, gdb=None):
        self.pattern = b"|/usr/share/apport/apport -p%p %s %c %d %P %E"
        self.writes, self.gdb_calls = [], 0
        self.fail_write = self.break_readback = False
        self.gdb_path = gdb

    def read_pattern(self):
        return self.pattern

    def write_pattern(self, value):
        self.writes.append(value)
        if self.fail_write:
            raise OSError("no sudo")
        if not (self.break_readback and len(self.writes) == 1):
            self.pattern = value

    def gdb(self, deadline, temp_root):
        self.gdb_calls += 1
        return self.gdb_path


def write_gdb(path, reports=None, log=None, sleep=0, noise=""):
    """A fake GDB. It writes a report for the core named last on its command line, and talks too much."""
    code = f'''#!{sys.executable}
import json, os, sys, time
log = {log!r}
if log:
    with open(log, "a") as handle:
        handle.write(json.dumps({{"argv": sys.argv[1:], "env": sorted(os.environ)}}) + "\\n")
sys.stdout.write({noise!r} + repr(dict(os.environ)))
sys.stderr.write({noise!r} + repr(dict(os.environ)))
time.sleep({sleep})
reports = {reports!r}
name = os.path.basename(sys.argv[-1])
report = reports.get(name, reports.get("*"))
if report is not None:
    with open(os.environ["DIAGNOSTIC_JSON"], "x") as out:
        json.dump(report, out)
'''
    with open(path, "w") as handle:
        handle.write(code)
    os.chmod(path, 0o755)


class Base(unittest.TestCase):
    def setUp(self):
        before = resource.getrlimit(resource.RLIMIT_CORE)
        self.addCleanup(lambda: self.assertEqual(resource.getrlimit(resource.RLIMIT_CORE), before))
        self.dir = tempfile.mkdtemp(prefix="cc-test.")
        self.addCleanup(lambda: subprocess.run(["rm", "-rf", self.dir], check=True))
        self.temp = os.path.join(self.dir, "temp")
        os.mkdir(self.temp)
        self.cli = os.path.join(self.dir, "zalki")
        write_cli(self.cli)
        self.gdb = os.path.join(self.dir, "gdb")
        self.log = os.path.join(self.dir, "gdb.log")
        write_core(os.path.join(self.dir, "good.core"), os.path.realpath(self.cli))

    def run_capture(self, command, system, **env):
        """Run the capture and return (exit code, everything written to stdout or stderr, also by programs it starts)."""
        out = io.StringIO()
        files = []
        saved = [os.dup(1), os.dup(2)]
        try:
            for number in (1, 2):
                handle = tempfile.TemporaryFile(mode="w+b")
                files.append(handle)
                os.dup2(handle.fileno(), number)
            with contextlib.redirect_stdout(out), mock.patch.dict(os.environ, {"GITHUB_TOKEN": SECRET, **env}):
                code = capture.run(command, self.cli, system, self.temp)
        finally:
            for number, fd in zip((1, 2), saved):
                os.dup2(fd, number)
                os.close(fd)
            text = out.getvalue()
            for handle in files:
                handle.seek(0)
                text += handle.read().decode("utf-8", "replace")
                handle.close()
        return code, text

    def crash_command(self, *cores, code=1):
        """A command that leaves cores in the private folder (made-up crash), then fails."""
        copies = " ".join(f'cp "{source}" "$(ls -d {self.temp}/crash-cores.*)/{name}";' for name, source in cores)
        return ["sh", "-c", f"{copies} exit {code}"]

    def assert_clean(self, system):
        self.assertEqual(os.listdir(self.temp), [] if not os.path.exists(os.path.join(self.temp, "crash-gdb")) else [])
        self.assertTrue(system.pattern.startswith(b"|/usr/share/apport/apport"), system.pattern)


class InfoLine(Base):
    def test_only_the_fixed_fields_are_read(self):
        proc = os.path.join(self.dir, "proc")
        os.mkdir(proc)
        with open(os.path.join(proc, "cpuinfo"), "w") as handle:
            handle.write("processor\t: 0\nvendor_id\t: GenuineIntel\nmodel name\t: Intel(R) Xeon(R) Platinum 8370C CPU @ 2.80GHz\n"
                         "flags\t\t: fpu vme avx2 avx512f avx512bw amx_tile ssbd hostname=build-01 secret\nserial\t: 1234\n")
        line = capture.info_line(268435456, proc=proc, release="6.17.0-1010-azure")
        self.assertEqual(line, 'kernel=6.17.0-1010-azure cpu="Intel Xeon Platinum 8370C CPU @ 2.80GHz" '
                                'flags=avx2,avx512f,avx512bw,amx_tile core_limit=268435456')
        for word in ("hostname", "build-01", "serial", "GenuineIntel", "ssbd", "secret"):
            self.assertNotIn(word, line)

    def test_odd_values_become_unavailable(self):
        proc = os.path.join(self.dir, "proc")
        os.mkdir(proc)
        with open(os.path.join(proc, "cpuinfo"), "w") as handle:
            handle.write("model name\t: Evil\x00CPU é `id` $(x)\nflags\t: nothing\n")
        line = capture.info_line(resource.RLIM_INFINITY, proc=proc, release="6.1\nSECRET")
        self.assertEqual(line, 'kernel=unavailable cpu="unavailable" flags=none core_limit=unlimited')
        self.assertEqual(capture.info_line(None, proc=os.path.join(self.dir, "missing"), release="6.1"),
                         'kernel=6.1 cpu="unavailable" flags=none core_limit=unavailable')


class Setup(Base):
    def test_passing_command_starts_no_apt_and_no_gdb(self):
        system = Fake(self.gdb)
        with mock.patch.object(capture, "run_limited", side_effect=AssertionError("started a program")):
            code, out = self.run_capture(["true"], system)
        self.assertEqual(code, 0)
        self.assertEqual(system.gdb_calls, 0)
        self.assertEqual(len(system.writes), 2)  # the private folder, then the old pattern back
        self.assertRegex(out, r"^crash-capture: kernel=\S+ cpu=\".*\" flags=\S+ core_limit=\d+\n$")
        self.assert_clean(system)

    def test_the_limit_is_one_gib_but_not_more_than_the_hard_limit_or_an_eighth_of_the_free_space(self):
        gib = 1024 ** 3
        free = lambda amount: mock.patch.object(capture.shutil, "disk_usage", return_value=mock.Mock(free=amount))
        with free(100 * gib):
            self.assertEqual(capture.core_limit(self.dir, resource.RLIM_INFINITY), gib)
            self.assertEqual(capture.core_limit(self.dir, 5 * 1024 * 1024), 5 * 1024 * 1024)
        with free(3 * gib):
            self.assertEqual(capture.core_limit(self.dir, resource.RLIM_INFINITY), 3 * gib // 8)
        with mock.patch.object(capture.shutil, "disk_usage", side_effect=OSError("no")):
            self.assertEqual(capture.core_limit(self.dir, resource.RLIM_INFINITY), gib)

    def test_the_command_gets_the_limit_and_the_same_environment(self):
        system = Fake(self.gdb)
        before = resource.getrlimit(resource.RLIMIT_CORE)
        result = os.path.join(self.dir, "child.json")
        program = ("import os,resource,json;"
                   f"json.dump([resource.getrlimit(resource.RLIMIT_CORE), sorted(os.environ.items())], open({result!r}, 'w'))")
        with mock.patch.dict(os.environ, {"GITHUB_TOKEN": SECRET}), \
                mock.patch.object(capture.shutil, "disk_usage", return_value=mock.Mock(free=100 * 1024 ** 3)):
            expected = sorted(os.environ.items())
            code, _ = self.run_capture([sys.executable, "-c", program], system)
        with open(result) as handle:
            limit, environment = json.load(handle)
        self.assertEqual(code, 0)
        self.assertEqual(limit[0], 1073741824)
        self.assertEqual([tuple(item) for item in environment], expected)
        self.assertEqual(resource.getrlimit(resource.RLIMIT_CORE), before)

    def test_a_failed_setup_keeps_the_result_and_runs_the_command(self):
        for name, change in (("write", {"fail_write": True}), ("readback", {"break_readback": True})):
            with self.subTest(name):
                system = Fake(self.gdb)
                for key, value in change.items():
                    setattr(system, key, value)
                code, out = self.run_capture(["sh", "-c", "exit 4"], system)
                self.assertEqual(code, 4)
                self.assertIn("crash-capture: setup failed\n", out)
                self.assertNotIn("core found", out)
                self.assertEqual(system.gdb_calls, 0)
                self.assertEqual(os.listdir(self.temp), [])
                self.assertTrue(system.pattern.startswith(b"|/usr/share/apport/apport"))

    def test_a_failing_setrlimit_runs_the_command_without_the_limit_and_cleans_up(self):
        system = Fake(self.gdb)
        with mock.patch.object(capture.resource, "setrlimit", side_effect=OSError("no limit")):
            code, out = self.run_capture(["sh", "-c", "exit 4"], system)
        self.assertEqual(code, 4)
        self.assertIn("crash-capture: core limit unavailable\n", out)
        self.assertEqual(len(system.writes), 2)
        self.assert_clean(system)

    def test_cleanup_runs_when_the_command_runner_raises(self):
        system = Fake(self.gdb)
        with mock.patch.object(capture, "run_command", side_effect=RuntimeError("boom")), self.assertRaises(RuntimeError):
            self.run_capture(["true"], system)
        self.assertEqual(len(system.writes), 2)
        self.assert_clean(system)

    def test_no_runner_temp_or_a_long_one_means_no_setup(self):
        system = Fake(self.gdb)
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            self.assertEqual(capture.run(["sh", "-c", "exit 5"], self.cli, system, ""), 5)
        self.assertIn("setup unavailable", out.getvalue())
        long = os.path.join(self.dir, "x" * 90)
        os.mkdir(long)
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            self.assertEqual(capture.run(["sh", "-c", "exit 6"], self.cli, system, long), 6)
        self.assertIn("setup failed", out.getvalue())
        self.assertEqual(system.writes, [])
        self.assertEqual(os.listdir(long), [])

    def test_the_pattern_goes_to_sudo_tee_as_data(self):
        calls = []
        with mock.patch.object(subprocess, "run", side_effect=lambda *a, **k: calls.append((a, k))):
            capture.System().write_pattern(b"|/bin/sh -c 'echo $(id)'; core.%e.%p")
        argv = calls[0][0][0]
        self.assertEqual(argv, ["sudo", "-n", "--", "/usr/bin/tee", "/proc/sys/kernel/core_pattern"])
        self.assertEqual(calls[0][1]["input"], b"|/bin/sh -c 'echo $(id)'; core.%e.%p\n")
        self.assertNotIn("shell", calls[0][1])

    def test_the_exact_workflow_entry_runs_in_isolated_mode(self):
        script = os.path.join(HERE, "capture.py")
        env = {"PATH": os.environ["PATH"], "HOME": self.dir}
        for exit_code in (0, 3):
            done = subprocess.run([sys.executable, "-I", script, "run", "--cli", self.cli, "--", "sh", "-c", f"exit {exit_code}"],
                                  env=env, capture_output=True, text=True, timeout=60)
            self.assertEqual(done.returncode, exit_code, done.stderr)
            self.assertIn("crash-capture: setup unavailable", done.stdout)
            self.assertIn("crash-capture: kernel=", done.stdout)
        bad = subprocess.run([sys.executable, "-I", script, "run"], env=env, capture_output=True, text=True, timeout=60)
        self.assertEqual(bad.returncode, 2)


class Reading(Base):
    def crash(self, system, cores, **options):
        write_gdb(self.gdb, log=self.log, **options)
        system.gdb_path = self.gdb
        return self.run_capture(self.crash_command(*cores, code=7), system)

    def test_a_command_killed_by_signal_5_exits_with_133_and_its_core_is_read(self):
        write_gdb(self.gdb, log=self.log, reports={"*": good_report()})
        system = Fake(self.gdb)
        system.gdb_path = self.gdb
        copy = f'cp "{os.path.join(self.dir, "good.core")}" "$(ls -d {self.temp}/crash-cores.*)/core.zalki.4242";'
        code, out = self.run_capture(["sh", "-c", f"{copy} ulimit -c 0; kill -TRAP $$"], system)  # no real core of sh
        self.assertEqual(code, 133)
        self.assertIn("signal=5 code=128 ", out)
        self.assertIn("cores found=1 matching=1 unverified=0 unreadable=0\n", out)
        self.assertIn("reported=1 inspection=complete\n", out)

    def test_a_made_up_crash_prints_typed_fields_and_no_secret(self):
        hostile = good_report(frames=[
            {"function": "runtime.abort", "pc": "0x4a1b2c"},
            {"function": "GITHUB_TOKEN=" + SECRET, "pc": "0x1"},
            {"function": "evil.function", "pc": "/home/runner/work/secret/path"},
            {"function": "main.main\nGITHUB_TOKEN=" + SECRET, "pc": "0x2"}],
            environment=SECRET, arguments=["--token", SECRET], memory="AAAA", sp="0x5ae0\n" + SECRET)
        hostile["gsignal"]["lo"] = SECRET
        hostile["threads"] = True
        system = Fake()
        code, out = self.crash(system, [("core.zalki.4242", os.path.join(self.dir, "good.core"))],
                               reports={"*": hostile}, noise=SECRET + " ")
        self.assertEqual(code, 7)
        self.assertNotIn(SECRET, out)
        self.assertNotIn("/home/runner", out)
        self.assertIn("cores found=1 matching=1 unverified=0 unreadable=0\n", out)
        self.assertIn("core 1: size=", out)
        self.assertIn("signal=5 code=128 thread=2869 threads=unavailable\n", out)
        self.assertIn("core 1: pc=0x5ae07731e1d5 sp=unavailable\n", out)
        self.assertIn("gsignal low=unavailable high=0xc000108000 guard=0xc000100390", out)
        self.assertIn("frame 0 runtime.abort pc=0x4a1b2c\n", out)
        self.assertIn("frame 1 other pc=0x1\n", out)
        self.assertIn("frame 2 other pc=unavailable\n", out)
        self.assertIn("frame 3 other pc=0x2\n", out)
        self.assertIn("reported=1 inspection=complete\n", out)
        self.assert_clean(system)
        self.assertEqual(os.listdir(self.temp), [])

    def test_gdb_runs_with_a_small_fixed_environment_and_safe_options(self):
        system = Fake()
        self.crash(system, [("core.zalki.4242", os.path.join(self.dir, "good.core"))], reports={"*": good_report()})
        call = json.loads(slurp(self.log).splitlines()[0])
        names = [name for name in call["env"] if not name.startswith("__CF")]  # macOS adds one
        self.assertEqual(names, ["DEBUGINFOD_URLS", "DIAGNOSTIC_JSON", "HOME", "LC_ALL", "PATH"])
        for option in ("set auto-load off", "set debuginfod enabled off"):
            self.assertIn(option, call["argv"])
        self.assertIn("-nx", call["argv"])
        self.assertIn("-batch", call["argv"])
        self.assertEqual(call["argv"][-2], os.path.realpath(self.cli))
        self.assertTrue(call["argv"][-1].endswith("/core.zalki.4242"))

    def test_the_core_must_belong_to_this_build(self):
        other_path = os.path.join(self.dir, "other.core")
        write_core(other_path, "/somewhere/else/zalki")
        other_build = os.path.join(self.dir, "other-build.core")
        write_core(other_build, os.path.realpath(self.cli), build_id=b"another-build-id")
        good = os.path.join(self.dir, "good.core")
        cut = os.path.join(self.dir, "cut.core")
        spit(cut, slurp(good, "rb")[:-100], "wb")
        system = Fake()
        code, out = self.crash(system, [
            ("core.zalki.1", other_path), ("core.zalki.2", other_build), ("core.zalki.3", cut),
            ("core.zalki.test.4", good), ("core.zalki.5", good), ("core.other.6", good)],
            reports={"*": good_report()})
        self.assertEqual(code, 7)
        self.assertIn("cores found=6 matching=1 unverified=0 unreadable=1\n", out)
        self.assertEqual(out.count("core 1: size="), 1)
        self.assertIn("reported=1 inspection=incomplete\n", out)  # one core was cut off

    def test_at_most_three_matching_cores_are_read_and_the_rest_is_said(self):
        good = os.path.join(self.dir, "good.core")
        system = Fake()
        reports = {f"core.zalki.{n}": good_report(thread=100 + n, sp=f"0x{n}000") for n in range(1, 6)}
        code, out = self.crash(system, [(f"core.zalki.{n}", good) for n in range(1, 6)], reports=reports)
        self.assertIn("cores found=5 matching=5 unverified=0 unreadable=0\n", out)
        self.assertEqual(out.count("frame 0 runtime.abort"), 3)
        self.assertIn("reported=3 inspection=incomplete\n", out)
        for n in (1, 2, 3):  # the fields of one core stay together
            self.assertIn(f"thread={100 + n} threads=9\n", out)
            self.assertIn(f"sp=0x{n}000\n", out)

    def test_a_core_without_a_comparable_build_id_starts_neither_apt_nor_gdb(self):
        no_page = os.path.join(self.dir, "no-page.core")
        write_core(no_page, os.path.realpath(self.cli), with_page=False)
        no_notes = os.path.join(self.dir, "no-notes.core")
        write_core(no_notes, os.path.realpath(self.cli), build_id=None)
        for name, source, cli_change in (("no first page", no_page, {}), ("no note in the core", no_notes, {}),
                                         ("no note in the CLI", os.path.join(self.dir, "good.core"), {"build_id": None})):
            with self.subTest(name):
                write_cli(self.cli, **cli_change)
                system = Fake(self.gdb)
                with mock.patch.object(capture, "run_limited", side_effect=AssertionError("started a program")):
                    code, out = self.run_capture(self.crash_command(("core.zalki.1", source), code=7), system)
                self.assertEqual(code, 7)
                self.assertEqual(system.gdb_calls, 0)
                self.assertIn("cores found=1 matching=0 unverified=1 unreadable=0\n", out)
                self.assertIn("reported=0 inspection=incomplete\n", out)
                self.assertNotIn("core 1", out)
                self.assert_clean(system)

    def test_either_build_id_note_can_bind_the_core(self):
        gnu = b"made-up-gnu-build-id-0123"
        write_cli(self.cli, build_id=BUILD_ID, gnu_id=gnu)
        only_gnu = os.path.join(self.dir, "only-gnu.core")
        write_core(only_gnu, os.path.realpath(self.cli), build_id=None, gnu_id=gnu)
        wrong_gnu = os.path.join(self.dir, "wrong-gnu.core")
        write_core(wrong_gnu, os.path.realpath(self.cli), build_id=None, gnu_id=b"another-gnu-id")
        system = Fake()
        code, out = self.crash(system, [("core.zalki.1", only_gnu), ("core.zalki.2", wrong_gnu)], reports={"*": good_report()})
        self.assertIn("cores found=2 matching=1 unverified=0 unreadable=0\n", out)
        self.assertEqual(out.count("frame 0 runtime.abort"), 1)
        self.assertIn("reported=1 inspection=complete\n", out)

    def test_a_real_length_go_build_id_binds_and_conflicts_are_found(self):
        real = b"/".join(bytes([65 + n]) * 20 for n in range(4))  # four parts of 20 characters: 83 bytes
        self.assertEqual(len(real), 83)
        gnu = b"made-up-gnu-build-id-0123"
        write_cli(self.cli, build_id=real, gnu_id=gnu)
        same = os.path.join(self.dir, "same.core")
        write_core(same, os.path.realpath(self.cli), build_id=real, gnu_id=gnu)
        go_differs = os.path.join(self.dir, "go-differs.core")
        write_core(go_differs, os.path.realpath(self.cli), build_id=real[:-1] + b"Z", gnu_id=gnu)
        gnu_differs = os.path.join(self.dir, "gnu-differs.core")
        write_core(gnu_differs, os.path.realpath(self.cli), build_id=real, gnu_id=b"another-gnu-id")
        only_go = os.path.join(self.dir, "only-go.core")
        write_core(only_go, os.path.realpath(self.cli), build_id=real)
        system = Fake()
        code, out = self.crash(system, [("core.zalki.1", same), ("core.zalki.2", go_differs), ("core.zalki.3", gnu_differs),
                                        ("core.zalki.4", only_go)], reports={"*": good_report()})
        self.assertIn("cores found=4 matching=2 unverified=0 unreadable=0\n", out)  # the same ids, and Go alone
        self.assertEqual(out.count("frame 0 runtime.abort"), 2)
        self.assertEqual(capture.build_notes(go_image(real))[(b"Go\x00\x00", 4)], real)

    def test_reaching_the_file_limit_makes_the_inspection_incomplete(self):
        good = os.path.join(self.dir, "good.core")
        system = Fake()
        with mock.patch.object(capture, "MAX_CORE_FILES", 2):
            code, out = self.crash(system, [(f"core.zalki.{n}", good) for n in (1, 2, 3)], reports={"*": good_report()})
        self.assertIn("cores found=3 matching=2 unverified=0 unreadable=0\n", out)
        self.assertIn("reported=2 inspection=incomplete\n", out)

    def test_a_core_that_gdb_cannot_read_is_not_a_clean_zero(self):
        good = os.path.join(self.dir, "good.core")
        system = Fake()
        code, out = self.crash(system, [("core.zalki.1", good), ("core.zalki.2", good)],
                               reports={"core.zalki.2": good_report()})
        self.assertIn("core 1: not readable\n", out)
        self.assertIn("reported=1 inspection=incomplete\n", out)
        self.assertEqual(code, 7)

    def test_gdb_time_limit_keeps_the_result_and_cleans_up(self):
        good = os.path.join(self.dir, "good.core")
        system = Fake()
        started = time.monotonic()
        with mock.patch.object(capture, "GDB_SECONDS", 1.5), mock.patch.object(capture, "BUDGET_SECONDS", 6.0):
            code, out = self.crash(system, [("core.zalki.1", good), ("core.zalki.2", good)],
                                   reports={"*": good_report()}, sleep=60)
        self.assertLess(time.monotonic() - started, 30)
        self.assertEqual(code, 7)
        self.assertIn("inspection=incomplete\n", out)
        self.assertNotIn("frame 0", out)
        self.assert_clean(system)

    def test_a_missing_or_failed_gdb_prints_nothing_but_the_counts(self):
        good = os.path.join(self.dir, "good.core")
        system = Fake()
        system.gdb_path = None
        code, out = self.run_capture(self.crash_command(("core.zalki.1", good), code=9), system)
        self.assertEqual(code, 9)
        self.assertIn("cores found=1 matching=1 unverified=0 unreadable=0\n", out)
        self.assertIn("reported=0 inspection=incomplete\n", out)
        self.assertNotIn("core 1", out)
        self.assert_clean(system)

    def test_a_crash_of_the_capture_itself_prints_one_label(self):
        good = os.path.join(self.dir, "good.core")
        system = Fake(self.gdb)
        with mock.patch.object(capture, "cli_symbols", side_effect=RuntimeError(SECRET)):
            write_gdb(self.gdb, reports={"*": good_report()})
            code, out = self.run_capture(self.crash_command(("core.zalki.1", good), code=8), system)
        self.assertEqual(code, 8)
        self.assertIn("crash-capture: capture failed\n", out)
        self.assertNotIn(SECRET, out)
        self.assert_clean(system)

    def test_a_command_that_fails_without_a_core_says_so(self):
        system = Fake(self.gdb)
        code, out = self.run_capture(["sh", "-c", "exit 2"], system)
        self.assertEqual(code, 2)
        self.assertIn("cores found=0 matching=0 unverified=0 unreadable=0\ncrash-capture: reported=0 inspection=complete\n", out)
        self.assertEqual(system.gdb_calls, 0)


class Report(unittest.TestCase):
    def test_every_field_is_checked_again(self):
        symbols = {"runtime.abort"}
        report = capture.check_report(good_report(signal=99999, code=2**40, thread=-3, pc="0xZZ", extra="x",
                                                  frames=[{"function": "runtime.abort", "pc": "0x1", "handler_signal": 2**40}] * 50),
                                      symbols)
        self.assertEqual((report["signal"], report["code"], report["thread"], report["pc"]), ("unavailable",) * 4)
        self.assertEqual(len(report["frames"]), capture.MAX_FRAMES)
        self.assertEqual(report["frames"][0]["handler_signal"], "unavailable")
        self.assertNotIn("extra", report)
        with self.assertRaises(ValueError):
            capture.check_report(["not", "a", "report"], symbols)
        self.assertEqual(capture.function("runtime.abort", {"runtime.abort"}), "runtime.abort")
        self.assertEqual(capture.function("golang.org/x/sys/unix.Kill", {"golang.org/x/sys/unix.Kill"}), "other")
        self.assertEqual(capture.function("runtime.abort", set()), "other")


class Stopping(Base):
    def test_a_stop_signal_reaches_the_command_and_the_old_pattern_comes_back(self):
        system = Fake(self.gdb)
        started = time.monotonic()
        code, out = self.run_capture(["sh", "-c", "kill -TERM $PPID; sleep 60"], system)
        self.assertLess(time.monotonic() - started, 30)
        self.assertEqual(code, 128 + signal.SIGTERM)
        self.assertNotIn("cores found", out)  # a stopped job is not a crash
        self.assertEqual(system.gdb_calls, 0)
        self.assert_clean(system)
        self.assertEqual(signal.getsignal(signal.SIGTERM), signal.SIG_DFL)

    def test_a_stop_signal_during_the_capture_ends_it_and_cleans_up(self):
        good = os.path.join(self.dir, "good.core")
        write_gdb(self.gdb, reports={"*": good_report()}, sleep=60)
        system = Fake(self.gdb)
        timer = threading.Timer(2.0, os.kill, (os.getpid(), signal.SIGTERM))
        timer.start()
        self.addCleanup(timer.cancel)
        started = time.monotonic()
        code, out = self.run_capture(self.crash_command(("core.zalki.1", good), code=3), system)
        self.assertLess(time.monotonic() - started, 30)
        self.assertEqual(code, 3)
        self.assertIn("inspection=incomplete\n", out)
        self.assert_clean(system)


class Limits(unittest.TestCase):
    def test_a_program_that_keeps_the_pipe_open_cannot_stop_the_wait(self):
        holder = ("import os, subprocess; subprocess.Popen(['sleep', '12'], start_new_session=True); "
                  "os.execvp('sleep', ['sleep', '60'])")
        started = time.monotonic()
        code, output = capture.run_limited([sys.executable, "-c", holder], 1, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        self.assertLess(time.monotonic() - started, 11)
        self.assertEqual((code, output), (None, ""))

    def test_a_quick_program_returns_its_output(self):
        code, output = capture.run_limited([sys.executable, "-c", "print('hi')"], 30, stdout=subprocess.PIPE)
        self.assertEqual((code, output), (0, "hi\n"))


class Install(Base):
    def setUp(self):
        super().setUp()
        self.release = os.path.join(self.dir, "os-release")
        with open(self.release, "w") as handle:
            handle.write('ID=ubuntu\nVERSION_CODENAME="resolute"\n')

    def run_install(self, results, release=None):
        calls = []
        self.waits = []

        def fake(argv, seconds, **options):
            calls.append(argv)
            self.waits.append(seconds)
            return results.pop(0)

        out = io.StringIO()
        with mock.patch.object(capture, "run_limited", side_effect=fake), \
                mock.patch.object(capture, "GDB_PATH", self.cli), contextlib.redirect_stdout(out):
            result = capture.install_gdb(time.monotonic() + 100, self.temp, release or self.release)
        return result, calls, out.getvalue()

    def test_update_then_install_with_the_codename_of_the_machine(self):
        result, calls, out = self.run_install([(0, ""), (0, "")])
        self.assertEqual(result, self.cli)
        self.assertEqual(len(calls), 2)
        self.assertEqual(calls[1][-5:], ["install", "--yes", "--no-install-recommends", "--no-remove", "gdb"])
        for call, wait in zip(calls, self.waits):  # apt stops 8 s before the wait ends; the grace covers the rest
            self.assertLessEqual(int(call[5][:-1]) + 8, wait)
            self.assertLessEqual(wait + 7, 100 + capture.GRACE_SECONDS)  # the deadline of this test is 100 s away
        self.assertGreaterEqual(capture.GRACE_SECONDS, 7)
        for call in calls:  # the time limit runs as root inside sudo
            self.assertEqual(call[:5], ["sudo", "-n", "--", "/usr/bin/timeout", "--kill-after=5s"])
            self.assertRegex(call[5], r"^[0-9]+s$")
        text = slurp(os.path.join(self.temp, os.listdir(self.temp)[0], "ubuntu.sources"))
        self.assertIn("Suites: resolute resolute-updates", text)
        self.assertEqual(out, "")

    def test_one_retry_for_a_network_failure_then_a_label(self):
        result, calls, out = self.run_install([(100, "Temporary failure resolving 'archive.ubuntu.com'"), (0, ""), (0, "")])
        self.assertEqual(result, self.cli)
        self.assertEqual(len(calls), 3)
        result, calls, out = self.run_install([(100, "Could not resolve host"), (100, "Could not resolve host")])
        self.assertIsNone(result)
        self.assertEqual(out, "crash-capture: gdb install failed (network)\n")

    def test_other_failures_and_a_foreign_system_give_one_label(self):
        result, calls, out = self.run_install([(100, "E: Unable to locate package gdb")])
        self.assertIsNone(result)
        self.assertEqual(out, "crash-capture: gdb install failed (apt)\n")
        foreign = os.path.join(self.dir, "foreign")
        spit(foreign, "ID=debian\nVERSION_CODENAME=bookworm\n")
        result, calls, out = self.run_install([], release=foreign)
        self.assertIsNone(result)
        self.assertEqual(calls, [])
        self.assertEqual(out, "crash-capture: gdb install failed (os)\n")


if __name__ == "__main__":
    unittest.main()
