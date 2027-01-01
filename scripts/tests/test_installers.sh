#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# test_installers.sh — test harness for the OdooClaw installers (NRA-6291)
#
# Covers the acceptance criteria that can be checked without a live Odoo:
#   AC1  CLI contract: --help / --version / unknown flag exit codes
#   AC2  --dry-run creates and modifies nothing
#   AC3  compose-include integration is idempotent (unit level)
#   AC11 mutation self-check: this harness must go RED when a script is
#        broken on purpose (a test that cannot fail protects nothing)
#   AC12 negative paths fail readably with a non-zero exit code
#
# Usage:
#   bash scripts/tests/test_installers.sh
#
# Override targets (used by the mutation self-check and by CI):
#   DOODBA_SCRIPT=/path/to/install_doodba.sh
#   NATIVE_SCRIPT=/path/to/install_native.sh
#
# No external runtime is required: bash + coreutils only.
# ---------------------------------------------------------------------------
set -u

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
DOODBA_SCRIPT="${DOODBA_SCRIPT:-$REPO_ROOT/scripts/install_doodba.sh}"
NATIVE_SCRIPT="${NATIVE_SCRIPT:-$REPO_ROOT/scripts/install_native.sh}"

PASS_COUNT=0
FAIL_COUNT=0

TMP_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/odooclaw-installer-tests.XXXXXX")"
# shellcheck disable=SC2317,SC2329  # invoked indirectly via the EXIT trap below
cleanup() { rm -rf "$TMP_ROOT"; }
trap cleanup EXIT

pass() { PASS_COUNT=$((PASS_COUNT + 1)); printf 'ok   %s\n' "$1"; }
fail() { FAIL_COUNT=$((FAIL_COUNT + 1)); printf 'FAIL %s\n     %s\n' "$1" "$2"; }

# Snapshot a directory tree: file list + checksum of every file (POSIX cksum,
# available on macOS and Linux). Used to prove --dry-run writes nothing.
snapshot() {
  find "$1" -type f -print 2>/dev/null | LC_ALL=C sort | while IFS= read -r f; do
    printf '%s %s\n' "$f" "$(cksum < "$f" | awk '{print $1}')"
  done
}

script_version() {
  # Extract SCRIPT_VERSION="x.y.z" from a script file.
  grep -m1 'SCRIPT_VERSION=' "$1" | sed -E 's/.*SCRIPT_VERSION="?([0-9][0-9.]*)"?.*/\1/'
}

file_mode() {
  # GNU stat first (CI), then BSD stat (macOS developer machines).
  stat -c '%a' "$1" 2>/dev/null || stat -f '%Lp' "$1" 2>/dev/null
}

# --- fake Doodba project ---------------------------------------------------
make_fake_doodba_project() {
  local dir="$1" ver="${2:-18.0}"
  mkdir -p "$dir/odoo/custom/src/$ver"
  printf 'services:\n  odoo:\n    image: example/odoo\n' > "$dir/devel.yaml"
  printf 'services:\n  odoo:\n    image: example/odoo\n' > "$dir/prod.yaml"
  printf '%s' "$dir"
}

# ============================================================================
# AC1 — CLI contract (both installers)
# ============================================================================
test_cli_contract() {
  local name="$1" script="$2"
  local scratch ver out rc

  [ -f "$script" ] || { fail "$name: script missing" "$script not found"; return; }
  ver="$(script_version "$script")"
  [ -n "$ver" ] || { fail "$name: SCRIPT_VERSION" "cannot extract version from $script"; return; }

  # --help exits 0, prints usage, touches nothing
  scratch="$TMP_ROOT/$name-help"
  mkdir -p "$scratch"
  ( cd "$scratch" && bash "$script" --help > out.txt 2>&1 ); rc=$?
  if [ "$rc" -eq 0 ] && grep -qi 'usage' "$scratch/out.txt"; then
    pass "$name: --help exits 0 and prints usage"
  else
    fail "$name: --help exits 0 and prints usage" "rc=$rc output=$(head -c 200 "$scratch/out.txt" 2>/dev/null)"
  fi
  local after; after="$(snapshot "$scratch")"
  local before; before="$(printf '%s out.txt %s\n' "$scratch/out.txt" "$(cksum < "$scratch/out.txt" | awk '{print $1}')")"
  # out.txt is the only file; nothing else may exist
  if [ "$(printf '%s\n' "$after" | wc -l | tr -d ' ')" = "1" ]; then
    pass "$name: --help touched nothing else"
  else
    fail "$name: --help touched nothing else" "$after"
  fi

  # --version exits 0 and prints the script version
  out="$(bash "$script" --version 2>&1)"; rc=$?
  if [ "$rc" -eq 0 ] && printf '%s' "$out" | grep -q "$ver"; then
    pass "$name: --version exits 0 and prints $ver"
  else
    fail "$name: --version exits 0 and prints $ver" "rc=$rc out=$out"
  fi

  # unknown flag exits non-zero and prints usage
  out="$(bash "$script" --definitely-not-a-flag 2>&1)"; rc=$?
  if [ "$rc" -ne 0 ] && printf '%s' "$out" | grep -qi 'usage\|unknown'; then
    pass "$name: unknown flag exits $rc with usage"
  else
    fail "$name: unknown flag exits non-zero with usage" "rc=$rc out=$(printf '%s' "$out" | head -c 200)"
  fi

  # --version with a value selects the target Odoo version (T4 notation)
  # and is accepted together with --dry-run in a valid context.
  scratch="$TMP_ROOT/$name-versionarg"
  mkdir -p "$scratch"
  if [ "$name" = "install_doodba" ]; then
    make_fake_doodba_project "$scratch/project" "18.0" >/dev/null
    scratch="$scratch/project"
  fi
  ( cd "$scratch" && bash "$script" --version 18.0 --dry-run --yes > out2.txt 2>&1 ); rc=$?
  if [ "$rc" -eq 0 ]; then
    pass "$name: --version 18.0 --dry-run --yes exits 0"
  else
    fail "$name: --version 18.0 --dry-run --yes exits 0" "rc=$rc out=$(tail -c 300 "$scratch/out2.txt" 2>/dev/null)"
  fi
}

# ============================================================================
# AC2 — --dry-run writes nothing
# ============================================================================
test_dry_run_no_write() {
  local name="$1" script="$2" scratch before after rc
  scratch="$TMP_ROOT/$name-dryrun"
  mkdir -p "$scratch"

  if [ "$name" = "install_doodba" ]; then
    make_fake_doodba_project "$scratch/project" "18.0" >/dev/null
    scratch="$scratch/project"
    before="$(snapshot "$scratch")"
    ( cd "$scratch" && bash "$script" --dry-run --yes --odoo-version 18.0 > dry.txt 2>&1 ); rc=$?
    after="$(snapshot "$scratch")"
    # dry.txt is created by the test itself; compare excluding it
    local filtered_after; filtered_after="$(printf '%s\n' "$after" | grep -v '/dry.txt' || true)"
    if [ "$rc" -eq 0 ] && [ "$filtered_after" = "$before" ]; then
      pass "$name: --dry-run exits 0 and writes nothing"
    else
      fail "$name: --dry-run exits 0 and writes nothing" "rc=$rc diff before/after differs"
    fi
  else
    # native: fake odoo.conf + addons dir
    printf 'addons_path = /srv/odoo/addons\nxmlrpc_interface = False\n' > "$scratch/odoo.conf"
    mkdir -p "$scratch/addons"
    before="$(snapshot "$scratch")"
    ( cd "$scratch" && bash "$script" --dry-run --yes --odoo-version 18.0 \
        --odoo-conf "$scratch/odoo.conf" --addons-dir "$scratch/addons" \
        --gateway-dir "$scratch/gateway" > dry.txt 2>&1 ); rc=$?
    after="$(snapshot "$scratch")"
    local filtered_after; filtered_after="$(printf '%s\n' "$after" | grep -v '/dry.txt' || true)"
    if [ "$rc" -eq 0 ] && [ "$filtered_after" = "$before" ]; then
      pass "$name: --dry-run exits 0 and writes nothing"
    else
      fail "$name: --dry-run exits 0 and writes nothing" "rc=$rc"
    fi
    # D4: dry-run must show the exact addons_path change it would make
    if grep -q 'addons_path' "$scratch/dry.txt" && grep -q "$scratch/addons" "$scratch/dry.txt"; then
      pass "$name: --dry-run shows the addons_path diff"
    else
      fail "$name: --dry-run shows the addons_path diff" "$(grep -c addons_path "$scratch/dry.txt" 2>/dev/null) mentions"
    fi
  fi
}

# ============================================================================
# AC12 — negative paths fail readably, exit != 0, no stack trace
# ============================================================================
test_negative_paths() {
  local scratch out rc

  # doodba: --yes outside a Doodba project -> readable [FAIL]
  scratch="$TMP_ROOT/doodba-outside"
  mkdir -p "$scratch"
  out="$( cd "$scratch" && bash "$DOODBA_SCRIPT" --yes --odoo-version 18.0 2>&1 )"; rc=$?
  if [ "$rc" -ne 0 ] && printf '%s' "$out" | grep -q '\[FAIL\]' && printf '%s' "$out" | grep -qi 'doodba'; then
    pass "install_doodba: outside a Doodba project fails readably"
  else
    fail "install_doodba: outside a Doodba project fails readably" "rc=$rc out=$(printf '%s' "$out" | head -c 300)"
  fi

  # doodba: unsupported version -> readable [FAIL]
  scratch="$TMP_ROOT/doodba-badver"
  make_fake_doodba_project "$scratch" "18.0" >/dev/null
  out="$( cd "$scratch" && bash "$DOODBA_SCRIPT" --yes --odoo-version 15.0 2>&1 )"; rc=$?
  if [ "$rc" -ne 0 ] && printf '%s' "$out" | grep -q '\[FAIL\]' && printf '%s' "$out" | grep -qi 'unsupported\|supported'; then
    pass "install_doodba: unsupported version fails readably"
  else
    fail "install_doodba: unsupported version fails readably" "rc=$rc out=$(printf '%s' "$out" | head -c 300)"
  fi

  # doodba: docker missing -> readable [FAIL] mentioning docker.
  # Minimal PATH (only `date`, needed while the script initializes) so
  # `command -v docker` fails; bash itself is invoked by absolute path.
  scratch="$TMP_ROOT/doodba-nodocker"
  make_fake_doodba_project "$scratch" "18.0" >/dev/null
  mkdir -p "$TMP_ROOT/minbin"
  ln -sf "$(command -v date)" "$TMP_ROOT/minbin/date"
  out="$( cd "$scratch" && env PATH="$TMP_ROOT/minbin" "$(command -v bash)" "$DOODBA_SCRIPT" --yes --odoo-version 18.0 2>&1 )"; rc=$?
  if [ "$rc" -ne 0 ] && printf '%s' "$out" | grep -q '\[FAIL\]' && printf '%s' "$out" | grep -qi 'docker'; then
    pass "install_doodba: missing docker fails readably"
  else
    fail "install_doodba: missing docker fails readably" "rc=$rc out=$(printf '%s' "$out" | head -c 300)"
  fi

  # native: unsupported version -> readable [FAIL]
  scratch="$TMP_ROOT/native-badver"
  mkdir -p "$scratch"
  printf 'addons_path = /srv/odoo/addons\n' > "$scratch/odoo.conf"
  out="$( cd "$scratch" && bash "$NATIVE_SCRIPT" --yes --odoo-version 15.0 --odoo-conf "$scratch/odoo.conf" 2>&1 )"; rc=$?
  if [ "$rc" -ne 0 ] && printf '%s' "$out" | grep -q '\[FAIL\]' && printf '%s' "$out" | grep -qi 'unsupported\|supported'; then
    pass "install_native: unsupported version fails readably"
  else
    fail "install_native: unsupported version fails readably" "rc=$rc out=$(printf '%s' "$out" | head -c 300)"
  fi

  # native: --uninstall without a manifest -> readable [FAIL]
  scratch="$TMP_ROOT/native-nomanifest"
  mkdir -p "$scratch"
  out="$( cd "$scratch" && bash "$NATIVE_SCRIPT" --uninstall 2>&1 )"; rc=$?
  if [ "$rc" -ne 0 ] && printf '%s' "$out" | grep -q '\[FAIL\]' && printf '%s' "$out" | grep -qi 'manifest'; then
    pass "install_native: --uninstall without manifest fails readably"
  else
    fail "install_native: --uninstall without manifest fails readably" "rc=$rc out=$(printf '%s' "$out" | head -c 300)"
  fi
}

# ============================================================================
# AC3 — compose include integration is idempotent (unit level)
# ============================================================================
test_compose_include_idempotent() {
  local scratch f count rc

  # Case A: compose file WITHOUT an include: block
  scratch="$TMP_ROOT/compose-a"
  mkdir -p "$scratch"
  f="$scratch/devel.yaml"
  printf 'services:\n  odoo:\n    image: example/odoo\n' > "$f"
  (
    set -u
    # shellcheck source=/dev/null
    source "$DOODBA_SCRIPT"
    ensure_compose_include_entry "$f"
    ensure_compose_include_entry "$f"
  ) >/dev/null 2>&1; rc=$?
  count="$(grep -c 'odooclaw\.yaml' "$f" 2>/dev/null || true)"
  if [ "$rc" -eq 0 ] && [ "$count" = "1" ]; then
    pass "compose include (no include block): two runs -> exactly one entry"
  else
    fail "compose include (no include block): two runs -> exactly one entry" "rc=$rc count=$count"
  fi

  # Case B: compose file WITH an existing include: list
  scratch="$TMP_ROOT/compose-b"
  mkdir -p "$scratch"
  f="$scratch/prod.yaml"
  printf 'include:\n  - common.yaml\n\nservices:\n  odoo:\n    image: example/odoo\n' > "$f"
  (
    set -u
    # shellcheck source=/dev/null
    source "$DOODBA_SCRIPT"
    ensure_compose_include_entry "$f"
    ensure_compose_include_entry "$f"
  ) >/dev/null 2>&1; rc=$?
  count="$(grep -c 'odooclaw\.yaml' "$f" 2>/dev/null || true)"
  if [ "$rc" -eq 0 ] && [ "$count" = "1" ]; then
    pass "compose include (existing include list): two runs -> exactly one entry"
  else
    fail "compose include (existing include list): two runs -> exactly one entry" "rc=$rc count=$count"
  fi

  # Case C: second run must not modify the file again (no new backup, same content)
  scratch="$TMP_ROOT/compose-c"
  mkdir -p "$scratch"
  f="$scratch/devel.yaml"
  printf 'services:\n  odoo:\n    image: example/odoo\n' > "$f"
  (
    set -u
    # shellcheck source=/dev/null
    source "$DOODBA_SCRIPT"
    ensure_compose_include_entry "$f"
  ) >/dev/null 2>&1
  before="$(snapshot "$scratch")"
  (
    set -u
    # shellcheck source=/dev/null
    source "$DOODBA_SCRIPT"
    ensure_compose_include_entry "$f"
  ) >/dev/null 2>&1
  after="$(snapshot "$scratch")"
  if [ "$before" = "$after" ]; then
    pass "compose include: re-run is a no-op (no duplicate, no new backup)"
  else
    fail "compose include: re-run is a no-op (no duplicate, no new backup)" "tree changed on re-run"
  fi
}

# ============================================================================
# AC3 (native) — addons_path patching is idempotent (unit level)
# ============================================================================
test_native_addons_path_idempotent() {
  local scratch f out1 out2 rc
  scratch="$TMP_ROOT/native-addonspath"
  mkdir -p "$scratch"
  f="$scratch/odoo.conf"
  printf 'addons_path = /srv/odoo/addons,/srv/extra\nxmlrpc_interface = False\n' > "$f"

  out1="$(
    set -u
    # shellcheck source=/dev/null
    source "$NATIVE_SCRIPT"
    patch_addons_path "$f" "/srv/claude-addons"
  )" 2>/dev/null; rc=$?
  out2="$(
    set -u
    # shellcheck source=/dev/null
    source "$NATIVE_SCRIPT"
    patch_addons_path "$f" "/srv/claude-addons"
  )" 2>/dev/null

  local count
  count="$(grep -c '/srv/claude-addons' "$f" 2>/dev/null || true)"
  if [ "$rc" -eq 0 ] && [ "$out1" = "/srv/odoo/addons,/srv/extra,/srv/claude-addons" ] &&
     [ "$out2" = "$out1" ] && [ "$count" = "1" ] &&
     grep -q 'xmlrpc_interface = False' "$f"; then
    pass "native addons_path: two runs -> one entry, rest of conf intact"
  else
    fail "native addons_path: two runs -> one entry, rest of conf intact" "rc=$rc count=$count out1=$out1 out2=$out2"
  fi

  # Re-running with a directory already present must be a no-op.
  out1="$(
    set -u
    # shellcheck source=/dev/null
    source "$NATIVE_SCRIPT"
    patch_addons_path "$f" "/srv/odoo/addons"
  )" 2>/dev/null
  if [ "$out1" = "/srv/odoo/addons,/srv/extra,/srv/claude-addons" ]; then
    pass "native addons_path: existing entry -> unchanged"
  else
    fail "native addons_path: existing entry -> unchanged" "out=$out1"
  fi
}

# ============================================================================
# AC7 — --uninstall reverts a recorded installation (unit level)
# ============================================================================
test_native_uninstall_reverts() {
  local scratch rc
  scratch="$TMP_ROOT/native-uninstall"
  mkdir -p "$scratch/addons/mail_bot_odooclaw" "$scratch/addons/odooclaw_mcp" "$scratch/gateway"
  printf 'addons_path = /srv/odoo/addons,/srv/claude-addons\n' > "$scratch/odoo.conf"
  chmod 640 "$scratch/odoo.conf"  # restoring addons_path must not change the mode
  printf 'services: {}\n' > "$scratch/odooclaw-native.yaml"
  printf 'SECRET=1\n' > "$scratch/odooclaw-native.env"
  cat > "$scratch/.odooclaw-native-install" <<EOF
MANIFEST_ODOO_CONF="$scratch/odoo.conf"
MANIFEST_OLD_ADDONS_PATH="/srv/odoo/addons"
MANIFEST_NEW_ADDONS_PATH="/srv/odoo/addons,/srv/claude-addons"
MANIFEST_GATEWAY_DIR="$scratch/gateway"
MANIFEST_MODULES_COPIED="$scratch/addons/mail_bot_odooclaw
$scratch/addons/odooclaw_mcp"
EOF
  ( cd "$scratch" && set -u
    # shellcheck source=/dev/null
    source "$NATIVE_SCRIPT"
    phase_uninstall ) > "$TMP_ROOT/uninstall.out" 2>&1; rc=$?
  if [ "$rc" -eq 0 ] \
     && grep -q '^addons_path = /srv/odoo/addons$' "$scratch/odoo.conf" \
     && [ "$(file_mode "$scratch/odoo.conf")" = "640" ] \
     && [ ! -d "$scratch/addons/mail_bot_odooclaw" ] \
     && [ ! -d "$scratch/addons/odooclaw_mcp" ] \
     && [ ! -f "$scratch/odooclaw-native.yaml" ] \
     && [ ! -f "$scratch/odooclaw-native.env" ] \
     && [ ! -f "$scratch/.odooclaw-native-install" ] \
     && [ -d "$scratch/gateway" ]; then
    pass "native --uninstall: conf restored, modules + generated files removed, gateway kept"
  else
    # shellcheck disable=SC2012  # diagnostic message only; ls output is informational
    fail "native --uninstall: conf restored, modules + generated files removed, gateway kept" \
      "rc=$rc conf=$(grep -m1 addons_path "$scratch/odoo.conf" 2>/dev/null) mods=[$(ls "$scratch/addons" 2>/dev/null | tr '\n' ' ')] out=$(tail -c 200 "$TMP_ROOT/uninstall.out")"
  fi
}

# ============================================================================
# AC13 — a patched file keeps its mode and owner (regression: mktemp + mv
# turned a 0640 odoo.conf into 0600 root:root, so Odoo could not read its own
# configuration after the post-install restart)
# ============================================================================
test_patch_preserves_mode() {
  local scratch conf before after

  scratch="$TMP_ROOT/perm-native"
  mkdir -p "$scratch"
  conf="$scratch/odoo.conf"
  printf 'addons_path = /srv/odoo/addons\n' > "$conf"
  chmod 640 "$conf"
  before="$(file_mode "$conf")"
  (
    set -u
    # shellcheck source=/dev/null
    source "$NATIVE_SCRIPT"
    patch_addons_path "$conf" "/srv/claude-addons" >/dev/null
  ) 2>/dev/null
  after="$(file_mode "$conf")"
  if [ "$before" = "640" ] && [ "$before" = "$after" ] &&
     grep -q '^addons_path = /srv/odoo/addons,/srv/claude-addons$' "$conf"; then
    pass "native addons_path: patching keeps the file mode ($before)"
  else
    fail "native addons_path: patching keeps the file mode" "before=$before after=$after"
  fi

  scratch="$TMP_ROOT/perm-doodba"
  mkdir -p "$scratch"
  conf="$scratch/devel.yaml"
  printf 'services:\n  odoo:\n    image: example/odoo\n' > "$conf"
  chmod 644 "$conf"
  before="$(file_mode "$conf")"
  (
    set -u
    # shellcheck source=/dev/null
    source "$DOODBA_SCRIPT"
    ensure_compose_include_entry "$conf" >/dev/null
  ) 2>/dev/null
  after="$(file_mode "$conf")"
  if [ "$before" = "644" ] && [ "$before" = "$after" ] &&
     grep -q -- '- odooclaw.yaml' "$conf"; then
    pass "doodba compose include: patching keeps the file mode ($before)"
  else
    fail "doodba compose include: patching keeps the file mode" "before=$before after=$after"
  fi
}

# ============================================================================
# AC11 — mutation self-check: the harness must detect a broken script
# ============================================================================
test_mutation_self_check() {
  local name="$1" script="$2" broken out
  broken="$TMP_ROOT/mutated-$(basename "$script")"
  # Break the --help handling on purpose: rename the case branch so --help
  # falls into the unknown-option path (exit != 0).
  if ! sed 's/--help|-h)/--help-renamed)/' "$script" > "$broken"; then
    fail "$name: mutation self-check" "could not create mutated copy"
    return
  fi
  if grep -q -- '--help-renamed)' "$broken"; then
    : # mutation applied
  else
    fail "$name: mutation self-check" "mutation pattern '--help|-h)' not found in $script — harness assumption broken"
    return
  fi
  out="$(bash "$broken" --help 2>&1)"; local rc=$?
  if [ "$rc" -ne 0 ]; then
    pass "$name: mutation detected (broken --help exits $rc)"
  else
    fail "$name: mutation detected" "broken copy still exits 0 on --help — harness cannot fail"
  fi
}

# ============================================================================
# Local TTS (NeuTTS Mini 1): model download, config migration, --no-tts
# ============================================================================
sha256_of() {
  { sha256sum "$1" 2>/dev/null || shasum -a 256 "$1"; } | awk '{print $1}'
}

test_local_tts_wiring() {
  local scratch rc sha out before after

  # --- ensure_tts_model_file: checksum verified, idempotent, rejects garbage
  scratch="$TMP_ROOT/tts-models"
  mkdir -p "$scratch/src"
  printf 'backbone-bytes\n' > "$scratch/src/neutts-backbone-q8_0.gguf"
  sha="$(sha256_of "$scratch/src/neutts-backbone-q8_0.gguf")"

  # shellcheck disable=SC2016  # the child bash expands its own $1..$4
  env TTS_MODELS_BASE_URL="file://$scratch/src" bash -c '
    set -u
    # shellcheck source=/dev/null
    source "$1"
    ensure_tts_model_file "$2" "$3" "$4"
  ' _ "$DOODBA_SCRIPT" "neutts-backbone-q8_0.gguf" "$sha" "$scratch/models" >/dev/null 2>&1; rc=$?
  if [ "$rc" -eq 0 ] && cmp -s "$scratch/src/neutts-backbone-q8_0.gguf" "$scratch/models/neutts-backbone-q8_0.gguf"; then
    pass "local-tts: model file downloaded and sha256 verified"
  else
    fail "local-tts: model file downloaded and sha256 verified" "rc=$rc"
  fi

  # A file already on disk with the right hash is not downloaded again: make
  # the source unreadable and the call must still succeed.
  mv "$scratch/src/neutts-backbone-q8_0.gguf" "$scratch/src/moved-away"
  # shellcheck disable=SC2016  # the child bash expands its own $1..$4
  env TTS_MODELS_BASE_URL="file://$scratch/src" bash -c '
    set -u
    # shellcheck source=/dev/null
    source "$1"
    ensure_tts_model_file "$2" "$3" "$4"
  ' _ "$DOODBA_SCRIPT" "neutts-backbone-q8_0.gguf" "$sha" "$scratch/models" >/dev/null 2>&1; rc=$?
  if [ "$rc" -eq 0 ] && [ ! -e "$scratch/models/neutts-backbone-q8_0.gguf.part" ]; then
    pass "local-tts: existing model with right hash is kept (no re-download)"
  else
    fail "local-tts: existing model with right hash is kept (no re-download)" "rc=$rc"
  fi

  # Wrong hash: the download is discarded and nothing is left behind.
  printf 'tampered\n' > "$scratch/src/neutts-backbone-q8_0.gguf"
  # shellcheck disable=SC2016  # the child bash expands its own $1..$4
  env TTS_MODELS_BASE_URL="file://$scratch/src" bash -c '
    set -u
    # shellcheck source=/dev/null
    source "$1"
    ensure_tts_model_file "$2" "$3" "$4"
  ' _ "$DOODBA_SCRIPT" "neutts-backbone-q8_0.gguf" "$sha" "$scratch/models-bad" >/dev/null 2>&1; rc=$?
  if [ "$rc" -ne 0 ] && [ ! -e "$scratch/models-bad/neutts-backbone-q8_0.gguf" ] && [ ! -e "$scratch/models-bad/neutts-backbone-q8_0.gguf.part" ]; then
    pass "local-tts: checksum mismatch refuses the file and leaves nothing behind"
  else
    fail "local-tts: checksum mismatch refuses the file and leaves nothing behind" "rc=$rc"
  fi

  # --- patch_config_json_tts: existing install gets local-tts, edge-tts off
  if command -v python3 >/dev/null 2>&1; then
    scratch="$TMP_ROOT/tts-config"
    mkdir -p "$scratch"
    cat > "$scratch/config.json" <<'JSON'
{
  "agents": { "defaults": { "provider": "openai", "model": "gpt-4o-mini" } },
  "tools": {
    "mcp": {
      "enabled": true,
      "servers": {
        "edge-tts": { "enabled": true, "command": "edge-tts-mcp.py", "args": [], "env": { "PYTHONUNBUFFERED": "1" } }
      }
    }
  }
}
JSON
    (
      set -u
      # shellcheck source=/dev/null
      source "$DOODBA_SCRIPT"
      TTS_READY=1
      patch_config_json_tts "$scratch/config.json"
    ) >/dev/null 2>&1; rc=$?
    if [ "$rc" -eq 0 ] && python3 - "$scratch/config.json" <<'PY'
import json, sys
cfg = json.load(open(sys.argv[1], encoding="utf-8"))
servers = cfg["tools"]["mcp"]["servers"]
local = servers["local-tts"]
assert local["enabled"] is True
assert local["command"] == "local-tts-mcp.py"
assert local["env"]["TTS_MODELS_DIR"] == "/models/neutts-mini-1"
assert local["env"]["TTS_DEFAULT_VOICE"] == "lucia"
assert local["env"]["NEUTTS_TELEMETRY"] == "0"
assert servers["edge-tts"]["enabled"] is False
PY
    then
      pass "local-tts: existing config.json gains local-tts and disables edge-tts"
    else
      fail "local-tts: existing config.json gains local-tts and disables edge-tts" "rc=$rc"
    fi

    # Second run is a no-op: no new backup, same bytes.
    before="$(snapshot "$scratch")"
    (
      set -u
      # shellcheck source=/dev/null
      source "$DOODBA_SCRIPT"
      TTS_READY=1
      patch_config_json_tts "$scratch/config.json"
    ) >/dev/null 2>&1
    after="$(snapshot "$scratch")"
    if [ "$before" = "$after" ]; then
      pass "local-tts: config patch is a no-op on re-run (no new backup)"
    else
      fail "local-tts: config patch is a no-op on re-run (no new backup)" "tree changed on re-run"
    fi

    # Without a ready model: local-tts is NOT added, edge-tts stays enabled,
    # and the file is left byte-identical (a later run retries the download).
    scratch="$TMP_ROOT/tts-config-fallback"
    mkdir -p "$scratch"
    cat > "$scratch/config.json" <<'JSON'
{"tools": {"mcp": {"servers": {"edge-tts": {"enabled": true, "command": "edge-tts-mcp.py", "args": []}}}}}
JSON
    (
      set -u
      # shellcheck source=/dev/null
      source "$DOODBA_SCRIPT"
      # shellcheck disable=SC2034  # read by the sourced patch_config_json_tts
      TTS_READY=0
      patch_config_json_tts "$scratch/config.json"
    ) >/dev/null 2>&1
    if python3 - "$scratch/config.json" <<'PY'
import json, sys
cfg = json.load(open(sys.argv[1], encoding="utf-8"))
servers = cfg["tools"]["mcp"]["servers"]
assert "local-tts" not in servers, "local-tts added without a ready model"
assert servers["edge-tts"]["enabled"] is True, "edge-tts disabled without a ready model"
assert cfg["gateway"]["host"] == "0.0.0.0", "gateway.host not opened for the Odoo webhook"
PY
    then
      pass "local-tts: model not ready -> no local-tts, edge-tts stays on, gateway opened"
    else
      fail "local-tts: model not ready -> no local-tts, edge-tts stays on, gateway opened" "unexpected config"
    fi

    # Operator switched the site to edge-tts: the installer must respect it.
    scratch="$TMP_ROOT/tts-config-switch"
    mkdir -p "$scratch"
    cat > "$scratch/config.json" <<'JSON'
{
  "tools": {
    "mcp": {
      "servers": {
        "local-tts": { "enabled": false, "command": "local-tts-mcp.py", "args": [], "env": { "TTS_DEFAULT_VOICE": "carmen" } },
        "edge-tts": { "enabled": true, "command": "edge-tts-mcp.py", "args": [] }
      }
    }
  }
}
JSON
    (
      set -u
      # shellcheck source=/dev/null
      source "$DOODBA_SCRIPT"
      # shellcheck disable=SC2034  # read by the sourced patch_config_json_tts
      TTS_READY=1
      patch_config_json_tts "$scratch/config.json"
    ) >/dev/null 2>&1
    if python3 - "$scratch/config.json" <<'PY'
import json, sys
servers = json.load(open(sys.argv[1], encoding="utf-8"))["tools"]["mcp"]["servers"]
assert servers["local-tts"]["enabled"] is False, "installer flipped local-tts back on"
assert servers["edge-tts"]["enabled"] is True, "installer disabled the chosen edge-tts"
assert servers["local-tts"]["env"]["TTS_DEFAULT_VOICE"] == "carmen", "operator voice overwritten"
assert servers["local-tts"]["env"]["TTS_LANGUAGE"] == "es", "missing env key not filled"
assert servers["local-tts"]["env"]["NEUTTS_TELEMETRY"] == "0"
assert json.load(open(sys.argv[1], encoding="utf-8"))["gateway"]["host"] == "0.0.0.0"
PY
    then
      pass "local-tts: operator's engine choice and voice survive a re-run"
    else
      fail "local-tts: operator's engine choice and voice survive a re-run" "flags or env overwritten"
    fi
  else
    pass "local-tts: python3 absent, config patch assertions skipped"
  fi

  # --- --dry-run announces the local TTS (and --no-tts opts out)
  scratch="$TMP_ROOT/tts-dryrun"
  make_fake_doodba_project "$scratch/project" "18.0" >/dev/null
  out="$( cd "$scratch/project" && bash "$DOODBA_SCRIPT" --dry-run --yes --odoo-version 18.0 2>&1 )"
  if printf '%s' "$out" | grep -q 'Local TTS:      enabled'; then
    pass "local-tts: --dry-run announces local TTS enabled by default"
  else
    fail "local-tts: --dry-run announces local TTS enabled by default" "$(printf '%s' "$out" | grep -i 'local tts' | head -1)"
  fi
  out="$( cd "$scratch/project" && bash "$DOODBA_SCRIPT" --dry-run --yes --odoo-version 18.0 --no-tts 2>&1 )"
  if printf '%s' "$out" | grep -q 'Local TTS:      disabled'; then
    pass "local-tts: --no-tts disables it in --dry-run"
  else
    fail "local-tts: --no-tts disables it in --dry-run" "$(printf '%s' "$out" | grep -i 'local tts' | head -1)"
  fi
}

# ============================================================================
# NRA-6983 — TinyASR local STT models (installer wiring)
# ============================================================================
test_tinyasr_wiring() {
  local scratch rc sha out before after

  # --- ensure_stt_model_file: download the .gz, unpack it and verify the
  # --- sha256 of the UNPACKED file (what libtinyasr actually loads).
  scratch="$TMP_ROOT/stt-models"
  mkdir -p "$scratch/src"
  printf 'tinyasr-pack-bytes\n' > "$scratch/src/en-es-it-pt.tzf"
  gzip -c "$scratch/src/en-es-it-pt.tzf" > "$scratch/src/en-es-it-pt.tzf.gz"
  sha="$(sha256_of "$scratch/src/en-es-it-pt.tzf")"

  # shellcheck disable=SC2016  # the child bash expands its own $1..$5
  env TINYASR_MODELS_BASE_URL="file://$scratch/src" bash -c '
    set -u
    # shellcheck source=/dev/null
    source "$1"
    ensure_stt_model_file "$2" "$3" "$4" "$5"
  ' _ "$DOODBA_SCRIPT" "en-es-it-pt.tzf.gz" "en-es-it-pt.tzf" "$sha" "$scratch/models" >/dev/null 2>&1; rc=$?
  if [ "$rc" -eq 0 ] && cmp -s "$scratch/src/en-es-it-pt.tzf" "$scratch/models/en-es-it-pt.tzf"; then
    pass "tinyasr: model downloaded, unpacked and sha256 verified"
  else
    fail "tinyasr: model downloaded, unpacked and sha256 verified" "rc=$rc"
  fi

  # A file already on disk with the right hash is not downloaded again: make
  # the source unreadable and the call must still succeed.
  mv "$scratch/src/en-es-it-pt.tzf.gz" "$scratch/src/moved-away.gz"
  # shellcheck disable=SC2016  # the child bash expands its own $1..$5
  env TINYASR_MODELS_BASE_URL="file://$scratch/src" bash -c '
    set -u
    # shellcheck source=/dev/null
    source "$1"
    ensure_stt_model_file "$2" "$3" "$4" "$5"
  ' _ "$DOODBA_SCRIPT" "en-es-it-pt.tzf.gz" "en-es-it-pt.tzf" "$sha" "$scratch/models" >/dev/null 2>&1; rc=$?
  if [ "$rc" -eq 0 ] && [ ! -e "$scratch/models/en-es-it-pt.tzf.part" ] && [ ! -e "$scratch/models/en-es-it-pt.tzf.gz.part" ]; then
    pass "tinyasr: existing model with right hash is kept (no re-download)"
  else
    fail "tinyasr: existing model with right hash is kept (no re-download)" "rc=$rc"
  fi

  # Corrupted source: the download is discarded and nothing is left behind.
  printf 'tampered-bytes\n' > "$scratch/src/other.tzf"
  gzip -c "$scratch/src/other.tzf" > "$scratch/src/en-es-it-pt.tzf.gz"
  # shellcheck disable=SC2016  # the child bash expands its own $1..$5
  env TINYASR_MODELS_BASE_URL="file://$scratch/src" bash -c '
    set -u
    # shellcheck source=/dev/null
    source "$1"
    ensure_stt_model_file "$2" "$3" "$4" "$5"
  ' _ "$DOODBA_SCRIPT" "en-es-it-pt.tzf.gz" "en-es-it-pt.tzf" "$sha" "$scratch/models-bad" >/dev/null 2>&1; rc=$?
  if [ "$rc" -ne 0 ] && [ ! -e "$scratch/models-bad/en-es-it-pt.tzf" ] && [ ! -e "$scratch/models-bad/en-es-it-pt.tzf.part" ] && [ ! -e "$scratch/models-bad/en-es-it-pt.tzf.gz.part" ]; then
    pass "tinyasr: checksum mismatch discards the file leaving no residue"
  else
    fail "tinyasr: checksum mismatch discards the file leaving no residue" "rc=$rc"
  fi

  # --- patch_config_json_stt: fills TINYASR_MODELS_DIR into the whisper-stt
  # --- env, idempotently, respecting an operator-set value.
  if command -v python3 >/dev/null 2>&1; then
    scratch="$TMP_ROOT/stt-config"
    mkdir -p "$scratch"
    cat > "$scratch/config.json" <<'JSON'
{
  "tools": {
    "mcp": {
      "enabled": true,
      "servers": {
        "whisper-stt": { "enabled": true, "command": "whisper-stt-mcp.py", "args": [], "env": { "PYTHONUNBUFFERED": "1" } },
        "edge-tts": { "enabled": true, "command": "edge-tts-mcp.py", "args": [], "env": {} }
      }
    }
  }
}
JSON
    (
      set -u
      # shellcheck source=/dev/null
      source "$DOODBA_SCRIPT"
      patch_config_json_stt "$scratch/config.json"
    ) >/dev/null 2>&1; rc=$?
    if [ "$rc" -eq 0 ] && python3 - "$scratch/config.json" <<'PY'
import json, sys
cfg = json.load(open(sys.argv[1], encoding="utf-8"))
env = cfg["tools"]["mcp"]["servers"]["whisper-stt"]["env"]
assert env["TINYASR_MODELS_DIR"] == "/models/tinyasr", env
PY
    then
      pass "tinyasr: config.json patched with TINYASR_MODELS_DIR"
    else
      fail "tinyasr: config.json patched with TINYASR_MODELS_DIR" "rc=$rc"
    fi

    # Re-run with an operator-set value: it must survive untouched.
    python3 - "$scratch/config.json" <<'PY'
import json, sys
path = sys.argv[1]
cfg = json.load(open(path, encoding="utf-8"))
cfg["tools"]["mcp"]["servers"]["whisper-stt"]["env"]["TINYASR_MODELS_DIR"] = "/opt/custom/tinyasr"
with open(path, "w", encoding="utf-8") as fh:
    json.dump(cfg, fh, indent=2)
PY
    (
      set -u
      # shellcheck source=/dev/null
      source "$DOODBA_SCRIPT"
      patch_config_json_stt "$scratch/config.json"
    ) >/dev/null 2>&1; rc=$?
    if [ "$rc" -eq 0 ] && python3 - "$scratch/config.json" <<'PY'
import json, sys
cfg = json.load(open(sys.argv[1], encoding="utf-8"))
env = cfg["tools"]["mcp"]["servers"]["whisper-stt"]["env"]
assert env["TINYASR_MODELS_DIR"] == "/opt/custom/tinyasr", env
PY
    then
      pass "tinyasr: operator-set TINYASR_MODELS_DIR survives a re-run"
    else
      fail "tinyasr: operator-set TINYASR_MODELS_DIR survives a re-run" "rc=$rc or value overwritten"
    fi

    # No whisper-stt server entry: the file is left untouched, rc 0.
    scratch="$TMP_ROOT/stt-config-noserver"
    mkdir -p "$scratch"
    printf '{\n  "tools": { "mcp": { "enabled": true, "servers": {} } }\n}\n' > "$scratch/config.json"
    before="$(cksum < "$scratch/config.json")"
    (
      set -u
      # shellcheck source=/dev/null
      source "$DOODBA_SCRIPT"
      patch_config_json_stt "$scratch/config.json"
    ) >/dev/null 2>&1; rc=$?
    after="$(cksum < "$scratch/config.json")"
    if [ "$rc" -eq 0 ] && [ "$before" = "$after" ]; then
      pass "tinyasr: config without whisper-stt is left untouched"
    else
      fail "tinyasr: config without whisper-stt is left untouched" "rc=$rc"
    fi
  else
    pass "tinyasr: python3 absent, config patch assertions skipped"
  fi

  # --- --dry-run announces the local STT models (and --no-stt opts out)
  scratch="$TMP_ROOT/stt-dryrun"
  make_fake_doodba_project "$scratch/project" "18.0" >/dev/null
  out="$( cd "$scratch/project" && bash "$DOODBA_SCRIPT" --dry-run --yes --odoo-version 18.0 2>&1 )"
  if printf '%s' "$out" | grep -q 'Local STT:' && printf '%s' "$out" | grep -q 'TinyASR'; then
    pass "tinyasr: --dry-run announces local STT enabled by default"
  else
    fail "tinyasr: --dry-run announces local STT enabled by default" "$(printf '%s' "$out" | grep -i 'stt\|tinyasr' | head -2)"
  fi
  out="$( cd "$scratch/project" && bash "$DOODBA_SCRIPT" --dry-run --yes --odoo-version 18.0 --no-stt 2>&1 )"
  rc=$?
  if [ "$rc" -eq 0 ] && printf '%s' "$out" | grep -q 'Local STT:      disabled'; then
    pass "tinyasr: --no-stt disables it in --dry-run"
  else
    fail "tinyasr: --no-stt disables it in --dry-run" "rc=$rc"
  fi

  # --- The post-build verification hint must be an invocable compose form.
  # --- `docker compose -f odooclaw.yaml run --rm odooclaw ...` fails with
  # --- `service "odooclaw" depends on undefined service "odoo"` (the odoo
  # --- service lives in devel.yaml/prod.yaml), and --no-deps alone does NOT
  # --- help: the validation happens at project load. Measured with a minimal
  # --- repro: odooclaw.yaml-only -> rc 1; `-f prod.yaml` (include resolves
  # --- odoo) + --no-deps -> rc 0 without starting the dependencies.
  out="$(
    set -u
    # shellcheck source=/dev/null
    source "$DOODBA_SCRIPT"
    # shellcheck disable=SC2034  # read by the sourced stt_warmup_or_hint
    STT_READY=1
    # shellcheck disable=SC2034  # read by the sourced stt_warmup_or_hint
    TINYASR_BIN=""
    stt_warmup_or_hint
  )"
  if printf '%s' "$out" | grep -q -- '-f prod.yaml -f odooclaw.yaml run --rm --no-deps'; then
    pass "tinyasr: post-build hint uses an invocable compose form (--no-deps + stack file)"
  else
    fail "tinyasr: post-build hint uses an invocable compose form (--no-deps + stack file)" "$(printf '%s' "$out" | grep -i 'docker compose' | head -1)"
  fi
}


test_odoo_token_provisioning() {
  local scratch out webhook reply
  scratch="$TMP_ROOT/odoo-tokens"
  mkdir -p "$scratch/.docker" "$scratch/odooclaw/config"

  # First run with no files: two fresh, different hex secrets.
  out="$( cd "$scratch" && bash -c '
    set -u
    # shellcheck source=/dev/null
    source "$1"
    seed_odoo_tokens
    printf "%s %s" "$CFG_ODOO_WEBHOOK_TOKEN" "$CFG_ODOO_REPLY_TOKEN"
  ' _ "$DOODBA_SCRIPT" )"
  webhook="${out%% *}"
  reply="${out#* }"
  if [ "${#webhook}" -eq 48 ] && [ "${#reply}" -eq 48 ] && [ "$webhook" != "$reply" ]; then
    pass "tokens: installer generates two 48-char secrets for webhook and reply"
  else
    fail "tokens: installer generates two 48-char secrets for webhook and reply" "got ${#webhook}/${#reply}"
  fi

  # Re-run keeps the existing values written in .docker/odoo.env.
  cat > "$scratch/.docker/odoo.env" <<EOF
ODOOCLAW_WEBHOOK_TOKEN=$webhook
ODOOCLAW_REPLY_TOKEN=$reply
EOF
  out="$( cd "$scratch" && bash -c '
    set -u
    # shellcheck source=/dev/null
    source "$1"
    seed_odoo_tokens
    printf "%s %s" "$CFG_ODOO_WEBHOOK_TOKEN" "$CFG_ODOO_REPLY_TOKEN"
  ' _ "$DOODBA_SCRIPT" )"
  if [ "$out" = "$webhook $reply" ]; then
    pass "tokens: re-run reuses the secrets already in .docker/odoo.env"
  else
    fail "tokens: re-run reuses the secrets already in .docker/odoo.env" "values changed"
  fi

  # Existing config.json webhook_token is adopted when the env has none.
  rm -f "$scratch/.docker/odoo.env"
  cat > "$scratch/odooclaw/config/config.json" <<'JSON'
{"channels": {"odoo": {"enabled": true, "webhook_token": "existing-token"}}}
JSON
  out="$( cd "$scratch" && bash -c '
    set -u
    # shellcheck source=/dev/null
    source "$1"
    seed_odoo_tokens
    printf "%s %s" "$CFG_ODOO_WEBHOOK_TOKEN" "$CFG_ODOO_REPLY_TOKEN"
  ' _ "$DOODBA_SCRIPT" )"
  webhook="${out%% *}"
  if [ "$webhook" = "existing-token" ]; then
    pass "tokens: webhook token already in config.json is kept"
  else
    fail "tokens: webhook token already in config.json is kept" "got $webhook"
  fi

  # The config patch fills channels.odoo.webhook_token when it is missing.
  scratch="$TMP_ROOT/odoo-tokens-config"
  mkdir -p "$scratch"
  cat > "$scratch/config.json" <<'JSON'
{"channels": {"odoo": {"enabled": true}}, "tools": {"mcp": {"servers": {}}}}
JSON
  if (
    set -u
    # shellcheck source=/dev/null
    source "$DOODBA_SCRIPT"
    # shellcheck disable=SC2034  # read by the sourced patch_config_json_tts
    TTS_READY=0
    # shellcheck disable=SC2034  # read by the sourced patch_config_json_tts
    CFG_ODOO_WEBHOOK_TOKEN="patched-token"
    patch_config_json_tts "$scratch/config.json"
  ) >/dev/null 2>&1 && python3 - "$scratch/config.json" <<'PY'
import json, sys
cfg = json.load(open(sys.argv[1], encoding="utf-8"))
assert cfg["channels"]["odoo"]["webhook_token"] == "patched-token"
PY
  then
    pass "tokens: existing config.json gains channels.odoo.webhook_token"
  else
    fail "tokens: existing config.json gains channels.odoo.webhook_token" "token not written"
  fi

  # An operator-set token in config.json is not overwritten.
  python3 - "$scratch/config.json" <<'PY'
import json, sys
path = sys.argv[1]
cfg = json.load(open(path, encoding="utf-8"))
cfg["channels"]["odoo"]["webhook_token"] = "operator-token"
json.dump(cfg, open(path, "w", encoding="utf-8"), indent=2)
PY
  if (
    set -u
    # shellcheck source=/dev/null
    source "$DOODBA_SCRIPT"
    # shellcheck disable=SC2034
    TTS_READY=0
    # shellcheck disable=SC2034
    CFG_ODOO_WEBHOOK_TOKEN="patched-token"
    patch_config_json_tts "$scratch/config.json"
  ) >/dev/null 2>&1 && python3 - "$scratch/config.json" <<'PY'
import json, sys
cfg = json.load(open(sys.argv[1], encoding="utf-8"))
assert cfg["channels"]["odoo"]["webhook_token"] == "operator-token"
PY
  then
    pass "tokens: operator-set webhook_token survives the patch"
  else
    fail "tokens: operator-set webhook_token survives the patch" "token overwritten"
  fi
}

# ============================================================================
# Run everything
# ============================================================================
echo "== OdooClaw installer test harness =="
echo "doodba: $DOODBA_SCRIPT"
echo "native: $NATIVE_SCRIPT"
echo

test_cli_contract "install_doodba" "$DOODBA_SCRIPT"
test_cli_contract "install_native" "$NATIVE_SCRIPT"
test_dry_run_no_write "install_doodba" "$DOODBA_SCRIPT"
test_dry_run_no_write "install_native" "$NATIVE_SCRIPT"
test_negative_paths
test_compose_include_idempotent
test_local_tts_wiring
test_tinyasr_wiring
test_odoo_token_provisioning
test_native_addons_path_idempotent
test_native_uninstall_reverts
test_patch_preserves_mode
test_mutation_self_check "install_doodba" "$DOODBA_SCRIPT"
test_mutation_self_check "install_native" "$NATIVE_SCRIPT"

echo
echo "passed=$PASS_COUNT failed=$FAIL_COUNT"
if [ "$FAIL_COUNT" -gt 0 ]; then
  echo "RESULT: RED"
  exit 1
fi
echo "RESULT: GREEN ($PASS_COUNT tests)"
exit 0