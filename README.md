# PDF Converter — Go (`pdf2epub-go`)

Rewrite ringan berbasis **Go murni (zero external Go modules, Go 1.19+)** dari `pdf-converter` khusus untuk konversi **PDF → EPUB 3**. Seluruh UI **Web / PWA** (`PDF Converter`) di-embed langsung ke dalam **1 binary tunggal** (`//go:embed all:web_static`), sehingga hemat RAM dan mudah di-deploy di **Linux (Debian/Ubuntu)**, **CachyOS / Arch Linux**, **macOS**, **Raspberry Pi**, maupun **Termux (Android)**.

## Fitur Utama

- **Konversi PDF → EPUB 3 (1 binary, zero external Go deps)**: tidak butuh runtime Python, Node.js, atau virtual environment.
- **UI Web / PWA Terembed (`PDF Converter`)**:
  - Antrean upload multi-PDF, riwayat job, pembatalan job, dan bar status ringkas (**Runtime & TTL Job**).
  - Editor PDF pra-konversi (`qpdf`) untuk crop margin dan hapus halaman dengan preview.
  - Pilihan di bagian **3. Pengaturan Halaman, Teks & Layout** tetap dipertahankan setelah submit agar tidak perlu diisi ulang (reset hanya lewat tombol Reset).
- **Ekstraksi Teks & Layout Cerdas**:
  - Penggabungan span, reflow paragraf, perbaikan *soft hyphenation*, dan pemisahan dialog (`Format Percakapan`) termasuk penyaringan label metadata bibliografi (`ISBN:`, `Editor:`, `Alih bahasa:`, dsb.).
  - Filter **CropBox**: teks/watermark di luar area crop PDF (mis. watermark vertikal di tepi halaman) ikut dibuang.
- **Ekstraksi Gambar & Ilustrasi Cepat untuk PDF Besar**:
  - Deteksi cepat halaman bergambar via `pdfimages -list` + analisis teks global `pdftohtml -xml -i`, lalu render/ekstraksi per halaman secara paralel (menghindari timeout pada buku 200+ halaman).
  - Pemisahan overlay halaman penuh vs gambar sub-halaman (mis. denah rumah).
  - Pelestarian ilustrasi **latar gelap** (mis. denah putih di atas latar hitam) dan ekspansi panel **vektor + raster** agar infografis tidak terpotong.
  - Opsi menyimpan blok **non-Latin / Arab** dan blok **rata tengah** sebagai gambar inline, serta opsi halaman wajib gambar (`--image-pages`).
- **OCR PDF Hasil Scan (Tesseract)**:
  - OCR otomatis pada halaman bergambar/minim teks, dilengkapi perbaikan kolom **dialog satu-baseline** (`Nama : dialog`) pada output Tesseract TSV.
  - `OMP_THREAD_LIMIT=1` diaktifkan otomatis agar tidak terjadi *thread oversubscription*.
- **Pemrosesan Paralel (`--workers`)**: worker pool terbatas per PDF untuk mempercepat render gambar & OCR pada perangkat multi-core.
- **Hardening Mode Publik**: `PUT /api/settings` dinonaktifkan (`403 Forbidden`), batas halaman `MaxPDFPages = 800`, kepercayaan header proxy terbatas ke loopback, timeout HTTP ketat, dan parameter `Workers` hanya dapat diatur dari server/CLI.

## Kebutuhan Sistem Eksternal

- **`poppler-utils`** (`pdfinfo`, `pdftohtml`, `pdftoppm`, `pdfimages`) — wajib.
- **`tesseract-ocr`** (+ data bahasa `eng` & `ind`) — opsional/rekomendasi untuk PDF hasil scan.
- **`qpdf`** — wajib untuk fitur crop margin & hapus halaman di editor PDF pra-konversi.
- **`epubcheck`** — opsional untuk validasi tambahan EPUB 3.

## Instalasi Dependensi & Menjalankan per Platform

### Linux (Debian / Ubuntu)
```bash
sudo apt update
sudo apt install -y poppler-utils tesseract-ocr tesseract-ocr-eng tesseract-ocr-ind qpdf golang-go

go build -trimpath -ldflags="-s -w" -o pdf2epub ./cmd/pdf2epub
./pdf2epub --check-deps
./pdf2epub --host 0.0.0.0 --port 8000 --max-jobs 2 --workers 2 --job-ttl-seconds 3600
```

### CachyOS / Arch Linux
```bash
sudo pacman -S --needed poppler tesseract tesseract-data-eng tesseract-data-ind qpdf go

go build -trimpath -ldflags="-s -w" -o pdf2epub ./cmd/pdf2epub
./pdf2epub --check-deps
./pdf2epub --host 0.0.0.0 --port 8000 --max-jobs 2 --workers 4 --job-ttl-seconds 3600
```

### macOS (Homebrew)
```bash
brew install poppler tesseract tesseract-lang qpdf go

go build -trimpath -ldflags="-s -w" -o pdf2epub ./cmd/pdf2epub
./pdf2epub --check-deps
./pdf2epub --host 127.0.0.1 --port 8000 --max-jobs 2 --workers 4 --job-ttl-seconds 3600
```
Untuk binary siap pakai Apple Silicon: `make mac` (menghasilkan `pdf2epub-darwin-arm64`).

### Raspberry Pi (3B / 4 / 5 — ARM64)
```bash
sudo apt update
sudo apt install -y poppler-utils tesseract-ocr tesseract-ocr-eng tesseract-ocr-ind qpdf
```
Disarankan cross-compile dari PC/Mac agar hemat waktu & RAM:
```bash
make arm64
# salin pdf2epub-linux-arm64 ke Raspberry Pi, lalu chmod +x
```
Rekomendasi runtime untuk **Raspberry Pi 3B (1 GB RAM)**:
```bash
GOMEMLIMIT=192MiB ./pdf2epub \
  --host 0.0.0.0 --port 8000 \
  --max-jobs 1 --workers 1 --job-ttl-seconds 900
```
Untuk Raspberry Pi 4/5 (4–8 GB RAM), gunakan `--workers 2` hingga `--workers 4`.

### Termux (Android)

1. **Pasang paket di Termux** (gunakan Termux dari F-Droid / GitHub, bukan Play Store):
   ```bash
   pkg update && pkg upgrade -y
   pkg install -y poppler tesseract qpdf golang
   ```
   Jika bahasa Indonesia (`ind.traineddata`) belum tersedia di paket Tesseract Termux:
   ```bash
   curl -fsSL -o "$PREFIX/share/tessdata/ind.traineddata" \
     https://github.com/tesseract-ocr/tessdata_fast/raw/main/ind.traineddata
   ```
   *(Opsional, pastikan `eng.traineddata` juga ada di `$PREFIX/share/tessdata/`.)*

2. **Build langsung di Termux** (atau salin binary dari `make arm64`):
   ```bash
   cd ~/pdf2epub-go
   go build -trimpath -ldflags="-s -w" -o pdf2epub ./cmd/pdf2epub
   ./pdf2epub --check-deps
   ```

3. **Jalankan di foreground** (akses lokal / LAN):
   ```bash
   # Jaga CPU tetap aktif saat layar mati (butuh Termux:API jika dipakai)
   command -v termux-wake-lock >/dev/null && termux-wake-lock

   # Untuk HP RAM 2–4 GB, gunakan --max-jobs 1 dan --workers 1 atau 2
   GOMEMLIMIT=192MiB ./pdf2epub \
     --host 0.0.0.0 --port 8000 \
     --max-jobs 1 --workers 2 --job-ttl-seconds 900
   ```
   Buka `http://127.0.0.1:8000` di browser HP, atau `http://<IP-HP>:8000` dari perangkat satu Wi-Fi. Jika memakai `cloudflared`, jalankan dengan `--host 127.0.0.1`.

4. **Jalankan di background dengan `restart_service.sh`**:
   ```bash
   chmod +x scripts/restart_service.sh
   HOST="127.0.0.1" PORT="8000" MAX_JOBS="1" TTL_SECONDS="900" ./scripts/restart_service.sh
   ```

5. **Auto-start saat HP boot (`Termux:Boot`)**:
   ```bash
   mkdir -p ~/.termux/boot
   cp ~/pdf2epub-go/scripts/boot_pdf2epub.sh ~/.termux/boot/start-pdf2epub.sh
   chmod +x ~/pdf2epub-go/scripts/restart_service.sh ~/.termux/boot/start-pdf2epub.sh
   ```
   `boot_pdf2epub.sh` mengaktifkan `termux-wake-lock`, memastikan `sshd` berjalan, dan menjalankan `pdf2epub` di `127.0.0.1:8000`. Jika `cloudflared` dijalankan terpisah, biarkan blok `cloudflared` di bagian bawah skrip tetap dikomentari.

## Referensi Flag Server & CLI

### Mode Server Web / PWA (`./pdf2epub`)
| Flag | Default | Keterangan |
|---|---|---|
| `-host` | `0.0.0.0` | Alamat listen (`127.0.0.1` untuk lokal/tunnel, `0.0.0.0` untuk LAN) |
| `-port` | `8000` | Port server HTTP |
| `-max-jobs` | `2` | Maksimal job konversi paralel |
| `-workers` | `1` | Worker paralel per PDF (`1`–`16`, mis. `4` untuk render/OCR lebih cepat) |
| `-max-pages` | `800` | Batas maksimal halaman per file PDF yang diunggah |
| `-max-session` | `10` | Maksimal sesi aktif bersamaan (`0` = tanpa batas; lebihnya dapat halaman HTTP `429`) |
| `-session-idle-minutes` | `15` | Durasi idle sebelum slot sesi dilepas otomatis (menit, min `1`) |
| `-job-ttl-seconds` | `3600` | Hapus otomatis job selesai lebih lama dari N detik (`0` = nonaktif) |
| `-jobs-dir` | `_web_jobs` | Folder penyimpanan job (bisa via env `WEB_JOBS_DIR`) |
| `-check-deps` | `false` | Periksa dependensi sistem lalu keluar |

### Mode CLI (`./pdf2epub convert`)
| Flag | Default | Keterangan |
|---|---|---|
| `-in` | *(wajib)* | Path file PDF / komik (`.cbz`, `.cbr`, `.cb7`, `.cbt`) sumber (juga bisa argumen posisional pertama) |
| `-out` | `<nama>.epub` | Path file EPUB 3 output |
| `-ocr-lang` | `eng+ind` | Bahasa OCR Tesseract |
| `-no-ocr` | `false` | Matikan OCR |
| `-all-pages-as-image` | `false` | Simpan semua halaman PDF langsung sebagai gambar tanpa OCR/ekstraksi teks |
| `-non-latin-as-image` | `false` | Simpan teks non-Latin/Arab sebagai gambar inline |
| `-center-align-as-image` | `false` | Simpan blok teks rata tengah sebagai gambar |
| `-image-pages` | `""` | Nomor halaman wajib gambar (mis. `2,3,10-12`) |
| `-exclude-pages` | `""` | Nomor halaman yang dihapus (mis. `5,20-22`) |
| `-cover` | `""` | Path cover eksternal (JPG/PNG) |
| `-workers` | `1` | Jumlah worker paralel per PDF |

Contoh CLI:
```bash
./pdf2epub convert -in buku.pdf -out buku.epub \
  --ocr-lang eng+ind --non-latin-as-image --center-align-as-image --workers 4
```

### Environment Variable Otomatis
- `GOMEMLIMIT`: default `256 MiB` (via `debug.SetMemoryLimit`) jika tidak di-set.
- `OMP_THREAD_LIMIT`: default `1` untuk mencegah rebutan thread saat Tesseract jalan paralel.
- `WEB_JOBS_DIR`: override default folder `-jobs-dir`.

## Build, Cross-Compile & Pengujian

```bash
make build      # binary untuk OS/arch saat ini -> ./pdf2epub
make amd64      # binary statis Linux amd64     -> ./pdf2epub-linux-amd64
make arm64      # binary statis Linux arm64     -> ./pdf2epub-linux-arm64
make mac        # binary statis macOS arm64     -> ./pdf2epub-darwin-arm64

go vet ./...
go test -race ./...
```
