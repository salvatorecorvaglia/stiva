import os
from pathlib import Path
import subprocess
import tempfile
import unittest


SCRIPT = Path(__file__).resolve().parents[1] / "backup-production.sh"


class BackupProductionTest(unittest.TestCase):
    def run_backup(self, verify_status, export_status=None):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for directory in ("data", "backup", "metrics"):
                (root / directory).mkdir()
            log = root / "docker.log"
            docker = root / "docker"
            docker.write_text(
                """#!/bin/sh
printf '%s\\n' "$*" >> "$BACKUP_TEST_LOG"
case " $* " in
  *' ps --status running '*) echo stiva-test ;;
  *' verify-backup '*) exit "$BACKUP_TEST_VERIFY_STATUS" ;;
esac
"""
            )
            docker.chmod(0o755)
            restic = root / "restic"
            restic.write_text(
                """#!/bin/sh
printf 'restic %s in %s\\n' "$*" "$PWD" >> "$BACKUP_TEST_LOG"
exit "$BACKUP_TEST_EXPORT_STATUS"
"""
            )
            restic.chmod(0o755)
            env = {
                **os.environ,
                "PATH": f"{root}:{os.environ['PATH']}",
                "STIVA_ENV_FILE": str(root / "test.env"),
                "STIVA_BACKUP_ROOT": str(root / "backup"),
                "STIVA_DATA_PATH": str(root / "data"),
                "STIVA_TEXTFILE_DIR": str(root / "metrics"),
                "STIVA_IMAGE": "stiva:test",
                "BACKUP_TEST_LOG": str(log),
                "BACKUP_TEST_VERIFY_STATUS": str(verify_status),
                "BACKUP_TEST_EXPORT_STATUS": str(export_status or 0),
                "STIVA_RESTIC_TAG": "" if export_status is None else "stiva-test",
                "RESTIC_REPOSITORY": str(root / "repository"),
                "RESTIC_REPOSITORY_FILE": "",
                "RESTIC_PASSWORD_FILE": "",
            }
            result = subprocess.run(
                ["bash", str(SCRIPT)], env=env, capture_output=True, text=True, timeout=10
            )
            commands = log.read_text().splitlines()
            expected = [
                " stop stiva",
                " backup --data-dir ",
                " start stiva",
                "/_ready",
                " verify-backup ",
            ]
            positions = [
                next(i for i, command in enumerate(commands) if fragment in command)
                for fragment in expected
            ]
            self.assertEqual(positions, sorted(set(positions)), commands)
            self.assertEqual(sum(line.endswith(" start stiva") for line in commands), 1)
            self.assertFalse((root / "backup" / ".stiva-backup-lock").exists())
            self.assertTrue((root / "metrics" / "stiva-backup-created.prom").is_file())
            offsite = root / "metrics" / "stiva-backup-offsite.prom"
            exports = [command for command in commands if command.startswith("restic ")]
            if export_status is not None and verify_status == 0:
                self.assertEqual(len(exports), 1)
                self.assertGreater(commands.index(exports[0]), positions[-1])
                self.assertIn("restic backup --tag stiva-test -- stiva-", exports[0])
                self.assertEqual(Path(exports[0].rsplit(' in ', 1)[-1]).resolve(), root.resolve() / 'backup')
                self.assertEqual(offsite.is_file(), export_status == 0)
            else:
                self.assertFalse(exports)
                self.assertFalse(offsite.exists())
            return result, (root / "metrics" / "stiva-backup.prom").is_file()

    def test_restart_and_readiness_precede_verification(self):
        result, verified = self.run_backup(0)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(verified)

    def test_failed_verification_does_not_publish_freshness(self):
        result, verified = self.run_backup(1)
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse(verified)

    def test_verified_backup_is_exported_after_restart(self):
        result, verified = self.run_backup(0, export_status=0)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(verified)

    def test_partial_export_preserves_local_verification(self):
        result, verified = self.run_backup(0, export_status=3)
        self.assertNotEqual(result.returncode, 0)
        self.assertTrue(verified)

    def test_failed_verification_prevents_remote_export(self):
        result, verified = self.run_backup(1, export_status=0)
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse(verified)
