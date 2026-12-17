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
DRY_RUN=false

for arg in "$@"; do
  case "$arg" in
    --force) FORCE=true ;;
    --skip-llama) SKIP_LLAMA=true ;;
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
    echo "  4. Write gateway config -> $CONFIG_DST (port $LLAMA_PORT)"
  else
    $SKIP_LLAMA || echo "  1. Build llama.cpp -> $LLAMA_DIR"
    echo "  2. Download $LLAMA_MODEL_REPO/$LLAMA_MODEL_FILE -> $MODELS_DIR"
    echo "  3. Download $VISION_MODEL_REPO/$VISION_MODEL_FILE -> $MODELS_DIR"
    echo "  4. Download $VISION_MODEL_REPO/$VISION_MMPROJ_FILE -> $MODELS_DIR"
    echo "  5. Write gateway config -> $CONFIG_DST (ports $LLAMA_PORT / $VISION_PORT)"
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
# 3. Gateway config (local endpoints, OpenAI-compatible)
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
  "ocr": {
    "vision_base_url": "$VISION_BASE",
    "vision_model": "$VISION_ID",
    "vision_api_key": "local"
  },
  "engram": { "enabled": false, "mcp_server": "engram" }
}
EOF

# ---------------------------------------------------------------------------
# 4. Run instructions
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
EOF
fi
