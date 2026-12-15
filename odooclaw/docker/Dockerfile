# ============================================================
# Stage 1: Build the odooclaw binary
# ============================================================
FROM golang:1.25-alpine AS builder

RUN apk add --no-cache git make

WORKDIR /src

# Cache dependencies
COPY go.mod go.sum ./
RUN go mod download

# Copy source and build
COPY . .
RUN make build

# ============================================================
# Stage 2: Runtime image (Debian-based for AI compatibility)
# ============================================================
# We use python:3.11-slim instead of Alpine because AI libraries 
# (whisper, numpy, etc.) have pre-built wheels for Debian/glibc.
# Compiling them on Alpine (musl) is slow, error-prone and fragile.
FROM python:3.11-slim

# Install system dependencies
# ffmpeg: required for audio processing
# curl: for healthcheck
# ca-certificates: for HTTPS
# poppler-utils: pdftoppm — required by ocr-invoice MCP to render PDF pages
#   to images before sending them to the local vision model
RUN apt-get update && apt-get install -y --no-install-recommends \
    ffmpeg \
    curl \
    git \
    ca-certificates \
    tzdata \
    poppler-utils \
    && rm -rf /var/lib/apt/lists/*

# Install Python dependencies
# faster-whisper: local STT backend (CTranslate2, CPU int8) used by the
# whisper-stt skill as its default method; openai-whisper is NOT installed.
# av<14: faster-whisper declares av>=11 with no upper bound, but PyAV 14+
# removed the metadata_errors kwarg its audio decoder passes to av.open, so
# a fresh install with av 19 fails every transcription at decode time.
# edge-tts: text-to-speech
# pandas/openpyxl: for excel processing
RUN pip install --no-cache-dir \
    pandas \
    openpyxl \
    xlrd \
    requests \
    edge-tts \
    aiohttp \
    faster-whisper \
    "av<14"

# Create non-root user and group
RUN groupadd -r odooclaw && useradd -r -g odooclaw -u 1000 -m odooclaw

# Copy binary from builder
COPY --from=builder /src/build/odooclaw /usr/local/bin/odooclaw

# Copy Odoo MCP server package and dependencies
COPY workspace/skills/odoo-mcp/requirements.txt /tmp/odoo-mcp-reqs.txt
RUN pip install --no-cache-dir -r /tmp/odoo-mcp-reqs.txt || true
COPY workspace/skills/odoo-mcp/src /opt/odoo-mcp
ENV PYTHONPATH="/opt/odoo-mcp:${PYTHONPATH}"

# Copy Edge TTS MCP server script
COPY workspace/skills/edge-tts/server.py /usr/local/bin/edge-tts-mcp.py
RUN chmod +x /usr/local/bin/edge-tts-mcp.py

# Copy Whisper STT MCP server script
COPY workspace/skills/whisper-stt/server.py /usr/local/bin/whisper-stt-mcp.py
RUN chmod +x /usr/local/bin/whisper-stt-mcp.py

# Copy OCR-invoice MCP server script (PDF/document tools)
COPY workspace/skills/ocr-invoice/server.py /usr/local/bin/ocr-invoice-mcp.py
RUN chmod +x /usr/local/bin/ocr-invoice-mcp.py
# 4-layer pipeline engine (OCR_MODE=pipeline): pipeline.py must sit next to the MCP script
COPY workspace/skills/ocr-invoice/pipeline.py /usr/local/bin/pipeline.py
RUN chmod +x /usr/local/bin/pipeline.py
# read_document: attachment bytes -> text -> structured block (imported by server.py)
COPY workspace/skills/ocr-invoice/document_reader.py /usr/local/bin/document_reader.py

# Copy RLM-utils MCP server script (needs shebang for exec format)
COPY workspace/skills/rlm-utils/server.py /usr/local/bin/rlm-utils-mcp.py
RUN printf '#!/usr/bin/env python3\n' | cat - /usr/local/bin/rlm-utils-mcp.py > /tmp/rlm-utils-mcp.py && \
    mv /tmp/rlm-utils-mcp.py /usr/local/bin/rlm-utils-mcp.py && \
    chmod +x /usr/local/bin/rlm-utils-mcp.py

# Create cache directory for whisper models
RUN mkdir -p /home/odooclaw/.cache && \
    chown -R odooclaw:odooclaw /home/odooclaw

# Switch to non-root user
USER odooclaw
WORKDIR /home/odooclaw

# Pre-download the default faster-whisper model as the odooclaw user into the
# skill's default model dir (~/.cache/odooclaw/whisper) so the first voice
# note does not pay the download cost. Non-fatal: offline builds still work,
# the skill downloads the model on first use.
RUN python3 -c "from faster_whisper import WhisperModel; WhisperModel('small', device='cpu', compute_type='int8', download_root='/home/odooclaw/.cache/odooclaw/whisper')" \
    || echo "Model pre-download skipped (will download on first use)"

# Run onboard to create initial directories and config
RUN /usr/local/bin/odooclaw onboard

# Health check
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD curl -f http://localhost:18790/health || exit 1

ENTRYPOINT ["odooclaw"]
CMD ["gateway"]