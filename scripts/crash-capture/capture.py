#!/usr/bin/env python3
"""Run a command, and read the core of a crashed zalki command line.

    python3 -I scripts/crash-capture/capture.py run --cli bin/zalki -- COMMAND...

The Linux Test job runs its tests through this script. Before the command it
prints one line about the machine and lets the kernel write cores into one
private folder, with a size limit for the command only. After the command it
returns the exact exit code of the command. Only when the command fails, it
looks for cores of the zalki command line that was built in this job, reads up
to three of them with GDB, and prints typed fields (numbers, addresses and
function names of this build). It never prints the environment, arguments,
memory, strings or paths of a core, and never uploads a core or a GDB log.
A problem in the capture prints one fixed label and never changes the result
of the command.
"""
import json
import os
import re
import resource
import shutil
import signal
import stat
import struct
import subprocess
import sys
import tempfile
import time

CORE_LIMIT = 1024 * 1024 * 1024
CORE_FILES = 8  # this many full-size cores must fit in the free disk space
BUDGET_SECONDS = 150.0
GRACE_SECONDS = 15.0  # inside the budget: stopping a program (kill, 5 s read, 2 s wait) after its time limit
GDB_SECONDS = 45.0
APT_SECONDS = 60.0
MAX_CORES = 3
MAX_CORE_FILES = 200
MAX_FRAMES = 32
PATTERN_PATH = "/proc/sys/kernel/core_pattern"
GDB_PATH = "/usr/bin/gdb"
READER = os.path.join(os.path.dirname(os.path.abspath(__file__)), "core_reader.py")
CPU_FLAGS = ("avx2", "avx512f", "avx512dq", "avx512cd", "avx512bw", "avx512vl", "avx512_vnni", "avx512_bf16",
             "amx_tile", "amx_int8", "amx_bf16")
CORE_NAME = re.compile(r"core\.[A-Za-z0-9_.-]{1,40}\.[0-9]{1,10}")
CLI_CORE_NAME = re.compile(r"core\.zalki\.[0-9]{1,10}")
PATTERN_OK = re.compile(r"/[A-Za-z0-9_./-]{1,90}/core\.%e\.%p")
FUNCTION = re.compile(
    r"(?:[a-z][a-z0-9_]*(?:/[a-z][a-z0-9_]*)*|github\.com/zalkilabs/zalki(?:/[A-Za-z0-9_-]+)*)\.[A-Za-z_(][A-Za-z0-9_.*()\[\]-]{0,160}")
HEX = re.compile(r"0x[0-9a-f]{1,16}")
UNAVAILABLE = "unavailable"
STOPPED = []  # stop signals that the runner sent to this script
ACTIVE = []  # programs of the capture that run now
NETWORK_FAILURE = re.compile(
    r"Temporary failure resolving|Could not resolve|Could not connect|Connection (failed|reset|refused|timed out)|"
    r"Network is unreachable|50[234] +(Bad Gateway|Service|Gateway)", re.IGNORECASE)


def say(text):
    print("crash-capture: " + text, flush=True)


class System:
    """The parts of the machine the capture changes. Tests replace it."""

    def read_pattern(self):
        with open(PATTERN_PATH, "rb") as handle:
            return handle.read(4096).rstrip(b"\n")

    def write_pattern(self, value):
        """Set the core pattern. The value goes to a file, never to a shell."""
        subprocess.run(["sudo", "-n", "--", "/usr/bin/tee", PATTERN_PATH], input=value + b"\n", check=True,
                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=10)

    def gdb(self, deadline, temp_root):
        """The path of GDB, installed from the Ubuntu archive when it is missing; None on failure."""
        if os.access(GDB_PATH, os.X_OK):
            return GDB_PATH
        return install_gdb(deadline, temp_root)


def info_line(core_limit, proc="/proc", release=None):
    """One line: kernel, CPU model, a fixed list of CPU flags, core limit. Nothing else of the machine."""
    kernel = release if release is not None else os.uname().release
    if not re.fullmatch(r"[0-9A-Za-z._+~-]{1,64}", kernel):
        kernel = UNAVAILABLE
    model, flags = UNAVAILABLE, []
    try:
        with open(os.path.join(proc, "cpuinfo"), "rb") as handle:
            text = handle.read(1 << 20).decode("ascii", "replace")
        for line in text.splitlines():
            key, _, value = line.partition(":")
            key, value = key.strip(), value.strip()
            if key == "model name" and model == UNAVAILABLE:
                value = re.sub(r"\((?:R|TM|tm|r)\)", "", value)
                value = re.sub(r"\s+", " ", value).strip()
                model = value if re.fullmatch(r"[A-Za-z0-9 .@+_-]{1,64}", value) else UNAVAILABLE
            if key == "flags" and not flags:
                present = set(value.split())
                flags = [flag for flag in CPU_FLAGS if flag in present]
    except OSError:
        pass
    if core_limit == resource.RLIM_INFINITY:
        limit = "unlimited"
    else:
        limit = str(core_limit) if isinstance(core_limit, int) and core_limit >= 0 else UNAVAILABLE
    return f'kernel={kernel} cpu="{model}" flags={",".join(flags) or "none"} core_limit={limit}'


class State:
    def __init__(self, cores_dir, old_pattern, temp_root):
        self.cores_dir, self.old_pattern, self.temp_root = cores_dir, old_pattern, temp_root
        self.limit = None
        self.gdb_home = None


def prepare(system, temp_root):
    """Make the private core folder and point the kernel at it. Returns State, or None after a label."""
    if not temp_root or not os.path.isabs(temp_root) or not os.path.isdir(temp_root):
        say("setup unavailable")
        return None
    cores_dir = tempfile.mkdtemp(prefix="crash-cores.", dir=temp_root)
    state = State(cores_dir, None, temp_root)
    pattern = cores_dir + "/core.%e.%p"
    try:
        if not PATTERN_OK.fullmatch(pattern):
            raise ValueError("pattern")
        state.old_pattern = system.read_pattern()
        system.write_pattern(pattern.encode("ascii"))
        if system.read_pattern() != pattern.encode("ascii"):
            raise ValueError("readback")
    except Exception:  # noqa: BLE001 - any setup problem is one label
        say("setup failed")
        cleanup(state, system)
        return None
    _, hard = resource.getrlimit(resource.RLIMIT_CORE)
    state.limit = core_limit(cores_dir, hard)
    return state


def core_limit(folder, hard):
    """The size limit for one core: CORE_LIMIT, but not more than the hard limit and not more than 1/CORE_FILES of the free space."""
    limit = CORE_LIMIT if hard == resource.RLIM_INFINITY else min(CORE_LIMIT, hard)
    try:
        return min(limit, shutil.disk_usage(folder).free // CORE_FILES)
    except OSError:
        return limit


def run_command(argv, limit):
    """Run the command with the same stdout and stderr. Returns its exit code (128 + n for signal n).

    The core size limit is set for this script while the command starts, so that the command and its
    children inherit it, and set back at once. If the limit cannot be set, the command runs without it."""
    old = resource.getrlimit(resource.RLIMIT_CORE)
    limited = False
    if limit is not None:
        try:
            resource.setrlimit(resource.RLIMIT_CORE, (limit, old[1]))
            limited = True
        except (OSError, ValueError):
            say("core limit unavailable")
    try:
        process = subprocess.Popen(argv)
    except OSError:
        say("command could not start")
        return 127
    finally:
        if limited:
            try:
                resource.setrlimit(resource.RLIMIT_CORE, old)
            except (OSError, ValueError):
                say("core limit not restored")
    ACTIVE.append((process, False))
    if STOPPED:  # a stop signal came while the command started
        process.send_signal(STOPPED[-1])
    process.wait()
    ACTIVE.remove((process, False))
    code = process.returncode
    return 128 - code if code < 0 else code


def forward(number, _frame):
    """A stop signal of the runner: pass it on to the running programs, so that a cancelled job stops as before."""
    STOPPED.append(number)
    for process, own_group in list(ACTIVE):
        try:
            if process.poll() is not None:
                continue
            if own_group:  # a program of the capture: end it, the capture stops
                os.killpg(process.pid, signal.SIGKILL)
            else:  # the command: it gets the same signal
                process.send_signal(number)
        except OSError:
            pass


# --- ELF parts: symbols of the CLI, core notes, Go build id ---

def read_exact(handle, offset, size):
    handle.seek(offset)
    data = handle.read(size)
    if len(data) != size:
        raise ValueError("short read")
    return data


def notes_of(data):
    """Yield (name, type, desc) of the notes in a bytes block."""
    at = 0
    while at + 12 <= len(data):
        namesz, descsz, kind = struct.unpack_from("<III", data, at)
        at += 12
        name = data[at:at + namesz]
        at += (namesz + 3) & ~3
        desc = data[at:at + descsz]
        at += (descsz + 3) & ~3
        yield name, kind, desc


def elf_header(data):
    if len(data) < 64 or data[:6] != b"\x7fELF\x02\x01":
        raise ValueError("not ELF64")
    kind, machine = struct.unpack_from("<HH", data, 16)
    phoff, shoff = struct.unpack_from("<QQ", data, 32)
    phentsize, phnum, shentsize, shnum = struct.unpack_from("<HHHH", data, 54)
    return kind, machine, phoff, phentsize, phnum, shoff, shentsize, shnum


BUILD_NOTES = {(b"Go\x00\x00", 4): 160, (b"GNU\x00", 3): 64}  # the Go build id and the GNU build id, with their size limit


def build_notes(image):
    """The build id notes of an executable image, from the notes segments that lie inside the image bytes."""
    found = {}
    try:
        _, _, phoff, phentsize, phnum, _, _, _ = elf_header(image)
        if phentsize != 56 or phnum > 64:
            return found
        for index in range(phnum):
            kind, _, offset, _, _, size, _, _ = struct.unpack_from("<IIQQQQQQ", image, phoff + index * 56)
            if kind == 4 and offset + size <= len(image):
                for name, note, desc in notes_of(image[offset:offset + size]):
                    if 0 < len(desc) <= BUILD_NOTES.get((name, note), 0):
                        found[(name, note)] = desc
    except (ValueError, struct.error):
        pass
    return found


def same_build(left, right):
    """True or False when a build id note exists on both sides; None when no note can be compared."""
    common = set(left) & set(right)
    if not common:
        return None
    return all(left[key] == right[key] for key in common)


def cli_symbols(path):
    """The exact function names of the CLI binary, or an empty set."""
    names = set()
    try:
        with open(path, "rb") as handle:
            head = read_exact(handle, 0, 64)
            _, _, _, _, _, shoff, shentsize, shnum = elf_header(head)
            if shentsize != 64 or shnum > 4096:
                return names
            sections = [struct.unpack("<IIQQQQIIQQ", read_exact(handle, shoff + index * 64, 64)) for index in range(shnum)]
            for _, kind, _, _, offset, size, link, _, _, entsize in sections:
                if kind != 2 or entsize != 24 or size > 64 << 20 or link >= len(sections):
                    continue
                strings = sections[link]
                if strings[5] > 64 << 20:
                    continue
                table = read_exact(handle, offset, size)
                text = read_exact(handle, strings[4], strings[5])
                for index in range(size // 24):
                    name, info, _, _, _, _ = struct.unpack_from("<IBBHQQ", table, index * 24)
                    if info & 15 == 2 and name < len(text):
                        end = text.find(b"\x00", name)
                        names.add(text[name:end].decode("ascii", "replace"))
    except (OSError, ValueError, struct.error):
        return set()
    return names


def check_core(directory, name, cli_real, cli_notes):
    """Say whether a core file belongs to this CLI build.

    'match' needs the Go build id of the CLI file and the same id in the core. 'unverified' is a core of
    the right path whose build id cannot be compared. 'other' is another program or build. 'broken' is a
    file that is not a whole core."""
    try:
        fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=directory)
    except OSError:
        return "broken", 0
    with os.fdopen(fd, "rb") as core:
        info = os.fstat(core.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or info.st_size > 2 * CORE_LIMIT:
            return "broken", 0
        try:
            kind, machine, phoff, phentsize, phnum, _, _, _ = elf_header(read_exact(core, 0, 64))
            if kind != 4 or machine != 62 or phentsize != 56 or not 0 < phnum <= 4096:
                return "broken", info.st_size
            heads = [struct.unpack("<IIQQQQQQ", read_exact(core, phoff + index * 56, 56)) for index in range(phnum)]
            if any(head[2] + head[5] > info.st_size for head in heads):
                return "broken", info.st_size
            start = None
            for head in heads:
                if head[0] == 4 and head[5] <= 8 << 20:
                    for note_name, note, desc in notes_of(read_exact(core, head[2], head[5])):
                        if note_name == b"CORE\x00" and note == 0x46494C45:
                            start = file_start(desc, cli_real)
            if start is None:
                return "other", info.st_size
            found = {}
            for head in heads:
                if head[0] == 1 and head[3] == start and head[5] >= 4096:
                    found = build_notes(read_exact(core, head[2], 4096))
                    break
            verdict = same_build(found, cli_notes)
            if verdict is None:
                return "unverified", info.st_size
            return ("match" if verdict else "other"), info.st_size
        except (OSError, ValueError, struct.error):
            return "broken", info.st_size


def file_start(desc, cli_real):
    """The start address of the mapping of the CLI file at offset 0, from an NT_FILE note."""
    count, _ = struct.unpack_from("<QQ", desc, 0)
    if count > 100000:
        return None
    rows = struct.unpack_from("<" + "QQQ" * count, desc, 16)
    paths = desc[16 + 24 * count:].split(b"\x00")
    for index in range(count):
        start, _, offset = rows[3 * index:3 * index + 3]
        if offset == 0 and index < len(paths) and paths[index] == cli_real.encode("utf-8", "surrogateescape"):
            return start
    return None


# --- the report: every field is checked again here ---

def number(value, low, high):
    return value if isinstance(value, int) and not isinstance(value, bool) and low <= value <= high else UNAVAILABLE


def address(value):
    return value if isinstance(value, str) and HEX.fullmatch(value) else UNAVAILABLE


def function(value, symbols):
    if isinstance(value, str) and value in symbols and FUNCTION.fullmatch(value):
        return value
    return "other"


def check_report(raw, symbols):
    """Typed fields only. Anything else in the raw report is dropped."""
    if not isinstance(raw, dict):
        raise ValueError("report")
    gsignal = raw.get("gsignal") if isinstance(raw.get("gsignal"), dict) else {}
    frames = []
    for item in (raw.get("frames") if isinstance(raw.get("frames"), list) else [])[:MAX_FRAMES]:
        item = item if isinstance(item, dict) else {}
        frames.append({"function": function(item.get("function"), symbols), "pc": address(item.get("pc")),
                       "handler_signal": number(item.get("handler_signal"), 1, 64) if "handler_signal" in item else None})
    return {
        "signal": number(raw.get("signal"), 1, 64), "code": number(raw.get("code"), -(2**31), 2**31 - 1),
        "thread": number(raw.get("thread"), 1, 2**31 - 1), "threads": number(raw.get("threads"), 1, 100000),
        "pc": address(raw.get("pc")), "sp": address(raw.get("sp")),
        "gsignal": {key: address(gsignal.get(key)) for key in ("lo", "hi", "guard", "sched_pc", "sched_sp")},
        "frames": frames,
    }


def print_report(index, size, report):
    prefix = f"core {index}:"
    say(f"{prefix} size={size} at_limit={'yes' if size >= CORE_LIMIT else 'no'} signal={report['signal']} "
        f"code={report['code']} thread={report['thread']} threads={report['threads']}")
    say(f"{prefix} pc={report['pc']} sp={report['sp']}")
    gsignal = report["gsignal"]
    say(f"{prefix} gsignal low={gsignal['lo']} high={gsignal['hi']} guard={gsignal['guard']} "
        f"saved_pc={gsignal['sched_pc']} saved_sp={gsignal['sched_sp']}")
    for number_, frame in enumerate(report["frames"]):
        handled = f" handler_signal={frame['handler_signal']}" if frame["handler_signal"] is not None else ""
        say(f"{prefix} frame {number_} {frame['function']} pc={frame['pc']}{handled}")


# --- GDB and the Ubuntu archive ---

def run_limited(argv, seconds, **options):
    """Run a program with a time limit; kill its group at the limit. Returns (exit code, output) or (None, '').

    No wait here is open-ended: after the kill, the output is read for 5 more seconds only."""
    try:
        process = subprocess.Popen(argv, start_new_session=True, stdin=subprocess.DEVNULL, **options)
    except OSError:
        return None, ""
    ACTIVE.append((process, True))
    try:
        out, _ = process.communicate(timeout=max(1.0, seconds))
        return process.returncode, (out or b"").decode("utf-8", "replace")
    except subprocess.TimeoutExpired:
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except OSError:
            pass
        try:
            process.communicate(timeout=5)
        except subprocess.TimeoutExpired:
            if process.stdout:
                process.stdout.close()
            try:
                process.wait(timeout=2)
            except subprocess.TimeoutExpired:
                pass
        return None, ""
    finally:
        ACTIVE.remove((process, True))


def install_gdb(deadline, temp_root, os_release="/etc/os-release"):
    release = {}
    try:
        with open(os_release, encoding="ascii", errors="replace") as handle:
            for line in handle:
                key, _, value = line.rstrip("\n").partition("=")
                release[key] = value.strip('"')
    except OSError:
        pass
    codename = release.get("VERSION_CODENAME", "")
    if release.get("ID") != "ubuntu" or not re.fullmatch(r"[a-z]{3,20}", codename):
        say("gdb install failed (os)")
        return None
    work = tempfile.mkdtemp(prefix="crash-apt.", dir=temp_root)
    os.chmod(work, 0o755)
    for folder in ("lists", "archives"):
        os.mkdir(os.path.join(work, folder), 0o755)
    sources = os.path.join(work, "ubuntu.sources")
    keyring = "/usr/share/keyrings/ubuntu-archive-keyring.gpg"
    with open(sources, "w", encoding="ascii") as handle:
        handle.write(f"Types: deb\nURIs: https://archive.ubuntu.com/ubuntu/\nSuites: {codename} {codename}-updates\n"
                     f"Components: main\nSigned-By: {keyring}\n\nTypes: deb\nURIs: https://security.ubuntu.com/ubuntu/\n"
                     f"Suites: {codename}-security\nComponents: main\nSigned-By: {keyring}\n")
    options = ["-o", f"Dir::Etc::sourcelist={sources}", "-o", "Dir::Etc::sourceparts=-",
               "-o", f"Dir::State::lists={work}/lists", "-o", f"Dir::Cache::archives={work}/archives",
               "-o", "Dir::Cache::pkgcache=", "-o", "Dir::Cache::srcpkgcache=", "-o", "Acquire::Retries=0",
               "-o", "Acquire::https::Timeout=15", "-o", "Acquire::Languages=none"]

    def apt(step, seconds):
        # The time limit runs as root, inside sudo, so that it can stop apt and its children.
        return ["sudo", "-n", "--", "/usr/bin/timeout", "--kill-after=5s", f"{int(seconds)}s", "/usr/bin/env",
                "LC_ALL=C", "DEBIAN_FRONTEND=noninteractive", "/usr/bin/apt-get"] + options + step

    retry = True
    for step in (["-o", "APT::Update::Error-Mode=any", "update"],
                 ["install", "--yes", "--no-install-recommends", "--no-remove", "gdb"]):
        while True:
            left = min(APT_SECONDS, deadline - time.monotonic())
            if left < 15:
                say("gdb install failed (time)")
                return None
            # apt stops 8 s before the wait ends (its kill grace is 5 s), so the whole step stays inside left.
            code, output = run_limited(apt(step, left - 8), left, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            if code == 0:
                break
            if retry and code not in (None, 124, 137) and NETWORK_FAILURE.search(output):
                retry = False
                continue
            if code in (None, 124, 137):
                cause = "time"
            else:
                cause = "network" if NETWORK_FAILURE.search(output) else "apt"
            say(f"gdb install failed ({cause})")
            return None
    return GDB_PATH if os.access(GDB_PATH, os.X_OK) else None


def read_core(gdb, cli, cores_dir, name, seconds, home):
    """Run GDB on one core. Returns the raw report, or None; all GDB text stays private."""
    target = os.path.join(home, "report.json")
    env = {"PATH": "/usr/bin:/bin", "HOME": home, "LC_ALL": "C", "DEBUGINFOD_URLS": "", "DIAGNOSTIC_JSON": target}
    argv = [gdb, "-nx", "-batch", "-iex", "set auto-load off", "-iex", "set debuginfod enabled off",
            "-iex", "set pagination off", "-iex", "set confirm off", "-ex", "source " + READER, cli,
            os.path.join(cores_dir, name)]
    code, _ = run_limited(argv, seconds, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    if code is None:
        return None
    try:
        fd = os.open(target, os.O_RDONLY | os.O_NOFOLLOW)
        with os.fdopen(fd, "rb") as handle:
            if not stat.S_ISREG(os.fstat(handle.fileno()).st_mode):
                return None
            return json.loads(handle.read(1 << 20).decode("ascii"))
    except (OSError, ValueError):
        return None
    finally:
        try:
            os.unlink(target)
        except OSError:
            pass


def capture(state, system, cli):
    """Count the cores, then read up to three that belong to this CLI build."""
    deadline = time.monotonic() + BUDGET_SECONDS - GRACE_SECONDS
    cli_real = os.path.realpath(cli)
    every = sorted(name for name in os.listdir(state.cores_dir) if CORE_NAME.fullmatch(name))
    names = every[:MAX_CORE_FILES]
    try:
        with open(cli_real, "rb") as handle:
            cli_notes = build_notes(handle.read(1 << 18))
    except OSError:
        cli_notes = {}
    directory = os.open(state.cores_dir, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        matches, broken, unverified = [], 0, 0
        for name in names:
            if CLI_CORE_NAME.fullmatch(name):
                verdict, size = check_core(directory, name, cli_real, cli_notes)
                if verdict == "match":
                    matches.append((name, size))
                broken += verdict == "broken"
                unverified += verdict == "unverified"
    finally:
        os.close(directory)
    say(f"cores found={len(every)} matching={len(matches)} unverified={unverified} unreadable={broken}")
    # Anything that was not read, for any reason, makes the inspection incomplete: it never reads as "no crash".
    complete = not (broken or unverified or len(every) > len(names) or len(matches) > MAX_CORES)
    reported = 0
    if matches:
        gdb = system.gdb(deadline, state.temp_root)
        if gdb is None or STOPPED:
            complete = False
        else:
            reported, complete = read_matches(state, gdb, cli_real, matches[:MAX_CORES], deadline, complete)
    say(f"reported={reported} inspection={'complete' if complete else 'incomplete'}")


def read_matches(state, gdb, cli_real, matches, deadline, complete):
    """Run GDB on each core and print its fields. Returns (reported count, complete)."""
    symbols = cli_symbols(cli_real)
    home = state.gdb_home = tempfile.mkdtemp(prefix="crash-gdb.", dir=state.temp_root)
    reported = 0
    for name, size in matches:
        left = min(GDB_SECONDS, deadline - time.monotonic())
        if left < 3 or STOPPED:
            return reported, False
        raw = read_core(gdb, cli_real, state.cores_dir, name, left, home)
        if raw is None:
            complete = False
            say(f"core {reported + 1}: not readable")
            continue
        try:
            print_report(reported + 1, size, check_report(raw, symbols))
            reported += 1
        except (ValueError, TypeError):
            complete = False
            say("report not usable")
    return reported, complete


def cleanup(state, system):
    """Remove the cores and put the old core pattern back. Problems print a label."""
    ok = True
    try:
        directory = os.open(state.cores_dir, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
        try:
            for name in os.listdir(directory):
                try:
                    os.unlink(name, dir_fd=directory)
                except OSError:
                    ok = False
        finally:
            os.close(directory)
        os.rmdir(state.cores_dir)
    except OSError:
        ok = False
    if state.gdb_home:
        shutil.rmtree(state.gdb_home, ignore_errors=True)
    if state.old_pattern is not None:
        try:
            system.write_pattern(state.old_pattern)
            ok = ok and system.read_pattern() == state.old_pattern
        except Exception:  # noqa: BLE001
            ok = False
    if not ok:
        say("cleanup incomplete")


def run(argv, cli, system=None, temp_root=None):
    system = system or System()
    temp_root = temp_root if temp_root is not None else os.environ.get("RUNNER_TEMP", "")
    numbers = (signal.SIGINT, signal.SIGTERM, signal.SIGHUP)
    old = [signal.signal(number, forward) for number in numbers]
    del STOPPED[:]
    try:
        try:
            state = prepare(system, temp_root)
        except Exception:  # noqa: BLE001
            say("setup failed")
            state = None
        limit = state.limit if state else None
        try:
            say(info_line(limit if limit is not None else resource.getrlimit(resource.RLIMIT_CORE)[0]))
        except Exception:  # noqa: BLE001
            say("info unavailable")
        try:
            code = run_command(argv, limit)
            if state is not None and code != 0 and not STOPPED:
                try:
                    capture(state, system, cli)
                except Exception:  # noqa: BLE001 - never replace the result of the command
                    say("capture failed")
        finally:
            if state is not None:
                cleanup(state, system)
        return code
    finally:
        for number, handler in zip(numbers, old):
            signal.signal(number, handler)


def main(args):
    if len(args) < 5 or args[0] != "run" or args[1] != "--cli" or args[3] != "--":
        print("usage: capture.py run --cli PATH -- COMMAND...", file=sys.stderr)
        return 2
    return run(args[4:], args[2])


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
