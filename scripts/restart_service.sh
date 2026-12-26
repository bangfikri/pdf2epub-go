#!/usr/bin/env bash
set -euo pipefail

APP_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="${BIN:-$APP_DIR/pdf2epub}"
HOST="${HOST:-0.0.0.0}"
PORT="${PORT:-8000}"
MAX_JOBS="${MAX_JOBS:-1}"
TTL_SECONDS="${TTL_SECONDS:-3600}"
JOBS_DIR="${JOBS_DIR:-$APP_DIR/_web_jobs}"
PID_FILE="$APP_DIR/pdf2epub.pid"
LOG_FILE="$APP_DIR/pdf2epub.log"

if [ ! -x "$BIN" ]; then
  if [ -x "$APP_DIR/pdf2epub-linux-arm64" ]; then
    BIN="$APP_DIR/pdf2epub-linux-arm64"
  else
    echo "Binary tidak ditemukan di $BIN"
    echo "Jalankan 'go build -trimpath -ldflags=\"-s -w\" -o pdf2epub ./cmd/pdf2epub' terlebih dahulu."
    exit 1
  fi
fi

# Hentikan instance lama jika masih berjalan
if [ -f "$PID_FILE" ]; then
  OLD_PID="$(cat "$PID_FILE" 2>/dev/null || true)"
  if [ -n "$OLD_PID" ] && kill -0 "$OLD_PID" 2>/dev/null; then
    echo "Menghentikan instance lama (PID $OLD_PID)..."
    kill "$OLD_PID" 2>/dev/null || true
    for _ in $(seq 1 10); do
      kill -0 "$OLD_PID" 2>/dev/null || break
      sleep 0.3
    done
    kill -9 "$OLD_PID" 2>/dev/null || true
  fi
  rm -f "$PID_FILE"
fi

mkdir -p "$JOBS_DIR"
nohup "$BIN" \
  --host "$HOST" \
  --port "$PORT" \
  --max-jobs "$MAX_JOBS" \
  --job-ttl-seconds "$TTL_SECONDS" \
  --jobs-dir "$JOBS_DIR" \
  >> "$LOG_FILE" 2>&1 < /dev/null &

NEW_PID=$!
echo "$NEW_PID" > "$PID_FILE"

for _ in $(seq 1 15); do
  if command -v curl >/dev/null 2>&1 && curl -sf "http://127.0.0.1:${PORT}/api/health" >/dev/null 2>&1; then
    echo "pdf2epub-go aktif (PID $NEW_PID) di http://${HOST}:${PORT}"
    echo "Log: $LOG_FILE"
    exit 0
  fi
  sleep 0.3
done

echo "pdf2epub-go dijalankan (PID $NEW_PID), cek log jika belum merespons: $LOG_FILE"
