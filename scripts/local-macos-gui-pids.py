#!/usr/bin/env python3
"""List only this user's GUI PIDs for one installed Water executable.

macOS ps flattens argv, so a config path containing spaces and a CLI invocation
with global flags cannot safely be distinguished by splitting its output.
Read KERN_PROCARGS2 for candidates and classify the actual argument vector.
"""
import ctypes
import errno
import os
import struct
import subprocess
import sys


def parse_procargs(data):
    argc = struct.unpack_from("@i", data)[0]
    if argc < 1:
        raise ValueError("missing argv")
    executable, sep, tail = data[4:].partition(b"\0")
    if not executable or not sep:
        raise ValueError("missing executable path")
    # The kernel pads between the executable string and argv[0], not between
    # individual arguments. Preserve empty arguments as well as spaces.
    argv = tail.lstrip(b"\0").split(b"\0", argc)
    if len(argv) != argc + 1:
        raise ValueError("incomplete argv")
    return os.fsdecode(executable), [os.fsdecode(arg) for arg in argv[:argc]]


def read_procargs(pid):
    libc = ctypes.CDLL(None, use_errno=True)
    sysctl = libc.sysctl
    sysctl.argtypes = (ctypes.POINTER(ctypes.c_int), ctypes.c_uint,
                       ctypes.c_void_p, ctypes.POINTER(ctypes.c_size_t),
                       ctypes.c_void_p, ctypes.c_size_t)
    # Darwin CTL_KERN=1, KERN_PROCARGS2=49.
    mib = (ctypes.c_int * 3)(1, 49, pid)
    buf = ctypes.create_string_buffer(os.sysconf("SC_ARG_MAX"))
    size = ctypes.c_size_t(len(buf))
    if sysctl(mib, len(mib), buf, ctypes.byref(size), None, 0) != 0:
        code = ctypes.get_errno()
        raise OSError(code, os.strerror(code))
    return parse_procargs(buf.raw[:size.value])


def is_gui(args):
    # Match GUI flags accepted by gouiapp.Run, not the top-level control roles.
    # In particular, --socket / --config can precede a CLI subcommand.
    value_flags = {"socket", "control-socket", "config", "ssh"}
    index = 0
    while index < len(args):
        arg = args[index]
        if arg == "--":
            return index == len(args) - 1
        if arg.startswith("-psn_"):
            index += 1
            continue
        if not arg.startswith("-"):
            return False
        flag, equals, value = arg.lstrip("-").partition("=")
        if flag in value_flags:
            if not equals:
                index += 1
                if index >= len(args):
                    return False
        elif flag != "foreground" or (equals and value not in
                                      {"1", "0", "t", "T", "f", "F", "true", "True", "TRUE", "false", "False", "FALSE"}):
            return False
        index += 1
    return True


def list_gui_pids(target):
    target = os.path.realpath(target)
    name = os.path.basename(target)
    # comm selects the real executable, never a shell merely mentioning it.
    rows = subprocess.run(["ps", "-axww", "-o", "pid=,uid=,state=,comm="],
                          check=True, capture_output=True, text=True, timeout=5)
    for line in rows.stdout.splitlines():
        fields = line.split(None, 3)
        if len(fields) != 4:
            raise ValueError("invalid process inventory")
        pid, uid, state, command = fields
        if int(uid) != os.geteuid() or state.startswith("Z"):
            continue
        if os.path.basename(command) != name:
            continue
        pid = int(pid)
        try:
            executable, argv = read_procargs(pid)
        except OSError as error:
            if error.errno == errno.ESRCH:
                continue
            # KERN_PROCARGS2 may return EINVAL as a process exits.
            try:
                os.kill(pid, 0)
            except ProcessLookupError:
                continue
            raise
        if os.path.realpath(executable) == target and is_gui(argv[1:]):
            yield pid


if __name__ == "__main__":
    try:
        for pid in list_gui_pids(sys.argv[1]):
            print(pid)
    except (OSError, ValueError, struct.error, subprocess.SubprocessError) as error:
        print(f"error: could not discover Water GUI processes: {error}", file=sys.stderr)
        sys.exit(1)
