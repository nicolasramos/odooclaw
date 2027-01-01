#!/usr/bin/env bash
#
# OdooClaw local setup — one-shot installer
# -----------------------------------------
# Linux: builds llama.cpp (CPU inference), downloads the GGUF models from
# HuggingFace and generates the gateway config with local endpoints.
# macOS (Apple Silicon): uses MLX through oMLX, downloads the MLX models and
# generates the same gateway config. Never builds or runs llama.cpp on a Mac.
#
# Usage:
#   curl -fsSL https://odooclaw.dev/install.sh | bash   # or ./scripts/setup-local.sh
#   ./scripts/setup-local.sh --force      # re-download models
#   ./scripts/setup-local.sh --skip-llama # only models + config
#   ./scripts/setup-local.sh --skip-ocr   # skip the local OCR runtime
#   ./scripts/setup-local.sh --skip-stt   # skip the TinyASR STT models
#   ./scripts/setup-local.sh --dry-run    # show what would be done
#
set -euo pipefail

log()  { printf '\033[1;32m[odooclaw]\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[odooclaw]\033[0m %s\n' "$*"; }
die()  { printf '\033[1;31m[odooclaw]\033[0m %s\n' "$*" >&2; exit 1; }

# ---------------------------------------------------------------------------
# Configuration
# ---------------------------------------------------------------------------
ODOOCLAW_HOME="${ODOOCLAW_HOME:-$HOME/.odooclaw}"
MODELS_DIR="$ODOOCLAW_HOME/models"
LLAMA_DIR="$ODOOCLAW_HOME/llama.cpp"
CONFIG_DST="$ODOOCLAW_HOME/config.json"

# Local STT (TinyASR, NRA-6983): models live under $MODELS_DIR/tinyasr unless
# TINYASR_MODELS_DIR points elsewhere. The HF repo serves them gzip-compressed;
# the sha256 constants below are of the UNPACKED files (validated 2027-01-01).
TINYASR_MODELS_DIR="${TINYASR_MODELS_DIR:-$MODELS_DIR/tinyasr}"
TINYASR_MODELS_BASE_URL="${TINYASR_MODELS_BASE_URL:-https://huggingface.co/TelegramMessenger/TinyASR/resolve/main/models}"
TINYASR_PACK_SHA="93d31b5893148bc52012611ad0075fd84d1b51eee5b32bac8fca39fa1c8afdf3"   # en-es-it-pt.tzf
TINYASR_VAD_SHA="f6f4407b41e05e277e7f5cfd9b9ae957b1dfe763c6076a934734c0b448e09b31"     # silero_vad.onnx
TINYASR_PARA_SHA="0a1d94dd4580a67ba3a38946ff66681e2640bf02e411604410a12b6103896ac9"    # tinypar.tpar

# Repo root (this script may also run through a pipe: no BASH_SOURCE then).
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]:-$0}")" 2>/dev/null && pwd || true)"
if [ -n "$SCRIPT_DIR" ] && [ -d "$SCRIPT_DIR/.." ]; then
  REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
else
  REPO_ROOT="$PWD"
fi

# Local OCR runtime: isolated venv with rapidocr (PP-OCRv6) + onnxruntime.
OCR_VENV="$ODOOCLAW_HOME/venv-ocr"
OCR_PY="$OCR_VENV/bin/python3"
OCR_SKILL_SRC="$REPO_ROOT/workspace/skills/ocr-invoice"
OCR_SKILL_DST="$ODOOCLAW_HOME/workspace/skills/ocr-invoice"
OCR_SERVER="$OCR_SKILL_DST/server.py"

# Platform detection: Darwin arm64 -> MLX (oMLX), Linux -> llama.cpp
OS="$(uname -s)"
ARCH="$(uname -m)"
if [ "$OS" = "Darwin" ]; then
  if [ "$ARCH" != "arm64" ]; then
    die "OdooClaw on macOS requires Apple Silicon (MLX through oMLX); llama.cpp is not supported on Mac."
  fi
  PLATFORM="apple"
else
  PLATFORM="linux"
fi

# Models published on HuggingFace (canonical, GGUF format)
LLAMA_MODEL_REPO="nicolasramos/odooclaw-light-1.2b-ft"
LLAMA_MODEL_FILE="odooclaw-light-1.2b-ft-Q4_K_M.gguf"
VISION_MODEL_REPO="nicolasramos/odooclaw-vision"
VISION_MODEL_FILE="odooclaw-vision-Q5_K_M.gguf"
VISION_MMPROJ_FILE="mmproj-odooclaw-vision-Q8_0.gguf"

# Apple (MLX) variants — same canonical models, MLX format
LLAMA_MODEL_MLX_REPO="nicolasramos/odooclaw-light-1.2b-ft-mlx"
VISION_MODEL_MLX_REPO="nicolasramos/odooclaw-vision-mlx"

LLAMA_PORT="${LLAMA_PORT:-8082}"    # chat + tool calling
VISION_PORT="${VISION_PORT:-8093}"  # vision / OCR

FORCE=false
SKIP_LLAMA=false
SKIP_OCR=false
SKIP_STT=false
DRY_RUN=false

for arg in "$@"; do
  case "$arg" in
    --force) FORCE=true ;;
    --skip-llama) SKIP_LLAMA=true ;;
    --skip-ocr) SKIP_OCR=true ;;
    --skip-stt) SKIP_STT=true ;;
    --dry-run) DRY_RUN=true ;;
    *) echo "Unknown option: $arg" >&2; exit 1 ;;
  esac
done

omlx_bin() {
  if command -v omlx >/dev/null 2>&1; then
    command -v omlx
    return 0
  fi
  local candidate
  for candidate in "$HOME/.omlx/bin/omlx" "$HOME/.local/bin/omlx" "/Applications/oMLX.app/Contents/MacOS/omlx-cli"; do
    if [ -x "$candidate" ]; then
      echo "$candidate"
      return 0
    fi
  done
  return 1
}

if $DRY_RUN; then
  log "Dry run — platform: $PLATFORM"
  if [ "$PLATFORM" = "apple" ]; then
    $SKIP_LLAMA || echo "  1. Check oMLX (MLX runtime, installed separately) -> omlx serve"
    echo "  2. Download $LLAMA_MODEL_MLX_REPO (MLX) -> $MODELS_DIR/odooclaw-light-1.2b-ft-mlx"
    echo "  3. Download $VISION_MODEL_MLX_REPO (MLX) -> $MODELS_DIR/odooclaw-vision-mlx"
    $SKIP_OCR || echo "  4. Install local OCR runtime (rapidocr / PP-OCRv6, CPU) -> $OCR_VENV"
    $SKIP_STT || echo "  - Download TinyASR STT models (~35MB, sha256 checked) -> $TINYASR_MODELS_DIR"
    echo "  5. Write gateway config -> $CONFIG_DST (port $LLAMA_PORT)"
  else
    $SKIP_LLAMA || echo "  1. Build llama.cpp -> $LLAMA_DIR"
    echo "  2. Download $LLAMA_MODEL_REPO/$LLAMA_MODEL_FILE -> $MODELS_DIR"
    echo "  3. Download $VISION_MODEL_REPO/$VISION_MODEL_FILE -> $MODELS_DIR"
    echo "  4. Download $VISION_MODEL_REPO/$VISION_MMPROJ_FILE -> $MODELS_DIR"
    $SKIP_OCR || echo "  5. Install local OCR runtime (rapidocr / PP-OCRv6, CPU) -> $OCR_VENV"
    $SKIP_STT || echo "  - Download TinyASR STT models (~35MB, sha256 checked) -> $TINYASR_MODELS_DIR"
    echo "  6. Write gateway config -> $CONFIG_DST (ports $LLAMA_PORT / $VISION_PORT)"
  fi
  exit 0
fi

command -v curl >/dev/null || die "curl is required (brew install curl / apt install curl)"
if [ "$PLATFORM" = "linux" ] && ! $SKIP_LLAMA && [ ! -x "$LLAMA_DIR/build/bin/llama-server" ]; then
  command -v cmake >/dev/null || die "cmake is required (brew install cmake / apt install cmake)"
  command -v git >/dev/null || die "git is required to clone llama.cpp"
fi

mkdir -p "$MODELS_DIR" "$ODOOCLAW_HOME"

# ---------------------------------------------------------------------------
# 1. Runtime: llama.cpp (Linux) or oMLX (Apple Silicon)
# ---------------------------------------------------------------------------
OMLX_BIN=""
if $SKIP_LLAMA; then
  log "Skipping runtime install (--skip-llama)"
elif [ "$PLATFORM" = "apple" ]; then
  if OMLX_BIN="$(omlx_bin)"; then
    log "oMLX found ($OMLX_BIN) — skipping install"
  else
    OMLX_BIN=""
    warn "oMLX not found. On Apple Silicon OdooClaw uses MLX through oMLX, never llama.cpp."
    warn "Install oMLX from https://github.com/jundot/omlx/releases (DMG) or with Homebrew:"
    warn "  brew tap jundot/omlx https://github.com/jundot/omlx && brew install jundot/omlx/omlx"
    warn "Continuing with the MLX model download and gateway config; install oMLX before starting the servers."
  fi
elif [ -x "$LLAMA_DIR/build/bin/llama-server" ]; then
  log "llama.cpp already installed ($LLAMA_DIR) — skipping"
else
  log "Cloning and building llama.cpp (this takes a few minutes)..."
  if [ ! -d "$LLAMA_DIR/.git" ]; then
    git clone --depth 1 https://github.com/ggml-org/llama.cpp.git "$LLAMA_DIR"
  fi
  cmake -S "$LLAMA_DIR" -B "$LLAMA_DIR/build" -DLLAMA_CURL=ON >/dev/null
  cmake --build "$LLAMA_DIR/build" --config Release -j"$(nproc 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || echo 4)" >/dev/null
  log "llama.cpp built: $LLAMA_DIR/build/bin/llama-server"
fi

# ---------------------------------------------------------------------------
# 2. Models from HuggingFace (skip when present, unless --force)
#    Apple: MLX format (oMLX native). Linux: GGUF (llama.cpp).
# ---------------------------------------------------------------------------
download() { # repo file dest
  local repo="$1" file="$2" dest="$3"
  if [ -f "$dest" ] && ! $FORCE; then
    log "Already present: $(basename "$dest") — skipping (--force to re-download)"
    return
  fi
  log "Downloading $repo/$file ..."
  curl -fL --progress-bar "https://huggingface.co/$repo/resolve/main/$file" -o "$dest"
  [ -s "$dest" ] || die "Download failed for $file"
}

download_dir() { # repo dest_dir  (snapshot download for MLX model dirs)
  local repo="$1" dest="$2"
  if [ -f "$dest/config.json" ] && ! $FORCE; then
    log "Already present: $repo — skipping (--force to re-download)"
    return
  fi
  log "Downloading $repo (MLX snapshot)..."
  mkdir -p "$dest"
  # Download the essential MLX files via the HF resolve API
  for f in config.json model.safetensors model.safetensors.index.json \
           tokenizer.json tokenizer_config.json chat_template.jinja \
           special_tokens_map.json generation_config.json README.md; do
    curl -fL --progress-bar "https://huggingface.co/$repo/resolve/main/$f" -o "$dest/$f" 2>/dev/null \
      || rm -f "$dest/$f"  # optional file
  done
  [ -s "$dest/config.json" ] || die "Download failed for $repo (no config.json)"
  # model.safetensors may be split into shards (index.json lists them)
  if [ -f "$dest/model.safetensors.index.json" ]; then
    python3 - "$dest" "$repo" <<'PYEOF'
import json, os, subprocess, sys
dest, repo = sys.argv[1], sys.argv[2]
idx = json.load(open(os.path.join(dest, "model.safetensors.index.json")))
for wf in idx.get("weight_map", {}).values():
    p = os.path.join(dest, wf)
    if not os.path.exists(p):
        url = f"https://huggingface.co/{repo}/resolve/main/{wf}"
        subprocess.run(["curl", "-fL", "--progress-bar", url, "-o", p], check=True)
PYEOF
  fi
}

if [ "$PLATFORM" = "apple" ]; then
  # Light model: MLX snapshot (oMLX native) — repo exists on HF
  download_dir "$LLAMA_MODEL_MLX_REPO" "$MODELS_DIR/odooclaw-light-1.2b-ft-mlx"
  # Vision model: MLX snapshot (NRA-542 published 2026-08-12)
  download_dir "$VISION_MODEL_MLX_REPO" "$MODELS_DIR/odooclaw-vision-mlx"
else
  download "$LLAMA_MODEL_REPO"  "$LLAMA_MODEL_FILE"   "$MODELS_DIR/$LLAMA_MODEL_FILE"
  download "$VISION_MODEL_REPO" "$VISION_MODEL_FILE"  "$MODELS_DIR/$VISION_MODEL_FILE"
  download "$VISION_MODEL_REPO" "$VISION_MMPROJ_FILE" "$MODELS_DIR/$VISION_MMPROJ_FILE"
fi

# ---------------------------------------------------------------------------
# 2b. Local STT models (TinyASR, NRA-6983)
#     HF serves them gzip-compressed while libtinyasr loads them uncompressed:
#     each file is downloaded to .gz.part, unpacked to .part, sha256-verified
#     (of the UNPACKED file) and renamed atomically. Failures leave no residue.
# ---------------------------------------------------------------------------
stt_sha256() { # file -> sha256 hex (portable: sha256sum on Linux, shasum on macOS)
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

ensure_stt_model_file() { # gz_name name sha256_of_unpacked
  local gz="$1" name="$2" sha="$3"
  local dest="${TINYASR_MODELS_DIR}/${name}" actual
  if [ -f "$dest" ] && ! $FORCE; then
    log "Already present: $name — skipping (--force to re-download)"
    return 0
  fi
  log "Downloading $gz ..."
  if ! curl -fL --progress-bar "${TINYASR_MODELS_BASE_URL}/${gz}" -o "${dest}.gz.part"; then
    rm -f "${dest}.gz.part"
    die "Download failed for $gz"
  fi
  if ! gzip -dc "${dest}.gz.part" > "${dest}.part"; then
    rm -f "${dest}.gz.part" "${dest}.part"
    die "Could not unpack $gz"
  fi
  rm -f "${dest}.gz.part"
  actual="$(stt_sha256 "${dest}.part")"
  if [ "$actual" != "$sha" ]; then
    rm -f "${dest}.part"
    die "Checksum mismatch for $name; the file was discarded"
  fi
  mv "${dest}.part" "$dest"
  log "Downloaded $name ($(du -h "$dest" | cut -f1))"
}

if $SKIP_STT; then
  log "Skipping local STT models (--skip-stt); voice notes keep the whisper CLI fallback"
else
  mkdir -p "$TINYASR_MODELS_DIR"
  ensure_stt_model_file "en-es-it-pt.tzf.gz" "en-es-it-pt.tzf" "$TINYASR_PACK_SHA"
  ensure_stt_model_file "silero_vad.onnx.gz" "silero_vad.onnx" "$TINYASR_VAD_SHA"
  ensure_stt_model_file "tinypar.tpar.gz"    "tinypar.tpar"    "$TINYASR_PARA_SHA"

  TINYASR_BIN_PATH="${TINYASR_BIN:-$(command -v odooclaw-tinyasr 2>/dev/null || true)}"
  if [ -n "$TINYASR_BIN_PATH" ] && [ -x "$TINYASR_BIN_PATH" ]; then
    if "$TINYASR_BIN_PATH" --check --models-dir "$TINYASR_MODELS_DIR" >/dev/null 2>&1; then
      log "TinyASR models verified (--check)"
    else
      warn "TinyASR --check failed — inspect $TINYASR_MODELS_DIR"
    fi
  else
    log "TinyASR models ready in $TINYASR_MODELS_DIR (the odooclaw-tinyasr binary ships inside the Docker image)"
  fi
fi

# ---------------------------------------------------------------------------
# 3. Local OCR runtime: rapidocr (PP-OCRv6, Apache-2.0) on CPU
#    The ocr-invoice skill reads invoice scans locally before any vision model.
# ---------------------------------------------------------------------------
OCR_READY=false
if $SKIP_OCR; then
  log "Skipping local OCR runtime install (--skip-ocr)"
elif ! command -v python3 >/dev/null 2>&1; then
  warn "python3 not found — skipping the local OCR runtime (the skill will fall back to the vision model)"
elif ! python3 -c 'import sys; raise SystemExit(0 if sys.version_info >= (3, 10) else 1)' >/dev/null 2>&1; then
  warn "python3 >= 3.10 is required for the local OCR runtime (found: $(python3 -V 2>&1)) — skipping"
else
  if [ -x "$OCR_PY" ] && "$OCR_PY" -c "import rapidocr, onnxruntime" >/dev/null 2>&1; then
    if $FORCE; then
      log "Reinstalling local OCR runtime (--force) -> $OCR_VENV"
      "$OCR_PY" -m pip install --quiet --upgrade rapidocr onnxruntime || warn "pip upgrade failed — keeping the installed OCR runtime"
    else
      log "Local OCR runtime already installed ($OCR_VENV) — skipping"
    fi
  else
    log "Installing local OCR runtime (rapidocr / PP-OCRv6, CPU) -> $OCR_VENV"
    if [ ! -x "$OCR_PY" ]; then
      python3 -m venv "$OCR_VENV" || die "python3 -m venv failed (install python3-venv / python3.10+)"
    fi
    "$OCR_PY" -m pip install --quiet --upgrade pip >/dev/null 2>&1 || true
    "$OCR_PY" -m pip install --quiet rapidocr onnxruntime || die "pip install rapidocr onnxruntime failed"
  fi
  if "$OCR_PY" -c "import rapidocr, onnxruntime" >/dev/null 2>&1; then
    OCR_READY=true
    log "Local OCR runtime ready: $OCR_PY"
    # Ship the ocr-invoice skill next to the workspace so the MCP server can be registered.
    if [ -d "$OCR_SKILL_SRC" ]; then
      mkdir -p "$OCR_SKILL_DST"
      cp -R "$OCR_SKILL_SRC/." "$OCR_SKILL_DST/"
    elif [ ! -f "$OCR_SERVER" ]; then
      warn "ocr-invoice skill not found at $OCR_SKILL_SRC — run 'odooclaw onboard', then re-run this script"
      OCR_READY=false
    fi
  else
    warn "Local OCR runtime verification failed — the skill will fall back to the vision model"
  fi
fi

# ---------------------------------------------------------------------------
# 4. Gateway config (local endpoints, OpenAI-compatible)
# ---------------------------------------------------------------------------
if [ "$PLATFORM" = "apple" ]; then
  # One oMLX server serves both MLX models from the models directory.
  MODEL_ID="odooclaw-light-1.2b-ft-mlx"
  VISION_ID="odooclaw-vision-mlx"
  VISION_BASE="http://127.0.0.1:$LLAMA_PORT/v1"
else
  MODEL_ID="local/odooclaw-light-1.2b"
  VISION_ID="odooclaw-vision"
  VISION_BASE="http://127.0.0.1:$VISION_PORT/v1"
fi
# The ocr-invoice MCP server only goes into the config when its runtime and
# skill files are in place; otherwise the tool would fail on startup.
if $OCR_READY && [ -f "$OCR_SERVER" ]; then
  OCR_MCP_BLOCK="$(cat <<JSON
  "tools": {
    "mcp": {
      "enabled": true,
      "servers": {
        "ocr-invoice": {
          "enabled": true,
          "command": "$OCR_PY",
          "args": ["$OCR_SERVER"],
          "env": {
            "PYTHONUNBUFFERED": "1",
            "OCR_MODE": "auto",
            "OCR_RAPIDOCR_TIER": "tiny",
            "OCR_MAX_PAGES": "10",
            "OCR_IMAGE_DPI": "170",
            "VISION_API_BASE": "$VISION_BASE",
            "VISION_MODEL": "$VISION_ID",
            "OPENAI_API_KEY": "local"
          }
        }
      }
    }
  },
JSON
)"
else
  OCR_MCP_BLOCK=""
fi
log "Writing gateway config -> $CONFIG_DST"
cat > "$CONFIG_DST" <<EOF
{
  "agents": {
    "defaults": {
      "workspace": "$ODOOCLAW_HOME/workspace",
      "restrict_to_workspace": true,
      "model_name": "odooclaw-local",
      "max_tokens": 8192,
      "temperature": 0.7,
      "max_tool_iterations": 20,
      "context_window_tokens": 4096,
      "tool_result_max_chars": 4000
    }
  },
  "model_list": [
    {
      "model_name": "odooclaw-local",
      "model": "$MODEL_ID",
      "api_key": "local",
      "api_base": "http://127.0.0.1:$LLAMA_PORT/v1"
    }
  ],
$OCR_MCP_BLOCK
  "ocr": {
    "vision_base_url": "$VISION_BASE",
    "vision_model": "$VISION_ID",
    "vision_api_key": "local"
  },
  "engram": { "enabled": false, "mcp_server": "engram" }
}
EOF

# When the config carries a whisper-stt entry (kept from an earlier setup or
# added by hand), make sure its env points TinyASR at the models downloaded
# above. An operator-set TINYASR_MODELS_DIR is never overwritten. The fresh
# template has no whisper-stt entry, so this is usually a no-op.
if command -v python3 >/dev/null 2>&1; then
  python3 - "$CONFIG_DST" "$TINYASR_MODELS_DIR" <<'PYEOF' || warn "Could not patch whisper-stt env in $CONFIG_DST"
import json, sys

path, models_dir = sys.argv[1], sys.argv[2]
try:
    with open(path, encoding="utf-8") as fh:
        cfg = json.load(fh)
except (OSError, ValueError):
    sys.exit(0)

servers = cfg.get("tools", {}).get("mcp", {}).get("servers", {})
whisper = servers.get("whisper-stt")
if not isinstance(whisper, dict):
    sys.exit(0)

env = whisper.setdefault("env", {})
if str(env.get("TINYASR_MODELS_DIR", "") or "").strip():
    sys.exit(0)

env["TINYASR_MODELS_DIR"] = models_dir
with open(path, "w", encoding="utf-8") as fh:
    json.dump(cfg, fh, indent=2, ensure_ascii=False)
    fh.write("\n")
print(f"[odooclaw] whisper-stt env patched: TINYASR_MODELS_DIR={models_dir}")
PYEOF
fi

# ---------------------------------------------------------------------------
# 5. Run instructions
# ---------------------------------------------------------------------------
if [ "$PLATFORM" = "apple" ]; then
  OMLX_CMD="${OMLX_BIN:-omlx}"
  cat <<EOF

✅ OdooClaw local setup complete (Apple Silicon, MLX).

Models:
  $MODELS_DIR/odooclaw-light-1.2b-ft-mlx (MLX)
  $MODELS_DIR/odooclaw-vision-mlx (MLX)

Start the servers with oMLX (both models, one OpenAI-compatible port):

  $OMLX_CMD serve --model-dir "$MODELS_DIR" --port $LLAMA_PORT

Gateway config: $CONFIG_DST

Local OCR (CPU, no GPU):
  $([ "$OCR_READY" = "true" ] && echo "ready — $OCR_PY (rapidocr / PP-OCRv6)" || echo "not installed — invoices fall back to the vision model")

Local STT (TinyASR):
  $([ "$SKIP_STT" = "false" ] && echo "$TINYASR_MODELS_DIR — voice notes transcribed locally in es" || echo "skipped (--skip-stt)")
EOF
else
  cat <<EOF

✅ OdooClaw local setup complete (Linux, llama.cpp).

Models:
  $MODELS_DIR/$LLAMA_MODEL_FILE
  $MODELS_DIR/$VISION_MODEL_FILE
  $MODELS_DIR/$VISION_MMPROJ_FILE

Start the servers:

  # Chat + tool calling (port $LLAMA_PORT) — ngram-mod n=16 benchmarked +49% (NRA-541)
  $LLAMA_DIR/build/bin/llama-server -m $MODELS_DIR/$LLAMA_MODEL_FILE \\
    --host 127.0.0.1 --port $LLAMA_PORT --ctx-size 4096 \\
    --spec-type ngram-mod --spec-ngram-mod-n-min 4 --spec-ngram-mod-n-max 16 --spec-ngram-mod-n-match 24

  # Vision / OCR (port $VISION_PORT)
  $LLAMA_DIR/build/bin/llama-server -m $MODELS_DIR/$VISION_MODEL_FILE \\
    --mmproj $MODELS_DIR/$VISION_MMPROJ_FILE \\
    --host 127.0.0.1 --port $VISION_PORT

Gateway config: $CONFIG_DST

Local OCR (CPU, no GPU):
  $([ "$OCR_READY" = "true" ] && echo "ready — $OCR_PY (rapidocr / PP-OCRv6)" || echo "not installed — invoices fall back to the vision model")

Local STT (TinyASR):
  $([ "$SKIP_STT" = "false" ] && echo "$TINYASR_MODELS_DIR — voice notes transcribed locally in es" || echo "skipped (--skip-stt)")
EOF
fi
