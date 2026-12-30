"""Local installer lifecycle tests; no real application or signals are used.

Run: python3 -m unittest discover -s scripts -p test_install_local_macos_app.py
"""
import errno
import importlib.util
import os
from pathlib import Path
import shutil
import struct
import subprocess
import tempfile
import unittest
from unittest.mock import patch


SCRIPTS = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("local_gui_pids", SCRIPTS / "local-macos-gui-pids.py")
discovery = importlib.util.module_from_spec(spec)
spec.loader.exec_module(discovery)


class DiscoveryTests(unittest.TestCase):
    def test_procargs_preserves_spaces_and_empty_arguments(self):
        executable = "/Applications/Water Dev.app/Contents/MacOS/water-dev"
        args = [executable, "--config", "/tmp/file name.json", "--ssh", ""]
        blob = (struct.pack("@i", len(args)) + os.fsencode(executable) + b"\0\0\0"
                + b"\0".join(os.fsencode(arg) for arg in args) + b"\0EXTRA=environment\0")
        self.assertEqual(discovery.parse_procargs(blob), (executable, args))

    def test_only_gui_roles(self):
        for args in ([], ["-psn_0_123"], ["--foreground", "--config", "/tmp/a b.json"],
                     ["--control-socket=/tmp/path ctl", "--ssh", "server"], ["-foreground"]):
            with self.subTest(args=args):
                self.assertTrue(discovery.is_gui(args))
        for args in (["--internal-server"], ["--pty-supervisor"], ["--internal-install-update", "file"],
                     ["__ssh_askpass"], ["tui"], ["mcp"], ["--socket", "/tmp/a b", "ctl"],
                     ["--config=/tmp/a b", "state"], ["--config"], ["--version"]):
            with self.subTest(args=args):
                self.assertFalse(discovery.is_gui(args))

    def test_pid_discovery_uses_executable_uid_state_and_exact_argv(self):
        target = "/Applications/Water Dev.app/Contents/MacOS/water-dev"
        other = "/Other/Water Dev.app/Contents/MacOS/water-dev"
        uid = os.geteuid()
        rows = "\n".join(f"{pid} {owner} {state} {command}" for pid, owner, state, command in [
            (101, uid, "S", target), (102, uid, "S", target), (103, uid, "S", target),
            (104, uid, "S", target), (105, uid + 1, "S", target), (106, uid, "Z", target),
            (107, uid, "S", other), (108, uid, "S", "/bin/bash"), (109, uid, "S", target),
        ])
        argv = {
            101: (target, [target, "--foreground", "--config", "/tmp/config with spaces"]),
            102: (target, [target, "--internal-server"]),
            103: (target, [target, "--pty-supervisor"]),
            104: (target, [target, "--config", "/tmp/config with spaces", "state"]),
            107: (other, [other]),
        }

        def read(pid):
            if pid == 109:
                raise OSError(errno.ESRCH, "exited")
            return argv[pid]

        with patch.object(discovery.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, rows)), \
                patch.object(discovery, "read_procargs", side_effect=read):
            self.assertEqual(list(discovery.list_gui_pids(target)), [101])

    def test_discovery_error_not_silently_empty(self):
        with patch.object(discovery.subprocess, "run", side_effect=subprocess.CalledProcessError(1, "ps")):
            with self.assertRaises(subprocess.CalledProcessError):
                list(discovery.list_gui_pids("/Applications/Water.app/Contents/MacOS/water"))


# All platform commands and the PID discovery executable are fixtures. The
# original shell entry point still handles staging, exit checks, and rollback.
PLATFORM = r"""#!/bin/bash
set -eu
command="$(basename "$0")"
case "$command" in
  uname) echo Darwin ;;
  codesign) echo Signature=valid ;;
  ditto) cp -R "$1" "$2" ;;
  discover)
    printf 'discover:%s\n' "$2" >>"$LOG"
    [[ "${DISCOVERY_ERROR:-0}" == 0 ]] || exit 1
    cat "$PIDS"
    ;;
  osascript)
    [[ "$(cat "$TARGET/version")" == "$OLD_VERSION" ]] || exit 77
    echo quit >>"$LOG"
    if [[ "${QUIT_MODE:-normal}" == normal ]]; then : >"$PIDS"; fi
    ;;
  kill)
    printf 'kill:%s\n' "$*" >>"$LOG"
    if [[ "${QUIT_MODE:-normal}" == term && "$1" == -TERM ]] ||
       [[ "${QUIT_MODE:-normal}" == force && "$1" == -KILL ]]; then
      : >"$PIDS"
    fi
    ;;
  sleep) : ;;
  mv)
    if [[ "${FAIL_REPLACE:-0}" == 1 && "$1" == *staging* ]]; then exit 1; fi
    /bin/mv "$@"
    if [[ "${RESTART_DURING_INSTALL:-0}" == 1 && "$1" == *staging* ]]; then echo 900000003 >"$PIDS"; fi
    ;;
  open)
    [[ "$1" == -a && "$2" == "$TARGET" ]] || exit 76
    [[ ! -s "$PIDS" ]] || exit 75
    echo open >>"$LOG"
    echo 900000001 >"$PIDS"
    ;;
esac
"""


class InstallerTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="water-macos-installer-")
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.scripts = self.root / "scripts"
        self.scripts.mkdir()
        self.installer = self.scripts / "install-local-macos-app.sh"
        shutil.copyfile(SCRIPTS / self.installer.name, self.installer)
        self.bin = self.root / "bin"
        self.bin.mkdir()
        for name in ["uname", "codesign", "ditto", "discover", "osascript", "kill", "sleep", "mv", "open"]:
            executable = self.bin / name
            executable.write_text(PLATFORM.replace(r"\$", "$"))
            executable.chmod(0o755)
        self.install_dir = self.root / "Applications With Spaces"
        self.install_dir.mkdir()
        self.log = self.root / "log"
        self.log.touch()
        self.pids = self.root / "pids"
        self.pids.write_text("900000001\n900000002\n")

    def fixture(self, variant="release"):
        name = "Water Dev.app" if variant == "dev" else "Water.app"
        self.target = self.install_dir / name
        self.target.mkdir()
        (self.target / "version").write_text("old")
        built = self.root / "dist" / name
        built.mkdir(parents=True)
        (built / "version").write_text("new")
        self.env = dict(os.environ, PATH=f"{self.bin}{os.pathsep}{os.environ['PATH']}",
                        WATER_PYTHON=str(self.bin / "discover"), INSTALL_DIR=str(self.install_dir),
                        WATER_APP_VARIANT=variant, TARGET=str(self.target), PIDS=str(self.pids),
                        LOG=str(self.log), OLD_VERSION="old")

    def run_install(self, *args, **env):
        return subprocess.run(["bash", str(self.installer), "--skip-build", *args],
                              env=dict(self.env, **env), capture_output=True, text=True, timeout=15)

    def test_two_relaunches_leave_one_gui(self):
        self.fixture("dev")
        for old in ("old", "new"):
            result = self.run_install("--relaunch", OLD_VERSION=old)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(self.pids.read_text(), "900000001\n")
            self.assertEqual((self.target / "version").read_text(), "new")
        log = self.log.read_text()
        self.assertIn(f"discover:{self.target}/Contents/MacOS/water-dev", log)
        self.assertEqual(log.count("quit\n"), 2)
        self.assertEqual(log.count("open\n"), 2)

    def test_force_escalation_targets_only_discovered_pids(self):
        self.fixture()
        result = self.run_install("--relaunch", QUIT_MODE="force")
        self.assertEqual(result.returncode, 0, result.stderr)
        log = self.log.read_text()
        self.assertIn("kill:-TERM 900000001 900000002", log)
        self.assertIn("kill:-KILL 900000001 900000002", log)
        self.assertEqual(self.pids.read_text(), "900000001\n")

    def test_surviving_gui_prevents_replacement_and_launch(self):
        self.fixture()
        result = self.run_install("--relaunch", QUIT_MODE="stuck")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("installation aborted", result.stderr)
        self.assertEqual((self.target / "version").read_text(), "old")
        self.assertNotIn("open\n", self.log.read_text())

    def test_discovery_failure_prevents_replacement_and_launch(self):
        self.fixture()
        result = self.run_install("--relaunch", DISCOVERY_ERROR="1")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual((self.target / "version").read_text(), "old")
        self.assertNotIn("open\n", self.log.read_text())

    def test_gui_started_during_replacement_prevents_duplicate_launch(self):
        self.fixture()
        result = self.run_install("--relaunch", RESTART_DURING_INSTALL="1")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("refusing to launch a second GUI", result.stderr)
        self.assertEqual((self.target / "version").read_text(), "new")
        self.assertNotIn("open\n", self.log.read_text())

    def test_failed_replacement_rolls_back(self):
        self.fixture()
        result = self.run_install("--relaunch", FAIL_REPLACE="1")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual((self.target / "version").read_text(), "old")
        self.assertNotIn("open\n", self.log.read_text())

    def test_install_without_relaunch_never_touches_gui(self):
        self.fixture()
        result = self.run_install()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.pids.read_text(), "900000001\n900000002\n")
        self.assertEqual(self.log.read_text(), "")
        self.assertEqual((self.target / "version").read_text(), "new")


if __name__ == "__main__":
    unittest.main()
