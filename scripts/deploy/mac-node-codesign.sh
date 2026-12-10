#!/bin/bash
# Stable macOS code signing helper for persona-node and companion Persona CLI binaries.
#
# Why: Go's linker signs darwin builds ad hoc (Identifier=a.out, Designated Requirement=cdhash).
# Even ad-hoc re-signing with a fixed identifier keeps DR=cdhash, so macOS privacy grants
# (TCC: App Management, Full Disk Access, Accessibility, ...) break on every rebuild or update.
# Signing with a stable certificate + fixed identifier (default: com.nwverse.<program>) binds
# the Designated Requirement to the certificate + identifier instead of the transient cdhash.
#
# Subcommands:
#   status [binary]                     Inspect binary signature, node-signing.json and keychain identities
#   detect [--explicit-only] [--no-auto] Resolve signing identity (prints identity to stdout)
#   sign <file-or-dir> [options]        Sign one Mach-O binary or a directory of *-darwin-{amd64,arm64} binaries
#   init-config [options]               Write/update $PERSONA_HOME/node-signing.json for resident node auto-signing
#   create-local-cert [options]         Create a long-lived self-signed local code signing cert in login keychain
#
# Environment variables:
#   PERSONA_NODE_CODESIGN_IDENTITY      Explicit signing identity (certificate CN or 40-char SHA-1)
#   PERSONA_CODESIGN_IDENTITY           Fallback explicit signing identity
#   PERSONA_NODE_CODESIGN_IDENTIFIER    Override signing identifier (default: com.nwverse.<program>)
#   PERSONA_NODE_CODESIGN_LOCAL_CERT    Preferred local cert CN (default: "Persona Node Local Code Signing")
#   PERSONA_NODE_CODESIGN_AUTO          Set to 0 to disable automatic keychain discovery (default: 1)
#   PERSONA_SIGNING_KEYCHAIN            Optional keychain path for security/codesign
#   PERSONA_HOME                        Persona state directory (default: $HOME/.persona)
set -euo pipefail

LOCAL_CERT_DEFAULT="${PERSONA_NODE_CODESIGN_LOCAL_CERT:-Persona Node Local Code Signing}"
STATE_DIR="${PERSONA_HOME:-$HOME/.persona}"
CONFIG_PATH="$STATE_DIR/node-signing.json"

usage() {
  cat <<'EOF'
Usage:
  mac-node-codesign.sh status [binary]
  mac-node-codesign.sh detect [--explicit-only] [--no-auto]
  mac-node-codesign.sh sign <file-or-dir> [--identity <id>] [--identifier <bundle-id>]
                            [--allow-adhoc-fallback] [--explicit-only] [--no-auto] [--force]
  mac-node-codesign.sh init-config [--identity <id>] [--identifier <bundle-id>] [--config <path>]
  mac-node-codesign.sh create-local-cert [--name <cn>] [--days <days>] [--keychain <path>]
EOF
}

is_darwin_with_codesign() {
  [ "$(uname -s)" = Darwin ] && command -v codesign >/dev/null 2>&1
}

is_macho() {
  local path=$1 magic
  [ -f "$path" ] && [ ! -L "$path" ] || return 1
  magic=$(od -An -tx1 -N4 "$path" 2>/dev/null | tr -d ' \n\r\t' | tr 'A-F' 'a-f')
  case "$magic" in
    cffaedfe|cefaedfe|feedfacf|feedface|cafebabe|bebafeca) return 0 ;;
    *) return 1 ;;
  esac
}

default_identifier_for_file() {
  local base prog
  base=$(basename "$1")
  case "$base" in
    *-darwin-amd64) prog=${base%-darwin-amd64} ;;
    *-darwin-arm64) prog=${base%-darwin-arm64} ;;
    *) prog=$base ;;
  esac
  if [ -n "${PERSONA_NODE_CODESIGN_IDENTIFIER:-}" ]; then
    printf '%s\n' "$PERSONA_NODE_CODESIGN_IDENTIFIER"
  else
    printf 'com.nwverse.%s\n' "$prog"
  fi
}

read_config_field() {
  local cfg=$1 key=$2
  [ -f "$cfg" ] || return 1
  if command -v python3 >/dev/null 2>&1; then
    python3 - "$cfg" "$key" <<'PY'
import json, sys
path, key = sys.argv[1], sys.argv[2]
try:
    data = json.load(open(path, "r", encoding="utf-8"))
except Exception:
    sys.exit(1)
val = data.get(key)
if isinstance(val, str) and val.strip():
    print(val.strip())
    sys.exit(0)
sys.exit(1)
PY
    return $?
  fi
  # Minimal fallback if python3 is unavailable.
  sed -n "s/.*\"$key\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p" "$cfg" | head -n 1 | grep -E '.+'
}

list_keychain_identities() {
  command -v security >/dev/null 2>&1 || return 1
  if [ -n "${PERSONA_SIGNING_KEYCHAIN:-}" ]; then
    security find-identity -v -p codesigning "$PERSONA_SIGNING_KEYCHAIN" 2>/dev/null || return 1
  else
    security find-identity -v -p codesigning 2>/dev/null || return 1
  fi
}

pick_keychain_identity() {
  local raw preferred=$1
  raw=$(list_keychain_identities) || return 1
  if command -v python3 >/dev/null 2>&1; then
    python3 -c '
import re, sys
preferred = sys.argv[1]
entries = []
for line in sys.stdin:
    m = re.match(r"^\s*\d+\)\s+([0-9A-Fa-f]{40})\s+\"([^\"]+)\"", line)
    if m:
        entries.append((m.group(1).upper(), m.group(2)))
if not entries:
    sys.exit(1)

def emit(matches):
    if len(matches) == 1:
        sha1, name = matches[0]
        same_name = [e for e in entries if e[1] == name]
        print(sha1 if len(same_name) > 1 else name)
        sys.exit(0)
    return False

emit([e for e in entries if e[1] == preferred])
emit(entries)
emit([e for e in entries if e[1].startswith("Developer ID Application:")])
emit([e for e in entries if e[1].startswith("Apple Development:")])
sys.exit(2)
' "$preferred" <<<"$raw"
    return $?
  fi
  # Awk fallback without python3: pick preferred CN or unique identity.
  local count match
  match=$(printf '%s\n' "$raw" | awk -F'"' -v p="$preferred" '$2 == p { print $2; exit }')
  if [ -n "$match" ]; then
    printf '%s\n' "$match"
    return 0
  fi
  count=$(printf '%s\n' "$raw" | awk -F'"' '/^[[:space:]]*[0-9]+\)[[:space:]]+[0-9A-Fa-f]{40}[[:space:]]+"/ { c++ } END { print c+0 }')
  if [ "$count" -eq 1 ]; then
    printf '%s\n' "$raw" | awk -F'"' '/^[[:space:]]*[0-9]+\)[[:space:]]+[0-9A-Fa-f]{40}[[:space:]]+"/ { print $2; exit }'
    return 0
  fi
  [ "$count" -gt 1 ] && return 2
  return 1
}

detect_identity() {
  local explicit_only=0 no_auto=0 cfg=$CONFIG_PATH
  while [ $# -gt 0 ]; do
    case "$1" in
      --explicit-only) explicit_only=1 ;;
      --no-auto) no_auto=1 ;;
      --config) cfg=$2; shift ;;
      *) echo "mac-node-codesign: unknown detect option: $1" >&2; return 2 ;;
    esac
    shift
  done

  if [ -n "${PERSONA_NODE_CODESIGN_IDENTITY:-}" ]; then
    printf '%s\n' "$PERSONA_NODE_CODESIGN_IDENTITY"
    return 0
  fi
  if [ -n "${PERSONA_CODESIGN_IDENTITY:-}" ]; then
    printf '%s\n' "$PERSONA_CODESIGN_IDENTITY"
    return 0
  fi
  [ "$explicit_only" -eq 1 ] && return 1

  local from_cfg
  if from_cfg=$(read_config_field "$cfg" identity 2>/dev/null) && [ -n "$from_cfg" ] && [ "$from_cfg" != "-" ]; then
    printf '%s\n' "$from_cfg"
    return 0
  fi

  if [ "$no_auto" -eq 1 ] || [ "${PERSONA_NODE_CODESIGN_AUTO:-1}" = "0" ]; then
    return 1
  fi

  pick_keychain_identity "$LOCAL_CERT_DEFAULT"
}

has_certificate_signature() {
  local target=$1 dr
  dr=$(codesign -d -r - "$target" 2>&1) || return 1
  case "$dr" in
    *"designated => identifier "*) ;;
    *) return 1 ;;
  esac
  case "$dr" in
    *"certificate"*) ;;
    *) return 1 ;;
  esac
  case "$dr" in
    *"cdhash"*) return 1 ;;
  esac
  codesign --verify --strict "$target" >/dev/null 2>&1
}

verify_stable_signature() {
  local target=$1 identifier=$2 dr
  codesign --verify --strict "$target" >/dev/null 2>&1 || return 1
  dr=$(codesign -d -r - "$target" 2>&1) || return 1
  case "$dr" in
    *"designated => identifier \"$identifier\""*) ;;
    *) return 1 ;;
  esac
  case "$dr" in
    *"cdhash"*) return 1 ;;
  esac
  return 0
}

sign_one_file() {
  local target=$1 identity=$2 identifier=$3 allow_adhoc=$4 force_replace=$5
  if ! is_macho "$target"; then
    return 0
  fi
  if [ "$force_replace" -eq 0 ] && has_certificate_signature "$target"; then
    echo "note: $(basename "$target") already has a valid certificate signature; preserving it" >&2
    return 0
  fi

  local dir stage err_out=""
  dir=$(dirname "$target")
  stage=$(mktemp "$dir/.codesign-stage.XXXXXX") || return 1
  if ! cp -p "$target" "$stage" || ! chmod 755 "$stage"; then
    rm -f "$stage"
    return 1
  fi

  local cs_args=(--force --identifier "$identifier" --timestamp=none)
  if [ -n "${PERSONA_SIGNING_KEYCHAIN:-}" ]; then
    cs_args+=(--keychain "$PERSONA_SIGNING_KEYCHAIN")
  fi

  if [ -n "$identity" ] && [ "$identity" != "-" ]; then
    if err_out=$(codesign "${cs_args[@]}" --sign "$identity" "$stage" 2>&1) && verify_stable_signature "$stage" "$identifier"; then
      mv -f "$stage" "$target"
      return 0
    fi
    if [ "$allow_adhoc" -eq 0 ]; then
      rm -f "$stage"
      echo "error: failed to sign $target with identity '$identity' ($identifier): ${err_out:-verification failed}" >&2
      return 1
    fi
    echo "note: $target could not be signed with '$identity' (${err_out:-DR check failed}); falling back to ad-hoc identifier $identifier" >&2
  elif [ "$allow_adhoc" -eq 0 ]; then
    rm -f "$stage"
    echo "error: no code signing identity configured for $target (set PERSONA_NODE_CODESIGN_IDENTITY or run mac-node-codesign.sh init-config)" >&2
    return 1
  else
    echo "note: no signing identity configured for $target; using ad-hoc identifier $identifier (set PERSONA_NODE_CODESIGN_IDENTITY or ~/.persona/node-signing.json to keep macOS TCC grants across updates)" >&2
  fi

  # Graceful ad-hoc fallback under fixed identifier.
  if codesign --force --sign - --identifier "$identifier" "$stage" >/dev/null 2>&1; then
    mv -f "$stage" "$target"
  else
    rm -f "$stage"
    echo "note: $target keeps the Go linker's ad-hoc identifier a.out (codesign failed)" >&2
  fi
  return 0
}

cmd_sign() {
  local target="" identity="" identifier="" allow_adhoc=0 explicit_only=0 no_auto=0 force_replace=0
  local cfg=$CONFIG_PATH
  while [ $# -gt 0 ]; do
    case "$1" in
      --identity) identity=$2; shift ;;
      --identifier) identifier=$2; shift ;;
      --config) cfg=$2; shift ;;
      --allow-adhoc-fallback) allow_adhoc=1 ;;
      --explicit-only) explicit_only=1 ;;
      --no-auto) no_auto=1 ;;
      --force) force_replace=1 ;;
      -h|--help) usage; return 0 ;;
      -*) echo "mac-node-codesign: unknown sign option: $1" >&2; return 2 ;;
      *)
        if [ -n "$target" ]; then
          echo "mac-node-codesign: unexpected extra argument: $1" >&2
          return 2
        fi
        target=$1 ;;
    esac
    shift
  done

  if [ -z "$target" ]; then
    echo "mac-node-codesign: sign requires <file-or-dir>" >&2
    return 2
  fi

  if ! is_darwin_with_codesign; then
    return 0
  fi

  if [ -z "$identity" ]; then
    local detect_args=(--config "$cfg")
    [ "$explicit_only" -eq 1 ] && detect_args+=(--explicit-only)
    [ "$no_auto" -eq 1 ] && detect_args+=(--no-auto)
    local rc=0
    identity=$(detect_identity "${detect_args[@]}") || rc=$?
    if [ "$rc" -eq 2 ]; then
      echo "note: multiple code signing certificates exist in keychain; set PERSONA_NODE_CODESIGN_IDENTITY or ~/.persona/node-signing.json to choose one" >&2
      identity=""
    fi
  fi

  if [ -z "$identifier" ] && [ -f "$cfg" ]; then
    identifier=$(read_config_field "$cfg" identifier 2>/dev/null || true)
  fi

  if [ -d "$target" ]; then
    local f file_id
    for f in "$target"/*-darwin-amd64 "$target"/*-darwin-arm64; do
      [ -f "$f" ] || continue
      if [ -n "$identifier" ] && [ "$(basename "$f" | sed 's/-darwin-.*//')" = "persona-node" ]; then
        file_id=$identifier
      else
        file_id=$(default_identifier_for_file "$f")
      fi
      sign_one_file "$f" "$identity" "$file_id" "$allow_adhoc" "$force_replace"
    done
    return 0
  fi

  if [ ! -f "$target" ]; then
    echo "mac-node-codesign: file not found: $target" >&2
    return 1
  fi
  local final_id=${identifier:-$(default_identifier_for_file "$target")}
  sign_one_file "$target" "$identity" "$final_id" "$allow_adhoc" "$force_replace"
}

cmd_status() {
  local target="${1:-$STATE_DIR/bin/persona-node}"
  echo "=== Target Binary ==="
  echo "Path: $target"
  if [ -f "$target" ]; then
    if is_darwin_with_codesign; then
      codesign -dv --verbose=4 "$target" 2>&1 || true
      echo "--- Designated Requirement ---"
      codesign -d -r - "$target" 2>&1 || true
      if has_certificate_signature "$target"; then
        echo "Assessment: STABLE (certificate-backed DR, survives rebuilds/updates)"
      else
        echo "Assessment: UNSTABLE (ad-hoc/cdhash DR; macOS TCC grants will reset after updates)"
      fi
    else
      echo "codesign unavailable on this host"
    fi
  else
    echo "File does not exist"
  fi
  echo ""
  echo "=== Config ($CONFIG_PATH) ==="
  if [ -f "$CONFIG_PATH" ]; then
    cat "$CONFIG_PATH"
  else
    echo "(not configured)"
  fi
  echo ""
  echo "=== Keychain Codesigning Identities ==="
  list_keychain_identities || echo "(none or keychain unavailable)"
}

cmd_init_config() {
  local identity="" identifier="" cfg=$CONFIG_PATH
  while [ $# -gt 0 ]; do
    case "$1" in
      --identity) identity=$2; shift ;;
      --identifier) identifier=$2; shift ;;
      --config) cfg=$2; shift ;;
      -h|--help) usage; return 0 ;;
      *) echo "mac-node-codesign: unknown init-config option: $1" >&2; return 2 ;;
    esac
    shift
  done

  if [ -z "$identity" ]; then
    identity=$(detect_identity --config "$cfg") || {
      echo "mac-node-codesign: could not auto-detect a unique code signing identity; pass --identity \"<name-or-sha1>\"" >&2
      return 1
    }
  fi
  if [ "$identity" = "-" ]; then
    echo "mac-node-codesign: refusing ad-hoc identity '-'" >&2
    return 1
  fi

  mkdir -p "$(dirname "$cfg")"
  local tmp
  tmp=$(mktemp "$(dirname "$cfg")/.node-signing.XXXXXX")
  if command -v python3 >/dev/null 2>&1; then
    python3 - "$identity" "$identifier" "$tmp" <<'PY'
import json, sys
identity, identifier, out = sys.argv[1], sys.argv[2], sys.argv[3]
doc = {"identity": identity}
if identifier:
    doc["identifier"] = identifier
with open(out, "w", encoding="utf-8") as f:
    json.dump(doc, f, indent=2, ensure_ascii=False)
    f.write("\n")
PY
  else
    if [ -n "$identifier" ]; then
      printf '{\n  "identity": "%s",\n  "identifier": "%s"\n}\n' "$identity" "$identifier" >"$tmp"
    else
      printf '{\n  "identity": "%s"\n}\n' "$identity" >"$tmp"
    fi
  fi
  chmod 600 "$tmp"
  mv -f "$tmp" "$cfg"
  echo "Wrote $cfg (identity: $identity${identifier:+, identifier: $identifier})"
}

cmd_create_local_cert() {
  local cn=$LOCAL_CERT_DEFAULT days=3650 keychain="${PERSONA_SIGNING_KEYCHAIN:-$HOME/Library/Keychains/login.keychain-db}"
  while [ $# -gt 0 ]; do
    case "$1" in
      --name) cn=$2; shift ;;
      --days) days=$2; shift ;;
      --keychain) keychain=$2; shift ;;
      -h|--help) usage; return 0 ;;
      *) echo "mac-node-codesign: unknown create-local-cert option: $1" >&2; return 2 ;;
    esac
    shift
  done

  if ! is_darwin_with_codesign || ! command -v openssl >/dev/null 2>&1 || ! command -v security >/dev/null 2>&1; then
    echo "mac-node-codesign: create-local-cert requires macOS with codesign, security, and openssl" >&2
    return 1
  fi

  if security find-certificate -c "$cn" "$keychain" >/dev/null 2>&1; then
    echo "Certificate '$cn' already exists in $keychain."
    echo "Verify trust status with: security find-identity -v -p codesigning"
    return 0
  fi

  local work pass
  work=$(mktemp -d "${TMPDIR:-/tmp}/persona-local-cert.XXXXXX")
  trap 'rm -rf "$work"' RETURN
  pass=$(openssl rand -hex 16)

  cat >"$work/cert.cnf" <<EOF
[ req ]
default_bits       = 2048
distinguished_name = req_distinguished_name
x509_extensions    = v3_codesign
prompt             = no

[ req_distinguished_name ]
CN = $cn

[ v3_codesign ]
basicConstraints       = critical,CA:false
keyUsage               = critical,digitalSignature
extendedKeyUsage       = critical,codeSigning
subjectKeyIdentifier   = hash
EOF

  openssl req -x509 -newkey rsa:2048 -nodes -days "$days" \
    -keyout "$work/key.pem" -out "$work/cert.pem" \
    -config "$work/cert.cnf" >/dev/null 2>&1
  openssl pkcs12 -export -legacy -inkey "$work/key.pem" -in "$work/cert.pem" \
    -out "$work/cert.p12" -passout "pass:$pass" >/dev/null 2>&1 || \
  openssl pkcs12 -export -inkey "$work/key.pem" -in "$work/cert.pem" \
    -out "$work/cert.p12" -passout "pass:$pass" >/dev/null 2>&1

  security import "$work/cert.p12" -k "$keychain" -P "$pass" -T /usr/bin/codesign >/dev/null
  echo "Imported self-signed code signing certificate '$cn' (valid $days days) into $keychain."
  echo "Next (manual trust step by you in Keychain Access, no automatic trust store edits performed):"
  echo "  1. Open Keychain Access -> login -> Certificates -> double-click '$cn'"
  echo "  2. Expand 'Trust' -> set 'Code Signing' to 'Always Trust'"
  echo "  3. Verify with: security find-identity -v -p codesigning"
}

main() {
  local sub=${1:-}
  [ -n "$sub" ] || { usage >&2; exit 2; }
  shift
  case "$sub" in
    status) cmd_status "$@" ;;
    detect) detect_identity "$@" ;;
    sign) cmd_sign "$@" ;;
    init-config) cmd_init_config "$@" ;;
    create-local-cert) cmd_create_local_cert "$@" ;;
    -h|--help) usage ;;
    *) echo "mac-node-codesign: unknown subcommand: $sub" >&2; usage >&2; exit 2 ;;
  esac
}

main "$@"
