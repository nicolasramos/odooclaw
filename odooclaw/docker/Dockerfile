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
# openai-whisper: local STT (includes CLI and torch)
# edge-tts: text-to-speech (cloud, optional)
# neutts: local text-to-speech (NeuTTS Mini 1, CPU only, no torch)
# pandas/openpyxl: for excel processing
RUN pip install --no-cache-dir \
    pandas \
    openpyxl \
    xlrd \
    requests \
    edge-tts \
    aiohttp \
    openai-whisper \
    neutts==2.0.1 \
    rapidocr \
    onnxruntime

# Pre-download whisper model small (so it doesn't download on first use)
RUN python3 -c "import whisper; whisper.load_model('small')" || echo "Model pre-download skipped"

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

# Copy Local TTS MCP server script (NeuTTS Mini 1 on CPU; model files come
# from the ./odooclaw/models volume mounted at /models)
COPY workspace/skills/local-tts/server.py /usr/local/bin/local-tts-mcp.py
RUN chmod +x /usr/local/bin/local-tts-mcp.py

# Copy Whisper STT MCP server script
COPY workspace/skills/whisper-stt/server.py /usr/local/bin/whisper-stt-mcp.py
RUN chmod +x /usr/local/bin/whisper-stt-mcp.py

# Copy OCR-invoice MCP server script (PDF/document tools)
COPY workspace/skills/ocr-invoice/server.py /usr/local/bin/ocr-invoice-mcp.py
RUN chmod +x /usr/local/bin/ocr-invoice-mcp.py
# 4-layer pipeline engine (OCR_MODE=pipeline): pipeline.py must sit next to the MCP script
COPY workspace/skills/ocr-invoice/pipeline.py /usr/local/bin/pipeline.py
RUN chmod +x /usr/local/bin/pipeline.py
# Local CPU OCR engine (PP-OCRv6): rapidocr_extractor.py must sit next to the MCP script
COPY workspace/skills/ocr-invoice/rapidocr_extractor.py /usr/local/bin/rapidocr_extractor.py
RUN chmod +x /usr/local/bin/rapidocr_extractor.py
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

# Run onboard to create initial directories and config
RUN /usr/local/bin/odooclaw onboard

# Health check
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD curl -f http://localhost:18790/health || exit 1

ENTRYPOINT ["odooclaw"]
CMD ["gateway"]