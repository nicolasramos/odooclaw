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
SCRIPT_VERSION="1.3.2"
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

# Local TTS (NeuTTS Mini 1 on CPU). Weights are mirrored under our own
# Hugging Face repo so the installer can download them unattended; the three
# hashes below come from that repo's SHA256SUMS.
readonly TTS_MODELS_REPO="nicolasramos/odooclaw-tts-mini-1"
TTS_MODELS_BASE_URL="${TTS_MODELS_BASE_URL:-https://huggingface.co/${TTS_MODELS_REPO}/resolve/main}"
readonly TTS_MODELS_BASE_URL
readonly TTS_MODELS_SUBDIR="odooclaw/models/neutts-mini-1"
TTS_DEFAULT_VOICE="${TTS_DEFAULT_VOICE:-lucia}"
readonly TTS_DEFAULT_VOICE
readonly TTS_BACKBONE_SHA="03385d49ed39ff33cb560cb996b4d687c2bd504d9f9cc4bc1e829ee6deb7c119"
readonly TTS_DECODER_SHA="3d08dd4dc9ba827b15aa14dc6e3f84bf5fee78d72f4e70ceb204090025bdc72d"
readonly TTS_CONFIG_SHA="ec547e9ac8d964987062919bbc89c9d5145ca7190f8dd7f517041ec6805ee574"

# Local STT (TinyASR, NRA-6983). The upstream Hugging Face repo serves the
# model files gzip-compressed; libtinyasr loads them UNCOMPRESSED, so the
# installer downloads the .gz, unpacks it and verifies the sha256 of the
# unpacked file. Hashes validated on 2027-01-01 against the files served for
# pack version 10 (models.json). The sidecar binary itself is compiled inside
# the Docker image (odooclaw/docker/Dockerfile), not downloaded here.
readonly TINYASR_MODELS_BASE_URL="${TINYASR_MODELS_BASE_URL:-https://huggingface.co/TelegramMessenger/TinyASR/resolve/main/models}"
readonly TINYASR_MODELS_SUBDIR="odooclaw/models/tinyasr"
# Container-side path: ./odooclaw/models is mounted at /models (read-only).
readonly TINYASR_MODELS_CONTAINER_DIR="/models/tinyasr"
readonly TINYASR_PACK_SHA="93d31b5893148bc52012611ad0075fd84d1b51eee5b32bac8fca39fa1c8afdf3"   # en-es-it-pt.tzf (en/es/it/pt)
readonly TINYASR_VAD_SHA="f6f4407b41e05e277e7f5cfd9b9ae957b1dfe763c6076a934734c0b448e09b31"     # silero_vad.onnx
readonly TINYASR_PARA_SHA="0a1d94dd4580a67ba3a38946ff66681e2640bf02e411604410a12b6103896ac9"    # tinypar.tpar (optional)
readonly STT_DEFAULT_LANG="es"

# -- Runtime state (set by parse_args) ---------------------------------------
ASSUME_YES=0
DRY_RUN=0
ODOO_VERSION_OVERRIDE=""
INSTALL_TTS=1
TTS_READY=0
INSTALL_STT=1
STT_READY=0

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
  --no-tts                Skip the local TTS model (NeuTTS Mini 1, ~122 MB)
                          and leave the cloud edge-tts enabled instead.
  --no-stt                Skip the local STT models (TinyASR, ~35 MB); voice
                          notes keep using the whisper CLI fallback.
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
  TTS_DEFAULT_VOICE        Voice for the local TTS   (default: lucia)
  TTS_MODELS_BASE_URL      Alternative download base for the local TTS
                           model files                 (default: the
                           nicolasramos/odooclaw-tts-mini-1 HF repo)
  TINYASR_MODELS_BASE_URL  Alternative download base for the TinyASR STT
                           model files                 (default: the
                           TelegramMessenger/TinyASR HF repo)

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
      --no-tts)
        INSTALL_TTS=0
        shift
        ;;
      --no-stt)
        INSTALL_STT=0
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
  case "$provider" in
    anthropic)   DEFAULT_MODEL="claude-sonnet-4-20250514"; DEFAULT_BASE="https://api.anthropic.com" ;;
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
  if [ "$INSTALL_TTS" -eq 1 ]; then
    echo "    odooclaw/models/neutts-mini-1/              - local TTS model (NeuTTS Mini 1, ~122 MB, sha256 checked)"
  fi
  if [ "$INSTALL_STT" -eq 1 ]; then
    echo "    ${TINYASR_MODELS_SUBDIR}/                   - local STT models (TinyASR, ~35 MB, sha256 checked)"
  fi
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
  if [ "$INSTALL_TTS" -eq 1 ]; then
    echo "    Local TTS:      enabled (NeuTTS Mini 1 on CPU, voice ${TTS_DEFAULT_VOICE}; edge-tts disabled)"
  else
    echo "    Local TTS:      disabled (--no-tts; edge-tts cloud stays enabled)"
  fi
  if [ "$INSTALL_STT" -eq 1 ]; then
    echo "    Local STT:      enabled (TinyASR sidecar, language ${STT_DEFAULT_LANG:-es}; whisper CLI stays as fallback)"
  else
    echo "    Local STT:      disabled (--no-stt; voice notes keep using the whisper CLI fallback)"
  fi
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
# PHASE 3b: Local TTS model (NeuTTS Mini 1, CPU)
# ============================================================================
tts_sha256() {
  sha256sum "$1" 2>/dev/null | awk '{print $1}'
}

# ensure_tts_model_file <filename> <sha256> [subdir]
# Idempotent: a file already on disk with the right hash is kept as is.
ensure_tts_model_file() {
  local name="$1" sha="$2" dir="${3:-$TTS_MODELS_SUBDIR}"
  local dest="${dir}/${name}"

  mkdir -p "$dir"
  if [ -f "$dest" ] && [ "$(tts_sha256 "$dest")" = "$sha" ]; then
    log "TTS model already present: ${name}"
    return 0
  fi
  if ! curl -fsSL --retry 3 --connect-timeout 20 -o "${dest}.part" "${TTS_MODELS_BASE_URL}/${name}"; then
    rm -f "${dest}.part"
    warn "Could not download ${name} from ${TTS_MODELS_BASE_URL}"
    return 1
  fi
  if [ "$(tts_sha256 "${dest}.part")" != "$sha" ]; then
    rm -f "${dest}.part"
    warn "Checksum mismatch for ${name}; the file was discarded"
    return 1
  fi
  mv "${dest}.part" "$dest"
  ok "TTS model downloaded: ${name} ($(du -h "$dest" | cut -f1))"
}

phase_tts_models() {
  separator "Phase 3b/7: Local TTS model (NeuTTS Mini 1, CPU)"

  if [ "$INSTALL_TTS" -ne 1 ]; then
    log "Local TTS skipped (--no-tts); edge-tts stays enabled."
    return 0
  fi

  local failed=0
  ensure_tts_model_file "neutts-backbone-q8_0.gguf" "$TTS_BACKBONE_SHA" || failed=1
  ensure_tts_model_file "neutts-decoder-q8_0.gguf" "$TTS_DECODER_SHA" || failed=1
  ensure_tts_model_file "config.json" "$TTS_CONFIG_SHA" || failed=1

  if [ "$failed" -eq 0 ]; then
    TTS_READY=1
    ok "Local TTS ready: voice ${TTS_DEFAULT_VOICE}, models in ${TTS_MODELS_SUBDIR}"
  else
    TTS_READY=0
    warn "Local TTS model incomplete; edge-tts will stay enabled as fallback."
    warn "Re-run the installer later to retry the download."
  fi
}

# patch_config_json_tts <config.json>
# Local TTS migration for an existing config.json:
#   - local-tts absent and model ready      -> add it enabled, disable edge-tts
#   - local-tts absent and model not ready  -> leave the file untouched (a
#     later re-run retries the download)
#   - local-tts already present             -> respect the operator's choice:
#     only fill env keys that are missing, never flip an `enabled` flag. That
#     is how a site switches between local-tts and edge-tts (or replaces the
#     TTS server), and the installer must not undo it on the next run.
# Writes nothing when the file already has the wanted values.
patch_config_json_tts() {
  local cfg="$1" result

  if ! command -v python3 >/dev/null 2>&1; then
    warn "python3 not found: edit ${cfg} by hand to add the local-tts MCP server."
    return 0
  fi

  if result="$(python3 - "$cfg" "$TTS_READY" "$TTS_DEFAULT_VOICE" "${CFG_ODOO_WEBHOOK_TOKEN:-}" <<'PY'
import json
import shutil
import sys
import time

path, ready, voice = sys.argv[1], sys.argv[2], sys.argv[3]
webhook_token = sys.argv[4] if len(sys.argv) > 4 else ""
with open(path, encoding="utf-8") as fh:
    cfg = json.load(fh)

# The gateway HTTP server binds gateway.host (default 127.0.0.1). In the
# container the Odoo side has to reach the webhook, so loopback would make
# Odoo's POST /webhook/odoo fail with "connection refused".
gateway = cfg.get("gateway")
if not isinstance(gateway, dict):
    gateway = {}
    cfg["gateway"] = gateway
if str(gateway.get("host", "") or "").strip() in ("", "127.0.0.1", "localhost"):
    gateway["host"] = "0.0.0.0"
gateway.setdefault("port", 18790)
gateway_fixed = gateway.get("host") == "0.0.0.0"

# Odoo signs webhooks with odooclaw.webhook_token (environment fallback:
# ODOOCLAW_WEBHOOK_TOKEN) and the gateway checks channels.odoo.webhook_token.
odoo_channel = cfg.setdefault("channels", {}).setdefault("odoo", {})
token_filled = False
if webhook_token and not str(odoo_channel.get("webhook_token", "") or "").strip():
    odoo_channel["webhook_token"] = webhook_token
    token_filled = True

reasons = []
if gateway_fixed:
    reasons.append("gateway")
if token_filled:
    reasons.append("webhook-token")

servers = cfg.setdefault("tools", {}).setdefault("mcp", {}).setdefault("servers", {})
has_local = isinstance(servers.get("local-tts"), dict)

if not has_local and ready != "1":
    rendered = json.dumps(cfg, indent=2, ensure_ascii=False) + "\n"
    with open(path, encoding="utf-8") as fh:
        current = fh.read()
    if rendered == current:
        print("skipped")
        sys.exit(0)
    shutil.copyfile(path, f"{path}.bak.{int(time.time())}")
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(rendered)
    print("updated:" + "+".join(reasons) if reasons else "updated")
    sys.exit(0)

if has_local:
    local = servers["local-tts"]
    env = local.setdefault("env", {})
    env.setdefault("PYTHONUNBUFFERED", "1")
    env.setdefault("TTS_MODELS_DIR", "/models/neutts-mini-1")
    env.setdefault("TTS_DEFAULT_VOICE", voice)
    env.setdefault("TTS_LANGUAGE", "es")
    env.setdefault("NEUTTS_TELEMETRY", "0")
    env.setdefault("DO_NOT_TRACK", "1")
    action = "unchanged"
else:
    local = {
        "enabled": True,
        "command": "local-tts-mcp.py",
        "args": [],
        "env": {
            "PYTHONUNBUFFERED": "1",
            "TTS_MODELS_DIR": "/models/neutts-mini-1",
            "TTS_DEFAULT_VOICE": voice,
            "TTS_LANGUAGE": "es",
            "NEUTTS_TELEMETRY": "0",
            "DO_NOT_TRACK": "1",
        },
    }
    servers["local-tts"] = local
    if isinstance(servers.get("edge-tts"), dict):
        servers["edge-tts"]["enabled"] = False
    action = "updated:" + "+".join(["local-tts"] + reasons)

rendered = json.dumps(cfg, indent=2, ensure_ascii=False) + "\n"
with open(path, encoding="utf-8") as fh:
    current = fh.read()
if rendered == current:
    print("unchanged")
    sys.exit(0)
shutil.copyfile(path, f"{path}.bak.{int(time.time())}")
with open(path, "w", encoding="utf-8") as fh:
    fh.write(rendered)
if action == "unchanged" and reasons:
    action = "updated:" + "+".join(reasons)
print(action)
PY
  )"; then
    case "$result" in
      skipped)  log "Local TTS model not ready yet: ${cfg} left untouched (re-run to retry)." ;;
      unchanged) ok "config.json already carries local-tts and the shared secrets; enabled flags untouched." ;;
      updated:*) ok "config.json patched (${result#updated:})." ;;
      *)         ok "config.json checked." ;;
    esac
  else
    warn "Could not patch ${cfg}; add the local-tts server by hand."
  fi
}

# ============================================================================
# PHASE 3c: Local STT models (TinyASR)
# ============================================================================

# ensure_stt_model_file <gz_name> <name> <sha256_of_unpacked> [subdir]
# The Hugging Face repo serves the TinyASR files gzip-compressed while
# libtinyasr loads them uncompressed, so this downloads to <name>.gz.part,
# unpacks via `gzip -dc` into <name>.part, verifies the sha256 of the
# UNPACKED file (what the sidecar actually hashes at load time) and renames
# atomically. Idempotent: a file already on disk with the right hash is kept.
# Any failure discards every temporary file: no residue on disk.
ensure_stt_model_file() {
  local gz_name="$1" name="$2" sha="$3" dir="${4:-$TINYASR_MODELS_SUBDIR}"
  local dest="${dir}/${name}"

  mkdir -p "$dir"
  if [ -f "$dest" ] && [ "$(tts_sha256 "$dest")" = "$sha" ]; then
    log "STT model already present: ${name}"
    return 0
  fi
  if ! curl -fsSL --retry 3 --connect-timeout 20 -o "${dest}.gz.part" \
      "${TINYASR_MODELS_BASE_URL}/${gz_name}"; then
    rm -f "${dest}.gz.part"
    warn "Could not download ${gz_name} from ${TINYASR_MODELS_BASE_URL}"
    return 1
  fi
  if ! gzip -dc "${dest}.gz.part" > "${dest}.part" 2>/dev/null; then
    rm -f "${dest}.gz.part" "${dest}.part"
    warn "Could not unpack ${gz_name}; the file was discarded"
    return 1
  fi
  rm -f "${dest}.gz.part"
  if [ "$(tts_sha256 "${dest}.part")" != "$sha" ]; then
    rm -f "${dest}.part"
    warn "Checksum mismatch for ${name}; the file was discarded"
    return 1
  fi
  mv "${dest}.part" "$dest"
  ok "STT model downloaded: ${name} ($(du -h "$dest" | cut -f1))"
}

phase_stt_models() {
  separator "Phase 3c/7: Local STT models (TinyASR)"

  if [ "$INSTALL_STT" -ne 1 ]; then
    log "Local STT skipped (--no-stt); voice notes keep the whisper CLI fallback."
    return 0
  fi

  local failed=0
  ensure_stt_model_file "en-es-it-pt.tzf.gz" "en-es-it-pt.tzf" "$TINYASR_PACK_SHA" || failed=1
  ensure_stt_model_file "silero_vad.onnx.gz" "silero_vad.onnx" "$TINYASR_VAD_SHA" || failed=1
  ensure_stt_model_file "tinypar.tpar.gz"    "tinypar.tpar"    "$TINYASR_PARA_SHA" || failed=1

  if [ "$failed" -eq 0 ]; then
    STT_READY=1
    ok "Local STT ready: models in ${TINYASR_MODELS_SUBDIR} (language ${STT_DEFAULT_LANG})"
  else
    STT_READY=0
    warn "Local STT models incomplete; the whisper CLI stays as transcription fallback."
    warn "Re-run the installer later to retry the download."
  fi

  stt_warmup_or_hint
}

# stt_warmup_or_hint
# Advisory gate after the download: when the sidecar binary is reachable on
# this host, run its --check against the models directory. The binary normally
# ships inside the Docker image, so on a plain host this only prints the
# container-side verification command. A failing check warns but never aborts
# the installation.
stt_warmup_or_hint() {
  if [ "$STT_READY" -ne 1 ]; then
    return 0
  fi
  local bin="${TINYASR_BIN:-}"
  if [ -z "$bin" ]; then
    bin="$(command -v odooclaw-tinyasr 2>/dev/null || true)"
  fi
  if [ -n "$bin" ] && [ -x "$bin" ]; then
    log "Warming up TinyASR models (--check)..."
    if "$bin" --check --models-dir "${TINYASR_MODELS_SUBDIR}" >/dev/null 2>&1; then
      ok "TinyASR models verified (--check)."
    else
      warn "TinyASR --check failed; inspect ${TINYASR_MODELS_SUBDIR} and re-run the installer."
    fi
  else
    log "TinyASR models ready in ${TINYASR_MODELS_SUBDIR} (the sidecar binary ships inside the image)."
    echo "    After building the image, verify with (measured rc 0; odooclaw.yaml alone fails because"
    echo "    the 'odoo' service lives in the stack file, and --no-deps keeps odoo/redis from starting):"
    echo "      docker compose -f prod.yaml -f odooclaw.yaml run --rm --no-deps odooclaw odooclaw-tinyasr --check --models-dir ${TINYASR_MODELS_CONTAINER_DIR}"
    echo "    (On a dev stack, replace prod.yaml with devel.yaml.)"
  fi
}

# patch_config_json_stt <config.json>
# STT wiring for an existing config.json: fills TINYASR_MODELS_DIR into the
# whisper-stt server env when it is missing or empty. An operator-set value
# (any non-empty string) is respected and never overwritten. A config without
# a whisper-stt entry is left untouched (the fresh template already carries
# the key, so this only migrates configs written before NRA-6983).
patch_config_json_stt() {
  local cfg="$1" result

  if ! command -v python3 >/dev/null 2>&1; then
    warn "python3 not found: add \"TINYASR_MODELS_DIR\": \"${TINYASR_MODELS_CONTAINER_DIR}\" to the whisper-stt env in ${cfg} by hand."
    return 0
  fi

  if result="$(python3 - "$cfg" "$TINYASR_MODELS_CONTAINER_DIR" <<'PY'
import json
import shutil
import sys
import time

path, models_dir = sys.argv[1], sys.argv[2]
with open(path, encoding="utf-8") as fh:
    cfg = json.load(fh)

servers = cfg.get("tools", {}).get("mcp", {}).get("servers", {})
whisper = servers.get("whisper-stt")
if not isinstance(whisper, dict):
    print("absent")
    sys.exit(0)

env = whisper.setdefault("env", {})
if str(env.get("TINYASR_MODELS_DIR", "") or "").strip():
    print("unchanged")
    sys.exit(0)

env["TINYASR_MODELS_DIR"] = models_dir
rendered = json.dumps(cfg, indent=2, ensure_ascii=False) + "\n"
with open(path, encoding="utf-8") as fh:
    current = fh.read()
if rendered == current:
    print("unchanged")
    sys.exit(0)
shutil.copyfile(path, f"{path}.bak.{int(time.time())}")
with open(path, "w", encoding="utf-8") as fh:
    fh.write(rendered)
print("updated")
PY
  )"; then
    case "$result" in
      absent)    log "config.json has no whisper-stt server entry; STT env left untouched." ;;
      unchanged) ok "config.json whisper-stt env already carries TINYASR_MODELS_DIR; operator value untouched." ;;
      updated)   ok "config.json patched (whisper-stt env TINYASR_MODELS_DIR=${TINYASR_MODELS_CONTAINER_DIR})." ;;
      *)         ok "config.json checked." ;;
    esac
  else
    warn "Could not patch ${cfg}; add \"TINYASR_MODELS_DIR\": \"${TINYASR_MODELS_CONTAINER_DIR}\" to the whisper-stt env by hand."
  fi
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
# random_hex_token <bytes>: hex secret with openssl, falling back to urandom.
random_hex_token() {
  local bytes="${1:-24}"
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -hex "$bytes"
  else
    head -c "$bytes" /dev/urandom | od -An -tx1 | tr -d ' \n'
  fi
}

# The gateway and Odoo share two secrets:
#   ODOOCLAW_WEBHOOK_TOKEN  Odoo signs the webhook with it; the gateway checks it
#   ODOOCLAW_REPLY_TOKEN    the gateway sends it on delegated RPC to Odoo
# Both go to .docker/odoo.env (read by the odoo service and by odooclaw) and
# the webhook token also goes to config.json. Re-runs keep the existing values
# so nothing has to be re-keyed in Odoo.
seed_odoo_tokens() {
  local env_file=".docker/odoo.env"
  local config_file="odooclaw/config/config.json"
  CFG_ODOO_WEBHOOK_TOKEN=""
  CFG_ODOO_REPLY_TOKEN=""

  if [ -f "$env_file" ]; then
    CFG_ODOO_WEBHOOK_TOKEN=$(grep -m1 '^ODOOCLAW_WEBHOOK_TOKEN=' "$env_file" | cut -d= -f2- || true)
    CFG_ODOO_REPLY_TOKEN=$(grep -m1 '^ODOOCLAW_REPLY_TOKEN=' "$env_file" | cut -d= -f2- || true)
  fi

  if [ -z "$CFG_ODOO_WEBHOOK_TOKEN" ] && [ -s "$config_file" ] && command -v python3 >/dev/null 2>&1; then
    CFG_ODOO_WEBHOOK_TOKEN=$(python3 - "$config_file" <<'PYEXTRACT'
import json
import sys

try:
    with open(sys.argv[1], encoding="utf-8") as fh:
        cfg = json.load(fh)
    print((cfg.get("channels", {}).get("odoo", {}) or {}).get("webhook_token", "") or "")
except Exception:
    print("")
PYEXTRACT
)
  fi

  if [ -z "$CFG_ODOO_WEBHOOK_TOKEN" ]; then
    CFG_ODOO_WEBHOOK_TOKEN=$(random_hex_token 24)
  fi
  if [ -z "$CFG_ODOO_REPLY_TOKEN" ]; then
    CFG_ODOO_REPLY_TOKEN=$(random_hex_token 24)
  fi
}

phase_generate_configs() {
  seed_odoo_tokens
  separator "Phase 5/7: Generating configuration files"

  local env_file=".docker/odoo.env"
  local config_file="odooclaw/config/config.json"

  # --- .docker/odoo.env ---
  # Backup existing
  if [ -f "$env_file" ]; then
    cp "$env_file" "${env_file}.bak.$(date +%s)"
    log "Existing ${env_file} backed up."

    # Remove old OdooClaw block if present (idempotent)
    if grep -q "# OdooClaw Settings" "$env_file"; then
      log "Removing old OdooClaw settings block from ${env_file}..."
      sed -i.bak '/# OdooClaw Settings/,/# End OdooClaw Settings/d' "$env_file" && rm -f "${env_file}.bak"
    fi
  else
    mkdir -p "$(dirname "$env_file")"
    touch "$env_file"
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
    echo "ODOOCLAW_CHANNELS_ODOO_ENABLED=true"
    echo "ODOOCLAW_CHANNELS_ODOO_WEBHOOK_HOST=0.0.0.0"
    echo "ODOOCLAW_GATEWAY_HOST=0.0.0.0"
    echo "ODOOCLAW_CHANNELS_ODOO_WEBHOOK_PORT=18790"
    echo "ODOOCLAW_CHANNELS_ODOO_WEBHOOK_PATH=/webhook/odoo"
    echo "ODOOCLAW_CHANNELS_ODOO_ALLOW_FROM="
    echo "ODOOCLAW_CHANNELS_ODOO_ALLOW_GROUP_MENTIONS=false"
    echo "ODOOCLAW_CHANNELS_ODOO_REASONING_CHANNEL_ID="
    echo "ODOOCLAW_REDIS_URL=redis://redis:6379/0"
    echo "ODOOCLAW_JOB_STORE=odoo"
    echo ""
    echo "# Shared secrets (gateway <-> Odoo). Odoo reads them when the system"
    echo "# parameter is empty; an explicit odooclaw.webhook_token /"
    echo "# odooclaw.reply_token in Odoo still wins."
    echo "ODOOCLAW_WEBHOOK_TOKEN=${CFG_ODOO_WEBHOOK_TOKEN}"
    echo "ODOOCLAW_CHANNELS_ODOO_WEBHOOK_TOKEN=${CFG_ODOO_WEBHOOK_TOKEN}"
    echo "ODOOCLAW_REPLY_TOKEN=${CFG_ODOO_REPLY_TOKEN}"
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

  ok "Environment written to ${env_file}"

  # --- config.json ---
  if [ -f "$config_file" ] && [ -s "$config_file" ]; then
    warn "Existing config.json found at ${config_file}. Keeping it."
    patch_config_json_tts "$config_file"
    patch_config_json_stt "$config_file"
    warn "Review it manually to ensure provider/channel settings are correct."
  else
    local tts_enabled="false" edge_tts_enabled="true"
    if [ "$TTS_READY" -eq 1 ]; then
      tts_enabled="true"
      edge_tts_enabled="false"
    fi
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
      "webhook_token": "${CFG_ODOO_WEBHOOK_TOKEN}",
      "allow_group_mentions": false
    }
  },
  "gateway": {
    "host": "0.0.0.0",
    "port": 18790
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
            "STT_OPENAI_MODEL": "\${STT_OPENAI_MODEL}",
            "TINYASR_MODELS_DIR": "${TINYASR_MODELS_CONTAINER_DIR}"
          }
        },
        "local-tts": {
          "enabled": ${tts_enabled},
          "command": "local-tts-mcp.py",
          "args": [],
          "env": {
            "PYTHONUNBUFFERED": "1",
            "TTS_MODELS_DIR": "/models/neutts-mini-1",
            "TTS_DEFAULT_VOICE": "${TTS_DEFAULT_VOICE}",
            "TTS_LANGUAGE": "es",
            "NEUTTS_TELEMETRY": "0",
            "DO_NOT_TRACK": "1"
          }
        },
        "edge-tts": {
          "enabled": ${edge_tts_enabled},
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
      - ODOOCLAW_GATEWAY_HOST=0.0.0.0
      - ODOOCLAW_CHANNELS_ODOO_WEBHOOK_PORT=18790
      - ODOOCLAW_CHANNELS_ODOO_WEBHOOK_PATH=/webhook/odoo
      - ODOOCLAW_CHANNELS_ODOO_ALLOW_FROM=${ODOOCLAW_CHANNELS_ODOO_ALLOW_FROM:-}
      - ODOOCLAW_CHANNELS_ODOO_ALLOW_GROUP_MENTIONS=${ODOOCLAW_CHANNELS_ODOO_ALLOW_GROUP_MENTIONS:-false}
      - ODOOCLAW_CHANNELS_ODOO_REASONING_CHANNEL_ID=${ODOOCLAW_CHANNELS_ODOO_REASONING_CHANNEL_ID:-}
      - ODOOCLAW_REDIS_URL=redis://redis:6379/0
      - ODOOCLAW_JOB_STORE=odoo
    ports:
      - "18790:18790"
    volumes:
      - odooclaw_data:/home/odooclaw/.odooclaw
      - ./odooclaw/config/config.json:/home/odooclaw/.odooclaw/config.json:ro
      - ./odooclaw/models:/models:ro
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

  printf '  %b3. Shared secrets:%b\n' "$BOLD" "$RESET"
  printf '     The installer wrote the webhook and reply tokens into\n'
  printf '     %b.docker/odoo.env%b and config.json (both sides match).\n' "$BOLD" "$RESET"
  printf '     Nothing to type in Odoo; an explicit odooclaw.webhook_token or\n'
  printf '     odooclaw.reply_token system parameter would override the env.\n\n' 

  printf '  %b4. Test in Odoo Discuss:%b\n' "$BOLD" "$RESET"
  printf '     Open a conversation and type %b@OdooClaw hello%b\n\n' "$BOLD" "$RESET"

  if [ "$TTS_READY" -eq 1 ]; then
    printf '  %b5. Voice:%b\n' "$BOLD" "$RESET"
    printf '     Local TTS is enabled (NeuTTS Mini 1 on CPU, voice %s, no internet).\n' "$TTS_DEFAULT_VOICE"
    printf '     Ask the bot for a voice reply: "mándame el resumen en un audio".\n\n'
  else
    printf '  %b5. Voice:%b\n' "$BOLD" "$RESET"
    printf '     Local TTS was not installed; edge-tts (cloud) stays enabled.\n\n'
  fi

  if [ "$STT_READY" -eq 1 ]; then
    printf '     Local STT (TinyASR) is ready: voice notes are transcribed locally\n'
    printf '     in %s, with the whisper CLI kept as fallback.\n\n' "$STT_DEFAULT_LANG"
  elif [ "$INSTALL_STT" -eq 1 ]; then
    printf '     Local STT models are incomplete; re-run the installer to retry.\n\n'
  fi

  if [ "$INSTALL_BROWSER_COPILOT" -eq 1 ]; then
    printf '  %b6. Browser Extension (optional):%b\n' "$BOLD" "$RESET"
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
  phase_tts_models
  phase_stt_models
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