#!/usr/bin/env bash
# Slim bare-metal systemd dual-slot blue-green hot upgrade for Persona v0.23.0 Hub Edge.
# Usage: hub-hot-upgrade.sh (--binary FILE | --rollback) [--target PATH] [--timeout 8m]
#        [--health-url URL] [--health-timeout SEC] [--skip-health] [--service UNIT] [--dry-run]
# Performs standby self-check -> Edge hold -> graceful drain -> slot activation -> /api/v1/health & /api/v1/health/deep probes.
# No destructive service-manager restart fallback. See docs/operations/hub-restart.md.
set -euo pipefail

# Keep setting-map writes disabled across bare-metal dual-slot switches.
unset PERSONA_SETTING_MAP_WRITES

fail() { echo "hub-hot-upgrade: $*" >&2; exit 1; }

persona_home="${PERSONA_HOME:-$HOME/.persona}"
target="$persona_home/bin/personad"
source_file=""
rollback=0
dry_run=0
switch_timeout="8m"
health_url=""
health_timeout=30
skip_health=0
service_unit=""

while (($#)); do
  case "$1" in
    --binary) source_file="${2:?missing binary}"; shift 2 ;;
    --target) target="${2:?missing target}"; shift 2 ;;
    --timeout) switch_timeout="${2:?missing timeout}"; shift 2 ;;
    --health-url) health_url="${2:?missing health url}"; shift 2 ;;
    --health-timeout) health_timeout="${2:?missing health timeout}"; shift 2 ;;
    --skip-health) skip_health=1; shift ;;
    --service) service_unit="${2:?missing systemd unit}"; shift 2 ;;
    --rollback) rollback=1; shift ;;
    --dry-run) dry_run=1; shift ;;
    -h|--help) sed -n '2,6p' "$0"; exit 0 ;;
    *) fail "unknown option $1" ;;
  esac
done

[[ "$health_timeout" =~ ^[0-9]+$ && "$health_timeout" -gt 0 ]] || fail "--health-timeout must be a positive integer"

if ((rollback)); then
  [[ -z "$source_file" ]] || fail "choose either --rollback or --binary"
  source_file="$target.prev"
fi

[[ "$target" == /* && -f "$target" && -x "$target" && ! -L "$target" ]] ||
  fail "target must be an absolute path to a regular installed executable"
[[ -f "$source_file" && -x "$source_file" ]] || fail "missing executable candidate or backup"
[[ ! -d "$target.prev" && ! -L "$target.prev" ]] || fail "invalid backup path"

derive_health_url() {
  local cfg="$persona_home/hub.json"
  [[ -f "$cfg" ]] || return 0
  python3 - "$cfg" <<'PY' 2>/dev/null || true
import json, sys
try:
    cfg = json.load(open(sys.argv[1]))
except Exception:
    sys.exit(0)
listen = (cfg.get("listen") or ":18660").strip()
if listen.startswith(":"):
    port = listen[1:]
    host = "127.0.0.1"
elif "]:" in listen:
    host, port = listen.rsplit(":", 1)
else:
    host, _, port = listen.rpartition(":")
    if not host or host in ("0.0.0.0", "*"):
        host = "127.0.0.1"
if port.isdigit():
    print(f"http://{host}:{port}")
PY
}

if (( ! skip_health )) && [[ -z "$health_url" ]]; then
  health_url="$(derive_health_url)"
fi
health_url="${health_url%/}"

probe_endpoint() {
  local url="$1" expect_ok="$2"
  local deadline=$((SECONDS + health_timeout))
  local last_status="000" last_body=""
  while true; do
    local out status body
    out=$(curl -sS --max-time 3 -w $'\n%{http_code}' "$url" 2>/dev/null || printf '\n000')
    status="${out##*$'\n'}"
    body="${out%$'\n'*}"
    last_status="$status"
    last_body="$body"
    if [[ "$status" == "200" ]]; then
      if [[ "$expect_ok" != "1" ]] || [[ "$body" == *'"ok":true'* || "$body" == *'"ok": true'* ]]; then
        return 0
      fi
    fi
    if (( SECONDS >= deadline )); then
      printf 'hub-hot-upgrade: health probe failed for %s (last HTTP %s: %s)\n' "$url" "$last_status" "${last_body:0:240}" >&2
      return 1
    fi
    sleep 1
  done
}

verify_health() {
  (( skip_health )) && return 0
  [[ -n "$health_url" ]] || return 0
  command -v curl >/dev/null 2>&1 || fail "curl is required for health verification (or pass --skip-health)"
  probe_endpoint "$health_url/api/v1/health" 1 || return 1
  probe_endpoint "$health_url/api/v1/health/deep" 0 || return 1
  printf 'health: ok (%s/api/v1/health & /api/v1/health/deep)\n' "$health_url"
}

if ((dry_run)); then
  printf 'Check Edge status%s, back up %q and atomically install %q\n' \
    "${service_unit:+ (systemd unit $service_unit)}" "$target" "$source_file"
  printf '%q hub switch --binary %q --prev %q --timeout %q\n' \
    "$target" "$target" "$target.prev" "$switch_timeout"
  if (( ! skip_health )) && [[ -n "$health_url" ]]; then
    printf 'Verify %s/api/v1/health and %s/api/v1/health/deep (timeout %ss)\n' \
      "$health_url" "$health_url" "$health_timeout"
  fi
  exit 0
fi

if [[ -n "$service_unit" ]]; then
  command -v systemctl >/dev/null 2>&1 || fail "systemctl not found for --service $service_unit"
  systemctl --user is-active --quiet "$service_unit" ||
    fail "systemd user unit $service_unit is not active; nothing changed"
fi

lock="$target.upgrade-lock"
mkdir -m 700 "$lock" || fail "another upgrade or an unresolved switch holds $lock"
cleanup() {
  rm -f "$lock/candidate" "$lock/previous" "$lock/restore"
  rmdir "$lock"
}
trap cleanup EXIT

status=$("$target" hub switch --status) || fail "no running Edge; nothing changed"
[[ "$status" == *" ($target)" ]] || fail "unexpected active program: $status"

# Stage both images on the target filesystem first, even on rollback, so the
# inverse image stays available at .prev if the switched slot cannot activate.
cp -p "$source_file" "$lock/candidate"
cp -p "$target" "$lock/previous"

# Once installed files change, keep the lock until the serving slot is verified.
trap - EXIT
mv -f "$lock/previous" "$target.prev"
mv -f "$lock/candidate" "$target"

if output=$("$target" hub switch --binary "$target" --prev "$target.prev" --timeout "$switch_timeout" 2>&1); then
  printf '%s\n' "$output"
  after=$("$target" hub switch --status) || fail "cannot verify switch; inspect $lock"
  printf '%s\n' "$after"
  [[ "$after" == *" ($target)" && "$after" != "$status" ]] || fail "unexpected slot; inspect $lock"
  cleanup
  if ! verify_health; then
    fail "slot switched, but post-switch health/deep check failed; inspect logs or run --rollback"
  fi
  if [[ -n "$service_unit" ]]; then
    systemctl --user is-active --quiet "$service_unit" ||
      fail "slot switched, but systemd unit $service_unit is no longer active"
  fi
else
  rc=$?
  printf '%s\n' "$output" >&2
  # A timeout or lost control connection can leave the old slot serving while
  # Edge is still switching. Only a final reply naming a serving build (or
  # local refusal exit 3) proves the old image is still active and safe to restore.
  after=$("$target.prev" hub switch --status) || after=""
  if [[ "$rc" == 3 || ( "$output" == *"(serving: "* && "$output" != *"(serving: , build 0)"* ) ]]; then
    if [[ "$after" == "$status" || "$after" == *" ($target.prev)" ]]; then
      cp -p "$target.prev" "$lock/restore"
      mv -f "$lock/restore" "$target"
      cleanup
      fail "switch failed; old executable restored. Verify the serving slot before retrying"
    fi
  fi
  fail "switch outcome uncertain ($after); inspect Edge status and $lock before continuing"
fi
