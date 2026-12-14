#!/usr/bin/env bash
# Switch a single, regular personad (or persona-hub) binary on a running Edge.
# Usage: hub-hot-upgrade.sh (--binary FILE | --rollback) [--target PATH] [--dry-run]
# No service-manager fallback. See docs/operations/zero-downtime-upgrade.md.
set -euo pipefail

fail() { echo "hub-hot-upgrade: $*" >&2; exit 1; }
target="${PERSONA_HOME:-$HOME/.persona}/bin/personad"
source_file=
rollback=0
dry_run=0
while (($#)); do
  case "$1" in
    --binary) source_file="${2:?missing binary}"; shift 2 ;;
    --target) target="${2:?missing target}"; shift 2 ;;
    --rollback) rollback=1; shift ;;
    --dry-run) dry_run=1; shift ;;
    -h|--help) sed -n '2,4p' "$0"; exit 0 ;;
    *) fail "unknown option $1" ;;
  esac
done
if ((rollback)); then
  [[ -z "$source_file" ]] || fail "choose either --rollback or --binary"
  source_file="$target.prev"
fi
[[ "$target" == /* && -f "$target" && -x "$target" && ! -L "$target" ]] ||
  fail "target must be an absolute path to a regular installed executable"
[[ -f "$source_file" && -x "$source_file" ]] || fail "missing executable candidate or backup"
[[ ! -d "$target.prev" && ! -L "$target.prev" ]] || fail "invalid backup path"
if ((dry_run)); then
  printf 'Check Edge status, back up %q and atomically install %q\n' "$target" "$source_file"
  printf '%q hub switch --binary %q --prev %q --timeout 8m\n' "$target" "$target" "$target.prev"
  exit 0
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
# Stage both images first, even on rollback. The inverse switch is then
# available as .prev if the restored slot cannot activate.
cp -p "$source_file" "$lock/candidate"
cp -p "$target" "$lock/previous"
# Once files change, an interruption needs an explicit status check.
# Keep the lock until the serving program has been verified.
trap - EXIT
mv -f "$lock/previous" "$target.prev"
mv -f "$lock/candidate" "$target"
if output=$("$target" hub switch --binary "$target" --prev "$target.prev" --timeout 8m 2>&1); then
  printf '%s\n' "$output"
  after=$("$target" hub switch --status) || fail "cannot verify switch; inspect $lock"
  printf '%s\n' "$after"
  [[ "$after" == *" ($target)" && "$after" != "$status" ]] || fail "unexpected slot; inspect $lock"
  cleanup
else
  rc=$?
  printf '%s\n' "$output" >&2
  # A timeout or lost control connection can leave the old slot serving
  # while the Edge is still switching. Only a final reply names a serving
  # build. Exit 3 is a local refusal before the switch was submitted.
  after=$("$target.prev" hub switch --status) || after=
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
