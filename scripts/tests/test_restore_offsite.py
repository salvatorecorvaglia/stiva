import os
from pathlib import Path
import subprocess
import tempfile
import unittest


SCRIPT = Path(__file__).resolve().parents[1] / "restore-offsite.sh"


class OffsiteRestoreTest(unittest.TestCase):
    def run_restore(self, native_status=0, extra_directory=False):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            restore = root / "restore"
            restore.mkdir()
            metrics = root / "metrics"
            metrics.mkdir()
            log = root / "docker.log"
            restic = root / "restic"
            restic.write_text(
                """#!/bin/sh
[ "$1" = restore ] && [ "$2" = abcdef012345 ] && [ "$3" = --target ] || exit 2
mkdir "$4/stiva-before"
if [ "$RESTORE_TEST_EXTRA" = yes ]; then mkdir "$4/stiva-other"; fi
"""
            )
            docker = root / "docker"
            docker.write_text(
                """#!/bin/sh
printf '%s\\n' "$@" > "$RESTORE_TEST_LOG"
case "$*" in
  *' --network none '*' restore --source /snapshot/stiva-before --output /drill/data') ;;
  *) exit 2 ;;
esac
[ "$RESTORE_TEST_STATUS" = 0 ] || exit "$RESTORE_TEST_STATUS"
for arg do
  case "$arg" in
    *:/drill) mkdir "${arg%:/drill}/data"; exit $? ;;
  esac
done
exit 2
"""
            )
            for tool in (restic, docker):
                tool.chmod(0o755)
            env = {
                **os.environ,
                "PATH": f"{root}:{os.environ['PATH']}",
                "STIVA_RESTORE_ROOT": str(restore),
                "STIVA_TEXTFILE_DIR": str(metrics),
                "STIVA_IMAGE": "stiva:test",
                "RESTORE_TEST_LOG": str(log),
                "RESTORE_TEST_STATUS": str(native_status),
                "RESTORE_TEST_EXTRA": "yes" if extra_directory else "no",
            }
            restored_metric = metrics / "stiva-backup-restore.prom"
            restored_metric.write_text("stiva_backup_last_restored_timestamp_seconds 1\n")
            result = subprocess.run(
                ["bash", str(SCRIPT), "abcdef012345"], env=env, capture_output=True, text=True, timeout=10
            )
            if extra_directory:
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse(log.exists())
            else:
                commands = log.read_text()
                self.assertIn(":/snapshot:ro\n", commands)
                self.assertIn("/output:/drill\n", commands)
            if native_status == 0 and not extra_directory:
                self.assertEqual(result.returncode, 0, result.stderr)
                [drill] = restore.iterdir()
                self.assertTrue((drill / "output" / "data").is_dir())
                self.assertFalse((drill / "snapshot").exists())
                self.assertTrue((metrics / "stiva-backup-restore-duration.prom").is_file())
                self.assertNotEqual(restored_metric.read_text().split()[-1], "1")
            else:
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(list(restore.iterdir()), [])
                self.assertEqual(restored_metric.read_text().split()[-1], "1")

    def test_restores_to_a_fresh_isolated_target(self):
        self.run_restore()

    def test_invalid_native_backup_keeps_previous_success(self):
        self.run_restore(native_status=1)

    def test_ambiguous_snapshot_is_rejected(self):
        self.run_restore(extra_directory=True)
