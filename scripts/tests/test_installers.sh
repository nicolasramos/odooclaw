#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# test_installers.sh — test harness for the OdooClaw installers (NRA-6291)
#
# Covers the acceptance criteria that can be checked without a live Odoo:
#   AC1  CLI contract: --help / --version / unknown flag exit codes
#   AC2  --dry-run creates and modifies nothing
#   AC3  compose-include integration is idempotent (unit level)
#   AC8  gateway config wiring in the generated files (bind address, reply
#        token, anthropic provider slots) — verify FAIL 2026-12-15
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
# shellcheck disable=SC2317,SC2329  # invoked indirectly via the EXIT trap below (newer shellcheck numbers it SC2317)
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
# NRA-6291 follow-up (UX review NRA-6305): documented commands must work
# verbatim — the revert hint and the README blocks are user-facing contracts
# ============================================================================

# The installer is commonly run via `bash <(curl -sL ...)`, which leaves no
# local install_native.sh on disk. A hint (or doc) telling the user to run
# `bash install_native.sh --uninstall` therefore exits 127. The printed hint
# must use the process-substitution form, which was measured working
# (exit 0, full restore) against the merged main on 2026-12-13.
test_uninstall_hint_curl_form() {
  if grep -q 'bash install_native\.sh --uninstall' "$NATIVE_SCRIPT"; then
    fail "native uninstall hint: works after a curl install" \
      "found 'bash install_native.sh --uninstall' — no such file after a process-substitution install (exit 127)"
    return
  fi
  if grep -q 'raw.githubusercontent.com/nicolasramos/odooclaw/main/scripts/install_native.sh) --uninstall' "$NATIVE_SCRIPT"; then
    pass "native uninstall hint: works after a curl install (process-substitution form)"
  else
    fail "native uninstall hint: works after a curl install" \
      "no process-substitution --uninstall hint found in $NATIVE_SCRIPT"
  fi
}

# The README "Installation in Odoo" blocks are meant to be copy-pasted.
# With --yes the installers require ODOO_PASSWORD and OPENAI_API_KEY (or
# ODOOCLAW_LLM_API_KEY) and fail with exit 1 — after copying the gateway
# tree — when those are missing. Every documented --yes block must carry them.
test_readme_yes_blocks_have_secrets() {
  local readme="$REPO_ROOT/README.md" section
  if [ ! -f "$readme" ]; then
    fail "README install blocks: carry required secrets" "no README at $readme"
    return
  fi
  section="$(sed -n '/^### Installation in Odoo$/,/^Manual route/p' "$readme")"
  if [ -z "$section" ]; then
    fail "README install blocks: carry required secrets" \
      "could not extract the 'Installation in Odoo' section"
    return
  fi
  local missing="" pw_keys key_hits blocks
  # Each documented --yes block must carry the secrets: require at least one
  # occurrence per block, not a single mention somewhere in the section.
  blocks="$(printf '%s' "$section" | grep -c -- '--yes --odoo-version')"
  pw_keys="$(printf '%s' "$section" | grep -c 'ODOO_PASSWORD')"
  key_hits="$(printf '%s' "$section" | grep -c 'OPENAI_API_KEY')"
  [ "$blocks" -ge 2 ] || missing="${missing} yes_blocks=$blocks(expected>=2)"
  [ "$pw_keys" -ge "$blocks" ] || missing="${missing} ODOO_PASSWORD x${pw_keys}"
  [ "$key_hits" -ge "$blocks" ] || missing="${missing} OPENAI_API_KEY x${key_hits}"
  if [ -z "$missing" ]; then
    pass "README install blocks: carry required secrets ($blocks --yes blocks)"
  else
    fail "README install blocks: carry required secrets" "missing:${missing}"
  fi
}

# README internal consistency (NRA-6381, r2 blocker): the odoo-addons branch
# `19.0` hosts the Odoo 20 port since 2026-12-13 (manifest 20.0.1.9.0 on both
# `19.0` and `20.0`, verified live). The support matrix further down the
# README says so; no other passage may claim Odoo 19 as a cleanly supported
# version. Mechanical guards: no "16.0/17.0/18.0/19.0" claims, no 19 in the
# Odoo badge.
test_readme_no_stale_odoo19_claims() {
  local readme="$REPO_ROOT/README.md" stale badge
  if [ ! -f "$readme" ]; then
    fail "README version claims: consistent with the support matrix" "no README at $readme"
    return
  fi
  stale="$(grep -n '16\.0/17\.0/18\.0/19\.0' "$readme")"
  if [ -n "$stale" ]; then
    fail "README version claims: consistent with the support matrix" \
      "stale 16.0/17.0/18.0/19.0 claim(s): $(printf '%s' "$stale" | head -3)"
    return
  fi
  badge="$(grep -n 'logo=odoo' "$readme")"
  if printf '%s' "$badge" | grep -q '19'; then
    fail "README version claims: consistent with the support matrix" \
      "Odoo badge still advertises 19: $badge"
    return
  fi
  pass "README version claims: consistent with the support matrix (no stale 19)"
}

# The version-table row for Odoo 19 must tell the truth about the repurposed
# branch (AC5: documentation says exactly what happens), not present branch
# `19.0` as the current home of a true Odoo 19 module set.
test_readme_odoo19_row_acknowledges_repurpose() {
  local readme="$REPO_ROOT/README.md" row
  if [ ! -f "$readme" ]; then
    fail "README version table: Odoo 19 row acknowledges the repurpose" "no README at $readme"
    return
  fi
  row="$(grep -m1 '^| \*\*Odoo 19\*\*' "$readme")"
  if [ -z "$row" ]; then
    fail "README version table: Odoo 19 row acknowledges the repurpose" \
      "no '| **Odoo 19** |' row found in the version table"
    return
  fi
  if ! printf '%s' "$row" | grep -q 'Odoo 20'; then
    fail "README version table: Odoo 19 row acknowledges the repurpose" \
      "row does not mention the Odoo 20 port: $row"
    return
  fi
  pass "README version table: Odoo 19 row acknowledges the repurpose"
}

# account_dynamic_rules is NOT ported to Odoo 20: on odoo-addons @20.0 its
# manifest still says 19.0.1.0.3 with the phantom account_fiscal_position
# dependency, and the upstream README @20.0 states "not ported to 20.0"
# in writing (branch note + module table). Any README line that mentions
# account_dynamic_rules next to an Odoo 20 claim must say "not ported"
# (NRA-6406, r3 UX blocker: AC5 again).
test_readme_account_dynamic_rules_20_honest() {
  local readme="$REPO_ROOT/README.md" bad
  if [ ! -f "$readme" ]; then
    fail "README account_dynamic_rules: Odoo 20 claims honest" "no README at $readme"
    return
  fi
  bad="$(grep -n 'account_dynamic_rules' "$readme" | grep -E '20\.0|Odoo 20' | grep -v 'not ported')"
  if [ -n "$bad" ]; then
    fail "README account_dynamic_rules: Odoo 20 claims honest" \
      "line(s) mention Odoo 20 without 'not ported': $bad"
    return
  fi
  pass "README account_dynamic_rules: Odoo 20 claims honest (every 20.x mention says not ported)"
}

# ============================================================================
# AC8 — native installer wires the gateway bind address and reply token
# (verify FAIL 2026-12-15 D1/D5: the gateway binds 127.0.0.1:18790 by
# default, so the published compose port answers "connection refused"; and
# the module controller is default-deny until the Odoo parameter
# odooclaw.reply_token matches the gateway's ODOOCLAW_REPLY_TOKEN)
# ============================================================================
test_native_gateway_env_wiring() {
  local scratch rc env compose published tok errs
  scratch="$TMP_ROOT/native-gateway-env"
  mkdir -p "$scratch/addons/mail_bot_odooclaw" "$scratch/gateway"
  printf 'addons_path = /srv/odoo/addons\n' > "$scratch/odoo.conf"
  # The fake install runs in ONE `bash -c` process: the installer is sourced
  # first (its top level resets ODOO_CONF/ADDONS_DIR/...), then the test
  # variables are plain shell assignments — the phases run in the same shell
  # and see them, no export needed. This also keeps shellcheck's SC2030/SC2031
  # ("modification is local to subshell") quiet: CI runs shellcheck bare and
  # the sourced script's top-level assignments otherwise register as an
  # "outer scope" for the exports.
  bash -c '
    set -u
    cd "$1" || exit 1
    # shellcheck source=/dev/null
    source "$2"
    ODOO_PASSWORD="dummy-pass"
    OPENAI_API_KEY="dummy-key"
    ODOO_CONF="$1/odoo.conf"
    ADDONS_DIR="$1/addons"
    ADDONS_DIR_ABS="$1/addons"
    GATEWAY_DIR="$1/gateway"
    WEBHOOK_PORT=18790
    ODOO_URL="http://host.docker.internal:8069"
    ODOO_VERSION="18.0"
    COPIED_PATHS=""
    phase_configure >/dev/null 2>&1
    phase_patch_conf_and_generate >/dev/null 2>&1
  ' _ "$scratch" "$NATIVE_SCRIPT" > "$TMP_ROOT/native-gateway-env.out" 2>&1; rc=$?
  env="$scratch/odooclaw-native.env"
  compose="$scratch/odooclaw-native.yaml"
  published="$(grep -oE '127\.0\.0\.1:[0-9]+:[0-9]+' "$compose" 2>/dev/null | head -1)"
  tok="$(grep -m1 '^ODOOCLAW_REPLY_TOKEN=' "$env" 2>/dev/null | cut -d= -f2-)"
  errs=""
  [ "$rc" -eq 0 ] || errs="${errs} generation rc=$rc;"
  grep -q '^ODOOCLAW_GATEWAY_HOST=0.0.0.0$' "$env" 2>/dev/null || errs="${errs} env: no ODOOCLAW_GATEWAY_HOST=0.0.0.0;"
  grep -q '^ODOOCLAW_GATEWAY_PORT=18790$' "$env" 2>/dev/null || errs="${errs} env: no ODOOCLAW_GATEWAY_PORT=18790;"
  [ "$published" = "127.0.0.1:18790:18790" ] || errs="${errs} compose publish='$published' (want 127.0.0.1:18790:18790);"
  if [ "${#tok}" -eq 64 ] && printf '%s' "$tok" | grep -qE '^[0-9a-f]{64}$'; then
    : # token ok
  else
    errs="${errs} env: no 64-hex ODOOCLAW_REPLY_TOKEN (len=${#tok});"
  fi
  if [ -z "$errs" ]; then
    pass "native env: gateway binds 0.0.0.0:18790 == compose publish + 64-hex reply token (AC8)"
  else
    fail "native env: gateway binds 0.0.0.0:18790 == compose publish + 64-hex reply token (AC8)" \
      "$errs out=$(tail -c 200 "$TMP_ROOT/native-gateway-env.out")"
  fi
}

# ============================================================================
# AC8 — anthropic provider: default model must exist in the gateway model
# registry (verify D2: claude-sonnet-4-20250514 is in no ModelList, so
# GetModelConfig kills startup) and the provider env slots must be wired
# (ConvertProvidersToModelList needs ODOOCLAW_PROVIDERS_ANTHROPIC_* to
# produce an anthropic entry at all)
# ============================================================================
test_native_anthropic_provider_wiring() {
  local scratch rc env model base errs
  local defaults="$REPO_ROOT/odooclaw/pkg/config/defaults.go"
  scratch="$TMP_ROOT/native-anthropic"
  mkdir -p "$scratch/addons/mail_bot_odooclaw" "$scratch/gateway"
  printf 'addons_path = /srv/odoo/addons\n' > "$scratch/odoo.conf"
  model="$( cd "$scratch" && set -u
    # shellcheck source=/dev/null
    source "$NATIVE_SCRIPT"
    llm_provider_defaults anthropic
    printf '%s' "$DEFAULT_MODEL" )"
  base="$( cd "$scratch" && set -u
    # shellcheck source=/dev/null
    source "$NATIVE_SCRIPT"
    llm_provider_defaults anthropic
    printf '%s' "$DEFAULT_BASE" )"
  errs=""
  [ -n "$model" ] || errs="${errs} no DEFAULT_MODEL for anthropic;"
  [ -n "$base" ] || errs="${errs} no DEFAULT_BASE for anthropic;"
  if [ -n "$model" ]; then
    grep -q "ModelName: \"${model}\"" "$defaults" 2>/dev/null \
      || errs="${errs} anthropic default model '$model' not in defaults.go ModelList;"
  fi
  # Same one-process `bash -c` pattern as test_native_gateway_env_wiring —
  # plain assignments, no exports, no SC2030/SC2031 surface.
  bash -c '
    set -u
    cd "$1" || exit 1
    # shellcheck source=/dev/null
    source "$2"
    ODOO_PASSWORD="dummy-pass"
    OPENAI_API_KEY="dummy-key"
    ODOOCLAW_LLM_PROVIDER="anthropic"
    ODOO_CONF="$1/odoo.conf"
    ADDONS_DIR="$1/addons"
    ADDONS_DIR_ABS="$1/addons"
    GATEWAY_DIR="$1/gateway"
    WEBHOOK_PORT=18790
    ODOO_URL="http://host.docker.internal:8069"
    ODOO_VERSION="18.0"
    COPIED_PATHS=""
    phase_configure >/dev/null 2>&1
    phase_patch_conf_and_generate >/dev/null 2>&1
  ' _ "$scratch" "$NATIVE_SCRIPT" > "$TMP_ROOT/native-anthropic.out" 2>&1; rc=$?
  [ "$rc" -eq 0 ] || errs="${errs} anthropic generation rc=$rc;"
  env="$scratch/odooclaw-native.env"
  # shellcheck disable=SC2016  # the literal ${OPENAI_*} must NOT expand — that is the wiring under test
  grep -qF 'ODOOCLAW_PROVIDERS_ANTHROPIC_API_KEY=${OPENAI_API_KEY}' "$env" 2>/dev/null \
    || errs="${errs} env: no ODOOCLAW_PROVIDERS_ANTHROPIC_API_KEY wiring;"
  # shellcheck disable=SC2016  # literal ${OPENAI_API_BASE} reference, expanded by docker compose at runtime
  grep -qF 'ODOOCLAW_PROVIDERS_ANTHROPIC_API_BASE=${OPENAI_API_BASE}' "$env" 2>/dev/null \
    || errs="${errs} env: no ODOOCLAW_PROVIDERS_ANTHROPIC_API_BASE wiring;"
  if [ -n "$model" ]; then
    grep -q "^ODOOCLAW_AGENTS_DEFAULTS_MODEL=${model}$" "$env" 2>/dev/null \
      || errs="${errs} env: AGENTS_DEFAULTS_MODEL != registry-resolvable model;"
  fi
  if [ -z "$errs" ]; then
    pass "native anthropic: registry-resolvable default model + provider env wiring (D2)"
  else
    fail "native anthropic: registry-resolvable default model + provider env wiring (D2)" \
      "$errs out=$(tail -c 200 "$TMP_ROOT/native-anthropic.out")"
  fi
}

# ============================================================================
# AC8 — doodba generator: the gateway bind keys must reach BOTH .docker/odoo.env
# and the compose environment list (verify D4: same 127.0.0.1 bind defect as
# native; compose `environment:` wins over env_file, so both need the keys)
# and the anthropic default model must be registry-resolvable (D2).
# Static guards: the doodba path is not the E2E blocker path and a full
# functional run would need a whole fake Doodba project.
# ============================================================================
test_doodba_gateway_bind_and_anthropic() {
  local s="$DOODBA_SCRIPT" model errs=""
  local defaults="$REPO_ROOT/odooclaw/pkg/config/defaults.go"
  # env block appended to .docker/odoo.env
  grep -q 'echo "ODOOCLAW_GATEWAY_HOST=0.0.0.0"' "$s" \
    || errs="${errs} env block: no ODOOCLAW_GATEWAY_HOST=0.0.0.0;"
  grep -q 'echo "ODOOCLAW_GATEWAY_PORT=18790"' "$s" \
    || errs="${errs} env block: no ODOOCLAW_GATEWAY_PORT=18790;"
  # compose environment list (quoted heredoc — compose-time literals)
  grep -qF -- '- ODOOCLAW_GATEWAY_HOST=0.0.0.0' "$s" \
    || errs="${errs} compose: no '- ODOOCLAW_GATEWAY_HOST=0.0.0.0' entry;"
  grep -qF -- '- ODOOCLAW_GATEWAY_PORT=18790' "$s" \
    || errs="${errs} compose: no '- ODOOCLAW_GATEWAY_PORT=18790' entry;"
  # anthropic default model must exist in the gateway registry
  model="$( cd "$TMP_ROOT" && set -u
    # shellcheck source=/dev/null
    source "$s"
    llm_provider_defaults anthropic
    printf '%s' "$DEFAULT_MODEL" )"
  if [ -z "$model" ]; then
    errs="${errs} no DEFAULT_MODEL for anthropic;"
  elif ! grep -q "ModelName: \"${model}\"" "$defaults" 2>/dev/null; then
    errs="${errs} anthropic default model '$model' not in defaults.go ModelList;"
  fi
  if [ -z "$errs" ]; then
    pass "doodba: gateway bind keys in env block + compose, anthropic model in registry (D1/D2/D4)"
  else
    fail "doodba: gateway bind keys in env block + compose, anthropic model in registry (D1/D2/D4)" "$errs"
  fi
}

# ============================================================================
# AC8 r6 — the native auto-config must talk to the HOST-side Odoo.
# ODOO_URL is the container-side address (host.docker.internal...), which
# does not resolve on a Linux host, so the XML-RPC auto-config always
# ended in "skipped" (r5 UX blocker, measured live on .21). The installer
# must derive a host-side URL (127.0.0.1:<port>) for its OWN calls while
# the gateway keeps the container-side one.
# ============================================================================
test_native_post_install_host_url() {
  local out rc urlfile u1 u2 u3 errs
  urlfile="$TMP_ROOT/hosturl.txt"
  out="$( bash -c '
    set -u
    URLFILE="$2"
    source "$1"
    # Stub the XML-RPC helper: capture the URL it would be called with.
    set_odoo_reply_token() { printf '%s' "$1" > "$URLFILE"; echo SET_OK; }
    ODOO_URL="http://host.docker.internal:8069"
    CFG_ODOO_DB="testdb"
    CFG_ODOO_USER="admin"
    CFG_ODOO_PASS="dummy-pass"
    CFG_REPLY_TOKEN="0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    # ENV_FILE/COMPOSE_FILE/MANIFEST_FILE are readonly at the script top
    # level — do not reassign; the printed names are enough for this test.
    WEBHOOK_PORT=18790
    phase_post_install
  ' _ "$NATIVE_SCRIPT" "$urlfile" 2>&1 )"; rc=$?
  u1="$( bash -c 'set -u; source "$1"; odoo_host_url "http://host.docker.internal:8069"' _ "$NATIVE_SCRIPT" 2>/dev/null )"
  u2="$( bash -c 'set -u; source "$1"; odoo_host_url "http://192.168.1.5:8069"' _ "$NATIVE_SCRIPT" 2>/dev/null )"
  u3="$( bash -c 'set -u; source "$1"; odoo_host_url "https://host.docker.internal:8443"' _ "$NATIVE_SCRIPT" 2>/dev/null )"
  errs=""
  [ "$rc" -eq 0 ] || errs="${errs} phase_post_install rc=$rc;"
  [ "$(cat "$urlfile" 2>/dev/null)" = "http://127.0.0.1:8069" ] \
    || errs="${errs} auto-config called with '$(cat "$urlfile" 2>/dev/null)' (want http://127.0.0.1:8069);"
  [ "$u1" = "http://127.0.0.1:8069" ] || errs="${errs} odoo_host_url(container-side)='$u1';"
  [ "$u2" = "http://192.168.1.5:8069" ] || errs="${errs} odoo_host_url(host-side passthrough)='$u2';"
  [ "$u3" = "https://127.0.0.1:8443" ] || errs="${errs} odoo_host_url(https container-side)='$u3';"
  printf '%s' "$out" | grep -q "auto-configured" \
    || errs="${errs} output lacks the SET_OK auto-config line;"
  if [ -z "$errs" ]; then
    pass "native auto-config uses host-side URL derived from ODOO_URL (r6 UX blocker)"
  else
    fail "native auto-config uses host-side URL derived from ODOO_URL (r6 UX blocker)" \
      "$errs out=$(printf '%s' "$out" | tail -c 200)"
  fi
}

# ============================================================================
# AC8 r6 — doodba route: reply token generated + wired to the gateway env +
# printed Odoo-side step (r5 UX blocker: 0 hits of ODOOCLAW_REPLY_TOKEN, no
# printed step), and the compose publish restricted to 127.0.0.1 (Seguridad
# R1: the unrestricted '18790:18790' line was pre-existing but only became
# live once the D1 bind fix made the container actually listen). Static
# guards — the doodba path has no cheap functional run.
# ============================================================================
test_doodba_token_and_restricted_publish() {
  local s="$DOODBA_SCRIPT" errs=""
  grep -q 'openssl rand -hex 32' "$s" \
    || errs="${errs} no reply-token generation (openssl rand -hex 32);"
  grep -q 'echo "ODOOCLAW_REPLY_TOKEN=' "$s" \
    || errs="${errs} env block: no ODOOCLAW_REPLY_TOKEN line;"
  awk '/^phase_post_install\(\)/,/^}/' "$s" | grep -q 'odooclaw.reply_token' \
    || errs="${errs} phase_post_install: no printed reply_token step;"
  grep -qF -- '- "127.0.0.1:18790:18790"' "$s" \
    || errs="${errs} compose: gateway port not restricted to 127.0.0.1;"
  if grep -qF -- '- "18790:18790"' "$s"; then
    errs="${errs} compose: unrestricted publish 18790:18790 still present;"
  fi
  if [ -z "$errs" ]; then
    pass "doodba: reply token generated + wired + printed step, publish restricted to 127.0.0.1 (r6)"
  else
    fail "doodba: reply token generated + wired + printed step, publish restricted to 127.0.0.1 (r6)" "$errs"
  fi
}

# ============================================================================
# NRA-6291 r7 — INSTALL_GUIDE.md must document the reply token for ALL routes
# (route C has no installer: the guide is its only instruction) and the
# troubleshooting table must diagnose the 401 correctly.
# ============================================================================
test_guide_reply_token_r7() {
  local g="$REPO_ROOT/odooclaw/docs/INSTALL_GUIDE.md" errs=""
  if [ ! -f "$g" ]; then
    fail "guide: reply token documented for routes A/B/C + 401 troubleshooting row (r7)" "INSTALL_GUIDE.md not found at $g"
    return
  fi
  grep -q 'odooclaw\.reply_token' "$g" \
    || errs="${errs} guide never mentions the odooclaw.reply_token parameter;"
  grep -q 'ODOOCLAW_REPLY_TOKEN' "$g" \
    || errs="${errs} guide never mentions ODOOCLAW_REPLY_TOKEN;"
  grep -qF -- '.docker/odoo.env' "$g" \
    || errs="${errs} route A variant missing: no .docker/odoo.env reference;"
  grep -qF -- 'nothing to do' "$g" \
    || errs="${errs} route B variant missing: no 'nothing to do' (auto-written by installer);"
  grep -qF -- 'odooclaw-native.env' "$g" \
    || errs="${errs} route B fallback missing: no odooclaw-native.env reference;"
  grep -qF -- 'openssl rand -hex 32' "$g" \
    || errs="${errs} route C variant missing: no 'openssl rand -hex 32' instruction;"
  grep -qF -- 'odooclaw.allowed_ips' "$g" \
    || errs="${errs} route C: allowed_ips alternative not mentioned;"
  grep -qF -- '401 "no security configuration"' "$g" \
    || errs="${errs} troubleshooting: no 401 'no security configuration' row;"
  grep -qF -- '401 "invalid token"' "$g" \
    || errs="${errs} troubleshooting: no 401 'invalid token' row;"
  grep -qF -- 'Module installs but the bot never answers' "$g" \
    || errs="${errs} troubleshooting: the existing 'bot never answers' row was removed (must stay);"
  if [ -z "$errs" ]; then
    pass "guide: reply token documented for routes A/B/C + 401 troubleshooting row (r7)"
  else
    fail "guide: reply token documented for routes A/B/C + 401 troubleshooting row (r7)" "$errs"
  fi
}

# ============================================================================
# NRA-6291 r7 N1 — ODOO_HOST_URL is the documented escape hatch when the
# derived host-side URL does not work; it must appear in usage().
# ============================================================================
test_native_usage_documents_host_url() {
  local out errs=""
  out="$(bash "$NATIVE_SCRIPT" --help 2>&1)" || errs="${errs} --help exited non-zero;"
  if ! printf '%s' "$out" | grep -q 'ODOO_HOST_URL'; then
    errs="${errs} usage() does not document ODOO_HOST_URL (invisible escape hatch);"
  fi
  if [ -z "$errs" ]; then
    pass "native: --help documents ODOO_HOST_URL (r7 N1)"
  else
    fail "native: --help documents ODOO_HOST_URL (r7 N1)" "$errs"
  fi
}

# ============================================================================
# NRA-6291 r7 N2 — re-running the doodba generator must REUSE an existing
# ODOOCLAW_REPLY_TOKEN instead of rotating it away from the Odoo-side
# parameter (this route has no XML-RPC auto-config to re-mirror it).
# Functional: seed a known token, run phase_generate_configs twice.
# ============================================================================
test_doodba_token_reuse_on_rerun() {
  local scratch errs="" tok count
  local seed="aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
  scratch="$(mktemp -d)"
  mkdir -p "$scratch/.docker" "$scratch/odooclaw/config"
  # Seed the file exactly like a previous real run left it: the token line
  # lives INSIDE the OdooClaw block (that block is what gets removed on
  # re-runs), so a re-run that does not capture the token first loses it.
  printf '# OdooClaw Settings\nODOOCLAW_REPLY_TOKEN=%s\n# End OdooClaw Settings\n' "$seed" \
    > "$scratch/.docker/odoo.env"
  ( cd "$scratch" && bash -c '
      source "$1"
      CFG_ODOO_DB="ddb"
      CFG_ODOO_USER="admin"
      CFG_ODOO_PASS="dummy"
      CFG_LLM_API_KEY="sk-dummy"
      CFG_LLM_API_BASE="https://api.example.test/v1"
      CFG_LLM_PROVIDER="openai"
      CFG_LLM_MODEL="gpt-4o-mini"
      INSTALL_BROWSER_COPILOT=0
      phase_generate_configs >/dev/null 2>&1
      phase_generate_configs >/dev/null 2>&1
    ' _ "$DOODBA_SCRIPT" ) || errs="${errs} phase_generate_configs failed in the sandbox;"
  count="$(grep -c '^ODOOCLAW_REPLY_TOKEN=' "$scratch/.docker/odoo.env" 2>/dev/null)" || count=0
  tok="$(grep '^ODOOCLAW_REPLY_TOKEN=' "$scratch/.docker/odoo.env" 2>/dev/null | head -1 | cut -d= -f2)"
  if [ "$count" != "1" ]; then
    errs="${errs} expected exactly 1 ODOOCLAW_REPLY_TOKEN line after two runs, got ${count};"
  fi
  if [ "$tok" != "$seed" ]; then
    errs="${errs} token was rotated on re-run (seeded value not preserved) — Odoo would keep the old one and answer 401;"
  fi
  rm -rf "$scratch"
  if [ -z "$errs" ]; then
    pass "doodba: re-run reuses the existing reply token, does not rotate (r7 N2)"
  else
    fail "doodba: re-run reuses the existing reply token, does not rotate (r7 N2)" "$errs"
  fi
}

# ============================================================================
# NRA-6291 r8 BLOQ — the guide documents the route-A .docker/odoo.env as
# "chmod 600" but install_doodba.sh never touched permissions (measured 644
# with umask 022). Functional: the generated env file must actually be 600.
# ============================================================================
test_doodba_env_file_mode_600() {
  local scratch errs="" mode
  scratch="$(mktemp -d)"
  mkdir -p "$scratch/.docker" "$scratch/odooclaw/config"
  ( cd "$scratch" && bash -c '
      source "$1"
      CFG_ODOO_DB="ddb"
      CFG_ODOO_USER="admin"
      CFG_ODOO_PASS="dummy"
      CFG_LLM_API_KEY="sk-dummy"
      CFG_LLM_API_BASE="https://api.example.test/v1"
      CFG_LLM_PROVIDER="openai"
      CFG_LLM_MODEL="gpt-4o-mini"
      INSTALL_BROWSER_COPILOT=0
      phase_generate_configs >/dev/null 2>&1
    ' _ "$DOODBA_SCRIPT" ) || errs="${errs} phase_generate_configs failed in the sandbox;"
  # GNU stat FIRST: on Linux `stat -f` means FILESYSTEM and happily prints a
  # full fs dump with exit 0 (that false-passed nothing / false-failed the CI
  # run), while BSD stat -f %Lp is the format flag. Validate the digits and
  # only then fall back to the BSD form.
  mode="$(stat -c %a "$scratch/.docker/odoo.env" 2>/dev/null || true)"
  case "$mode" in
    ''|*[!0-9]*) mode="$(stat -f %Lp "$scratch/.docker/odoo.env" 2>/dev/null || true)" ;;
  esac
  if [ "$mode" != "600" ]; then
    errs="${errs} .docker/odoo.env mode is ${mode:-unreadable}, expected 600 (the file holds ODOO_PASSWORD/OPENAI_API_KEY/reply token);"
  fi
  rm -rf "$scratch"
  if [ -z "$errs" ]; then
    pass "doodba: generated .docker/odoo.env is chmod 600 (r8 BLOQ)"
  else
    fail "doodba: generated .docker/odoo.env is chmod 600 (r8 BLOQ)" "$errs"
  fi
}

# ============================================================================
# NRA-6291 r8 BLOQ — the documentation guards pass with a FALSE claim inside
# (that is how "is `chmod 600`" shipped while the script had no chmod). This
# guard bites the claim itself: phase_generate_configs must set the mode the
# guide claims for the env file (and the mode must exist at all).
# ============================================================================
test_guide_chmod_claim_matches_script() {
  local g="$REPO_ROOT/odooclaw/docs/INSTALL_GUIDE.md" errs=""
  local guide_mode script_modes
  if [ ! -f "$g" ]; then
    fail "guide: chmod claim on .docker/odoo.env backed by the script (r8 BLOQ)" "INSTALL_GUIDE.md not found at $g"
    return
  fi
  # Comment lines are excluded on purpose: a "chmod 600" mentioned only in a
  # comment is exactly the false-claim class this guard exists to catch
  # (r7 lesson — grep-based doc guards passed with the lie inside).
  script_modes="$(awk '/^phase_generate_configs\(\)/,/^}/' "$DOODBA_SCRIPT" | grep -vE '^[[:space:]]*#' | grep -oE 'chmod [0-9]{3}' | grep -oE '[0-9]{3}' | sort -u)"
  if [ -z "$script_modes" ]; then
    errs="${errs} phase_generate_configs sets no chmod at all — the env file keeps the umask mode (644 with umask 022);"
  fi
  # The backticks are literal markdown code-span delimiters in the guide,
  # not command substitution — SC2016 is a false positive here.
  # shellcheck disable=SC2016
  guide_mode="$(grep -oE 'the file is `chmod [0-9]{3}`' "$g" | grep -oE '[0-9]{3}' | head -1)"
  if [ -n "$guide_mode" ]; then
    if ! printf '%s\n' "$script_modes" | grep -qx "$guide_mode"; then
      errs="${errs} guide claims the env file is chmod ${guide_mode} but phase_generate_configs does not set that mode;"
    fi
  fi
  if [ -z "$errs" ]; then
    pass "guide: chmod claim on .docker/odoo.env backed by the script (r8 BLOQ)"
  else
    fail "guide: chmod claim on .docker/odoo.env backed by the script (r8 BLOQ)" "$errs"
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
test_native_addons_path_idempotent
test_native_uninstall_reverts
test_patch_preserves_mode
test_uninstall_hint_curl_form
test_readme_yes_blocks_have_secrets
test_readme_no_stale_odoo19_claims
test_readme_odoo19_row_acknowledges_repurpose
test_readme_account_dynamic_rules_20_honest
test_native_gateway_env_wiring
test_native_anthropic_provider_wiring
test_doodba_gateway_bind_and_anthropic
test_native_post_install_host_url
test_doodba_token_and_restricted_publish
test_guide_reply_token_r7
test_native_usage_documents_host_url
test_doodba_token_reuse_on_rerun
test_doodba_env_file_mode_600
test_guide_chmod_claim_matches_script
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