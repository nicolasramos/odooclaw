# Non-negotiables — NRA-6983 (TinyASR local STT engine)

Table of things this change must NOT get wrong. Each row carries its
executable proof. The full battery (harness + pytest in both trees + rust
`cargo test`) was run **3 consecutive times** with identical results:
harness `passed=51 failed=0`, pytest `25 passed` (workspace) + `25 passed`
(embedded), rust `test result: ok. 30 passed; 0 failed`.

| # | Invariant | Executable proof | Result |
|---|-----------|------------------|--------|
| 1 | A corrupt or wrong-hash TinyASR download is discarded with **no residue** (`.part` / `.gz.part`) and a non-zero exit | `bash scripts/tests/test_installers.sh` → `tinyasr: checksum mismatch discards the file leaving no residue` | GREEN 3/3 |
| 2 | Model downloads are idempotent: a file already on disk with the right sha256 is kept, never re-downloaded | harness → `tinyasr: existing model with right hash is kept (no re-download)` (source moved away, call still rc 0) | GREEN 3/3 |
| 3 | An operator-set `TINYASR_MODELS_DIR` survives every installer re-run; a config without a `whisper-stt` entry is left byte-identical | harness → `tinyasr: operator-set TINYASR_MODELS_DIR survives a re-run` + `tinyasr: config without whisper-stt is left untouched` (cksum compare); same guard in `install-local-ai.sh` / `setup-local.sh` config patches | GREEN 3/3 |
| 4 | `--no-stt` / `--skip-stt` skip the download and the dry-run announces `Local STT:      disabled`; by default the plan names TinyASR; the post-build STT hint is an **invocable** compose form (`-f prod.yaml -f odooclaw.yaml run --rm --no-deps` — `odooclaw.yaml` alone fails to load because `odoo` lives in the stack file, and `--no-deps` keeps odoo/redis from starting) | harness → `tinyasr: --dry-run announces local STT enabled by default` + `tinyasr: --no-stt disables it in --dry-run` + `tinyasr: post-build hint uses an invocable compose form`; `setup-local.sh --dry-run` prints the TinyASR line, `--skip-stt` removes it | GREEN 3/3 |
| 5 | The skill tries tinyasr **before** the whisper CLI in local/auto mode, accepts only non-empty text, and logs the concrete fallback reason to stderr | `pytest workspace/skills/whisper-stt/tests/` (25 tests, incl. `test_tinyasr_backend.py` fallback-chain cases: success skips whisper; unavailable/failed/empty → whisper CLI + stderr log) | GREEN 3/3 |
| 6 | Sidecar contract: models-dir resolution flag > env (non-`${...}`) > candidates; args parsing rejects bad `--format`/`--threads`/lang with commas; join tokens assemble verbatim; **`--help` / `-h` prints usage and exits 0, short-circuiting any other invalid flag** | `cargo test --release` in `odooclaw/cmd/tinyasr` against the panic=unwind staticlib → 30 unit tests (incl. `parse_args_help_flags_are_accepted`, `parse_args_help_short_circuits_invalid_options`, `usage_text_documents_every_flag`, `reap_child_kills_and_reaps_a_running_child`); `--help` run locally → usage text, `RC=0`; e2e gate in the built image: `--check` rc 0, transcription rc 0, error path rc 1 with the ffmpeg child reaped | GREEN 3/3 |
| 7 | The models dir validation requires BOTH mandatory files (`en-es-it-pt.tzf`, `silero_vad.onnx`) non-empty and names the missing ones; optional `tinypar.tpar` absent only warns | rust tests `validate_models_dir_*` / `para_model_path_*` + `_tinyasr_status` missing-file tests in pytest | GREEN 3/3 |
| 8 | `whisper-list-methods` reports a `tinyasr` entry (available, binary, models_dir, missing) while preserving the whisper entries | pytest `test_whisper_list_methods_*` via `handle_request` | GREEN 3/3 |
| 9 | The shipped image contains the sidecar binary, NO Rust toolchain, and openai-whisper only behind `ARG INSTALL_WHISPER_FALLBACK` | `docker build -f odooclaw/docker/Dockerfile odooclaw` (both `=0` and default `=1`) + in-image checks: `command -v odooclaw-tinyasr`, `command -v cargo` absent, `odooclaw-tinyasr --check --models-dir /models/tinyasr` rc 0 | see delivery note (built + verified this branch) |
| 10 | CI runs the SIDECAR's tests (not the upstream checkout's) and compiles both staticlib configurations (panic=unwind for tests, panic=abort for ship); the job also smokes `--help` (rc 0) before rejecting `--format xml` | CI job script re-extracted from the edited `ci.yml`, `bash -n` OK; `--help` smoke verified locally against the ship binary (`RC=0`); full sim in phase 1: `Running unittests src/main.rs (odooclaw_tinyasr-…)` → tests green, ship build `Finished release` | GREEN (bash -n + local smoke) |

Notes:
- Security review (NRA-6987, verdict `pasa`) left two non-blocking observations.
  Observation 1 (ffmpeg `Child` not killed/waited on error paths → possible
  transient orphan/zombie) is **fixed here**: `transcribe_inner` now funnels every
  error through one `reap_child(&mut child)` (kill + wait), proven by
  `reap_child_kills_and_reaps_a_running_child` (RED: `E0425 cannot find function
  'reap_child'` → GREEN). Observation 2 (`setup-local.sh` skips hash verification
  for an existing file) is **deferred on purpose**: that script has no harness
  coverage and runs its side effects unguarded on source, so a TDD fix needs new
  test infrastructure; the reviewer noted its behaviour is coherent within the
  script. Proposed as a follow-up in the PR comment.
- The harness mutation self-check (`install_doodba: mutation detected`) stays green, so the
  suite still goes RED when a script is broken on purpose.
- `.lessons.md` validator: the 4 violations it reports are **pre-existing on origin/main**
  (verified by running `check_lessons.py` on `git show origin/main:.lessons.md`: same 4, same
  lines); the 3 entries added by this change introduce none.