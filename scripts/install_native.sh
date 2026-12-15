#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# install_native.sh - OdooClaw installer for existing NATIVE Odoo installations
#
# For the case: "I already run Odoo on this machine (installed natively on
# Linux, or in a plain container) and I want OdooClaw on top of it" — no
# Doodba involved.
#
# What it does:
#   1. Copies the OdooClaw modules (mail_bot_odooclaw + odooclaw_mcp) from
#      the odoo-addons repo (branch matching the Odoo version) into your
#      Odoo addons directory.
#   2. Adds that directory to `addons_path` in odoo.conf (timestamped backup
#      first; --dry-run shows the exact line change).
#   3. Places the gateway source and generates a standalone Docker Compose
#      file + env file. The gateway ALWAYS runs in a container: no binary is
#      installed inside your Odoo.
#   4. Writes an install manifest so `--uninstall` can revert everything.
#
# What it never does:
#   - It does not install system packages.
#   - It does not restart your Odoo service (the post-install steps tell you
#     how, and leave the decision to you).
#
# Usage:
#   bash scripts/install_native.sh --odoo-version 18.0 \
#       --odoo-conf /etc/odoo/odoo.conf --addons-dir /opt/odoo/addons --yes
#
# Or from a cloned repo:
#   bash scripts/install_native.sh --help
# ---------------------------------------------------------------------------
set -euo pipefail

# -- Constants ---------------------------------------------------------------
SCRIPT_VERSION="1.0.0"
readonly SCRIPT_VERSION
readonly ODOOCLAW_REPO="https://github.com/nicolasramos/odooclaw"
readonly ODOOCLAW_ADDONS_REPO="https://github.com/nicolasramos/odoo-addons"
# Every Odoo version from 16.0 on has a mail_bot_odooclaw branch in
# odoo-addons (verified with git ls-remote on 2026-12-13: 16.0, 17.0, 18.0,
# 19.0). mail_bot_odooclaw 19.0.1.9.0 is additionally measured as installed
# on a live Odoo 19 database (lab DB oc19test, 2026-11-28, re-queried
# 2026-12-13).
readonly SUPPORTED_VERSIONS=("16.0" "17.0" "18.0" "19.0")
readonly MANIFEST_FILE=".odooclaw-native-install"
readonly COMPOSE_FILE="odooclaw-native.yaml"
readonly ENV_FILE="odooclaw-native.env"
TEMP_REPO="/tmp/odooclaw_native_$(date +%s)"
readonly TEMP_REPO
ADDONS_TEMP_REPO="/tmp/odooclaw_native_addons_$(date +%s)"
readonly ADDONS_TEMP_REPO

# -- Runtime state (set by parse_args) ---------------------------------------
ASSUME_YES=0
DRY_RUN=0
UNINSTALL=0
ODOO_VERSION_OVERRIDE=""
ODOO_CONF="/etc/odoo/odoo.conf"
ADDONS_DIR=""
GATEWAY_DIR="odooclaw"
ODOO_URL="http://host.docker.internal:8069"
WEBHOOK_PORT="18790"

# -- Color helpers -----------------------------------------------------------
RED="" GREEN="" YELLOW="" BLUE="" BOLD="" RESET=""
if [ -t 1 ]; then
  RED="\033[0;31m"
  GREEN="\033[0;32m"
  YELLOW="\033[0;33m"
  BLUE="\033[0;34m"
  BOLD="\033[1m"
  RESET="\033[0m"
fi

log()  { printf '%b[INFO]%b  %s\n' "$BLUE" "$RESET" "$*"; }
warn() { printf '%b[WARN]%b  %s\n' "$YELLOW" "$RESET" "$*"; }
ok()   { printf '%b[OK]%b    %s\n' "$GREEN" "$RESET" "$*"; }
fail() { printf '%b[FAIL]%b  %s\n' "$RED" "$RESET" "$*" >&2; exit 1; }

separator() {
  printf '\n%b--- %s ---%b\n\n' "$BOLD" "$*" "$RESET"
}

usage() {
  cat <<'USAGE'
install_native.sh — OdooClaw installer for existing native (non-Doodba) Odoo

Usage:
  bash install_native.sh --odoo-version <ver> --odoo-conf <path> [options]

Options:
  --help, -h              Show this help and exit (changes nothing).
  --version               Print the script version and exit.
  --version <ver>         Select the target Odoo version (same as
                          --odoo-version <ver>).
  --odoo-version <ver>    Target Odoo version: 16.0, 17.0, 18.0 or 19.0.
  --odoo-conf <path>      Path to odoo.conf to patch (default:
                          /etc/odoo/odoo.conf).
  --addons-dir <path>     Odoo addons directory to install the modules
                          into. Created if missing. (default: ./addons)
  --gateway-dir <path>    Where the gateway source is placed
                          (default: ./odooclaw).
  --odoo-url <url>        URL where Odoo is reachable FROM the gateway
                          container (default: http://host.docker.internal:8069).
  --webhook-port <port>   Host port publishing the gateway webhook
                          (default: 18790, bound to 127.0.0.1).
  --yes, -y,
  --non-interactive       Accept all defaults; never prompt. Secrets must
                          come from the environment (see below).
  --dry-run, -n           Print the installation plan, including the exact
                          addons_path change. Creates and modifies nothing.
  --uninstall             Revert a previous installation using the manifest
                          written by this script (run from the same
                          directory).

Environment variables (used with --yes):
  ODOO_DB                 Odoo database name            (default: prod)
  ODOO_USERNAME           Odoo admin user               (default: admin)
  ODOO_PASSWORD           Odoo admin password           (required)
  ODOOCLAW_LLM_PROVIDER   openai, anthropic, openrouter, groq, ollama,
                          gemini                        (default: openai)
  ODOOCLAW_LLM_MODEL      Model name                    (provider default)
  ODOOCLAW_LLM_API_BASE   API base URL                  (provider default)
  ODOOCLAW_LLM_API_KEY    LLM API key; falls back to
  OPENAI_API_KEY          OPENAI_API_KEY                (required)
  ODOO_HOST_URL           Host-side URL the installer uses for its own
                          Odoo calls (reply-token auto-config). Default:
                          derived from --odoo-url, e.g.
                          http://127.0.0.1:8069. Set it when Odoo is not
                          reachable on that derived address.

Post-install (the script does NOT do these for you):
  1. Restart your Odoo service so the new addons_path takes effect.
  2. Apps -> Update Apps List -> install "OdooClaw AI Bot".
  3. Settings -> Technical -> Parameters: create odooclaw.webhook_url =
     http://127.0.0.1:WEBHOOK_PORT/webhook/odoo  (use the address Odoo can
     reach the gateway container on).
  4. docker compose -f odooclaw-native.yaml up -d --build
USAGE
}

# -- Cleanup -----------------------------------------------------------------
cleanup() {
  if [ -d "$TEMP_REPO" ]; then
    log "Cleaning up temp clone..."
    rm -rf "$TEMP_REPO"
  fi
  if [ -d "$ADDONS_TEMP_REPO" ]; then
    log "Cleaning up temp addons clone..."
    rm -rf "$ADDONS_TEMP_REPO"
  fi
}
trap cleanup EXIT

# -- Argument parsing ----------------------------------------------------------
parse_args() {
  while [ $# -gt 0 ]; do
    case "$1" in
      --help|-h)
        usage
        exit 0
        ;;
      --version)
        if [ $# -ge 2 ] && [ "${2#-}" = "$2" ]; then
          ODOO_VERSION_OVERRIDE="$2"
          shift 2
        else
          printf 'install_native.sh %s\n' "$SCRIPT_VERSION"
          exit 0
        fi
        ;;
      --version=*)
        ODOO_VERSION_OVERRIDE="${1#*=}"
        shift
        ;;
      --odoo-version)
        if [ $# -lt 2 ]; then
          echo "--odoo-version requires a value" >&2
          usage >&2
          exit 2
        fi
        ODOO_VERSION_OVERRIDE="$2"
        shift 2
        ;;
      --odoo-version=*)
        ODOO_VERSION_OVERRIDE="${1#*=}"
        shift
        ;;
      --odoo-conf)
        [ $# -ge 2 ] || { echo "--odoo-conf requires a value" >&2; usage >&2; exit 2; }
        ODOO_CONF="$2"; shift 2
        ;;
      --odoo-conf=*) ODOO_CONF="${1#*=}"; shift ;;
      --addons-dir)
        [ $# -ge 2 ] || { echo "--addons-dir requires a value" >&2; usage >&2; exit 2; }
        ADDONS_DIR="$2"; shift 2
        ;;
      --addons-dir=*) ADDONS_DIR="${1#*=}"; shift ;;
      --gateway-dir)
        [ $# -ge 2 ] || { echo "--gateway-dir requires a value" >&2; usage >&2; exit 2; }
        GATEWAY_DIR="$2"; shift 2
        ;;
      --gateway-dir=*) GATEWAY_DIR="${1#*=}"; shift ;;
      --odoo-url)
        [ $# -ge 2 ] || { echo "--odoo-url requires a value" >&2; usage >&2; exit 2; }
        ODOO_URL="$2"; shift 2
        ;;
      --odoo-url=*) ODOO_URL="${1#*=}"; shift ;;
      --webhook-port)
        [ $# -ge 2 ] || { echo "--webhook-port requires a value" >&2; usage >&2; exit 2; }
        WEBHOOK_PORT="$2"; shift 2
        ;;
      --webhook-port=*) WEBHOOK_PORT="${1#*=}"; shift ;;
      --yes|-y|--non-interactive) ASSUME_YES=1; shift ;;
      --dry-run|-n) DRY_RUN=1; shift ;;
      --uninstall) UNINSTALL=1; shift ;;
      *)
        echo "Unknown option: $1" >&2
        usage >&2
        exit 2
        ;;
    esac
  done

  if [ -n "$ODOO_VERSION_OVERRIDE" ]; then
    validate_version "$ODOO_VERSION_OVERRIDE"
  fi
  if [ -z "$ADDONS_DIR" ]; then
    ADDONS_DIR="./addons"
  fi
}

validate_version() {
  local candidate="$1" v valid=0
  for v in "${SUPPORTED_VERSIONS[@]}"; do
    if [ "$candidate" = "$v" ]; then
      valid=1
      break
    fi
  done
  if [ "$valid" -ne 1 ]; then
    fail "Unsupported Odoo version: ${candidate}. Supported: ${SUPPORTED_VERSIONS[*]}"
  fi
}

# -- Prompt helpers ----------------------------------------------------------
prompt_default() {
  local label="$1" default="$2" answer=""
  if [ "$ASSUME_YES" -eq 1 ]; then
    printf '%s\n' "$default"
    return 0
  fi
  printf '  %b%s%b [%s]: ' "$BOLD" "$label" "$RESET" "$default" >&2
  read -r answer || true
  printf '%s\n' "${answer:-$default}"
}

prompt_password() {
  local label="$1" answer=""
  printf '  %b%s%b: ' "$BOLD" "$label" "$RESET" >&2
  read -rs answer || true
  echo "" >&2
  printf '%s\n' "$answer"
}

llm_provider_defaults() {
  local provider="$1"
  DEFAULT_MODEL="gpt-4o-mini"
  DEFAULT_BASE="https://api.openai.com/v1"
  # Model names and API bases must be resolvable by the gateway (the
  # ModelList registry in odooclaw/pkg/config/defaults.go): an unknown model
  # kills startup with "model ... not found in model_list or providers"
  # (NRA-6291 verify D2). claude-sonnet-4-20250514 is in no registry entry.
  case "$provider" in
    anthropic)   DEFAULT_MODEL="claude-sonnet-4.6"; DEFAULT_BASE="https://api.anthropic.com/v1" ;;
    openrouter)  DEFAULT_MODEL="openai/gpt-4o-mini"; DEFAULT_BASE="https://openrouter.ai/api/v1" ;;
    groq)        DEFAULT_MODEL="llama-3.3-70b-versatile"; DEFAULT_BASE="https://api.groq.com/openai/v1" ;;
    ollama)      DEFAULT_MODEL="llama3"; DEFAULT_BASE="http://host.docker.internal:11434/v1" ;;
    gemini)      DEFAULT_MODEL="gemini-2.0-flash"; DEFAULT_BASE="https://generativelanguage.googleapis.com/v1beta/openai" ;;
  esac
}

# -- addons_path patching (unit-testable) --------------------------------------
# Adds $2 (an absolute directory) to the addons_path line of $1 if not
# already present. Idempotent: re-running with the same directory does not
# duplicate the entry. Prints the new addons_path value on stdout.
patch_addons_path() {
  local conf_file="$1" addons_abs="$2"
  [ -f "$conf_file" ] || fail "odoo.conf not found: ${conf_file} (pass --odoo-conf)"

  local current new
  current="$(grep -m1 '^[[:space:]]*addons_path[[:space:]]*=' "$conf_file" | sed -E 's/^[[:space:]]*addons_path[[:space:]]*=[[:space:]]*//')"
  if [ -z "$current" ]; then
    fail "No 'addons_path' entry found in ${conf_file}. This installer patches an existing Odoo configuration."
  fi

  # Exact-entry membership test on the comma-separated list.
  local IFS=',' entry found=0
  for entry in $current; do
    # trim whitespace
    entry="${entry#"${entry%%[![:space:]]*}"}"
    entry="${entry%"${entry##*[![:space:]]}"}"
    if [ "$entry" = "$addons_abs" ]; then
      found=1
      break
    fi
  done
  unset IFS

  if [ "$found" -eq 1 ]; then
    printf '%s\n' "$current"
    return 0
  fi

  new="${current},${addons_abs}"
  # Replace the line in place (portable: temp file + mv).
  local tmp
  tmp="$(mktemp)"
  awk -v newval="$new" '
    !done && /^[[:space:]]*addons_path[[:space:]]*=/ {
      print "addons_path = " newval
      done=1
      next
    }
    { print }
  ' "$conf_file" > "$tmp"
  # Write into the existing file instead of replacing it. `mv` would install the
  # temporary file together with its mode, so a 0640 odoo.conf touched as root
  # comes back as 0600 root:root and the Odoo service can no longer read it on
  # the next restart. Truncating in place keeps mode, owner and SELinux context.
  cat "$tmp" > "$conf_file"
  rm -f "$tmp"
  printf '%s\n' "$new"
}

# -- Uninstall ------------------------------------------------------------------
phase_uninstall() {
  separator "Uninstall — reverting the OdooClaw native installation"

  if [ ! -f "$MANIFEST_FILE" ]; then
    fail "No install manifest (${MANIFEST_FILE}) found in $(pwd). Run --uninstall from the directory where install_native.sh was executed, or revert manually (see --help)."
  fi

  # shellcheck source=/dev/null
  . "./$MANIFEST_FILE"

  local reverted_conf=0
  if [ -n "${MANIFEST_ODOO_CONF:-}" ] && [ -f "${MANIFEST_ODOO_CONF:-}" ] && [ -n "${MANIFEST_OLD_ADDONS_PATH:-}" ]; then
    local current
    current="$(grep -m1 '^[[:space:]]*addons_path[[:space:]]*=' "$MANIFEST_ODOO_CONF" | sed -E 's/^[[:space:]]*addons_path[[:space:]]*=[[:space:]]*//')" || true
    if [ "$current" = "${MANIFEST_NEW_ADDONS_PATH:-}" ]; then
      local tmp
      tmp="$(mktemp)"
      awk -v oldval="$MANIFEST_OLD_ADDONS_PATH" '
        !done && /^[[:space:]]*addons_path[[:space:]]*=/ {
          print "addons_path = " oldval
          done=1
          next
        }
        { print }
      ' "$MANIFEST_ODOO_CONF" > "$tmp"
      # Same reason as in patch_addons_path: keep the file's mode and owner.
      cat "$tmp" > "$MANIFEST_ODOO_CONF"
      rm -f "$tmp"
      ok "Restored addons_path in ${MANIFEST_ODOO_CONF}"
      reverted_conf=1
    else
      warn "${MANIFEST_ODOO_CONF} was modified since installation; addons_path NOT touched. Restore it manually to:"
      warn "  addons_path = ${MANIFEST_OLD_ADDONS_PATH}"
    fi
  fi

  # Newline-separated absolute paths recorded at install time.
  local mod
  while IFS= read -r mod; do
    [ -n "$mod" ] || continue
    if [ -d "$mod" ]; then
      rm -rf "$mod"
      ok "Removed copied module directory: $mod"
    else
      warn "Module directory not found (already removed?): $mod"
    fi
  done <<< "${MANIFEST_MODULES_COPIED:-}"

  local f
  for f in "$COMPOSE_FILE" "$ENV_FILE"; do
    if [ -f "$f" ]; then
      rm -f "$f"
      ok "Removed generated file: $f"
    fi
  done

  if [ -n "${MANIFEST_GATEWAY_DIR:-}" ] && [ -d "${MANIFEST_GATEWAY_DIR:-}" ]; then
    warn "Gateway source left in place at ${MANIFEST_GATEWAY_DIR} (it may contain local edits)."
    warn "Remove it manually if you no longer need it."
  fi

  rm -f "$MANIFEST_FILE"
  ok "Manifest removed."
  # NRA-6291 r6 (Seguridad suggestion, non-blocking): the Odoo-side parameter
  # the installer may have auto-configured stays behind — inert without the
  # module, but the operator should know it is there.
  log "Reminder: the Odoo system parameter odooclaw.reply_token (auto-configured at install time) was NOT removed — it is inert without the module; delete it under Settings -> Technical -> Parameters if you want."
  echo ""
  printf '%bUninstall complete.%b Restart your Odoo service for the addons_path change to take effect.\n' "$BOLD" "$RESET"
  [ "$reverted_conf" -eq 1 ] || true
}

# -- Phases ---------------------------------------------------------------------
phase_prerequisites() {
  separator "Phase 1/6: Checking prerequisites"

  local cmd
  for cmd in git python3 docker; do
    if command -v "$cmd" >/dev/null 2>&1; then
      ok "$cmd found ($(command -v "$cmd"))"
    elif [ "$DRY_RUN" -eq 1 ]; then
      warn "$cmd not found in PATH (dry-run continues)"
    else
      fail "$cmd is required but not found in PATH (python3 is needed to parse Odoo manifests; docker to run the gateway)"
    fi
  done

  if [ ! -f "$ODOO_CONF" ]; then
    if [ "$DRY_RUN" -eq 1 ]; then
      warn "odoo.conf not found at ${ODOO_CONF} (dry-run continues); pass --odoo-conf <path>"
    else
      fail "odoo.conf not found at ${ODOO_CONF}. Pass --odoo-conf <path> to your Odoo configuration file."
    fi
  elif [ ! -w "$ODOO_CONF" ]; then
    if [ "$DRY_RUN" -eq 1 ]; then
      warn "${ODOO_CONF} is not writable by the current user (dry-run continues)"
    else
      fail "${ODOO_CONF} is not writable. Run as the user that owns your Odoo configuration (or sudo)."
    fi
  fi
}

phase_detect_version() {
  separator "Phase 2/6: Selecting Odoo version"

  if [ -n "$ODOO_VERSION_OVERRIDE" ]; then
    ODOO_VERSION="$ODOO_VERSION_OVERRIDE"
    log "Odoo version given on the command line: ${ODOO_VERSION}"
  elif [ "$ASSUME_YES" -eq 1 ]; then
    fail "Non-interactive mode requires --odoo-version and one of: ${SUPPORTED_VERSIONS[*]}"
  else
    log "Supported versions: ${SUPPORTED_VERSIONS[*]}"
    ODOO_VERSION=$(prompt_default "Odoo version" "18.0")
  fi

  validate_version "$ODOO_VERSION"
  ok "Odoo version: ${ODOO_VERSION}"
}

phase_compute_plan() {
  # Reads odoo.conf (read-only) and computes the addons_path change that the
  # real run would make. Used by --dry-run and by the plan output.
  PLAN_ADDONS_ABS="$(cd "$(dirname "$ADDONS_DIR")" 2>/dev/null && pwd)/$(basename "$ADDONS_DIR")" || PLAN_ADDONS_ABS="$ADDONS_DIR"

  if [ -f "$ODOO_CONF" ]; then
    PLAN_CURRENT_ADDONS_PATH="$(grep -m1 '^[[:space:]]*addons_path[[:space:]]*=' "$ODOO_CONF" | sed -E 's/^[[:space:]]*addons_path[[:space:]]*=[[:space:]]*//')" || true
    if [ -n "$PLAN_CURRENT_ADDONS_PATH" ]; then
      local IFS=',' entry found=0
      for entry in $PLAN_CURRENT_ADDONS_PATH; do
        entry="${entry#"${entry%%[![:space:]]*}"}"
        entry="${entry%"${entry##*[![:space:]]}"}"
        if [ "$entry" = "$PLAN_ADDONS_ABS" ]; then
          found=1
          break
        fi
      done
      unset IFS
      if [ "$found" -eq 1 ]; then
        PLAN_NEW_ADDONS_PATH="$PLAN_CURRENT_ADDONS_PATH"
        PLAN_CONF_UNCHANGED=1
      else
        PLAN_NEW_ADDONS_PATH="${PLAN_CURRENT_ADDONS_PATH},${PLAN_ADDONS_ABS}"
      fi
    fi
  fi
}

phase_dry_run_plan() {
  separator "Dry run — installation plan (nothing will be modified)"

  phase_compute_plan

  printf '  %bSource:%b     %s (main)\n' "$BOLD" "$RESET" "$ODOOCLAW_REPO"
  printf '  %bAddons:%b     %s branch %s\n' "$BOLD" "$RESET" "$ODOOCLAW_ADDONS_REPO" "$ODOO_VERSION"
  echo ""
  printf '  %bModules that would be copied into %s:%b\n' "$BOLD" "$RESET" "$ADDONS_DIR"
  echo "    mail_bot_odooclaw/   (replaced if present)"
  echo "    odooclaw_mcp/        (module dependency, replaced if present)"
  echo ""
  printf '  %bodoo.conf change (%s):%b\n' "$BOLD" "$RESET" "$ODOO_CONF"
  if [ -n "${PLAN_CONF_UNCHANGED:-}" ]; then
    echo "    addons_path already contains ${PLAN_ADDONS_ABS} — no change needed."
  elif [ -n "${PLAN_NEW_ADDONS_PATH:-}" ]; then
    echo "    - addons_path = ${PLAN_CURRENT_ADDONS_PATH}"
    echo "    + addons_path = ${PLAN_NEW_ADDONS_PATH}"
    echo "    (a timestamped backup of odoo.conf is created first)"
  else
    echo "    (odoo.conf not readable here; the real run patches and backs it up)"
  fi
  echo ""
  printf '  %bFiles that would be created:%b\n' "$BOLD" "$RESET"
  echo "    ${GATEWAY_DIR}/          - gateway source (Docker build context)"
  echo "    ${COMPOSE_FILE}    - compose services (odooclaw, redis)"
  echo "    ${ENV_FILE}  - gateway environment (secrets; do not commit)"
  echo "    ${MANIFEST_FILE} - install manifest used by --uninstall"
  echo ""
  printf '  %bGateway runtime:%b\n' "$BOLD" "$RESET"
  echo "    ODOO_URL=${ODOO_URL}"
  echo "    webhook published on 127.0.0.1:${WEBHOOK_PORT} -> /webhook/odoo"
  echo ""
  printf '  %bConfiguration (secrets masked):%b\n' "$BOLD" "$RESET"
  echo "    Odoo DB:       ${ODOO_DB:-prod}"
  echo "    Odoo user:     ${ODOO_USERNAME:-admin}"
  echo "    Odoo password: \$ODOO_PASSWORD (set)"
  local provider="${ODOOCLAW_LLM_PROVIDER:-openai}"
  llm_provider_defaults "$provider"
  echo "    LLM provider:  $provider"
  echo "    LLM model:     ${ODOOCLAW_LLM_MODEL:-$DEFAULT_MODEL}"
  echo "    LLM API key:   \$ODOOCLAW_LLM_API_KEY / \$OPENAI_API_KEY (set)"
  echo ""
  printf '  %bNo files were created or modified.%b\n' "$GREEN" "$RESET"
}

phase_clone_and_copy() {
  separator "Phase 3/6: Downloading and placing OdooClaw files"

  log "Cloning OdooClaw repository (shallow)..."
  git clone --depth 1 "$ODOOCLAW_REPO" "$TEMP_REPO" >/dev/null 2>&1 || \
    fail "Failed to clone ${ODOOCLAW_REPO}"

  log "Cloning OdooClaw addons repository (branch ${ODOO_VERSION})..."
  git clone --depth 1 --branch "$ODOO_VERSION" "$ODOOCLAW_ADDONS_REPO" \
    "$ADDONS_TEMP_REPO" >/dev/null 2>&1 || \
    fail "Failed to clone ${ODOOCLAW_ADDONS_REPO} branch ${ODOO_VERSION}. Check that the branch exists."

  local module_src="$ADDONS_TEMP_REPO/mail_bot_odooclaw"
  [ -d "$module_src" ] || fail "Module mail_bot_odooclaw not found in ${ODOOCLAW_ADDONS_REPO} branch ${ODOO_VERSION}."
  local mcp_src="$ADDONS_TEMP_REPO/odooclaw_mcp"
  [ -d "$mcp_src" ] || fail "Module dependency odooclaw_mcp not found in ${ODOOCLAW_ADDONS_REPO} branch ${ODOO_VERSION} (mail_bot_odooclaw declares it in depends)."

  # Resolve any FURTHER local (in-repo) dependencies from the manifests, so
  # the module set is complete for the target version. Core Odoo modules
  # (mail, base_setup, base, web, ...) are not in the addons repo and are
  # skipped automatically.
  local extra_deps
  extra_deps="$(python3 - "$ADDONS_TEMP_REPO" <<'PYEOF'
import ast, os, sys
repo = sys.argv[1]
seen = {"mail_bot_odooclaw", "odooclaw_mcp"}
queue = list(seen)
extra = []
while queue:
    name = queue.pop()
    manifest = os.path.join(repo, name, "__manifest__.py")
    if not os.path.isfile(manifest):
        continue
    with open(manifest) as fh:
        src = fh.read()
    try:
        data = ast.literal_eval(src[src.index("{"):src.rindex("}") + 1])
    except Exception:
        continue
    for dep in data.get("depends", []):
        dep = dep.split(".")[0].strip()
        if dep in seen:
            continue
        if os.path.isdir(os.path.join(repo, dep)):
            seen.add(dep)
            extra.append(dep)
            queue.append(dep)
print(" ".join(extra))
PYEOF
)" || fail "Failed to parse module manifests with python3."

  mkdir -p "$ADDONS_DIR"
  ADDONS_DIR_ABS="$(cd "$ADDONS_DIR" && pwd)"

  COPIED_MODULES="mail_bot_odooclaw odooclaw_mcp"
  if [ -n "$extra_deps" ]; then
    COPIED_MODULES="$COPIED_MODULES $extra_deps"
    log "Additional in-repo dependencies detected: $extra_deps"
  fi

  # Absolute paths of everything copied, one per line — the manifest and
  # --uninstall iterate this list verbatim (measured on 2026-12-13: storing
  # comma-joined bare names made --uninstall skip the module removal).
  COPIED_PATHS=""
  local mod src dest
  for mod in $COPIED_MODULES; do
    src="$ADDONS_TEMP_REPO/$mod"
    dest="$ADDONS_DIR_ABS/$mod"
    [ -d "$src" ] || fail "Module directory not found in addons clone: $src"
    if [ -d "$dest" ]; then
      warn "Replacing existing ${dest}"
      rm -rf "$dest"
    fi
    cp -R "$src" "$dest"
    COPIED_PATHS="${COPIED_PATHS}${dest}
"
    ok "Installed module: ${dest}"
  done

  # Gateway source
  if [ -d "$GATEWAY_DIR" ] && [ -f "$GATEWAY_DIR/go.mod" ]; then
    warn "Gateway source already exists at ${GATEWAY_DIR}/. Updating..."
    rsync -a "$TEMP_REPO/odooclaw/" "$GATEWAY_DIR/" 2>/dev/null || {
      cp -Rn "$TEMP_REPO/odooclaw/." "$GATEWAY_DIR" 2>/dev/null || true
    }
  else
    mkdir -p "$GATEWAY_DIR"
    cp -R "$TEMP_REPO/odooclaw/." "$GATEWAY_DIR"
  fi
  ok "Gateway source placed in ${GATEWAY_DIR}/"
}

phase_configure() {
  separator "Phase 4/6: Configuration"

  local missing_secrets=""
  CFG_ODOO_DB="${ODOO_DB:-prod}"
  CFG_ODOO_USER="${ODOO_USERNAME:-admin}"
  CFG_ODOO_PASS="${ODOO_PASSWORD:-}"
  [ -n "$CFG_ODOO_PASS" ] || missing_secrets="${missing_secrets} ODOO_PASSWORD"

  CFG_LLM_PROVIDER="${ODOOCLAW_LLM_PROVIDER:-openai}"
  llm_provider_defaults "$CFG_LLM_PROVIDER"
  CFG_LLM_MODEL="${ODOOCLAW_LLM_MODEL:-$DEFAULT_MODEL}"
  CFG_LLM_API_BASE="${ODOOCLAW_LLM_API_BASE:-$DEFAULT_BASE}"
  CFG_LLM_API_KEY="${ODOOCLAW_LLM_API_KEY:-${OPENAI_API_KEY:-}}"
  [ -n "$CFG_LLM_API_KEY" ] || missing_secrets="${missing_secrets} OPENAI_API_KEY (or ODOOCLAW_LLM_API_KEY)"

  if [ -n "$missing_secrets" ]; then
    fail "Non-interactive mode (--yes) requires these environment variables:${missing_secrets}"
  fi

  # NRA-6291 verify D5/AC8: the module's webhook controller is default-deny —
  # a request is authorized only when its X-OdooClaw-Token header matches the
  # system parameter odooclaw.reply_token, or when the peer IP is inside
  # odooclaw.allowed_ips. Generate a per-install token: the gateway sends it
  # from ODOOCLAW_REPLY_TOKEN and phase_post_install tries to write the
  # Odoo-side parameter automatically. The value is never printed.
  if command -v openssl >/dev/null 2>&1; then
    CFG_REPLY_TOKEN="$(openssl rand -hex 32)"
  else
    CFG_REPLY_TOKEN="$(python3 -c 'import secrets; print(secrets.token_hex(32))')"
  fi

  log "Configuration (secrets masked):"
  log "  Odoo DB=${CFG_ODOO_DB} user=${CFG_ODOO_USER} password=********"
  log "  LLM provider=${CFG_LLM_PROVIDER} model=${CFG_LLM_MODEL} key=********"
  log "  Reply token generated (64 hex chars, value not shown)"
}

phase_patch_conf_and_generate() {
  separator "Phase 5/6: Patching odoo.conf and generating gateway files"

  # --- odoo.conf (backup + idempotent addons_path patch) ---
  local backup
  backup="${ODOO_CONF}.bak.$(date +%s)"
  cp "$ODOO_CONF" "$backup"
  ok "Backup of ${ODOO_CONF} written to ${backup}"

  local old_line new_path
  old_line="$(grep -m1 '^[[:space:]]*addons_path[[:space:]]*=' "$ODOO_CONF" | sed -E 's/^[[:space:]]*addons_path[[:space:]]*=[[:space:]]*//')"
  new_path="$(patch_addons_path "$ODOO_CONF" "$ADDONS_DIR_ABS")"
  if [ "$new_path" = "$old_line" ]; then
    ok "addons_path already contains ${ADDONS_DIR_ABS} (unchanged)"
  else
    ok "addons_path updated: ${new_path}"
  fi

  # --- gateway env file ---
  # NRA-6291 verify D2: for provider=anthropic the provider slots must be
  # wired — ConvertProvidersToModelList only produces an anthropic entry when
  # ODOOCLAW_PROVIDERS_ANTHROPIC_API_KEY/API_BASE are set; without them the
  # gateway dies at startup with "model ... not found in model_list or
  # providers". The values are stored as literal ${OPENAI_API_KEY} references:
  # docker compose expands env_file values from the project environment at
  # runtime (same pattern as the OPENAI keys above).
  local provider_env=""
  if [ "$CFG_LLM_PROVIDER" = "anthropic" ]; then
    provider_env="ODOOCLAW_PROVIDERS_ANTHROPIC_API_KEY=\${OPENAI_API_KEY}
ODOOCLAW_PROVIDERS_ANTHROPIC_API_BASE=\${OPENAI_API_BASE}"
  fi

  cat > "$ENV_FILE" <<ENVEOF
# OdooClaw gateway environment — generated by install_native.sh v${SCRIPT_VERSION}
# WARNING: contains secrets. Do NOT commit this file to git.
ODOO_URL=${ODOO_URL}
ODOO_DB=${CFG_ODOO_DB}
ODOO_USERNAME=${CFG_ODOO_USER}
ODOO_PASSWORD=${CFG_ODOO_PASS}
OPENAI_API_KEY=${CFG_LLM_API_KEY}
OPENAI_API_BASE=${CFG_LLM_API_BASE}
ODOOCLAW_AGENTS_DEFAULTS_PROVIDER=${CFG_LLM_PROVIDER}
ODOOCLAW_AGENTS_DEFAULTS_MODEL=${CFG_LLM_MODEL}
ODOOCLAW_PROVIDERS_OPENAI_API_KEY=\${OPENAI_API_KEY}
ODOOCLAW_PROVIDERS_OPENAI_API_BASE=\${OPENAI_API_BASE}
${provider_env}
ODOOCLAW_CHANNELS_ODOO_ENABLED=true
ODOOCLAW_CHANNELS_ODOO_WEBHOOK_HOST=0.0.0.0
ODOOCLAW_CHANNELS_ODOO_WEBHOOK_PORT=${WEBHOOK_PORT}
ODOOCLAW_CHANNELS_ODOO_WEBHOOK_PATH=/webhook/odoo
# NRA-6291 verify D1/AC8: the shared HTTP server that serves /webhook/odoo
# binds GatewayConfig.Host:Port, which defaults to 127.0.0.1:18790 — a
# listener on the container loopback only. The compose file publishes the
# port to the host, so without these two keys every host-side request got
# "connection refused". Bind all interfaces inside the container; the compose
# port mapping still restricts the host side to 127.0.0.1.
ODOOCLAW_GATEWAY_HOST=0.0.0.0
ODOOCLAW_GATEWAY_PORT=${WEBHOOK_PORT}
# NRA-6291 verify D5/AC8: sent by the gateway as X-OdooClaw-Token; must match
# the Odoo system parameter odooclaw.reply_token (phase_post_install tries to
# write it automatically; see also the manual fallback in step 3).
ODOOCLAW_REPLY_TOKEN=${CFG_REPLY_TOKEN}
ODOOCLAW_REDIS_URL=redis://redis:6379/0
ODOOCLAW_JOB_STORE=odoo
ENVEOF
  chmod 600 "$ENV_FILE" 2>/dev/null || true
  ok "Gateway environment written to ${ENV_FILE}"

  # --- compose file (gateway always in a container; D4) ---
  cat > "$COMPOSE_FILE" <<COMPOSEEOF
# OdooClaw gateway for a NATIVE Odoo installation (no Doodba).
# Generated by install_native.sh v${SCRIPT_VERSION}.
#
# Start with:  docker compose -f ${COMPOSE_FILE} up -d --build
services:
  odooclaw:
    build:
      context: ./${GATEWAY_DIR}
      dockerfile: docker/Dockerfile
    restart: unless-stopped
    env_file:
      - ${ENV_FILE}
    ports:
      - "127.0.0.1:${WEBHOOK_PORT}:${WEBHOOK_PORT}"
    extra_hosts:
      # Linux: make host.docker.internal resolve to the Docker host, where
      # the native Odoo listens (see --odoo-url).
      - "host.docker.internal:host-gateway"
    volumes:
      - odooclaw_native_data:/home/odooclaw/.odooclaw

  redis:
    image: redis:7-alpine
    command: redis-server --appendonly yes
    restart: unless-stopped

volumes:
  odooclaw_native_data:
COMPOSEEOF
  ok "Compose file written to ${COMPOSE_FILE}"

  # --- manifest for --uninstall ---
  {
    echo "MANIFEST_TIMESTAMP=\"$(date -u +%Y-%m-%dT%H:%M:%SZ)\""
    echo "MANIFEST_VERSION=\"${ODOO_VERSION}\""
    echo "MANIFEST_SCRIPT_VERSION=\"${SCRIPT_VERSION}\""
    echo "MANIFEST_ODOO_CONF=\"${ODOO_CONF}\""
    echo "MANIFEST_OLD_ADDONS_PATH=\"${old_line}\""
    echo "MANIFEST_NEW_ADDONS_PATH=\"${new_path}\""
    echo "MANIFEST_ADDONS_DIR=\"${ADDONS_DIR_ABS}\""
    echo "MANIFEST_GATEWAY_DIR=\"${GATEWAY_DIR}\""
    printf 'MANIFEST_MODULES_COPIED="%s"\n' "$COPIED_PATHS"
    echo "MANIFEST_CREATED_FILES=\"${COMPOSE_FILE},${ENV_FILE}\""
  } > "$MANIFEST_FILE"
  ok "Install manifest written to ${MANIFEST_FILE} (used by --uninstall)"
}

# NRA-6291 r6 (UX blocker, measured on .21): ODOO_URL is the CONTAINER-side
# address the gateway uses (default http://host.docker.internal:8069) and
# host.docker.internal does not resolve on a Linux host — so the installer's
# own XML-RPC auto-config always ended in "skipped". Derive the host-side
# URL (http://127.0.0.1:<port>) for the installer's OWN calls; a URL that is
# already host-side passes through unchanged. The gateway keeps using
# ODOO_URL (container-side) — the two are deliberately different.
# ODOO_HOST_URL overrides both (exotic setups where Odoo is not on loopback).
odoo_host_url() {
  local url="$1" port
  case "$url" in
    *host.docker.internal*)
      port="$(printf '%s' "$url" | sed -nE 's#^https?://[^:/]+:([0-9]+).*#\1#p')"
      [ -n "$port" ] || port=8069
      case "$url" in
        https://*) printf 'https://127.0.0.1:%s' "$port" ;;
        *)         printf 'http://127.0.0.1:%s' "$port" ;;
      esac
      ;;
    *) printf '%s' "$url" ;;
  esac
}

# Best-effort write of odooclaw.reply_token via XML-RPC so the gateway (which
# sends X-OdooClaw-Token from ODOOCLAW_REPLY_TOKEN) passes the module's
# default-deny authorize(). The password and the token travel on stdin, not
# argv (secrets must not appear in `ps`). Prints exactly one status word:
# SET_OK | AUTH_FAILED | SET_FAILED | UNREACHABLE (empty if python3 died).
set_odoo_reply_token() {
  local url="$1" db="$2" user="$3" pw="$4" token="$5"
  printf '%s\n%s\n' "$token" "$pw" | python3 -c '
import socket, sys, xmlrpc.client
socket.setdefaulttimeout(10)
url, db, user = sys.argv[1], sys.argv[2], sys.argv[3]
token = sys.stdin.readline().rstrip("\n")
pw = sys.stdin.readline().rstrip("\n")
try:
    common = xmlrpc.client.ServerProxy(url + "/xmlrpc/2/common", allow_none=True)
    uid = common.authenticate(db, user, pw, {})
except Exception:
    print("UNREACHABLE")
    sys.exit(0)
if not uid:
    print("AUTH_FAILED")
    sys.exit(0)
try:
    models = xmlrpc.client.ServerProxy(url + "/xmlrpc/2/object", allow_none=True)
    ids = models.execute_kw(db, uid, pw, "ir.config_parameter", "search",
                            [[["key", "=", "odooclaw.reply_token"]]])
    if ids:
        models.execute_kw(db, uid, pw, "ir.config_parameter", "write",
                          [ids, {"value": token}])
    else:
        models.execute_kw(db, uid, pw, "ir.config_parameter", "create",
                          [{"key": "odooclaw.reply_token", "value": token}])
    print("SET_OK")
except Exception:
    print("SET_FAILED")
' "$url" "$db" "$user" 2>/dev/null
}

phase_post_install() {
  separator "Phase 6/6: Post-install steps"

  echo ""
  printf '%b%bInstallation complete!%b\n\n' "$BOLD" "$GREEN" "$RESET"

  # NRA-6291 verify D5/AC8: try the Odoo side of the token handshake before
  # printing the steps, so step 3 can say whether it is still needed.
  # NRA-6291 r6: the call goes to the HOST-side URL (odoo_host_url) — the
  # container-side ODOO_URL does not resolve on the host.
  local tok_status tok_auto host_url
  host_url="${ODOO_HOST_URL:-$(odoo_host_url "$ODOO_URL")}"
  tok_status="$(set_odoo_reply_token "$host_url" "$CFG_ODOO_DB" "$CFG_ODOO_USER" "$CFG_ODOO_PASS" "$CFG_REPLY_TOKEN")"
  tok_auto=0
  case "$tok_status" in
    SET_OK)
      tok_auto=1
      ok "ODOOCLAW_REPLY_TOKEN written to Odoo system parameter odooclaw.reply_token at ${host_url} (auto-configured)."
      printf '     The step-1 restart makes running workers pick the new value up.\n\n'
      ;;
    AUTH_FAILED)
      warn "Could not authenticate to Odoo at ${host_url} (db=${CFG_ODOO_DB}, user=${CFG_ODOO_USER}) — auto-config skipped."
      ;;
    *)
      warn "Odoo not reachable at ${host_url} from this machine — auto-config skipped."
      ;;
  esac

  printf '%bFollow these steps to finish setup:%b\n\n' "$BOLD" "$RESET"

  printf '  %b1. Restart your Odoo service so the new addons_path takes effect:%b\n' "$BOLD" "$RESET"
  printf '     (the installer does NOT restart it for you)\n'
  printf '     systemctl restart odoo   # or your service manager / container\n\n'

  printf '  %b2. In Odoo, install the module:%b\n' "$BOLD" "$RESET"
  printf "     Apps -> Update Apps List -> search 'OdooClaw' -> Install\n\n"

  printf '  %b3. Configure the webhook and reply token in Odoo:%b\n' "$BOLD" "$RESET"
  printf '     Settings -> Technical -> Parameters -> System Parameters\n'
  printf '     Create: %bodooclaw.webhook_url%b = %bhttp://127.0.0.1:%s/webhook/odoo%b\n' "$BOLD" "$RESET" "$BOLD" "$WEBHOOK_PORT" "$RESET"
  printf '     (use the address your Odoo can use to reach the gateway\n'
  printf '      container; 127.0.0.1 works when Odoo runs on the same host)\n'
  if [ "$tok_auto" -eq 1 ]; then
    printf '     %bodooclaw.reply_token%b: already written automatically — nothing to do.\n\n' "$BOLD" "$RESET"
  else
    printf '     Also create: %bodooclaw.reply_token%b = the value of the\n' "$BOLD" "$RESET"
    printf '     ODOOCLAW_REPLY_TOKEN line in %s (chmod 600 — do not share it).\n' "$ENV_FILE"
    printf '     Without a matching token the module rejects webhook calls with\n'
    printf '     401 "no security configuration"; restart Odoo after creating it\n'
    printf '     so running workers pick the value up.\n\n'
  fi

  printf '  %b4. Start the gateway:%b\n' "$BOLD" "$RESET"
  printf '     docker compose -f %s up -d --build\n\n' "$COMPOSE_FILE"

  printf '  %b5. Test in Odoo Discuss:%b\n' "$BOLD" "$RESET"
  printf '     Open a conversation and type %b@OdooClaw hello%b\n\n' "$BOLD" "$RESET"

  printf '  %bTo revert everything (run from this directory):%b\n' "$BOLD" "$RESET"
  # Process-substitution form: it also works when the installer itself was
  # run via `bash <(curl -sL ...)`, which leaves no local copy behind
  # (NRA-6305: the old hint exited 127 in that case).
  printf '     bash <(curl -sL https://raw.githubusercontent.com/nicolasramos/odooclaw/main/scripts/install_native.sh) --uninstall\n\n'

  printf '%bWARNING: %s contains secrets. Do NOT commit it to git.%b\n' "$YELLOW" "$ENV_FILE" "$RESET"
}

# ============================================================================
# Main
# ============================================================================
main() {
  parse_args "$@"

  printf '\n%bOdooClaw Native Odoo Installer v%s%b\n' "$BOLD" "$SCRIPT_VERSION" "$RESET"
  printf '%bhttps://github.com/nicolasramos/odooclaw%b\n\n' "$BOLD" "$RESET"

  if [ "$UNINSTALL" -eq 1 ]; then
    phase_uninstall
    return 0
  fi

  phase_prerequisites
  phase_detect_version

  if [ "$DRY_RUN" -eq 1 ]; then
    phase_dry_run_plan
    return 0
  fi

  phase_clone_and_copy
  phase_configure
  phase_patch_conf_and_generate
  phase_post_install
}

# Run main only when executed directly, so that the test harness can source
# this file and unit-test individual functions (NRA-6291 AC3).
if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  main "$@"
fi