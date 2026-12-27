package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"pdf2epub-go/internal/config"
	"pdf2epub-go/internal/epub"
	"pdf2epub-go/internal/pdf"
	"pdf2epub-go/internal/server"
	"pdf2epub-go/internal/text"
)

func main() {
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(256 << 20)
	}
	if os.Getenv("OMP_THREAD_LIMIT") == "" {
		_ = os.Setenv("OMP_THREAD_LIMIT", "1")
	}
	if len(os.Args) > 1 && os.Args[1] == "convert" {
		runCLI(os.Args[2:])
		return
	}
	runServer(os.Args[1:])
}

func runServer(args []string) {
	fs := flag.NewFlagSet("pdf2epub", flag.ExitOnError)
	host := fs.String("host", "0.0.0.0", "Host listen (gunakan 0.0.0.0 untuk akses LAN/HP)")
	port := fs.Int("port", 8000, "Port server web")
	maxJobs := fs.Int("max-jobs", 2, "Maksimal konversi paralel")
	workers := fs.Int("workers", 1, "Jumlah worker paralel per PDF (mis. 4 untuk OCR/render lebih cepat)")
	maxPages := fs.Int("max-pages", server.MaxPDFPages, "Batas maksimal halaman per file PDF")
	maxSession := fs.Int("max-session", server.DefaultMaxSessions, "Maksimal sesi aktif bersamaan (0 = tanpa batas)")
	sessionIdleMin := fs.Int("session-idle-minutes", 15, "Durasi idle sebelum slot sesi dilepas (menit, min 1)")
	ttlSeconds := fs.Int("job-ttl-seconds", 3600, "Auto-cleanup job selesai lebih lama dari N detik (0 = nonaktif)")
	jobsDir := fs.String("jobs-dir", envOr("WEB_JOBS_DIR", "_web_jobs"), "Folder penyimpanan job")
	checkDeps := fs.Bool("check-deps", false, "Periksa ketersediaan dependensi sistem lalu keluar")
	_ = fs.Parse(args)

	if *checkDeps {
		printDeps()
		return
	}

	srv, err := server.New(*jobsDir, *maxJobs, *ttlSeconds)
	if err != nil {
		log.Fatalf("Gagal memulai server: %v", err)
	}
	defer srv.Close()
	srv.SetWorkers(*workers)
	srv.SetMaxPages(*maxPages)
	srv.SetMaxSessions(*maxSession)
	idleMin := *sessionIdleMin
	if idleMin < 1 {
		idleMin = 1
	}
	srv.SetSessionIdleTTL(time.Duration(idleMin) * time.Minute)

	addr := fmt.Sprintf("%s:%d", *host, *port)
	log.Printf("PDF Converter (Go) berjalan di http://%s (jobs dir: %s, max jobs: %d, workers: %d, max pages: %d, max session: %d, session idle: %dm, TTL: %ds)", addr, *jobsDir, *maxJobs, *workers, *maxPages, *maxSession, idleMin, *ttlSeconds)
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		ReadTimeout:       120 * time.Second,
		WriteTimeout:      180 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("Server berhenti: %v", err)
	}
}

func runCLI(args []string) {
	fs := flag.NewFlagSet("pdf2epub convert", flag.ExitOnError)
	inPath := fs.String("in", "", "Path file PDF sumber")
	outPath := fs.String("out", "", "Path file EPUB output (default: <nama>.epub)")
	ocrLang := fs.String("ocr-lang", "eng+ind", "Bahasa OCR Tesseract")
	noOCR := fs.Bool("no-ocr", false, "Matikan OCR")
	allPagesImg := fs.Bool("all-pages-as-image", false, "Simpan semua halaman sebagai gambar tanpa OCR/ekstraksi teks")
	nonLatin := fs.Bool("non-latin-as-image", false, "Simpan teks non-Latin/Arab sebagai gambar inline")
	centerImg := fs.Bool("center-align-as-image", false, "Simpan blok teks rata tengah sebagai gambar")
	imagePages := fs.String("image-pages", "", "Nomor halaman wajib gambar (mis. 2,3,10-12)")
	excludePages := fs.String("exclude-pages", "", "Nomor halaman yang dihapus (mis. 5,20-22)")
	cover := fs.String("cover", "", "Path cover eksternal (JPG/PNG)")
	workers := fs.Int("workers", 1, "Jumlah worker paralel per PDF")
	_ = fs.Parse(args)

	if *inPath == "" {
		if fs.NArg() > 0 {
			*inPath = fs.Arg(0)
		} else {
			log.Fatal("Gunakan: pdf2epub convert -in buku.pdf [-out buku.epub]")
		}
	}

	opts := config.DefaultOptions()
	opts.OCRLanguages = *ocrLang
	opts.OCREnabled = !*noOCR
	opts.AllPagesAsImage = *allPagesImg
	opts.NonLatinAsImage = *nonLatin
	opts.CenterAlignAsImage = *centerImg
	opts.ImageOnlyPages = *imagePages
	opts.ExcludePages = *excludePages
	opts.ExternalCoverPath = *cover
	opts.Workers = *workers
	opts = config.Sanitize(opts)

	target := *outPath
	if target == "" {
		target = strings.TrimSuffix(*inPath, filepath.Ext(*inPath)) + ".epub"
	}

	analyzeFn := pdf.Analyze
	if pdf.IsComicArchive(*inPath) {
		analyzeFn = pdf.AnalyzeComic
	}
	doc, err := analyzeFn(*inPath, opts, func(stage string, cur, tot int) {
		fmt.Printf("\r[%d/%d] %s", cur, tot, stage)
	}, nil)
	fmt.Println()
	if err != nil {
		log.Fatalf("Gagal menganalisis PDF: %v", err)
	}
	text.CleanDocument(doc, opts)
	if err := epub.Build(doc, opts, target); err != nil {
		log.Fatalf("Gagal membuat EPUB: %v", err)
	}
	fmt.Printf("EPUB 3 berhasil dibuat: %s\n", target)
}

func printDeps() {
	deps := pdf.CheckDependencies()
	status := func(ok bool) string {
		if ok {
			return "OK"
		}
		return "MISSING"
	}
	fmt.Println("Status Dependensi (pdf2epub-go):")
	fmt.Printf("  - Backend PDF (%s): %s\n", pdf.BackendName(), status(deps.PDFBackend))
	fmt.Printf("  - Tesseract OCR: %s\n", status(deps.TesseractOCR))
	fmt.Printf("  - QPDF (crop & hapus halaman PDF): %s\n", status(deps.QPDF))
	fmt.Printf("  - EPUBCheck (opsional): %s\n", status(deps.EPUBCheck))
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
