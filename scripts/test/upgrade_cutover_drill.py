#!/usr/bin/env python3
"""Rehearse a real Hub, Manager and Node upgrade in a disposable Linux sandbox."""

import argparse
import base64
from contextlib import contextmanager, suppress
from datetime import datetime, timezone
from functools import partial
import gzip
import hashlib
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import platform
import re
import secrets
import shlex
import shutil
import signal
import socket
import stat
import subprocess
import sys
import tempfile
import threading
import time
import traceback
import urllib.error
import urllib.request

if __name__ == "__main__":
    sys.dont_write_bytecode = True

from server_test_env import PROXY_VARIABLES, clean_environment

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
FIXTURE = HERE / "testdata/upgrade_cutover_drill"
WEBDEV_HELPER = Path("server/internal/update/webdev.py")
# The parent of #19911, before personad could fence writes by database generation.
LEGACY_REVISION = "32c1e23dd28bfcb3558960190800c81f199568cf"
SCENARIOS = ("normal", "controlled", "pre-commit-rollback", "post-commit-restore",
             "legacy-backup", "plain-packages", "dev-confirm-restart")
DATABASES = {"hub": "hub", "hub_manager": "manager", "external": "manager"}
POLICY = {"format": 1, "hub_from_generation": 1, "manager_from_generation": 1,
          "config": [{"path": "token", "warning": True}]}
UPDATE = "/api/v1/hub/update"
HTTP = urllib.request.build_opener(urllib.request.ProxyHandler({}))


class DrillError(Exception):
    """A drill assertion or prerequisite failed."""


def parse_args(argv):
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("--scenario", choices=("all", *SCENARIOS), default="all")
    parser.add_argument("--from-bin", type=Path, help="trusted predecessor personad release binary")
    parser.add_argument("--to-bin", type=Path,
                        help="trusted candidate for the selected scenario (controlled release candidate for all)")
    parser.add_argument("--keep-on-fail", action="store_true", help="keep private sandbox files after a failed run")
    return parser.parse_args(argv)


def emit(**record):
    print(json.dumps(record), flush=True)


@contextmanager
def timing(phase, **labels):
    start = time.monotonic()
    status = "FAIL"
    try:
        yield
        status = "PASS"
    finally:
        emit(phase=phase, seconds=round(time.monotonic() - start, 3), status=status, **labels)


def require(condition, label):
    if not condition:
        raise DrillError(label)


def check(condition, label):
    require(condition, label)
    emit(assertion=label, status="PASS")


@contextmanager
def block_web_cleanup(directory):
    mode = stat.S_IMODE(directory.stat().st_mode)
    # The installer renames the Web directory, so keep a handle to restore access.
    fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fchmod(fd, 0)
        yield
    finally:
        os.fchmod(fd, mode)
        os.close(fd)


def stop_process(process):
    if process.poll() is not None:
        return
    with suppress(ProcessLookupError):
        os.killpg(process.pid, signal.SIGTERM)
    try:
        process.wait(timeout=5)
    except subprocess.TimeoutExpired:
        with suppress(ProcessLookupError):
            os.killpg(process.pid, signal.SIGKILL)
        process.wait(timeout=5)


def finish_command(process, timeout):
    try:
        return process.wait(timeout=timeout)
    finally:
        stop_process(process)


def write_json(path, value):
    with path.open("w", encoding="utf-8") as out:
        json.dump(value, out)


def read_json(path):
    return json.loads(path.read_text(encoding="utf-8"))


def digest(path):
    with path.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def copy_program(source, target):
    target.parent.mkdir(parents=True, exist_ok=True)
    shutil.copyfile(source, target)
    target.chmod(0o700)


def start(command, log, *, cwd, env, stdout=None, stdin=None):
    with log.open("ab") as out:
        return subprocess.Popen(command, cwd=cwd, env=env, start_new_session=True,
                                stdin=subprocess.DEVNULL if stdin is None else stdin,
                                stdout=out if stdout is None else stdout, stderr=out)


def command(args, log, *, cwd, env, timeout=30, capture=False):
    with tempfile.TemporaryFile(dir=log.parent) as output:
        process = start(args, log, cwd=cwd, env=env, stdout=output if capture else None)
        status = finish_command(process, timeout)
        if capture:
            output.seek(0)
            raw = output.read()
            if status:
                with log.open("ab") as out:
                    out.write(raw)
        require(status == 0, f"{log.stem} exited with status {status}")
        return raw.decode() if capture else None


def overlay(root):
    # Go overlays only the candidate's composition points. The checkout and
    # the running program's upgrade logic remain the real ones.
    overrides = {}
    replacements = {
        "upgrade/hub_policy.go": ("return Registry{}", "return drillRegistry()"),
        "db/migration_ledger.go": ("{BaselineGeneration, BaselineGeneration}", "{2, 2}"),
    }
    for name, (before, after) in replacements.items():
        source = ROOT / "server/internal" / name
        raw = source.read_text()
        require(raw.count(before) == 1, f"update the drill overlay for {name}")
        target = root / source.name
        target.write_text(raw.replace(before, after))
        overrides[str(source)] = str(target)
    overrides[str(ROOT / "server/internal/upgrade/cutover_drill_fixture.go")] = str(FIXTURE / "migration.go")
    policy = root / "hub-preflight.json"
    write_json(policy, POLICY)
    overrides[str(ROOT / "server/internal/upgrade/hub-preflight.json")] = str(policy)
    result = root / "overlay.json"
    write_json(result, {"Replace": overrides})
    return result


def build_metadata(version, build, commit):
    return {"version": version, "build": int(build), "commit": commit}


def local_binary(run, binary):
    import pwd

    profile_homes = {Path.home(), Path(pwd.getpwuid(os.getuid()).pw_dir)}
    runtime_roots = [home / name for home in profile_homes for name in (".persona", ".jarvis")]
    runtime_roots.extend(Path(os.environ[key]).expanduser() for key in ("PERSONA_HOME", "JARVIS_HOME")
                         if os.environ.get(key))
    require(not any(binary.is_relative_to(path.resolve()) for path in runtime_roots),
            "copy release binaries out of any live Persona home before using them")
    record = json.loads(run("binary-metadata", ["go", "version", "-m", "-json", binary], capture=True))
    require(record["Path"] == "github.com/nwverse/persona/server/cmd/personad", "expected a personad binary")
    settings = {item["Key"]: item["Value"] for item in record["Settings"]}
    commit = next((flag.removeprefix("main.commit=") for flag in shlex.split(settings.get("-ldflags", ""))
                   if flag.startswith("main.commit=")), settings.get("vcs.revision", ""))
    require(re.fullmatch(r"[0-9a-f]{40}", commit), "supplied personad needs an embedded source commit")
    return {"commit": commit}


def prepare(root, args, scenarios):
    host = os.environ
    env = clean_environment(host)
    # Resolve build caches before moving HOME. Only the compiler uses those
    # paths and the caller's network route for fetching Go dependencies.
    env.update({key: value for key, value in host.items() if key.upper() in PROXY_VARIABLES})

    def run(name, argv, *, cwd=ROOT / "server", **kwargs):
        return command(argv, root / (name + ".log"), cwd=cwd, env=env, **kwargs)

    def build_binary(kind, build, *, cwd=ROOT / "server", extra=()):
        flags = " ".join(["-s -w -X main.channel=release",
                          *(f"-X main.{key}={value}" for key, value in build.items())])
        run("build-" + kind, ["go", "build", "-trimpath", *extra, "-ldflags", flags,
                             "-o", root / kind, "./cmd/personad"], cwd=cwd, timeout=600)

    caches = json.loads(run("go-env", ["go", "env", "-json", "GOCACHE", "GOMODCACHE", "GOPATH"], capture=True))
    build_home = root / "build-home"
    build_home.mkdir()
    env.update(caches, HOME=str(build_home), TMPDIR=str(root), GOTMPDIR=str(root), GOFLAGS="", GOWORK="off",
               CGO_ENABLED="0")
    commit = run("source-commit", ["git", "-C", ROOT, "rev-parse", "HEAD"], capture=True).strip()
    supplied = {}
    for role, binary in (("from", args.from_bin), ("to", args.to_bin)):
        if binary is not None:
            path = binary.resolve(strict=True)
            supplied[role] = (path, local_binary(run, path))
    variants = {"old": build_metadata("v0.0.1", 200001010000, commit)}
    if "normal" in scenarios:
        variants["normal"] = build_metadata("v0.0.2", 209901010000, commit)
    if any(scenario not in ("normal", "dev-confirm-restart") for scenario in scenarios):
        variants["controlled"] = build_metadata("v0.0.2", 209901010000, commit)
    if "dev-confirm-restart" in scenarios:
        number = 209901010001
        variants["development"] = build_metadata(f"web-dev-{commit[:12]}-{number}", number, commit)
        shutil.copyfile(ROOT / WEBDEV_HELPER, root / "webdev.py")
    policy_overlay = None
    for kind, build in variants.items():
        with timing("prepare_binary", binary=kind):
            source = supplied.get("from" if kind == "old" else "to")
            if source and (kind in ("old", "controlled") or args.scenario != "all"):
                copy_program(source[0], root / kind)
                variants[kind] = source[1]
            else:
                extra = []
                if kind in ("controlled", "development"):
                    policy_overlay = policy_overlay or overlay(root)
                    extra = ["-overlay", policy_overlay]
                build_binary(kind, build, extra=extra)
    if "legacy-backup" in scenarios:
        variants["legacy"] = build_metadata("v0.0.0", 199901010000, LEGACY_REVISION)
        with timing("prepare_binary", binary="legacy"), tempfile.TemporaryDirectory(dir=root) as temporary:
            source = Path(temporary)
            archive = source / "source.tar"
            run("archive-legacy", ["git", "-C", ROOT, "archive", "--output", archive, LEGACY_REVISION,
                                   "server", "sdk/go"], timeout=120)
            run("extract-legacy", ["tar", "-xf", archive], cwd=source, timeout=120)
            build_binary("legacy", variants["legacy"], cwd=source / "server")
            shutil.copyfile(source / WEBDEV_HELPER, root / "legacy-webdev.py")
    if any(scenario in ("controlled", "plain-packages") for scenario in scenarios):
        run("build-ws-observer", ["go", "build", "-trimpath", "-buildvcs=false", "-o", root / "watch",
                                  FIXTURE / "watch.go"], timeout=120)
    pg_bin = Path(run("pg-config", ["pg_config", "--bindir"], capture=True).strip()).resolve()
    require(pg_bin.is_relative_to("/usr") and (pg_bin / "initdb").is_file(),
            "install PostgreSQL server and client tools under /usr")
    write_json(root / "builds.json", {"pg_bin": str(pg_bin), **variants})


def namespace(root, scenario):
    # The allowlisted mounts contain the toolchain and the generated sandbox.
    # The caller's home, service sockets and network routes are unreachable.
    command = ["bwrap", "--unshare-user", "--unshare-net", "--unshare-pid", "--unshare-ipc",
               "--unshare-uts", "--hostname", "upgrade-drill", "--die-with-parent", "--new-session"]
    for path in ("/usr", "/bin", "/sbin", "/lib", "/lib64"):
        if Path(path).is_dir():
            command.extend(["--ro-bind", path, path])
    return [*command, "--proc", "/proc", "--dev", "/dev", "--dir", "/run",
            "--ro-bind", root / "etc", "/etc", "--bind", root, root, "--ro-bind", HERE, "/drill",
            "--chdir", root, "--clearenv", "--setenv", "PYTHONPATH", "/drill", "/usr/bin/python3", "-B",
            "-c", "import upgrade_cutover_drill as drill; drill.sandbox_main()", root, scenario]


def execute(root, args):
    require(sys.platform == "linux" and os.getuid() != 0 and shutil.which("bwrap"),
            "run as a non-root Linux user with bubblewrap installed")
    scenarios = SCENARIOS if args.scenario == "all" else (args.scenario,)
    (root / "etc").mkdir()
    (root / "etc/passwd").write_text(f"drill:x:{os.getuid()}:{os.getgid()}:Upgrade drill:{root}:/bin/sh\n")
    (root / "etc/group").write_text(f"drill:x:{os.getgid()}:\n")
    # The Web backup helper discovers libpq through the system library cache.
    library_cache = Path("/etc/ld.so.cache")
    if library_cache.is_file():
        shutil.copyfile(library_cache, root / "etc/ld.so.cache")
    with timing("build"):
        prepare(root, args, scenarios)
    for scenario in scenarios:
        with timing("scenario", scenario=scenario):
            run_sandbox(root, scenario)


def run_sandbox(root, scenario):
    process = start(namespace(root, scenario), root / (scenario + ".log"), cwd=root,
                    env=clean_environment(os.environ), stdout=sys.stdout)
    require(finish_command(process, 240) == 0, "isolated scenario failed")


def free_port():
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return listener.getsockname()[1]


def wait(label, probe, timeout=60):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            if result := probe():
                return result
        except (OSError, urllib.error.URLError):
            pass
        time.sleep(0.1)
    raise DrillError("timed out waiting for " + label)


class ReleaseHandler(SimpleHTTPRequestHandler):
    def log_message(self, message, *args):
        pass


@contextmanager
def publish(directory):
    handler = partial(ReleaseHandler, directory=directory)
    with ThreadingHTTPServer(("127.0.0.1", 0), handler) as server:
        worker = threading.Thread(target=server.serve_forever, daemon=True)
        worker.start()
        try:
            yield f"http://127.0.0.1:{server.server_port}"
        finally:
            server.shutdown()
            worker.join()


def public_event(event, private):
    raw = json.dumps(event, ensure_ascii=False)
    return (event.get("redacted") is True and all(value not in raw for value in private)
            and re.search(r"(?i)postgres(?:ql)?://|(?:^|[\s\x22])/(?!/)[\w.~-]", raw) is None)


class Lab:
    def __init__(self, root, directory, scenario, source, *, external_fault=False):
        self.root, self.directory, self.scenario, self.source = root, directory, scenario, source
        self.builds = read_json(root / "builds.json")
        self.candidate = {"normal": "normal", "dev-confirm-restart": "development"}.get(scenario, "controlled")
        self.controlled = self.candidate != "normal"
        self.publisher_packages = scenario in ("controlled", "pre-commit-rollback", "post-commit-restore")
        self.platform = {"x86_64": "linux-amd64", "aarch64": "linux-arm64"}[platform.machine()]
        self.pg_bin = Path(self.builds["pg_bin"])
        self.password, self.token = secrets.token_hex(24), secrets.token_hex(24)
        self.home = directory / "hub"
        self.manager = directory / "manager"
        self.hub_bin = self.home / "bin/personad"
        self.manager_bin = self.manager / "bin/personad"
        self.node_bin = directory / "node/personad"
        self.packages = self.hub_bin.parent / "nodes"
        self.attempt = self.home / "controlled-upgrade/attempt.json"
        self.pending = self.home / "update/pending.json"
        self.adopting = self.home / "update/development/adopting.json"
        self.dumps = directory / "dumps.log"
        self.health_port = free_port()
        self.pg_port = free_port()
        self.url = f"http://127.0.0.1:{self.health_port}"
        self.processes = []
        tmp = directory / "tmp"
        tmp.mkdir()
        tools = directory / "tools"
        tools.mkdir()
        copy_program(FIXTURE / "pg_dump", tools / "pg_dump")
        self.env = {"HOME": str(self.home), "PERSONA_HOME": str(self.home), "TMPDIR": str(tmp),
                    "PATH": f"{tools}:{self.pg_bin}:/usr/bin:/bin", "LC_ALL": "C",
                    "DRILL_PG_BIN": str(self.pg_bin), "DRILL_DUMPS": str(self.dumps), "GOMAXPROCS": "4"}
        self.manager_env = dict(self.env, HOME=str(self.manager), PERSONA_HOME=str(self.manager))
        if scenario == "post-commit-restore":
            if external_fault:
                self.manager_env["CUTOVER_DRILL_FAIL_DATABASE"] = "external"
            else:
                self.env["CUTOVER_DRILL_FAIL_DATABASE"] = "hub_manager"

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        for process in reversed(self.processes):
            stop_process(process)

    def spawn(self, label, argv, env=None):
        process = start(argv, self.directory / (label + ".log"), cwd=self.directory, env=env or self.env)
        self.processes.append(process)
        return process

    def run(self, label, argv, *, env=None, capture=False, timeout=30):
        return command(argv, self.directory / (label + ".log"), cwd=self.directory,
                       env=env or self.env, capture=capture, timeout=timeout)

    def identity(self, role):
        build = self.builds[role]
        version, detail = self.run("identity", [self.root / role, "version", "-v"], capture=True).splitlines()
        matched = re.fullmatch(r"channel release, build (\d{12})", detail)
        require(matched and re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._+-]*", version), "expected a release build identity")
        return build_metadata(version, matched[1], build["commit"])

    def sql(self, database, statement):
        env = dict(self.env, PGHOST="127.0.0.1", PGPORT=str(self.pg_port), PGUSER="drill",
                   PGPASSWORD=self.password, PGSSLMODE="disable", PGDATABASE=database, PGCONNECT_TIMEOUT="3")
        return self.run("sql", ["psql", "-XAtw", "--set=ON_ERROR_STOP=1", "-c", statement], env=env, capture=True).strip()

    def dsn(self, database):
        return f"postgres://drill:{self.password}@127.0.0.1:{self.pg_port}/{database}?sslmode=disable&passfile="

    def api(self, path, payload=None, *, method=None):
        data = None if payload is None else json.dumps(payload).encode()
        request = urllib.request.Request(self.url + path, data=data, method=method, headers={
            "Authorization": "Bearer " + self.token, "Content-Type": "application/json", "Accept-Language": "en"})
        try:
            with HTTP.open(request, timeout=12 if payload is not None else 2) as response:
                return json.load(response)
        except urllib.error.HTTPError as error:
            with error, (self.directory / "http.log").open("ab") as log:
                log.write(error.read() + b"\n")
            raise

    def start_hub(self):
        self.hub_process = self.spawn("hub", [self.hub_bin, "hub", "run"])

    def start_manager(self):
        self.manager_process = self.spawn("manager", [self.manager_bin, "manager", "run", "--dir", self.manager],
                                          self.manager_env)

    def hub_ready(self, build):
        result = self.api("/api/v1/health")
        return (all(result.get(key) == value for key, value in build.items())
                and result.get("update", {}).get("confirmed") is True)

    def manager_ready(self, manager_id, build):
        rows = self.api("/api/v1/managers")["managers"]
        return any(m["id"] == manager_id and m["online"] and m.get("version") == build["version"] for m in rows)

    def connected(self, hub, manager):
        wait("confirmed Hub", lambda: self.hub_ready(hub))
        wait("built-in Manager hello", lambda: self.manager_ready("assistant", hub))
        wait("external Manager hello", lambda: self.manager_ready(self.manager_id, manager))

        def node_ready():
            rows = self.api("/api/v1/machines")["machines"]
            return any(m["id"] == "drill-node" and m["online"] and m.get("node_version") == hub["version"] for m in rows)

        wait("resident Node hello", node_ready)
        check(digest(self.node_bin) == digest(self.root / ("old" if hub == self.old else self.candidate)),
              "Hub, both Managers and resident Node report the expected builds")

    def boot(self):
        self.old, self.new = self.identity("old"), self.identity(self.candidate)
        require(self.new["build"] > self.old["build"] and self.new["version"] != self.old["version"],
                "candidate needs a newer build and a different version")
        for path in (self.hub_bin, self.manager_bin, self.node_bin):
            copy_program(self.root / "old", path)
        # The local stdio relay reaches the resident socket, using a separate
        # executable so the Hub's exclusive-program cutover check can pass.
        (self.hub_bin.parent / "persona-node").symlink_to(self.node_bin)
        if self.publisher_packages:
            empty = self.directory / "packages/previous"
            empty.mkdir(parents=True)
            self.packages.symlink_to(empty)
        else:
            self.packages.mkdir()
        (self.home / "secret.key").write_bytes(secrets.token_bytes(32))
        pwfile = self.directory / "pg-password"
        pwfile.write_text(self.password + "\n")
        pgdata = self.directory / "pg"
        self.run("initdb", [self.pg_bin / "initdb", "-D", pgdata, "-U", "drill", "--auth=scram-sha-256",
                            "--pwfile", pwfile, "--no-locale", "--encoding=UTF8"])
        self.spawn("postgres", [self.pg_bin / "postgres", "-D", pgdata, "-h", "127.0.0.1",
                                "-p", str(self.pg_port), "-k", "", "-c", "log_connections=on"])
        wait("PostgreSQL readiness", lambda: subprocess.run(
            [self.pg_bin / "pg_isready", "-h", "127.0.0.1", "-p", str(self.pg_port), "-U", "drill"],
            env=self.env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=3).returncode == 0)
        self.sql("postgres", "CREATE DATABASE hub")
        self.sql("postgres", "CREATE DATABASE external")
        manager_conf = self.home / "managers/assistant/manager.json"
        manager_conf.parent.mkdir(parents=True)
        write_json(manager_conf, {"database_location": "hub_server"})
        self.hub_config = {
            "listen": f"127.0.0.1:{self.health_port}", "public_url": self.url, "token": self.token,
            "database_url": self.dsn("hub"), "update": {"url": self.source}, "auto_update_nodes": True,
            "machines": [{"id": "drill-node", "kind": "local", "name": "Drill node",
                          "herdr_autostart": False, "botmux": False, "usage_windows": False,
                          "codex_discovery": False, "claude_global_hooks": False}],
        }
        write_json(self.home / "hub.json", self.hub_config)
        self.spawn("node", [self.node_bin, "node", "--attach", "--supervised"])
        wait("resident Node socket", (self.home / "node-attach.sock").exists)
        self.start_hub()
        wait("predecessor Hub", lambda: self.hub_ready(self.old))
        self.api(UPDATE + "/settings", {"auto": False}, method="PUT")
        invite = self.api("/api/v1/managers", {"name": "Drill external Manager"})
        self.manager_id = invite["manager"]["id"]
        self.run("manager-join", [self.manager_bin, "manager", "join", self.url, invite["code"],
                                  "--dir", self.manager, "--database-url", self.dsn("external")], env=self.manager_env)
        self.start_manager()
        self.connected(self.old, self.old)
        for database in DATABASES:
            self.sql(database, "CREATE TABLE upgrade_drill_entries (id int PRIMARY KEY, body text NOT NULL)")
            self.sql(database, f"INSERT INTO upgrade_drill_entries VALUES (1, '{database}-first')")

    def release(self, directory):
        name = self.platform
        binary = self.root / self.candidate
        filename = "personad-" + name + ".gz"
        archive = directory / filename
        with binary.open("rb") as source, gzip.open(archive, "wb", compresslevel=1) as out:
            shutil.copyfileobj(source, out)
        artifact = {"name": filename, "size": archive.stat().st_size,
                    "sha256": digest(archive), "binary_sha256": digest(binary)}
        manifest = dict(self.new, released=datetime.now(timezone.utc).isoformat(),
                        protocol=self.api("/api/v1/health")["protocol"], files={name: artifact})
        if self.controlled:
            manifest["hub_preflight"] = POLICY
        write_json(directory / "latest.json", manifest)
        (directory / "SHA256SUMS").write_text(f'{artifact["sha256"]}  {filename}\n')
        version = directory / self.new["version"]
        version.mkdir()
        os.link(archive, version / filename)
        os.link(directory / "latest.json", version / "manifest.json")
        if self.publisher_packages:
            # The existing private publisher path retains the complete
            # release manifest, including the Manager's cutover declaration.
            self.published = self.directory / "packages/candidate"
            self.published.mkdir()
            write_json(self.published / "manifest.json", manifest)
            os.link(binary, self.published / filename.removesuffix(".gz"))

    def activate_packages(self):
        wait("confirmed Hub before publication", lambda: self.hub_ready(self.new))
        pending = self.packages.with_name("nodes-next")
        pending.symlink_to(self.published)
        pending.replace(self.packages)

    def check_release(self):
        response = self.api(UPDATE + "/check", {})
        latest = response.get("latest") or {}
        require(latest.get("build") == self.new["build"] and latest.get("newer"), "local release selected")
        findings = (response.get("upgrade") or {}).get("checks") or []
        if self.controlled:
            check([(item["category"], item["severity"]) for item in findings] == [("config", "warning")],
                  "verified candidate preflight emitted the synthetic configuration warning")
        else:
            check(not response.get("upgrade"), "local release has no controlled declaration")

    def seed_last_rows(self):
        for database in DATABASES:
            self.sql(database, f"INSERT INTO upgrade_drill_entries VALUES (2, '{database}-last') ON CONFLICT DO NOTHING")

    def update(self):
        self.seed_last_rows()
        self.api(UPDATE, {"now": True})

    def save_program_backup(self, role, build):
        # The real snapshot helper captures a stopped, disposable installation.
        # Applying it later must consume only the program, never this database.
        runtime = self.directory / "saved-install"
        runtime.mkdir()
        self.sql("postgres", "CREATE DATABASE saved_install")
        write_json(runtime / "hub.json", {"database_url": self.dsn("saved_install")})
        store = self.home / "update/development-backups"
        result = self.directory / "saved-backup.json"
        request = {
            "operation": "backup", "result": str(result), "runtime": str(runtime),
            "config": {"backup": {"builtin": True, "directory": str(store)}},
            "candidate": {"commit": self.old["commit"]}, "platform": self.platform,
            "executables": {"personad": str(self.root / role)},
            "from_version": build["version"], "from_commit": build["commit"], "from_build": build["build"],
        }
        helper = "legacy-webdev.py" if role == "legacy" else "webdev.py"
        if role == "development":
            request["from_hub_preflight"] = POLICY
        request_path = self.directory / "snapshot-request.json"
        write_json(request_path, request)
        with request_path.open("rb") as source:
            process = start([sys.executable, self.root / helper], self.directory / "make-backup.log",
                            cwd=self.directory, env=self.env, stdin=source)
            require(finish_command(process, 30) == 0, "saved program backup creation succeeded")
        backup_id = read_json(result)["id"]
        manifest = read_json(store / backup_id / "manifest.json")
        require(manifest["programs"]["personad"]["sha256"] == digest(self.root / role),
                "saved program checksum matches the built binary")
        if role == "legacy":
            check("hub_preflight" not in manifest, "the historical snapshot helper saved a program without a declaration")
        return backup_id

    def apply_backup(self, backup_id):
        self.api(UPDATE + "/settings", {"source": "web-dev", "auto": False}, method="PUT")
        versions = self.api(UPDATE + "/backups")["backups"]
        require(any(version["id"] == backup_id for version in versions), "saved version listed by Web development")
        self.api(UPDATE + "/backups/" + backup_id + "/apply", method="POST")

    def snapshots(self, home):
        return sorted((home / "controlled-upgrade/backups").glob("snapshot-*/manifest.json"))

    def verify_archive(self, home, databases):
        manifests = self.snapshots(home)
        require(len(manifests) == 1, "one complete controlled archive per installation")
        path = manifests[0]
        require(stat.S_IMODE(path.stat().st_mode) == 0o600 and stat.S_IMODE(path.parent.stat().st_mode) == 0o700,
                "private manifest and archive directory")
        manifest = read_json(path)
        require(manifest["format"] == 1 and manifest["from_version"] == self.old["version"]
                and manifest["to_version"] == self.new["version"] and manifest["next_steps"], "archive versions and steps")
        files = set()
        for item in manifest["files"]:
            member = path.parent / item["path"]
            require(member.resolve().is_relative_to(path.parent) and member.is_file(), "archive member path")
            info = member.stat()
            require(stat.S_IMODE(info.st_mode) == item["mode"] == 0o600 and info.st_size == item["size"]
                    and digest(member) == item["sha256"], "private archive member and matching checksum")
            files.add(item["path"])
        expected = {}
        for database in databases:
            identity = self.sql(database, "SELECT system_identifier::text || '/' || current_database() FROM pg_control_system()")
            expected[identity] = DATABASES[database]
        actual = {entry["identity"]: entry["part"] for entry in manifest["databases"]}
        require(actual == expected and len(manifest["databases"]) == len(expected), "only affected database identities dumped")
        for entry in manifest["databases"]:
            require((entry["from_generation"], entry["to_generation"]) == (1, 2) and entry["connection"] in files
                    and entry["dump"] in files, "database transition and private connection and archive")
            rows = self.run("dump-data", ["pg_restore", "--data-only", "--table=upgrade_drill_entries",
                                         "--file=-", path.parent / entry["dump"]], capture=True)
            database = entry["identity"].split("/")[-1]
            require(f"1\t{database}-first\n2\t{database}-last\n" in rows, "dump contains both predecessor rows")
        return path.parent, manifest

    def verify_data(self, database, *, migrated):
        table = "upgrade_drill_bodies" if migrated else "upgrade_drill_entries"
        rows = self.sql(database, f"SELECT id, body FROM {table} ORDER BY id")
        require(rows == f"1|{database}-first\n2|{database}-last", "exact seeded rows survived in " + database)
        receipt = f"part = 'upgrade:{DATABASES[database]}' AND name = 'upgrade:split-drill-entries'"
        if migrated:
            require(self.sql(database, "SELECT to_regclass('upgrade_drill_entries') IS NULL") == "t", "old table removed")
            same = self.sql(database, f"""SELECT count(*) FROM upgrade_drill_bodies b
                JOIN upgrade_drill_headers h USING (id) JOIN schema_migrations m ON {receipt}
                WHERE m.version = -2 AND b.xmin = h.xmin AND h.xmin = m.xmin""")
            require(same == "2", "table split and generation receipt share a transaction")
        else:
            require(self.sql(database, f"SELECT count(*) FROM schema_migrations WHERE {receipt}") == "0"
                    and self.sql(database, "SELECT to_regclass('upgrade_drill_headers') IS NULL") == "t",
                    "no partial table split or generation receipt")

    def verify_dumps(self, databases):
        observations = [line.split() for line in self.dumps.read_text().splitlines()]
        require(sorted(row[:3] for row in observations) ==
                sorted([name, edge, "0"] for name in databases for edge in ("before", "after")),
                "zero live writers at every dump boundary")
        connections = (self.directory / "postgres.log").read_bytes()
        # PostgreSQL logs a connection before it can write. Check the entire
        # Hub/built-in backup window, including the gap between their dumps.
        for affected in (("hub", "hub_manager"), ("external",)):
            offsets = [int(offset) for name, _, _, offset in observations if name in affected]
            first, last = min(offsets), max(offsets)
            for database in affected:
                app = "hub" if database == "hub" else "manager"
                login = f"database={database} application_name=persona-{app}".encode()
                require(login in connections[:first] and login not in connections[first:last],
                        "no service reconnected during the snapshot window")
        check(True,
              "all affected writers remained stopped across the real snapshot dumps")

    def events(self):
        return [json.loads(line) for line in (self.directory / "ws.log").read_text().splitlines(keepends=True)
                if line.endswith("\n")]

    def watch(self):
        self.spawn("ws", [self.root / "watch", self.url.replace("http:", "ws:") + "/api/v1/ws"],
                   dict(self.env, CUTOVER_DRILL_TOKEN=self.token))
        wait("WebSocket hello", lambda: {"type": "hello"} in self.events())

    def verify_public_status(self):
        def event_phases():
            return {((event.get("update", {}).get("upgrade") or {}).get("attempt") or {}).get("phase")
                    for event in self.events() if event["type"] == "hub_update"}

        wait("controlled WebSocket phases", lambda: {"backing_up", "may_commit", "confirming"} <= event_phases())
        events = [event for event in self.events() if event["type"] == "hub_update"]
        manager_token = read_json(self.manager / "manager.json")["token"]
        private = [str(self.root), self.token, self.password, manager_token]
        for key in (self.home / "secret.key", self.manager / "secret.key"):
            raw = key.read_bytes()
            private.extend((raw.hex(), base64.b64encode(raw).decode()))
        check(all(public_event(event, private) for event in events),
              "hub_update WebSocket phases are redacted and contain no local paths, DSNs or secrets")

    def no_backup(self):
        check(not self.snapshots(self.home) and not self.snapshots(self.manager) and not self.dumps.exists(),
              "no controlled backup was taken")

    def rollback_ready(self):
        old_digest = digest(self.root / "old")
        return digest(self.hub_bin) == old_digest and not self.pending.exists()

    def normal(self):
        # Make the ordinary standby fail before accepting traffic. The active
        # slot retains its in-memory configuration and can report the failure.
        self.check_release()
        config = self.home / "hub.json"
        raw = config.read_bytes()
        config.write_bytes(b"{")
        try:
            self.update()
            wait("ordinary failed standby rollback", lambda: self.api(UPDATE).get("state") == "failed"
                 and self.rollback_ready())
        finally:
            config.write_bytes(raw)
        self.connected(self.old, self.old)
        self.no_backup()
        self.check_release()
        self.update()
        self.connected(self.new, self.new)
        self.no_backup()
        for database in DATABASES:
            self.verify_data(database, migrated=False)
        emit(assertion="ordinary rollback and upgrade preserved every seeded row", status="PASS")

    def forward(self):
        self.watch()
        self.check_release()
        self.update()
        if self.publisher_packages:
            self.activate_packages()
        else:
            wait("confirmed Hub package index", lambda: self.hub_ready(self.new))
            index = read_json(self.packages / "package-manifest.json")
            check(self.packages.is_dir() and not self.packages.is_symlink()
                  and index.get("hub_preflight") == POLICY and index["build"] == self.new["build"],
                  "PublishPackages preserved the preflight declaration in the rebuilt plain-directory index")
        self.connected(self.new, self.new)
        if not self.publisher_packages:
            manager_update = self.manager / "update/development-manager"
            wait("standalone Manager cutover resolved",
                 lambda: read_json(self.manager / "controlled-upgrade/attempt.json")["phase"] == "resolved")
            current = read_json(manager_update / "state.json")["current"]
            check(current["from_generation"] == POLICY["manager_from_generation"]
                  and index["build"] == current["target"]["build"] == self.new["build"]
                  and index["files"][self.platform]["binary_sha256"] == current["sha256"]
                  == digest(manager_update / self.new["version"] / "persona-manager"),
                  "standalone Manager promoted the indexed program with its declared predecessor generation")
        self.verify_archive(self.home, ("hub", "hub_manager"))
        self.verify_archive(self.manager, ("external",))
        self.verify_dumps(DATABASES)
        for database in DATABASES:
            self.verify_data(database, migrated=True)
        require("may_commit for hub\n" in (self.directory / "hub.log").read_text() and
                "may_commit for hub_manager\n" in (self.directory / "hub.log").read_text() and
                "may_commit for external\n" in (self.directory / "manager.log").read_text(), "observed commit boundary")
        emit(assertion="private exact backups preceded may_commit and single-transaction splits in all three databases",
             status="PASS")
        self.verify_public_status()

    def legacy_backup(self, *, advanced):
        if advanced:
            self.check_release()
            self.update()
            wait("resolved controlled Hub upgrade", lambda: self.hub_ready(self.new))
            resolved = read_json(self.attempt)
            require(resolved["phase"] == "resolved", "cutover resolved before the legacy restore")
            for database in ("hub", "hub_manager"):
                self.verify_data(database, migrated=True)
        else:
            self.seed_last_rows()
        legacy = self.identity("legacy")
        backup_id = self.save_program_backup("legacy", legacy)
        installed = self.hub_bin.stat()
        self.apply_backup(backup_id)
        if advanced:
            def failed():
                status = self.api(UPDATE)
                return status if status["state"] == "failed" else None

            status = wait("legacy restore rejected by the running installer", failed)
            findings = status["upgrade"]["checks"]
            affected = {part for finding in findings
                        if (finding["category"], finding["severity"], finding["code"])
                        == ("db", "blocking", "database_incompatible") for part in finding["affected"]}
            check(affected == {"hub_database", "manager_database"}
                  and os.path.samestat(installed, self.hub_bin.stat())
                  and digest(self.hub_bin) == digest(self.root / self.candidate)
                  and read_json(self.attempt) == resolved and not self.pending.exists()
                  and not self.adopting.exists() and self.hub_ready(self.new),
                  "generation 2 refused the historical backup before any program replacement")
        else:
            wait("generation 1 Web backup confirmation", lambda: self.hub_ready(legacy) and not self.adopting.exists())
            check(digest(self.hub_bin) == digest(self.root / "legacy")
                  and not self.pending.exists() and not self.attempt.exists(),
                  "generation 1 applied and served the same historical program through Web development")
        for database in ("hub", "hub_manager"):
            self.verify_data(database, migrated=advanced)

    def dev_confirm_restart(self):
        self.seed_last_rows()
        backup_id = self.save_program_backup("development", self.new)
        blocker = self.home / "web/assets"
        blocker.mkdir(parents=True)
        (blocker / "drill").touch()
        hub_log = self.directory / "hub.log"

        def slot_pid():
            return int(re.findall(r"hub edge: slot [ab] started .* pid (\d+)\)", hub_log.read_text())[-1])

        def history():
            return [item for item in self.api(UPDATE + "/history")["history"] if item["to_build"] == self.new["build"]]

        with block_web_cleanup(blocker):
            self.apply_backup(backup_id)
            wait("post-Resolve Web cleanup", lambda: "update: confirmation Web cleanup:" in hub_log.read_text())
            resolved = read_json(self.attempt)
            receipt = read_json(self.adopting)
            previous_web = Path(receipt["web_prev"])
            confirmed = history()
            installed = self.hub_bin.stat()
            check(resolved["phase"] == "resolved" and resolved["attempt_id"] == receipt["controlled_attempt"]
                  and receipt["install_complete"] and not self.pending.exists()
                  and previous_web.is_dir() and digest(self.hub_bin.with_suffix(".prev")) == digest(self.root / "old")
                  and [(item["source"], item["result"]) for item in confirmed] == [("web-dev", "updated")],
                  "Web confirmation resolved the cutover and recorded success before cleanup was interrupted")
            pid = slot_pid()

        # The finalizer returned after the blocked removal. The Edge now has to
        # restart the candidate with its resolved adoption receipt still present.
        os.killpg(pid, signal.SIGKILL)
        wait("restarted candidate completed Web cleanup",
             lambda: slot_pid() != pid and not self.adopting.exists() and self.hub_ready(self.new))
        wait("restarted built-in Manager", lambda: self.manager_ready("assistant", self.new))
        for database in ("hub", "hub_manager"):
            self.verify_data(database, migrated=True)
        check(os.path.samestat(installed, self.hub_bin.stat())
              and digest(self.hub_bin) == digest(self.root / self.candidate)
              and read_json(self.attempt) == resolved and history() == confirmed
              and not previous_web.exists() and not (self.home / "web").exists() and not self.pending.exists(),
              "restart finished Web cleanup without reinstalling the predecessor or duplicating history")

    def precommit(self):
        self.check_release()
        self.dumps.with_suffix(".log.fail").touch()
        self.update()
        wait("automatic pre-commit rollback", lambda: self.dumps.exists() and self.rollback_ready()
             and self.hub_ready(self.old))
        self.connected(self.old, self.old)
        for database in DATABASES:
            self.verify_data(database, migrated=False)
        attempt = read_json(self.home / "controlled-upgrade/attempt.json")
        history = self.api(UPDATE + "/history")["history"]
        failed_dump = [line.split()[:3] for line in self.dumps.read_text().splitlines()]
        check(not self.snapshots(self.home) and not self.snapshots(self.manager)
              and attempt["phase"] == "resolved"
              and any(item["result"] == "rolled_back" and item["to_build"] == self.new["build"] for item in history)
              and len(failed_dump) == 1 and failed_dump[0][1:] == ["before", "0"],
              "snapshot failure automatically restored the predecessor with all original data")

    def recovery(self, home):
        diagnostic = home / "controlled-upgrade/attempt.json"

        def blocked():
            return diagnostic.is_file() and read_json(diagnostic).get("phase") == "commit_unknown"

        wait("commit-unknown recovery fence", blocked)

    def assert_fenced(self, argv, env):
        log = self.directory / "fenced.log"
        process = start(argv, log, cwd=self.directory, env=env)
        code = finish_command(process, 15)
        check(code != 0 and "controlled upgrade requires local recovery" in log.read_text(),
              "real predecessor startup was fenced before serving")

    def restore(self, home, databases, installed):
        archive, manifest = self.verify_archive(home, databases)
        previous, = map(Path, manifest["previous_programs"])
        require(previous.resolve().is_relative_to(self.directory) and digest(previous) == digest(self.root / "old"),
                "verified predecessor from manifest")
        diagnostic = read_json(home / "controlled-upgrade/attempt.json")
        require(diagnostic["backup"] == str(archive), "recover from the fenced attempt's archive")
        for entry in manifest["databases"]:
            for step in ("park_command", "restore_command"):
                self.run(step, ["sh", "-c", entry[step]], timeout=60)
            parked = entry["parked_database"]
            require(self.sql("postgres", f"SELECT count(*) FROM pg_database WHERE datname = '{parked}'") == "1",
                    "current database was preserved under its parked name")
        for database in databases:
            self.verify_data(database, migrated=False)
        for member in manifest["files"]:
            if member["path"].startswith("runtime/"):
                target = home / member["path"].removeprefix("runtime/")
                target.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(archive / member["path"], target)
        copy_program(previous, installed)
        for name in ("controlled-upgrade/attempt.json", "controlled-upgrade/recovery.json", "update/pending.json"):
            marker = home / name
            if marker.exists():
                marker.rename(archive / marker.name)
        emit(assertion="manifest park and pg_restore commands recovered the exact predecessor rows and ledger", status="PASS")

    def postcommit(self, *, external_fault):
        self.check_release()
        self.update()
        if external_fault:
            self.activate_packages()
        home, process = (self.manager, self.manager_process) if external_fault else (self.home, self.hub_process)
        self.recovery(home)
        if external_fault:
            stop_process(process)
            self.verify_data("external", migrated=False)
            self.assert_fenced([self.manager_bin, "manager", "run", "--dir", self.manager], self.manager_env)
            self.restore(self.manager, ("external",), self.manager_bin)
            self.start_manager()
            self.connected(self.new, self.old)
        else:
            stop_process(process)
            self.verify_data("hub", migrated=True)
            self.verify_data("hub_manager", migrated=False)
            require(digest(self.hub_bin) == digest(self.root / "controlled"), "post-commit rollback did not replace binary")
            self.assert_fenced([Path(str(self.hub_bin) + ".prev"), "hub", "run"], dict(self.env, PERSONA_HUB_EDGE="0"))
            self.restore(self.home, ("hub", "hub_manager"), self.hub_bin)
            self.start_hub()
            self.connected(self.old, self.old)
        self.verify_data("external", migrated=False)


def run_case(root, scenario, variant):
    directory = root / "-".join(filter(None, ("case", scenario, variant)))
    directory.mkdir()
    releases = directory / "release"
    releases.mkdir()
    labels = {"scenario": scenario}
    if variant:
        labels["variant"] = variant
    external_fault = variant == "external"
    with publish(releases) as url, Lab(root, directory, scenario, url, external_fault=external_fault) as lab:
        with timing("start_fleet", **labels):
            lab.boot()
            if scenario != "dev-confirm-restart":
                lab.release(releases)
        with timing("cutover", **labels):
            if scenario == "normal":
                lab.normal()
            elif scenario in ("controlled", "plain-packages"):
                lab.forward()
            elif scenario == "pre-commit-rollback":
                lab.precommit()
            elif scenario == "post-commit-restore":
                lab.postcommit(external_fault=external_fault)
            elif scenario == "legacy-backup":
                lab.legacy_backup(advanced=variant == "generation-2")
            else:
                lab.dev_confirm_restart()


def main(args):
    previous_umask = os.umask(0o077)
    root = Path(tempfile.mkdtemp(prefix="persona-up-", dir="/tmp"))
    status = 1
    try:
        with timing("drill"):
            execute(root, args)
        status = 0
    except (Exception, KeyboardInterrupt) as error:
        with (root / "driver.log").open("w") as log:
            traceback.print_exc(file=log)
        reason = str(error) if type(error) is DrillError else type(error).__name__
        emit(phase="driver", status="FAIL", reason=reason)
    finally:
        if status and args.keep_on_fail:
            emit(phase="cleanup", status="retained", evidence=str(root))
        else:
            shutil.rmtree(root)
        os.umask(previous_umask)
    print("PASS" if status == 0 else "FAIL", flush=True)
    return status


def sandbox_main():
    os.umask(0o077)
    root, scenario = Path(sys.argv[1]), sys.argv[2]
    try:
        variants = {"post-commit-restore": ("hub", "external"), "legacy-backup": ("generation-1", "generation-2")}
        for variant in variants.get(scenario, ("",)):
            run_case(root, scenario, variant)
    except DrillError as failure:
        emit(phase="assertion", status="FAIL", reason=str(failure))
        raise


if __name__ == "__main__":
    def interrupt(signum, frame):
        signal.signal(signal.SIGINT, signal.SIG_IGN)
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
        raise KeyboardInterrupt

    signal.signal(signal.SIGINT, interrupt)
    signal.signal(signal.SIGTERM, interrupt)
    raise SystemExit(main(parse_args(sys.argv[1:])))
