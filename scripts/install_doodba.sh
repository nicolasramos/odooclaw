#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# install_doodba.sh - OdooClaw installer for existing Doodba stacks
#
# Usage:
#   cd /path/to/your/doodba/project
#   bash <(curl -sL https://raw.githubusercontent.com/nicolasramos/odooclaw/main/scripts/install_doodba.sh)
#
# Or from a cloned repo:
#   bash scripts/install_doodba.sh
#
# Non-interactive (automation / CI):
#   ODOO_PASSWORD=... OPENAI_API_KEY=... \
#   bash scripts/install_doodba.sh --yes --odoo-version 18.0
#
# Preview without writing anything:
#   bash scripts/install_doodba.sh --dry-run --odoo-version 18.0
# ---------------------------------------------------------------------------
set -euo pipefail

# -- Constants ---------------------------------------------------------------
SCRIPT_VERSION="1.2.0"
readonly SCRIPT_VERSION
readonly ODOOCLAW_REPO="https://github.com/nicolasramos/odooclaw"
# The Odoo modules live in their own repository since their extraction out of
# ODOOCLAW_REPO. One branch per Odoo version, named after it.
readonly ODOOCLAW_ADDONS_REPO="https://github.com/nicolasramos/odoo-addons"
TEMP_REPO="/tmp/odooclaw_install_$(date +%s)"
readonly TEMP_REPO
ADDONS_TEMP_REPO="/tmp/odooclaw_addons_$(date +%s)"
readonly ADDONS_TEMP_REPO
# Odoo 19.0 was added in v1.2.0 (NRA-6291): mail_bot_odooclaw 19.0.1.9.0 is
# measured as installed on a live Odoo 19 database (odoo-addons branch 19.0,
# lab DB oc19test on 192.168.1.21, re-verified 2026-12-13). The Doodba
# *template* repo (odooclaw-doodba) has no 19.0 branch yet; that is tracked
# as a separate issue and does not block installing into an existing
# Doodba stack that already runs Odoo 19.
readonly SUPPORTED_VERSIONS=("16.0" "17.0" "18.0" "19.0")

# -- Runtime state (set by parse_args) ---------------------------------------
ASSUME_YES=0
DRY_RUN=0
ODOO_VERSION_OVERRIDE=""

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
install_doodba.sh — OdooClaw installer for existing Doodba stacks

Usage:
  bash install_doodba.sh [options]
  Must run from the root of a Doodba project (directory holding
  devel.yaml / prod.yaml / docker-compose.yml).

Options:
  --help, -h              Show this help and exit (changes nothing).
  --version               Print the script version and exit.
  --version <ver>         Select the target Odoo version (same as
                          --odoo-version <ver>).
  --odoo-version <ver>    Target Odoo version: 16.0, 17.0, 18.0 or 19.0.
                          Skips auto-detection.
  --yes, -y,
  --non-interactive       Accept all defaults; never prompt. Secrets must
                          come from the environment (see below).
  --dry-run, -n           Print the installation plan and exit. Creates
                          and modifies nothing.

Environment variables (used with --yes):
  ODOO_DB                 Odoo database name            (default: prod)
  ODOO_USERNAME            Odoo admin user              (default: admin)
  ODOO_PASSWORD            Odoo admin password          (required)
  ODOOCLAW_LLM_PROVIDER    openai, anthropic, openrouter, groq, ollama,
                           gemini                       (default: openai)
  ODOOCLAW_LLM_MODEL       Model name                   (provider default)
  ODOOCLAW_LLM_API_BASE    API base URL                 (provider default)
  ODOOCLAW_LLM_API_KEY     LLM API key; falls back to
  OPENAI_API_KEY           OPENAI_API_KEY               (required)
  ODOOCLAW_BROWSER_COPILOT Set to 1 to also install the
                           Browser Copilot service      (default: 0)
  ODOOCLAW_BROWSER_COPILOT_DOMAINS
                           Allowed domains for the Browser Copilot

Examples:
  bash install_doodba.sh --dry-run --odoo-version 18.0
  ODOO_PASSWORD=secret OPENAI_API_KEY=sk-... \
    bash install_doodba.sh --yes --odoo-version 18.0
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
        # Bare --version prints the script version; --version <ver> selects
        # the target Odoo version (notation used by the NRA-6291 test plan).
        if [ $# -ge 2 ] && [ "${2#-}" = "$2" ]; then
          ODOO_VERSION_OVERRIDE="$2"
          shift 2
        else
          printf 'install_doodba.sh %s\n' "$SCRIPT_VERSION"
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
      --yes|-y|--non-interactive)
        ASSUME_YES=1
        shift
        ;;
      --dry-run|-n)
        DRY_RUN=1
        shift
        ;;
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

prompt_yesno() {
  local label="$1" default="${2:-Y}" answer=""
  if [ "$ASSUME_YES" -eq 1 ]; then
    case "$default" in
      [Yy]*) return 0 ;;
      *) return 1 ;;
    esac
  fi
  local options=""
  [ "$default" = "Y" ] && options="[Y/n]" || options="[y/N]"
  printf '  %b%s%b %s: ' "$BOLD" "$label" "$RESET" "$options" >&2
  read -r answer || true
  answer="${answer:-$default}"
  [[ "$answer" =~ ^[Yy] ]]
}

# -- LLM provider defaults -----------------------------------------------------
# Sets DEFAULT_MODEL / DEFAULT_BASE for the given provider.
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

# -- Compose include helpers --------------------------------------------------
ensure_compose_include_entry() {
  local compose_target="$1"

  [ -f "$compose_target" ] || return 0

  if grep -Eq '^[[:space:]]*-[[:space:]]*odooclaw\.yaml([[:space:]]|$)' "$compose_target" ||
     grep -Eq '^[[:space:]]*include:[[:space:]]*\[[^]]*odooclaw\.yaml[^]]*\]' "$compose_target"; then
    ok "${compose_target} already includes odooclaw.yaml"
    return 0
  fi

  local backup_file
  backup_file="${compose_target}.bak.$(date +%s)"
  cp "$compose_target" "$backup_file"

  local tmp_file
  tmp_file="$(mktemp)"

  if grep -Eq '^[[:space:]]*include:[[:space:]]*$' "$compose_target"; then
    awk '
      BEGIN { inserted=0 }
      {
        print
        if ($0 ~ /^[[:space:]]*include:[[:space:]]*$/ && inserted == 0) {
          print "  - odooclaw.yaml"
          inserted=1
        }
      }
    ' "$compose_target" > "$tmp_file"
  else
    {
      printf 'include:\n'
      printf '  - odooclaw.yaml\n\n'
      cat "$compose_target"
    } > "$tmp_file"
  fi

  # See patch_addons_path in install_native.sh: writing in place keeps the
  # compose file's mode and owner instead of adopting mktemp's 0600.
  cat "$tmp_file" > "$compose_target"
  rm -f "$tmp_file"
  ok "Updated ${compose_target} with include: odooclaw.yaml (backup: ${backup_file})"
}

integrate_odooclaw_include() {
  local found_compose=0
  local compose_target

  for compose_target in devel.yaml prod.yaml; do
    if [ -f "$compose_target" ]; then
      found_compose=1
      ensure_compose_include_entry "$compose_target"
    fi
  done

  if [ "$found_compose" -eq 0 ]; then
    warn "No devel.yaml or prod.yaml found to auto-insert include."
    warn "You can still use: docker compose -f <stack>.yaml -f odooclaw.yaml up -d"
  fi
}

# ============================================================================
# PHASE 1: Prerequisites
# ============================================================================
phase_prerequisites() {
  separator "Phase 1/7: Checking prerequisites"

  # Location check first: running in the wrong directory is a cheap,
  # readable failure, and it must fire before any tool probing so that
  # non-interactive runs outside a Doodba project fail with a clear message
  # (NRA-6291 AC12).
  if [ ! -f "docker-compose.yml" ] && [ ! -f "devel.yaml" ] && [ ! -f "prod.yaml" ]; then
    warn "No docker-compose.yml, devel.yaml or prod.yaml found in $(pwd)."
    warn "Make sure you are in the root of a Doodba project."
    if [ "$ASSUME_YES" -eq 1 ]; then
      fail "Not inside a Doodba project. Run from the root of your Doodba stack (the directory holding devel.yaml / prod.yaml)."
    fi
    if ! prompt_yesno "Continue anyway?" "N"; then
      fail "Aborted by user."
    fi
  fi

  # Tool checks. In --dry-run mode a missing tool downgrades to a warning:
  # the plan is informational and must work on machines without Docker.
  local cmd
  for cmd in docker git openssl; do
    if command -v "$cmd" >/dev/null 2>&1; then
      ok "$cmd found ($(command -v "$cmd"))"
    elif [ "$DRY_RUN" -eq 1 ]; then
      warn "$cmd not found in PATH (dry-run continues)"
    else
      fail "$cmd is required but not found in PATH"
    fi
  done

  if docker compose version >/dev/null 2>&1; then
    ok "docker compose (plugin) found"
  elif command -v docker-compose >/dev/null 2>&1; then
    ok "docker-compose (standalone) found"
  elif [ "$DRY_RUN" -eq 1 ]; then
    warn "docker compose not found (dry-run continues)"
  else
    fail "docker compose (v2 plugin or standalone) is required"
  fi
}

# ============================================================================
# PHASE 2: Detect Odoo version
# ============================================================================
phase_detect_version() {
  separator "Phase 2/7: Detecting Odoo version"

  if [ -n "$ODOO_VERSION_OVERRIDE" ]; then
    ODOO_VERSION="$ODOO_VERSION_OVERRIDE"
    log "Odoo version given on the command line: ${ODOO_VERSION}"
    ok "Odoo version: ${ODOO_VERSION}"
    return 0
  fi

  local detected="" ver
  for ver in "${SUPPORTED_VERSIONS[@]}"; do
    if [ -d "odoo/custom/src/${ver}" ]; then
      detected="$ver"
      log "Found Odoo source directory: odoo/custom/src/${ver}"
    fi
  done

  if [ -n "$detected" ]; then
    # If multiple versions, pick deterministically.
    local count
    count=$(find odoo/custom/src -maxdepth 1 -mindepth 1 -type d -regex '.*/[0-9]+\.[0-9]+' | wc -l | tr -d ' ')
    if [ "$count" -gt 1 ]; then
      warn "Multiple Odoo versions detected."
      if [ "$ASSUME_YES" -eq 1 ]; then
        # SUPPORTED_VERSIONS is ordered ascending; $detected holds the last
        # (highest) supported version found, so non-interactive runs pick the
        # highest instead of prompting.
        ODOO_VERSION="$detected"
        log "Non-interactive mode: selecting the highest supported version: ${ODOO_VERSION}"
      else
        ODOO_VERSION=$(prompt_default "Which Odoo version to install the module for?" "$detected")
      fi
    else
      ODOO_VERSION="$detected"
    fi
  else
    warn "Could not auto-detect Odoo version from directory structure."
    log "Supported versions: ${SUPPORTED_VERSIONS[*]}"
    if [ "$ASSUME_YES" -eq 1 ]; then
      fail "Could not detect the Odoo version (no odoo/custom/src/<version> directory found). Re-run with --odoo-version and one of: ${SUPPORTED_VERSIONS[*]}"
    fi
    ODOO_VERSION=$(prompt_default "Enter Odoo version" "18.0")
  fi

  validate_version "$ODOO_VERSION"

  ok "Odoo version: ${ODOO_VERSION}"
}

# ============================================================================
# DRY-RUN plan (replaces phases 3-7 when --dry-run is given)
# ============================================================================
phase_dry_run_plan() {
  separator "Dry run — installation plan (nothing will be modified)"

  printf '  %bSource:%b     %s (main)\n' "$BOLD" "$RESET" "$ODOOCLAW_REPO"
  printf '  %bAddons:%b     %s branch %s\n' "$BOLD" "$RESET" "$ODOOCLAW_ADDONS_REPO" "$ODOO_VERSION"
  echo ""
  printf '  %bFiles that would be created or modified:%b\n' "$BOLD" "$RESET"
  echo "    odoo/custom/src/private/mail_bot_odooclaw/   - Odoo module (replaced)"
  echo "    odoo/custom/src/private/odooclaw_mcp/        - module dependency (replaced)"
  echo "    odooclaw/                                   - gateway source (build context)"
  echo "    odooclaw/config/config.json                 - created only if absent"
  echo "    odooclaw.yaml                               - compose services (odooclaw, redis)"
  echo "    .docker/odoo.env                            - backed up, OdooClaw block appended"
  echo "    devel.yaml / prod.yaml                      - 'include: odooclaw.yaml' added (backed up)"
  echo ""
  printf '  %bConfiguration (secrets masked):%b\n' "$BOLD" "$RESET"
  echo "    Odoo DB:        ${ODOO_DB:-prod}"
  echo "    Odoo user:      ${ODOO_USERNAME:-admin}"
  echo "    Odoo password:  \$ODOO_PASSWORD (set)"
  local provider="${ODOOCLAW_LLM_PROVIDER:-openai}"
  llm_provider_defaults "$provider"
  echo "    LLM provider:   $provider"
  echo "    LLM model:      ${ODOOCLAW_LLM_MODEL:-$DEFAULT_MODEL}"
  echo "    LLM API base:   ${ODOOCLAW_LLM_API_BASE:-$DEFAULT_BASE}"
  echo "    LLM API key:    \$ODOOCLAW_LLM_API_KEY / \$OPENAI_API_KEY (set)"
  case "${ODOOCLAW_BROWSER_COPILOT:-0}" in
    1|true|yes) echo "    Browser Copilot: enabled" ;;
    *)          echo "    Browser Copilot: disabled (set ODOOCLAW_BROWSER_COPILOT=1 to enable)" ;;
  esac
  echo ""
  printf '  %bNo files were created or modified.%b\n' "$GREEN" "$RESET"
}

# ============================================================================
# PHASE 3: Clone and copy files
# ============================================================================
phase_clone_and_copy() {
  separator "Phase 3/7: Downloading OdooClaw files"

  PRIVATE_ADDONS="odoo/custom/src/private"
  ODOOCLAW_DIR="odooclaw"

  # Clone (shallow)
  if [ ! -d "$TEMP_REPO/.git" ]; then
    log "Cloning OdooClaw repository (shallow)..."
    git clone --depth 1 "$ODOOCLAW_REPO" "$TEMP_REPO" >/dev/null 2>&1 || \
      fail "Failed to clone ${ODOOCLAW_REPO}"
    ok "Repository cloned."
  fi

  # Clone the Odoo modules repository at the branch matching the Odoo version.
  if [ ! -d "$ADDONS_TEMP_REPO/.git" ]; then
    log "Cloning OdooClaw addons repository (branch ${ODOO_VERSION})..."
    git clone --depth 1 --branch "$ODOO_VERSION" "$ODOOCLAW_ADDONS_REPO" \
      "$ADDONS_TEMP_REPO" >/dev/null 2>&1 || \
      fail "Failed to clone ${ODOOCLAW_ADDONS_REPO} branch ${ODOO_VERSION}. Check that the branch exists."
    ok "Addons repository cloned."
  fi

  # Verify the module exists for the selected version.
  # The modules were extracted out of ODOOCLAW_REPO into ODOOCLAW_ADDONS_REPO
  # (see its commit "remove Odoo modules extracted to odoo-addons repo"), which
  # keeps one branch per Odoo version. Reading them from the old in-tree path
  # made this phase fail for every supported version.
  local module_src="$ADDONS_TEMP_REPO/mail_bot_odooclaw"
  if [ ! -d "$module_src" ]; then
    fail "Module mail_bot_odooclaw not found in ${ODOOCLAW_ADDONS_REPO} branch ${ODOO_VERSION}."
  fi

  # Create directories
  log "Creating directories..."
  mkdir -p "$PRIVATE_ADDONS"
  mkdir -p "$ODOOCLAW_DIR"
  mkdir -p "$ODOOCLAW_DIR/config"

  # Copy Odoo module (idempotent: replace any previous copy)
  local module_dest="$PRIVATE_ADDONS/mail_bot_odooclaw"
  if [ -d "$module_dest" ]; then
    warn "Module already exists at ${module_dest}. Updating..."
    rm -rf "$module_dest"
  fi
  cp -R "$module_src" "$module_dest"
  ok "Odoo module copied to ${module_dest}"

  # mail_bot_odooclaw depends on odooclaw_mcp (same addons repo, every
  # supported branch). Without it Odoo refuses to install the module, so copy
  # it too. (NRA-6291: the installer previously copied only mail_bot_odooclaw.)
  local mcp_src="$ADDONS_TEMP_REPO/odooclaw_mcp"
  if [ -d "$mcp_src" ]; then
    local mcp_dest="$PRIVATE_ADDONS/odooclaw_mcp"
    if [ -d "$mcp_dest" ]; then
      rm -rf "$mcp_dest"
    fi
    cp -R "$mcp_src" "$mcp_dest"
    ok "Module dependency odooclaw_mcp copied to ${mcp_dest}"
  else
    warn "odooclaw_mcp not found in ${ODOOCLAW_ADDONS_REPO} branch ${ODOO_VERSION}."
    warn "mail_bot_odooclaw declares it as a dependency and will not install without it."
  fi

  # Copy gateway source (idempotent - only if not already present)
  if [ -f "$ODOOCLAW_DIR/go.mod" ]; then
    warn "Gateway source already exists at ${ODOOCLAW_DIR}/. Updating..."
    rsync -a --exclude='config/config.json' "$TEMP_REPO/odooclaw/" "$ODOOCLAW_DIR/" 2>/dev/null || {
      # Fallback if rsync not available
      cp -Rn "$TEMP_REPO/odooclaw/." "$ODOOCLAW_DIR" 2>/dev/null || true
    }
  else
    cp -R "$TEMP_REPO/odooclaw/." "$ODOOCLAW_DIR"
  fi
  ok "Gateway source copied to ${ODOOCLAW_DIR}/"

  # Copy example files for reference
  mkdir -p "$ODOOCLAW_DIR/examples"
  cp -R "$TEMP_REPO/examples/doodba/." "$ODOOCLAW_DIR/examples/" 2>/dev/null || true
  ok "Example files copied to ${ODOOCLAW_DIR}/examples/"
}

# ============================================================================
# PHASE 4: Interactive configuration
# ============================================================================
configure_non_interactive() {
  local missing_secrets=""

  CFG_ODOO_DB="${ODOO_DB:-prod}"
  CFG_ODOO_USER="${ODOO_USERNAME:-admin}"
  CFG_ODOO_PASS="${ODOO_PASSWORD:-}"
  if [ -z "$CFG_ODOO_PASS" ]; then
    missing_secrets="${missing_secrets} ODOO_PASSWORD"
  fi

  CFG_LLM_PROVIDER="${ODOOCLAW_LLM_PROVIDER:-openai}"
  llm_provider_defaults "$CFG_LLM_PROVIDER"
  CFG_LLM_MODEL="${ODOOCLAW_LLM_MODEL:-$DEFAULT_MODEL}"
  CFG_LLM_API_BASE="${ODOOCLAW_LLM_API_BASE:-$DEFAULT_BASE}"
  CFG_LLM_API_KEY="${ODOOCLAW_LLM_API_KEY:-${OPENAI_API_KEY:-}}"
  if [ -z "$CFG_LLM_API_KEY" ]; then
    missing_secrets="${missing_secrets} OPENAI_API_KEY (or ODOOCLAW_LLM_API_KEY)"
  fi

  case "${ODOOCLAW_BROWSER_COPILOT:-0}" in
    1|true|yes) INSTALL_BROWSER_COPILOT=1 ;;
    *)          INSTALL_BROWSER_COPILOT=0 ;;
  esac
  if [ "$INSTALL_BROWSER_COPILOT" -eq 1 ]; then
    CFG_BC_DOMAINS="${ODOOCLAW_BROWSER_COPILOT_DOMAINS:-${CFG_ODOO_DB}.com,localhost,127.0.0.1}"
  fi

  if [ -n "$missing_secrets" ]; then
    fail "Non-interactive mode (--yes) requires these environment variables:${missing_secrets}"
  fi

  log "Generating secure tokens..."
  BC_TOKEN=$(openssl rand -hex 16)

  log "Non-interactive configuration (secrets masked):"
  log "  Odoo DB=${CFG_ODOO_DB} user=${CFG_ODOO_USER} password=********"
  log "  LLM provider=${CFG_LLM_PROVIDER} model=${CFG_LLM_MODEL} api_base=${CFG_LLM_API_BASE} key=********"
  if [ "$INSTALL_BROWSER_COPILOT" -eq 1 ]; then
    log "  Browser Copilot enabled (domains: ${CFG_BC_DOMAINS})"
  else
    log "  Browser Copilot disabled"
  fi
}

phase_configure() {
  separator "Phase 4/7: Configuration"

  if [ "$ASSUME_YES" -eq 1 ]; then
    configure_non_interactive
    return 0
  fi

  # --- Odoo connection ---
  log "Odoo connection settings:"
  CFG_ODOO_DB=$(prompt_default "  Database name" "prod")
  CFG_ODOO_USER=$(prompt_default "  Admin username" "admin")
  log "  Admin password (input hidden):"
  CFG_ODOO_PASS=$(prompt_password "  Password")

  # --- LLM Provider ---
  log ""
  log "LLM provider settings:"
  log "  Supported: openai, anthropic, openrouter, groq, ollama, gemini"
  CFG_LLM_PROVIDER=$(prompt_default "  Provider" "openai")

  llm_provider_defaults "$CFG_LLM_PROVIDER"
  CFG_LLM_MODEL=$(prompt_default "  Model" "$DEFAULT_MODEL")
  CFG_LLM_API_BASE=$(prompt_default "  API base URL" "$DEFAULT_BASE")
  log "  API key (input hidden):"
  CFG_LLM_API_KEY=$(prompt_password "  API key")

  # --- Browser Copilot ---
  log ""
  log "Browser Copilot settings:"
  if prompt_yesno "Install Browser Copilot?" "Y"; then
    INSTALL_BROWSER_COPILOT=1
    local default_domains="${CFG_ODOO_DB}.com,localhost,127.0.0.1"
    CFG_BC_DOMAINS=$(prompt_default "  Allowed domains (comma-separated)" "$default_domains")
  else
    INSTALL_BROWSER_COPILOT=0
  fi

  # --- Generate tokens ---
  log ""
  log "Generating secure tokens..."
  BC_TOKEN=$(openssl rand -hex 16)
  ok "Browser Copilot token generated."
}

# ============================================================================
# PHASE 5: Generate config files
# ============================================================================
phase_generate_configs() {
  separator "Phase 5/7: Generating configuration files"

  local env_file=".docker/odoo.env"
  local config_file="odooclaw/config/config.json"

  # --- .docker/odoo.env ---
  # Backup existing
  if [ -f "$env_file" ]; then
    cp "$env_file" "${env_file}.bak.$(date +%s)"
    log "Existing ${env_file} backed up."

    # NRA-6291 r7 (N2): capture the existing reply token BEFORE the block
    # removal below, so a re-run reuses it instead of rotating it away from
    # the Odoo-side parameter (this route has no XML-RPC auto-config that
    # could re-mirror a new value).
    if grep -q "^ODOOCLAW_REPLY_TOKEN=" "$env_file"; then
      CFG_REPLY_TOKEN_PREV="$(sed -nE 's/^ODOOCLAW_REPLY_TOKEN=(.*)$/\1/p' "$env_file" | head -1)"
      log "Reusing existing ODOOCLAW_REPLY_TOKEN (not rotating on re-run)."
    fi

    # Remove old OdooClaw block if present (idempotent)
    if grep -q "# OdooClaw Settings" "$env_file"; then
      log "Removing old OdooClaw settings block from ${env_file}..."
      sed -i.bak '/# OdooClaw Settings/,/# End OdooClaw Settings/d' "$env_file" && rm -f "${env_file}.bak"
    fi
  else
    mkdir -p "$(dirname "$env_file")"
    touch "$env_file"
  fi

  # NRA-6291 r6 (UX blocker): per-install reply token for the module's
  # default-deny webhook controller. Written to the gateway env below; the
  # Odoo-side parameter odooclaw.reply_token is mirrored by the printed
  # post-install step (the Doodba Odoo has no stable host-side URL from the
  # installer, so there is no XML-RPC auto-config on this route).
  # NRA-6291 r7 (N2): reuse the token captured above when present.
  if [ -n "${CFG_REPLY_TOKEN_PREV:-}" ]; then
    CFG_REPLY_TOKEN="$CFG_REPLY_TOKEN_PREV"
  elif command -v openssl >/dev/null 2>&1; then
    CFG_REPLY_TOKEN="$(openssl rand -hex 32)"
  else
    CFG_REPLY_TOKEN="$(python3 -c 'import secrets; print(secrets.token_hex(32))')"
  fi

  {
    echo ""
    echo "# OdooClaw Settings"
    echo "ODOO_DB=${CFG_ODOO_DB}"
    echo "ODOO_USERNAME=${CFG_ODOO_USER}"
    echo "ODOO_PASSWORD=${CFG_ODOO_PASS}"
    echo ""
    echo "# LLM Provider"
    echo "OPENAI_API_KEY=${CFG_LLM_API_KEY}"
    echo "OPENAI_API_BASE=${CFG_LLM_API_BASE}"
    echo ""
    echo "# STT (OpenAI-compatible)"
    echo "STT_PROVIDER=auto"
    echo "STT_API_BASE=\${OPENAI_API_BASE}"
    echo "STT_API_KEY="
    echo "STT_OPENAI_MODEL=whisper-1"
    echo ""
    echo "# OdooClaw Gateway"
    echo "ODOOCLAW_AGENTS_DEFAULTS_PROVIDER=${CFG_LLM_PROVIDER}"
    echo "ODOOCLAW_AGENTS_DEFAULTS_MODEL=${CFG_LLM_MODEL}"
    echo "ODOOCLAW_PROVIDERS_OPENAI_API_KEY=\${OPENAI_API_KEY}"
    echo "ODOOCLAW_PROVIDERS_OPENAI_API_BASE=\${OPENAI_API_BASE}"
    if [ "$CFG_LLM_PROVIDER" = "anthropic" ]; then
      echo "# NRA-6291 verify D2: wire the anthropic provider slots — without them the"
      echo "# gateway model-list conversion produces no anthropic entry and startup dies."
      echo "ODOOCLAW_PROVIDERS_ANTHROPIC_API_KEY=\${OPENAI_API_KEY}"
      echo "ODOOCLAW_PROVIDERS_ANTHROPIC_API_BASE=\${OPENAI_API_BASE}"
    fi
    echo "ODOOCLAW_CHANNELS_ODOO_ENABLED=true"
    echo "ODOOCLAW_CHANNELS_ODOO_WEBHOOK_HOST=0.0.0.0"
    echo "ODOOCLAW_CHANNELS_ODOO_WEBHOOK_PORT=18790"
    echo "ODOOCLAW_CHANNELS_ODOO_WEBHOOK_PATH=/webhook/odoo"
    echo "# NRA-6291 verify D1/D4: the gateway shared HTTP server binds 127.0.0.1:18790"
    echo "# by default; without these keys the published compose port answers"
    echo "# connection refused (same defect as the native installer, fixed there)."
    echo "ODOOCLAW_GATEWAY_HOST=0.0.0.0"
    echo "ODOOCLAW_GATEWAY_PORT=18790"
    echo "# NRA-6291 r6: reply token for the module's default-deny webhook controller."
    echo "# Set the SAME value as the Odoo system parameter odooclaw.reply_token (printed step 3)."
    echo "ODOOCLAW_REPLY_TOKEN=${CFG_REPLY_TOKEN}"
    echo "ODOOCLAW_CHANNELS_ODOO_ALLOW_FROM="
    echo "ODOOCLAW_CHANNELS_ODOO_ALLOW_GROUP_MENTIONS=false"
    echo "ODOOCLAW_CHANNELS_ODOO_REASONING_CHANNEL_ID="
    echo "ODOOCLAW_REDIS_URL=redis://redis:6379/0"
    echo "ODOOCLAW_JOB_STORE=odoo"
    echo "ODOOCLAW_WORKSPACE_PATH=/home/odooclaw/.odooclaw/workspace"
    if [ "$INSTALL_BROWSER_COPILOT" -eq 1 ]; then
      echo ""
      echo "# Browser Copilot"
      echo "BROWSER_COPILOT_TOKEN=${BC_TOKEN}"
      echo "BROWSER_COPILOT_ALLOWED_DOMAINS=${CFG_BC_DOMAINS}"
      echo "BROWSER_COPILOT_READ_ONLY=true"
    fi
    echo "# End OdooClaw Settings"
  } >> "$env_file"

  # NRA-6291 r8 (BLOQ r7): the file holds secrets (ODOO_PASSWORD,
  # OPENAI_API_KEY, reply token) and the install guide documents it as
  # chmod 600 — without this line the umask (022) leaves it 644 (measured).
  # The native installer does the same on its env file.
  chmod 600 "$env_file"

  ok "Environment written to ${env_file}"

  # --- config.json ---
  if [ -f "$config_file" ] && [ -s "$config_file" ]; then
    warn "Existing config.json found at ${config_file}. Keeping it."
    warn "Review it manually to ensure provider/channel settings are correct."
  else
    cat > "$config_file" <<CONFIGJSON
{
  "agents": {
    "defaults": {
      "provider": "${CFG_LLM_PROVIDER}",
      "model": "${CFG_LLM_MODEL}"
    }
  },
  "channels": {
    "odoo": {
      "enabled": true,
      "webhook_host": "0.0.0.0",
      "webhook_port": 18790,
      "webhook_path": "/webhook/odoo",
      "allow_group_mentions": false
    }
  },
  "providers": {
    "openai": {
      "api_base": "${CFG_LLM_API_BASE}",
      "api_key": "\${OPENAI_API_KEY}"
    }
  },
  "tools": {
    "mcp": {
      "enabled": true,
      "servers": {
        "odoo-mcp": {
          "enabled": true,
          "command": "python3",
          "args": ["-m", "odoo_mcp.server"],
          "env": {
            "PYTHONUNBUFFERED": "1"
          }
        },
        "whisper-stt": {
          "enabled": true,
          "command": "whisper-stt-mcp.py",
          "args": [],
          "env": {
            "PYTHONUNBUFFERED": "1",
            "OPENAI_API_KEY": "\${OPENAI_API_KEY}",
            "STT_PROVIDER": "\${STT_PROVIDER}",
            "STT_API_BASE": "\${STT_API_BASE}",
            "STT_API_KEY": "\${STT_API_KEY}",
            "STT_OPENAI_MODEL": "\${STT_OPENAI_MODEL}"
          }
        },
        "edge-tts": {
          "enabled": true,
          "command": "edge-tts-mcp.py",
          "args": [],
          "env": {
            "PYTHONUNBUFFERED": "1"
          }
        },
        "ocr-invoice": {
          "enabled": true,
          "command": "ocr-invoice-mcp.py",
          "args": [],
          "env": {
            "PYTHONUNBUFFERED": "1",
            "VISION_API_BASE": "\${OPENAI_API_BASE}",
            "VISION_MODEL": "gpt-4o-mini",
            "OPENAI_API_KEY": "\${OPENAI_API_KEY}",
            "OCR_TIMEOUT_SECONDS": "240",
            "OCR_MAX_PAGES": "4",
            "OCR_IMAGE_DPI": "170"
          }
        },
        "rlm-utils": {
          "enabled": true,
          "command": "rlm-utils-mcp.py",
          "args": [],
          "env": {
            "PYTHONUNBUFFERED": "1",
            "WORKSPACE_PATH": "\${ODOOCLAW_WORKSPACE_PATH}"
          }
        }
      }
    }
  }
}
CONFIGJSON
    ok "Config written to ${config_file}"
  fi
}

# ============================================================================
# PHASE 6: Docker Compose setup
# ============================================================================
phase_docker_compose() {
  separator "Phase 6/7: Docker Compose setup"

  local compose_file="odooclaw.yaml"
  local has_yaml_include=0
  local f

  # Check if any existing compose file uses include: directive
  for f in devel.yaml prod.yaml docker-compose.yml; do
    if [ -f "$f" ] && grep -q "^include:" "$f" 2>/dev/null; then
      has_yaml_include=1
      break
    fi
  done

  # Generate the odooclaw.yaml compose file
  log "Generating ${compose_file}..."

  cat > "$compose_file" <<'COMPOSE_HEADER'
# OdooClaw services for Doodba stack
# Include this file in your docker-compose:
#   Option A (include directive): add "include: [odooclaw.yaml]" at the top of devel.yaml/prod.yaml
#   Option B (CLI flag): docker compose -f prod.yaml -f odooclaw.yaml up -d
COMPOSE_HEADER

  # odooclaw service
  cat >> "$compose_file" <<'ODOOCLAW_SVC'
services:
  odooclaw:
    build:
      context: ./odooclaw
      dockerfile: docker/Dockerfile
    restart: unless-stopped
    env_file:
      - .docker/odoo.env
    environment:
      - ODOO_URL=http://odoo:8069
      - ODOO_DB=${ODOO_DB:-prod}
      - ODOO_USERNAME=${ODOO_USERNAME:-admin}
      - ODOO_PASSWORD=${ODOO_PASSWORD}
      - ODOOCLAW_AGENTS_DEFAULTS_PROVIDER=${ODOOCLAW_AGENTS_DEFAULTS_PROVIDER:-openai}
      - ODOOCLAW_AGENTS_DEFAULTS_MODEL=${ODOOCLAW_AGENTS_DEFAULTS_MODEL:-gpt-4o-mini}
      - ODOOCLAW_PROVIDERS_OPENAI_API_KEY=${OPENAI_API_KEY}
      - ODOOCLAW_PROVIDERS_OPENAI_API_BASE=${OPENAI_API_BASE:-https://api.openai.com/v1}
      - ODOOCLAW_CHANNELS_ODOO_ENABLED=true
      - ODOOCLAW_CHANNELS_ODOO_WEBHOOK_HOST=0.0.0.0
      - ODOOCLAW_CHANNELS_ODOO_WEBHOOK_PORT=18790
      - ODOOCLAW_CHANNELS_ODOO_WEBHOOK_PATH=/webhook/odoo
      # NRA-6291 verify D1/D4: gateway bind — compose `environment:` wins over
      # env_file, so both carry the keys (mirrors .docker/odoo.env above).
      - ODOOCLAW_GATEWAY_HOST=0.0.0.0
      - ODOOCLAW_GATEWAY_PORT=18790
      - ODOOCLAW_CHANNELS_ODOO_ALLOW_FROM=${ODOOCLAW_CHANNELS_ODOO_ALLOW_FROM:-}
      - ODOOCLAW_CHANNELS_ODOO_ALLOW_GROUP_MENTIONS=${ODOOCLAW_CHANNELS_ODOO_ALLOW_GROUP_MENTIONS:-false}
      - ODOOCLAW_CHANNELS_ODOO_REASONING_CHANNEL_ID=${ODOOCLAW_CHANNELS_ODOO_REASONING_CHANNEL_ID:-}
      - ODOOCLAW_REDIS_URL=redis://redis:6379/0
      - ODOOCLAW_JOB_STORE=odoo
    ports:
      # NRA-6291 r6 (Seguridad R1): restrict the host-side publish to
      # loopback — the gateway only needs to be reachable from the odoo
      # container (same Docker network). The unrestricted line was
      # pre-existing but dead while the gateway bound 127.0.0.1 inside the
      # container; the D1 bind fix activated it.
      - "127.0.0.1:18790:18790"
    volumes:
      - odooclaw_data:/home/odooclaw/.odooclaw
      - ./odooclaw/config/config.json:/home/odooclaw/.odooclaw/config.json:ro
    depends_on:
      - odoo
      - redis
    networks:
      - default
ODOOCLAW_SVC

  # browser-copilot service (optional)
  if [ "$INSTALL_BROWSER_COPILOT" -eq 1 ]; then
    cat >> "$compose_file" <<'BC_SVC'

  browser-copilot:
    image: python:3.11-slim
    container_name: browser-copilot
    working_dir: /workspace
    restart: unless-stopped
    env_file:
      - .docker/odoo.env
    environment:
      - BROWSER_COPILOT_ALLOWED_DOMAINS=${BROWSER_COPILOT_ALLOWED_DOMAINS}
      - BROWSER_COPILOT_TOKEN=${BROWSER_COPILOT_TOKEN}
      - BROWSER_COPILOT_READ_ONLY=${BROWSER_COPILOT_READ_ONLY:-true}
    ports:
      - "127.0.0.1:8765:8765"
    volumes:
      - ./odooclaw:/workspace/odooclaw:ro
    command: >
      sh -lc "
      pip install --no-cache-dir -r /workspace/odooclaw/odooclaw/browser_copilot/requirements.txt &&
      uvicorn browser_copilot.app:app --host 0.0.0.0 --port 8765 --app-dir /workspace/odooclaw/odooclaw
      "
    depends_on:
      - odooclaw
    networks:
      - default
BC_SVC
  fi

  # redis service
  cat >> "$compose_file" <<'REDIS_SVC'

  redis:
    image: redis:7-alpine
    command: redis-server --appendonly yes
    restart: unless-stopped
    networks:
      - default
REDIS_SVC

  # volumes
  cat >> "$compose_file" <<'VOLUMES'

volumes:
  odooclaw_data:
VOLUMES

  ok "${compose_file} generated."

  # Auto-integrate include in common Doodba compose files
  integrate_odooclaw_include

  # --- Instructions for integration ---
  log "To integrate with your existing Doodba stack:"
  echo ""
  if [ "$has_yaml_include" -eq 1 ]; then
    printf '  %bOption A (recommended):%b The include directive is already in use.\n' "$GREEN" "$RESET"
    printf '  Add this line at the top of your compose file:\n'
    printf '    %binclude:\n      - odooclaw.yaml%b\n\n' "$BOLD" "$RESET"
  else
    printf '  %bOption A:%b Add at the top of your prod.yaml or devel.yaml:\n' "$GREEN" "$RESET"
    printf '    %binclude:\n      - odooclaw.yaml%b\n\n' "$BOLD" "$RESET"
  fi
  printf '  %bOption B:%b Use the -f flag when starting:\n' "$GREEN" "$RESET"
  printf '    %bdocker compose -f prod.yaml -f odooclaw.yaml up -d%b\n\n' "$BOLD" "$RESET"
}

# ============================================================================
# PHASE 7: Post-install instructions
# ============================================================================
phase_post_install() {
  separator "Phase 7/7: Post-install steps"

  echo ""
  printf '%b%bInstallation complete!%b\n\n' "$BOLD" "$GREEN" "$RESET"
  printf '%bFollow these steps to finish setup:%b\n\n' "$BOLD" "$RESET"

  printf '  %b1. Build and start the services:%b\n' "$BOLD" "$RESET"
  printf '     docker compose -f prod.yaml -f odooclaw.yaml build\n'
  printf '     docker compose -f prod.yaml -f odooclaw.yaml up -d\n\n'

  printf '  %b2. In Odoo, install the module:%b\n' "$BOLD" "$RESET"
  printf "     Go to Apps -> search 'OdooClaw' -> Install\n\n"

  printf '  %b3. Configure the webhook and reply token in Odoo:%b\n' "$BOLD" "$RESET"
  printf '     Go to Settings -> Technical -> Parameters -> System Parameters\n'
  printf '     Create: %bodooclaw.webhook_url%b = %bhttp://odooclaw:18790/webhook/odoo%b\n' "$BOLD" "$RESET" "$BOLD" "$RESET"
  printf '     Also create: %bodooclaw.reply_token%b = the value of the\n' "$BOLD" "$RESET"
  printf '     ODOOCLAW_REPLY_TOKEN line in .docker/odoo.env (generated by the installer).\n'
  printf '     The gateway sends it as X-OdooClaw-Token; without a matching token\n'
  printf '     the module rejects webhook calls with 401 "no security configuration".\n'
  printf '     Restart the odoo service afterwards so workers pick the value up.\n\n'

  printf '  %b4. Test in Odoo Discuss:%b\n' "$BOLD" "$RESET"
  printf '     Open a conversation and type %b@OdooClaw hello%b\n\n' "$BOLD" "$RESET"

  if [ "$INSTALL_BROWSER_COPILOT" -eq 1 ]; then
    printf '  %b5. Browser Extension (optional):%b\n' "$BOLD" "$RESET"
    printf '     Load the extension from: %bodooclaw/browser_extension/%b\n' "$BOLD" "$RESET"
    printf '     Open extension settings and set:\n'
    printf '       URL:   http://127.0.0.1:8765\n'
    printf '       Token: %b%s%b\n\n' "$BOLD" "$BC_TOKEN" "$RESET"
    printf '     If the Browser Copilot is behind a reverse proxy,\n'
    printf '     use your public URL instead (e.g. https://your-vps.com:8765).\n\n'
  fi

  printf '  %bFiles created:%b\n' "$BOLD" "$RESET"
  printf '     odooclaw/                    - Gateway source (build context)\n'
  printf '     odooclaw/config/config.json   - Agent configuration\n'
  printf '     odooclaw.yaml                 - Docker Compose services\n'
  printf '     .docker/odoo.env              - Environment variables (secrets)\n'
  printf '     odoo/custom/src/private/mail_bot_odooclaw/ - Odoo module\n'
  printf '     odoo/custom/src/private/odooclaw_mcp/      - Odoo module dependency\n\n'

  printf '  %bDocumentation:%b\n' "$BOLD" "$RESET"
  printf '     https://github.com/nicolasramos/odooclaw/tree/main/odooclaw/docs\n\n'

  printf '%bWARNING: .docker/odoo.env contains secrets. Do NOT commit it to git.%b\n' "$YELLOW" "$RESET"
}

# ============================================================================
# Main
# ============================================================================
main() {
  parse_args "$@"

  printf '\n%bOdooClaw Doodba Installer v%s%b\n' "$BOLD" "$SCRIPT_VERSION" "$RESET"
  printf '%bhttps://github.com/nicolasramos/odooclaw%b\n\n' "$BOLD" "$RESET"

  phase_prerequisites
  phase_detect_version

  if [ "$DRY_RUN" -eq 1 ]; then
    phase_dry_run_plan
    return 0
  fi

  phase_clone_and_copy
  phase_configure
  phase_generate_configs
  phase_docker_compose
  phase_post_install
}

# Run main only when executed directly, so that the test harness can source
# this file and unit-test individual functions (NRA-6291 AC3).
if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  main "$@"
fi