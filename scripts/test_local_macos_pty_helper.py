"""Exercise local --relaunch bundle replacement with fake platform commands."""
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


SCRIPTS = Path(__file__).resolve().parent
PLATFORM = r"""#!/bin/bash
set -eu
name="$(basename "$0")"
case "$name" in
  uname) echo Darwin ;;
  codesign)
    if [[ "$1" == --verify && "$4" == *staging* && "${FAIL_VERIFY:-0}" == 1 ]]; then exit 1; fi
    echo "Signature=valid"
    ;;
  ditto) cp -R "$1" "$2" ;;
  ps) : ;;
  open) echo open >>"$LOG" ;;
  ln)
    [[ "${FAIL_LINK:-0}" != 1 ]] || exit 1
    /bin/ln "$@"
    ;;
  mv)
    if [[ "${FAIL_SWAP:-0}" == 1 && "$1" == *staging* && "$1" == *.app.staging.* && "$1" != */Contents/* ]]; then
      exit 1
    fi
    /bin/mv "$@"
    ;;
esac
"""


class StableHelperTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="water-helper-install-")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        scripts = self.root / "scripts"
        scripts.mkdir()
        self.installer = scripts / "install-local-macos-app.sh"
        shutil.copyfile(SCRIPTS / self.installer.name, self.installer)
        self.bin = self.root / "bin"
        self.bin.mkdir()
        for name in ["uname", "codesign", "ditto", "ps", "open", "ln", "mv"]:
            fixture = self.bin / name
            fixture.write_text(PLATFORM)
            fixture.chmod(0o755)
        self.install = self.root / "Applications With Spaces"
        self.old = self.install / "Water.app" / "Contents" / "MacOS" / "water-pty"
        self.new = self.root / "dist" / "Water.app" / "Contents" / "MacOS" / "water-pty"
        for helper in [self.old, self.new]:
            helper.parent.mkdir(parents=True)
            helper.write_text("same signed helper bytes")
        os.utime(self.old, (100, 100))
        self.log = self.root / "log"
        self.log.touch()
        self.env = dict(os.environ, INSTALL_DIR=str(self.install), LOG=str(self.log),
                        PATH=f"{self.bin}{os.pathsep}{os.environ['PATH']}", WATER_APP_VARIANT="release")

    def run_install(self, **env):
        return subprocess.run(["bash", str(self.installer), "--skip-build", "--relaunch"],
                              env=dict(self.env, **env), capture_output=True, text=True, timeout=15)

    def test_two_gui_upgrades_reuse_exact_helper_inode_and_mtime(self):
        before = self.old.stat()
        for _ in range(3):
            result = self.run_install()
            self.assertEqual(result.returncode, 0, result.stderr)
            after = self.old.stat()
            self.assertEqual((before.st_dev, before.st_ino, before.st_mtime_ns),
                             (after.st_dev, after.st_ino, after.st_mtime_ns))
        self.assertEqual(self.log.read_text().count("open\n"), 3)

    def test_changed_helper_never_linked_and_swap_rolls_back(self):
        before = self.old.stat()
        self.new.write_text("different signed helper bytes")
        result = self.run_install(FAIL_SWAP="1")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.old.stat().st_ino, before.st_ino)
        self.assertEqual(self.old.read_text(), "same signed helper bytes")
        self.assertEqual(self.log.read_text(), "")

        result = self.run_install()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotEqual(self.old.stat().st_ino, before.st_ino)
        self.assertEqual(self.old.read_text(), "different signed helper bytes")

    def test_failed_hardlink_aborts_before_bundle_replacement(self):
        before = self.old.stat()
        result = self.run_install(FAIL_LINK="1")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.old.stat().st_ino, before.st_ino)
        self.assertEqual(self.log.read_text(), "")

    def test_failed_staging_verification_aborts_and_keeps_old_helper(self):
        before = self.old.stat()
        result = self.run_install(FAIL_VERIFY="1")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.old.stat().st_ino, before.st_ino)
        self.assertEqual(self.log.read_text(), "")


if __name__ == "__main__":
    unittest.main()
