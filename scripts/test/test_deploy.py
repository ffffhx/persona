"""Exercise the Hub deploy admission with a simulated SSH target and real shell execution."""

import os
from pathlib import Path
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[2]


class HubDeployAdmissionTest(unittest.TestCase):
    def test_staged_candidate_gates_database_and_rollback_files(self):
        source = (ROOT / "scripts/deploy/deploy.sh").read_text()
        check = "check_hub_upgrade() {" + source.split("check_hub_upgrade() {", 1)[1].split("\n}\n", 1)[0] + "\n}\n"
        hub_steps = "hub_plat=$(machine_platform" + source.split('"$HUB")\n      hub_plat=$(machine_platform', 1)[1].split(
            '\n      for p in persona-hub', 1
        )[0]
        for verdict, code in (("direct_start", 0), ("requires_controlled_update", 1), ("unknown", 1)):
            with self.subTest(verdict=verdict), tempfile.TemporaryDirectory() as temporary:
                directory = Path(temporary)
                state = directory / "state with spaces"
                (state / "bin").mkdir(parents=True)
                installed = state / "bin/personad"
                previous = state / "bin/personad.prev"
                installed.write_text("old binary without upgrade check\n")
                previous.write_text("saved preimage\n")
                (directory / "bin").mkdir()
                (directory / "scripts").symlink_to(ROOT / "scripts", target_is_directory=True)
                work = directory / "server"
                work.mkdir()
                (work / "bin").symlink_to(directory / "bin", target_is_directory=True)
                candidate = directory / "bin/personad-linux-amd64"
                candidate.write_text(f'''#!/bin/sh
[ "$*" = "upgrade check" ] || exit 2
[ "$(dirname "$0")" != "$PERSONA_HOME/bin" ] || exit 2
[ "$(cat "$PERSONA_HOME/bin/personad.prev")" = "saved preimage" ] || exit 2
printf 'check\\n' >> "$TRACE"
printf '%s\\n' '{verdict}'
exit {code}
''')
                trace = directory / "trace"
                sh = r'''set -euo pipefail
t=hub
PERSONA_HUB_SSH=mock
machine_platform() { echo linux-amd64; }
ssh() {
    if [ "${@: -1}" = "bash -s" ]; then
        cat >/dev/null
        printf 'db\n' >> "$TRACE"
    else
        bash -c "${@: -1}"
    fi
}
install_bin() {
    printf 'install\n' >> "$TRACE"
    cp "$PERSONA_HOME/bin/personad" "$PERSONA_HOME/bin/personad.prev"
}
''' + check + hub_steps
                result = subprocess.run(
                    ["bash", "-c", sh], cwd=work, text=True, capture_output=True, timeout=10,
                    env=dict(os.environ, PERSONA_HOME=str(state), TRACE=str(trace), TMPDIR=temporary),
                )
                self.assertEqual(result.returncode, code, result.stderr)
                self.assertIn(verdict, result.stdout)
                self.assertEqual(trace.read_text().splitlines(), ["check", "db", "install"] if code == 0 else ["check"])
                self.assertEqual(previous.read_text(), installed.read_text() if code == 0 else "saved preimage\n")
                self.assertEqual(set(directory.iterdir()), {state, directory / "bin", directory / "scripts", work, trace})


if __name__ == "__main__":
    unittest.main()
