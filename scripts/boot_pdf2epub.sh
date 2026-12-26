#!/data/data/com.termux/files/usr/bin/bash
# Salin ke ~/.termux/boot/start-pdf2epub.sh lalu jalankan:
#   chmod +x ~/.termux/boot/start-pdf2epub.sh

export PATH="/data/data/com.termux/files/usr/bin:$PATH"
APP_DIR="${APP_DIR:-$HOME/pdf2epub-go}"
LOG_DIR="$HOME/logs"
mkdir -p "$LOG_DIR"

# Jaga CPU tetap bangun saat layar mati
if command -v termux-wake-lock >/dev/null 2>&1; then
  termux-wake-lock
fi

# Tunggu jaringan siap setelah boot Android
sleep 5

# Pastikan sshd berjalan (opsional, hapus jika sudah di skrip boot terpisah)
if command -v sshd >/dev/null 2>&1 && ! pgrep -x sshd >/dev/null 2>&1; then
  sshd >> "$LOG_DIR/sshd.log" 2>&1 || true
fi

# Jalankan pdf2epub-go
if [ -x "$APP_DIR/scripts/restart_service.sh" ]; then
  HOST="127.0.0.1" PORT="8000" MAX_JOBS="1" TTL_SECONDS="900" \
    "$APP_DIR/scripts/restart_service.sh" >> "$LOG_DIR/boot-pdf2epub.log" 2>&1
fi

# Opsional: aktifkan jika cloudflared belum dijalankan di skrip boot terpisah
# if command -v cloudflared >/dev/null 2>&1 && ! pgrep -f "cloudflared tunnel" >/dev/null 2>&1; then
#   nohup cloudflared tunnel run nokia >> "$LOG_DIR/cloudflared.log" 2>&1 < /dev/null &
# fi
