"""Tests for scripts/deploy/mac-node-codesign.sh and darwin build/install signing hooks."""
import json
import os
from pathlib import Path
import platform
import shutil
import stat
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
HELPER = ROOT / "scripts/deploy/mac-node-codesign.sh"
DEPLOY = ROOT / "scripts/deploy/deploy.sh"
PUBLISH = ROOT / "scripts/release/publish.sh"
INSTALL = ROOT / "scripts/deploy/install.sh"
BASH = shutil.which("bash") or "/bin/bash"

# 64-bit little-endian Mach-O magic (MH_MAGIC_64 = 0xfeedfacf -> cf fa ed fe on disk)
FAKE_MACHO = b"\xcf\xfa\xed\xfe" + b"\x00" * 60


def write_executable(path: Path, body: str) -> None:
    path.write_text(body, encoding="utf-8")
    path.chmod(0o755)


class MacNodeCodesignHelperTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp, ignore_errors=True)
        self.stubs = self.tmp / "stubs"
        self.stubs.mkdir()
        self.home = self.tmp / "home"
        self.home.mkdir()
        self.state = self.home / ".persona"
        self.state.mkdir()
        self.log = self.tmp / "codesign.log"

        # Default stub uname reports Darwin.
        write_executable(
            self.stubs / "uname",
            "#!/bin/sh\nif [ \"$1\" = -s ]; then printf '%s\\n' \"${STUB_UNAME_S:-Darwin}\"; else /usr/bin/uname \"$@\"; fi\n",
        )
        # Default stub security outputs STUB_SECURITY_OUT.
        write_executable(
            self.stubs / "security",
            "#!/bin/sh\nprintf '%s\\n' \"${STUB_SECURITY_OUT:-}\"\n",
        )
        # Stub codesign records calls and simulates stable vs ad-hoc DR based on STUB_CODESIGN_MODE.
        write_executable(
            self.stubs / "codesign",
            """#!/bin/bash
printf '%s\\n' "$*" >> "$CODESIGN_LOG"
case "$1" in
  -d)
    target="${@: -1}"
    state_file="$target.stub_dr"
    if [ -f "$state_file" ]; then
      cat "$state_file"
      exit 0
    fi
    if [ "${STUB_INITIAL_OFFICIAL:-0}" = "1" ]; then
      echo 'designated => identifier "com.nwverse.persona-node" and anchor apple generic and certificate leaf[subject.OU] = "OFFICIAL1"'
    else
      echo '# designated => cdhash H"deadbeef00000000000000000000000000000000"'
    fi
    exit 0
    ;;
  --verify)
    if [ "${STUB_VERIFY_FAIL:-0}" = "1" ]; then
      echo "verify failed" >&2
      exit 1
    fi
    exit 0
    ;;
  --force)
    sign_id=""
    ident=""
    target="${@: -1}"
    prev=""
    for arg in "$@"; do
      case "$prev" in
        --sign) sign_id="$arg" ;;
        --identifier) ident="$arg" ;;
      esac
      prev="$arg"
    done
    if [ "${STUB_CERT_SIGN_FAIL:-0}" = "1" ] && [ "$sign_id" != "-" ]; then
      echo "errSecInternalComponent" >&2
      exit 1
    fi
    if [ "$sign_id" = "-" ]; then
      echo '# designated => cdhash H"1111111111111111111111111111111111111111"' > "$target.stub_dr"
    else
      echo "designated => identifier \\"$ident\\" and anchor apple generic and certificate leaf[subject.CN] = \\"$sign_id\\"" > "$target.stub_dr"
    fi
    exit 0
    ;;
esac
exit 0
""",
        )

    def env(self, **extra):
        base = {
            "PATH": f"{self.stubs}:/usr/bin:/bin",
            "HOME": str(self.home),
            "PERSONA_HOME": str(self.state),
            "CODESIGN_LOG": str(self.log),
        }
        base.update(extra)
        return base

    def run_helper(self, *args, **extra):
        return subprocess.run(
            [BASH, str(HELPER), *args],
            env=self.env(**extra),
            capture_output=True,
            text=True,
            timeout=15,
        )

    def test_detect_priority_and_modes(self):
        cfg = self.state / "node-signing.json"
        cfg.write_text(json.dumps({"identity": "Apple Development: FromConfig (CFG1234567)"}), encoding="utf-8")
        keychain_out = (
            '  1) 1111111111111111111111111111111111111111 "Persona Node Local Code Signing"\n'
            '  2) 2222222222222222222222222222222222222222 "Apple Development: Keychain (KEY1234567)"\n'
            "     2 valid identities found"
        )

        # Primary env wins over everything.
        r = self.run_helper(
            "detect",
            PERSONA_NODE_CODESIGN_IDENTITY="Apple Development: EnvWin (ENV1234567)",
            PERSONA_CODESIGN_IDENTITY="Apple Development: LegacyEnv (LEG1234567)",
            STUB_SECURITY_OUT=keychain_out,
        )
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(r.stdout.strip(), "Apple Development: EnvWin (ENV1234567)")

        # Config wins over keychain when env is unset.
        r = self.run_helper("detect", STUB_SECURITY_OUT=keychain_out)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(r.stdout.strip(), "Apple Development: FromConfig (CFG1234567)")

        # --explicit-only ignores config and keychain.
        r = self.run_helper("detect", "--explicit-only", STUB_SECURITY_OUT=keychain_out)
        self.assertNotEqual(r.returncode, 0)

        # Preferred local cert wins over other keychain certs when config is absent.
        cfg.unlink()
        r = self.run_helper("detect", STUB_SECURITY_OUT=keychain_out)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(r.stdout.strip(), "Persona Node Local Code Signing")

        # Unique Apple Development cert is selected when preferred local cert is absent.
        unique_dev = '  1) 2222222222222222222222222222222222222222 "Apple Development: Unique (UNI1234567)"\n     1 valid identities found'
        r = self.run_helper("detect", STUB_SECURITY_OUT=unique_dev)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(r.stdout.strip(), "Apple Development: Unique (UNI1234567)")

        # Auto-discovery disabled refuses keychain lookup.
        r = self.run_helper("detect", PERSONA_NODE_CODESIGN_AUTO="0", STUB_SECURITY_OUT=unique_dev)
        self.assertNotEqual(r.returncode, 0)

        # Multiple ambiguous Apple Development certs return exit code 2 without guessing.
        ambiguous = (
            '  1) 1111111111111111111111111111111111111111 "Apple Development: One (AAA1111111)"\n'
            '  2) 2222222222222222222222222222222222222222 "Apple Development: Two (BBB2222222)"\n'
            "     2 valid identities found"
        )
        r = self.run_helper("detect", STUB_SECURITY_OUT=ambiguous)
        self.assertEqual(r.returncode, 2)

    def test_sign_directory_with_certificate_and_fixed_identifiers(self):
        out_dir = self.tmp / "bin"
        out_dir.mkdir()
        (out_dir / "persona-node-darwin-arm64").write_bytes(FAKE_MACHO)
        (out_dir / "personad-darwin-amd64").write_bytes(FAKE_MACHO)
        (out_dir / "persona-node-linux-amd64").write_bytes(b"\x7fELF" + b"\x00" * 60)

        r = self.run_helper(
            "sign",
            str(out_dir),
            "--allow-adhoc-fallback",
            PERSONA_NODE_CODESIGN_IDENTITY="Apple Development: Sample (TEAM123456)",
        )
        self.assertEqual(r.returncode, 0, r.stderr)
        calls = self.log.read_text(encoding="utf-8")
        self.assertIn("--identifier com.nwverse.persona-node", calls)
        self.assertIn("--identifier com.nwverse.personad", calls)
        self.assertIn("--sign Apple Development: Sample (TEAM123456)", calls)
        self.assertNotIn("persona-node-linux-amd64", calls)

    def test_sign_falls_back_gracefully_when_no_cert_or_cert_fails(self):
        binary = self.tmp / "persona-node"
        binary.write_bytes(FAKE_MACHO)

        # Without fallback flag, missing cert fails clearly.
        r = self.run_helper("sign", str(binary), STUB_SECURITY_OUT="     0 valid identities found")
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("PERSONA_NODE_CODESIGN_IDENTITY", r.stderr)

        # With fallback flag, falls back to ad-hoc fixed identifier and prints note.
        r = self.run_helper(
            "sign", str(binary), "--allow-adhoc-fallback", STUB_SECURITY_OUT="     0 valid identities found"
        )
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn("ad-hoc identifier com.nwverse.persona-node", r.stderr)
        self.assertIn("--sign - --identifier com.nwverse.persona-node", self.log.read_text(encoding="utf-8"))

        # When cert signing fails (e.g. locked keychain), fallback still succeeds cleanly.
        self.log.unlink()
        r = self.run_helper(
            "sign",
            str(binary),
            "--allow-adhoc-fallback",
            PERSONA_NODE_CODESIGN_IDENTITY="Apple Development: Locked (LOCK123456)",
            STUB_CERT_SIGN_FAIL="1",
        )
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn("falling back to ad-hoc", r.stderr)

    def test_preserves_existing_certificate_signature_and_skips_linux(self):
        binary = self.tmp / "persona-node"
        binary.write_bytes(FAKE_MACHO)

        r = self.run_helper(
            "sign",
            str(binary),
            PERSONA_NODE_CODESIGN_IDENTITY="Apple Development: Local (LOC1234567)",
            STUB_INITIAL_OFFICIAL="1",
        )
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn("preserving it", r.stderr)
        self.assertNotIn("--force", self.log.read_text(encoding="utf-8"))

        # Linux host is a no-op (never breaks CI/cross-compilation).
        self.log.unlink()
        r = self.run_helper("sign", str(binary), STUB_UNAME_S="Linux")
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertFalse(self.log.exists())

    def test_init_config_writes_valid_0600_json(self):
        r = self.run_helper(
            "init-config",
            "--identity",
            "Apple Development: Sample (TEAM123456)",
            "--identifier",
            "com.nwverse.persona-node",
        )
        self.assertEqual(r.returncode, 0, r.stderr)
        cfg = self.state / "node-signing.json"
        self.assertTrue(cfg.is_file())
        self.assertEqual(stat.S_IMODE(cfg.stat().st_mode), 0o600)
        self.assertEqual(
            json.loads(cfg.read_text(encoding="utf-8")),
            {"identity": "Apple Development: Sample (TEAM123456)", "identifier": "com.nwverse.persona-node"},
        )

        # Ad-hoc '-' must be rejected.
        bad = self.run_helper("init-config", "--identity", "-")
        self.assertNotEqual(bad.returncode, 0)

    def test_deploy_publish_and_install_wiring(self):
        self.assertIn("mac-node-codesign.sh", DEPLOY.read_text(encoding="utf-8"))
        self.assertIn("sign_darwin_binaries bin", DEPLOY.read_text(encoding="utf-8"))
        pub_text = PUBLISH.read_text(encoding="utf-8")
        self.assertIn("mac-node-codesign.sh", pub_text)
        self.assertIn("--explicit-only --allow-adhoc-fallback", pub_text)
        inst_text = INSTALL.read_text(encoding="utf-8")
        self.assertIn("sign_darwin_installed", inst_text)
        self.assertIn("PERSONA_NODE_CODESIGN_IDENTITY", inst_text)

    def test_install_sh_sign_darwin_installed_signs_macho_and_skips_scripts(self):
        # Extract sign_darwin_installed from install.sh and run it under POSIX sh with stubs.
        text = INSTALL.read_text(encoding="utf-8")
        start = text.index("sign_darwin_installed() {")
        end = text.index("\n# place <name>", start)
        fn_src = text[start:end]

        macho = self.tmp / "persona-node"
        macho.write_bytes(FAKE_MACHO)
        script = self.tmp / "persona-node-script"
        script.write_text("#!/bin/sh\necho hi\n", encoding="utf-8")

        runner = f"""set -eu
os=darwin
STATE='{self.state}'
{fn_src}
sign_darwin_installed '{script}' persona-node
sign_darwin_installed '{macho}' persona-node
"""
        r = subprocess.run(
            ["/bin/sh", "-c", runner],
            env=self.env(PERSONA_NODE_CODESIGN_IDENTITY="Apple Development: InstallTest (INST123456)"),
            capture_output=True,
            text=True,
            timeout=15,
        )
        self.assertEqual(r.returncode, 0, r.stderr)
        calls = self.log.read_text(encoding="utf-8")
        self.assertNotIn("persona-node-script", calls)
        self.assertIn("--sign Apple Development: InstallTest (INST123456) --identifier com.nwverse.persona-node", calls)

    def test_real_codesign_two_builds_keep_identical_dr(self):
        identity = os.environ.get("PERSONA_TEST_CODESIGN_IDENTITY", "")
        if platform.system() != "Darwin" or not identity:
            self.skipTest("requires Darwin and PERSONA_TEST_CODESIGN_IDENTITY")
        go_bin = shutil.which("go")
        if not go_bin:
            self.skipTest("go not on PATH")

        bins = []
        for idx in ("build-one", "build-two"):
            src = self.tmp / f"{idx}.go"
            src.write_text(f'package main\nimport "fmt"\nfunc main() {{ fmt.Println("{idx}") }}\n', encoding="utf-8")
            out = self.tmp / f"persona-node-{idx}"
            subprocess.run([go_bin, "build", "-o", str(out), str(src)], check=True, capture_output=True, text=True)
            res = subprocess.run(
                [BASH, str(HELPER), "sign", str(out), "--identity", identity, "--identifier", "com.nwverse.persona-node"],
                env={**os.environ, "PERSONA_HOME": str(self.state)},
                capture_output=True,
                text=True,
                timeout=30,
            )
            self.assertEqual(res.returncode, 0, res.stderr)
            bins.append(out)

        drs, cdhashes = [], []
        for b in bins:
            dr = subprocess.run(["/usr/bin/codesign", "-d", "-r-", str(b)], check=True, capture_output=True, text=True)
            dv = subprocess.run(["/usr/bin/codesign", "-dv", "--verbose=4", str(b)], check=True, capture_output=True, text=True)
            dr_text = (dr.stdout + dr.stderr).split("designated => ", 1)[1].splitlines()[0].strip()
            cdhash = next(line.split("=", 1)[1] for line in (dv.stdout + dv.stderr).splitlines() if line.startswith("CDHash="))
            self.assertIn('identifier "com.nwverse.persona-node"', dr_text)
            self.assertNotIn("cdhash", dr_text)
            drs.append(dr_text)
            cdhashes.append(cdhash)

        self.assertEqual(drs[0], drs[1], "two distinct builds must share one identical Designated Requirement")
        self.assertNotEqual(cdhashes[0], cdhashes[1], "two distinct builds must have different CDHashes")


if __name__ == "__main__":
    unittest.main()
