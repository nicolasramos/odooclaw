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
DRY_RUN=false

for arg in "$@"; do
  case "$arg" in
    --force) FORCE=true ;;
    --skip-llama) SKIP_LLAMA=true ;;
    --skip-ocr) SKIP_OCR=true ;;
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
    echo "  5. Write gateway config -> $CONFIG_DST (port $LLAMA_PORT)"
  else
    $SKIP_LLAMA || echo "  1. Build llama.cpp -> $LLAMA_DIR"
    echo "  2. Download $LLAMA_MODEL_REPO/$LLAMA_MODEL_FILE -> $MODELS_DIR"
    echo "  3. Download $VISION_MODEL_REPO/$VISION_MODEL_FILE -> $MODELS_DIR"
    echo "  4. Download $VISION_MODEL_REPO/$VISION_MMPROJ_FILE -> $MODELS_DIR"
    $SKIP_OCR || echo "  5. Install local OCR runtime (rapidocr / PP-OCRv6, CPU) -> $OCR_VENV"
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
    # A venv made without python3-venv (no ensurepip) has python3 but no pip:
    # it cannot be repaired in place, so it is removed and recreated.
    if [ -x "$OCR_PY" ] && ! "$OCR_PY" -m pip --version >/dev/null 2>&1; then
      rm -rf "$OCR_VENV"
    fi
    if [ ! -x "$OCR_PY" ]; then
      # venv may exit 0 leaving a pip-less shell: the pip check below decides.
      python3 -m venv "$OCR_VENV" >/dev/null 2>&1 || true
    fi
    if [ -x "$OCR_PY" ] && "$OCR_PY" -m pip --version >/dev/null 2>&1; then
      "$OCR_PY" -m pip install --quiet --upgrade pip >/dev/null 2>&1 || true
      "$OCR_PY" -m pip install --quiet rapidocr onnxruntime \
        || warn "pip install rapidocr onnxruntime failed (no network?) — scanned invoices will fall back to the vision model"
    else
      # Never leave a pip-less venv behind: the next run would trust it.
      rm -rf "$OCR_VENV"
      warn "python3 -m venv produced no pip: install python3-venv (Debian/Ubuntu: apt install python3-venv) and re-run"
      warn "Local OCR runtime skipped — scanned invoices will fall back to the vision model"
    fi
  fi
  if [ -x "$OCR_PY" ] && "$OCR_PY" -c "import rapidocr, onnxruntime" >/dev/null 2>&1; then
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
    # Fetch the PP-OCRv6 weights now (RapidOCR downloads them on first use) so the
    # first invoice does not need network. A failure here is not fatal: the
    # engine fetches them later when it can.
    if [ "$OCR_READY" = "true" ] && [ -f "$OCR_SKILL_DST/rapidocr_extractor.py" ]; then
      # RapidOCR fetches the tier weights on the first inference, not on import:
      # run one on a drawn word so the cache is warm before any invoice arrives.
      WARM_PY="$OCR_SKILL_DST/.warmup_ocr.py"
      cat > "$WARM_PY" <<'PY'
import os
import tempfile

from PIL import Image, ImageDraw

import rapidocr_extractor as rx

im = Image.new("RGB", (360, 90), "white")
ImageDraw.Draw(im).text((12, 30), "FACTURA Total 21,00", fill="black")
path = os.path.join(tempfile.gettempdir(), "odooclaw-ocr-warmup.png")
im.save(path)
try:
    rx._run_engine(rx._get_engine(), path)
finally:
    os.unlink(path)
PY
      if ( cd "$OCR_SKILL_DST" && "$OCR_PY" "$WARM_PY" ) >/dev/null 2>&1; then
        log "PP-OCRv6 weights ready (cached in the venv, no network needed for the first invoice)"
      else
        warn "Could not pre-download the PP-OCRv6 weights — the first invoice will fetch them"
      fi
      rm -f "$WARM_PY"
    fi
  else
    warn "Local OCR runtime not available — scanned invoices use the vision model"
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
EOF
fi
