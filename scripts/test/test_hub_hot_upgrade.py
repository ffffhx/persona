"""Exercise the hot-upgrade helper entirely with disposable shell fixtures."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


SCRIPT = Path(__file__).resolve().parents[1] / "deploy" / "hub-hot-upgrade.sh"


class HotUpgrade(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.home = Path(tmp.name)
        self.target = self.home / 'bin' / 'personad'
        self.target.parent.mkdir()
        self.prev = self.target.with_suffix('.prev')
        self.candidate = self.home / 'new version'
        for binary, label in [(self.target, 'old'), (self.candidate, 'new')]:
            binary.write_text(f'''#!/bin/sh
echo "{label} $*" >> "$PERSONA_HOME/calls"
[ "$1 $2" = "hub switch" ] || exit 2
if [ "$3" = "--status" ]; then
    [ -z "$NO_EDGE" ] || exit 3
    slot=a
    [ ! -f "$PERSONA_HOME/active" ] || slot=$(cat "$PERSONA_HOME/active")
    echo "slot $slot serving ($PERSONA_HOME/bin/personad)"
    exit 0
fi
[ "$3" = "--binary" ] && [ "$4" = "$0" ] || exit 2
[ "$5" = "--prev" ] && [ "$6" = "$0.prev" ] && [ -x "$6" ] || exit 2
case "${{SWITCH_RC:-0}}" in
  0) echo "{label}" > "$PERSONA_HOME/active" ;;
  1) echo "hub switch: rejected (serving: old, build 1)" >&2 ;;
  *) echo "lost control connection" >&2 ;;
esac
exit "${{SWITCH_RC:-0}}"
''')
            binary.chmod(0o755)
        self.old = self.target.read_bytes()
        self.new = self.candidate.read_bytes()

    def invoke(self, *args, **env):
        return subprocess.run(['bash', str(SCRIPT), *args], capture_output=True, text=True,
                              env={**os.environ, 'PERSONA_HOME': str(self.home), **env})

    def test_switch_and_rollback(self):
        result = self.invoke('--binary', self.candidate)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.target.read_bytes(), self.prev.read_bytes()), (self.new, self.old))
        result = self.invoke('--rollback')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.target.read_bytes(), self.prev.read_bytes()), (self.old, self.new))

    def test_failed_switch_restores_installed_program(self):
        self.assertNotEqual(self.invoke('--binary', self.candidate, SWITCH_RC='1').returncode, 0)
        self.assertEqual(self.target.read_bytes(), self.old)
        self.assertEqual(self.prev.read_bytes(), self.old)

    def test_unknown_outcome_preserves_both_images_and_blocks_retry(self):
        result = self.invoke('--binary', self.candidate, SWITCH_RC='2')
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("outcome uncertain", result.stderr)
        self.assertEqual((self.target.read_bytes(), self.prev.read_bytes()), (self.new, self.old))
        self.assertNotEqual(self.invoke('--rollback').returncode, 0)

    def test_dry_run_and_missing_edge_leave_files_alone(self):
        self.assertEqual(self.invoke('--binary', self.candidate, '--dry-run').returncode, 0)
        self.assertFalse((self.home / 'calls').exists())
        self.assertNotEqual(self.invoke('--binary', self.candidate, NO_EDGE='1').returncode, 0)
        self.assertEqual(self.target.read_bytes(), self.old)
        self.assertFalse(self.prev.exists())


if __name__ == '__main__':
    unittest.main()
