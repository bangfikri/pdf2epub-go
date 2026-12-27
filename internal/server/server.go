package server

import (
	"archive/zip"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"io/fs"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"pdf2epub-go/internal/config"
	"pdf2epub-go/internal/epub"
	"pdf2epub-go/internal/models"
	"pdf2epub-go/internal/pdf"
	"pdf2epub-go/internal/text"
)

//go:embed all:web_static
var embeddedStatic embed.FS

var forbiddenCharsRe = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]+`)

const (
	maxUploadBytes       = 30 << 20  // 30 MB max HTTP upload body (public mode)
	multipartMemoryLimit = 8 << 20   // 8 MB in-RAM multipart buffer; remainder spills to disk
	sessionCookieName    = "pdf2epub_sid"
)

// Server wraps the HTTP handler and JobManager.
type Server struct {
	jm        *JobManager
	staticFS  fs.FS
	mux       *http.ServeMux
	pdfSem    chan struct{}
	workers   int
	maxPages  int
	sessions  *SessionTracker
	stopCh    chan struct{}
}

// New constructs a Server with embedded web_static assets and starts TTL cleanup.
func New(jobsDir string, maxConcurrent, ttlSeconds int) (*Server, error) {
	jm, err := NewJobManager(jobsDir, maxConcurrent, ttlSeconds)
	if err != nil {
		return nil, err
	}
	sub, err := fs.Sub(embeddedStatic, "web_static")
	if err != nil {
		return nil, err
	}
	s := &Server{
		jm:       jm,
		staticFS: sub,
		mux:      http.NewServeMux(),
		pdfSem:   make(chan struct{}, 2),
		workers:  1,
		maxPages: MaxPDFPages,
		sessions: NewSessionTracker(DefaultMaxSessions, DefaultSessionIdleTTL),
		stopCh:   make(chan struct{}),
	}
	s.registerRoutes()
	go s.cleanupLoop()
	return s, nil
}

// SetWorkers configures the number of parallel page workers per PDF conversion.
func (s *Server) SetWorkers(n int) {
	if n < 1 {
		n = 1
	} else if n > 16 {
		n = 16
	}
	s.workers = n
}

// SetMaxPages configures the maximum allowed page count per uploaded PDF.
func (s *Server) SetMaxPages(n int) {
	if n < 1 {
		n = MaxPDFPages
	}
	s.maxPages = n
}

func (s *Server) effectiveMaxPages() int {
	if s.maxPages < 1 {
		return MaxPDFPages
	}
	return s.maxPages
}

// SetMaxSessions configures the maximum concurrent active sessions (0 = unlimited).
func (s *Server) SetMaxSessions(n int) {
	s.sessions.SetMax(n)
}

// SetSessionIdleTTL configures the idle timeout before a session slot is freed.
func (s *Server) SetSessionIdleTTL(d time.Duration) {
	s.sessions.SetIdleTTL(d)
}

// Handler returns the root http.Handler.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		s.mux.ServeHTTP(w, r)
	})
}

// Close stops background cleanup goroutines.
func (s *Server) Close() {
	select {
	case <-s.stopCh:
	default:
		close(s.stopCh)
	}
}

func (s *Server) cleanupLoop() {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			s.jm.CleanupExpired()
			s.sessions.Prune()
		case <-s.stopCh:
			return
		}
	}
}

func (s *Server) registerRoutes() {
	fileSrv := http.FileServer(http.FS(s.staticFS))

	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			sid := sessionPeek(r)
			if allowed, active, maxLimit, waitSec := s.sessions.Allow(sid); !allowed {
				w.Header().Set("Retry-After", strconv.Itoa(waitSec))
				w.Header().Set("Cache-Control", "private, no-store")
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write(renderSessionLimitPage(active, maxLimit, waitSec))
				return
			}
			s.serveEmbedded(w, "index.html", "text/html; charset=utf-8", "private, no-cache")
		case "/manifest.json":
			s.serveEmbedded(w, "manifest.json", "application/manifest+json", "private, no-cache")
		case "/sw.js":
			s.serveEmbedded(w, "sw.js", "application/javascript", "private, no-cache")
		default:
			if strings.HasPrefix(r.URL.Path, "/api/") {
				s.handleAPI(w, r)
				return
			}
			writeJSON(w, http.StatusNotFound, map[string]any{"detail": "Not found"})
		}
	})

	s.mux.Handle("/static/", http.StripPrefix("/static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "vendor/pdfjs-") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "private, no-cache")
		}
		fileSrv.ServeHTTP(w, r)
	})))

	s.mux.HandleFunc("/api/", s.handleAPI)
}

func (s *Server) serveEmbedded(w http.ResponseWriter, name, contentType, cacheControl string) {
	data, err := fs.ReadFile(s.staticFS, name)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", cacheControl)
	_, _ = w.Write(data)
}

func (s *Server) handleAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	path := r.URL.Path
	sidPeek := sessionPeek(r)
	if path == "/api/session/release" && r.Method == http.MethodPost {
		s.sessions.Release(sidPeek)
		writeJSON(w, http.StatusOK, map[string]any{"released": true})
		return
	}
	exempt := path == "/api/health" || path == "/api/system"
	if !exempt {
		if allowed, active, maxLimit, waitSec := s.sessions.Allow(sidPeek); !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(waitSec))
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"detail":              fmt.Sprintf("Batas sesi aktif tercapai (%d/%d). Silakan tunggu sesi pengguna lain selesai.", active, maxLimit),
				"code":                "max_session_reached",
				"active_sessions":     active,
				"max_sessions":        maxLimit,
				"retry_after_seconds": waitSec,
			})
			return
		}
	}
	session := sessionFromRequest(w, r)

	switch {
	case path == "/api/health" && r.Method == http.MethodGet:
		s.handleHealth(w)
	case path == "/api/system" && r.Method == http.MethodGet:
		s.handleSystem(w)
	case path == "/api/settings" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, s.jm.LoadSettings())
	case path == "/api/settings" && r.Method == http.MethodPut:
		writeJSON(w, http.StatusForbidden, map[string]any{"detail": "Pengaturan default global dinonaktifkan pada mode publik."})
	case path == "/api/convert" && r.Method == http.MethodPost:
		s.handleConvert(w, r, session)
	case path == "/api/pdf/inspect" && r.Method == http.MethodPost:
		s.handlePDFInspect(w, r)
	case path == "/api/pdf/preview" && r.Method == http.MethodPost:
		s.handlePDFPreview(w, r)
	case path == "/api/pdf/edit" && r.Method == http.MethodPost:
		s.handlePDFEdit(w, r)
	case path == "/api/jobs" && r.Method == http.MethodGet:
		list := s.jm.List(session)
		writeJSON(w, http.StatusOK, map[string]any{"jobs": list})
	case path == "/api/jobs/cleanup" && r.Method == http.MethodPost:
		removed := s.jm.CleanupSession(session)
		writeJSON(w, http.StatusOK, map[string]any{"removed": removed})
	case strings.HasPrefix(path, "/api/jobs/"):
		s.handleJobSubroute(w, r, session, strings.TrimPrefix(path, "/api/jobs/"))
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "Endpoint tidak ditemukan."})
	}
}

func (s *Server) handleHealth(w http.ResponseWriter) {
	deps := pdf.CheckDependencies()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":            "ok",
		"pdf_backend":       pdf.BackendName(),
		"dependencies":      deps,
		"supported_formats": []string{"epub"},
		"defaults":          config.DefaultOptions(),
	})
}

func (s *Server) handleSystem(w http.ResponseWriter) {
	active, queued := s.jm.ActiveCounts()
	var sysUptime *int64
	if raw, err := os.ReadFile("/proc/uptime"); err == nil {
		fields := strings.Fields(string(raw))
		if len(fields) > 0 {
			if f, err := strconv.ParseFloat(fields[0], 64); err == nil {
				v := int64(f)
				sysUptime = &v
			}
		}
	}
	activeSess, maxSess, sessIdle := s.sessions.Stats()
	writeJSON(w, http.StatusOK, map[string]any{
		"app_uptime_seconds":    int64(time.Since(s.jm.appStartTime).Seconds()),
		"system_uptime_seconds": sysUptime,
		"job_ttl_seconds":       s.jm.ttlSeconds,
		"active_jobs":           active,
		"queued_jobs":           queued,
		"active_sessions":       activeSess,
		"max_sessions":          maxSess,
		"session_idle_seconds":  sessIdle,
	})
}

func (s *Server) handleConvert(w http.ResponseWriter, r *http.Request, session string) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	if err := r.ParseMultipartForm(multipartMemoryLimit); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "Gagal membaca form upload."})
		return
	}
	files := r.MultipartForm.File["pdfs"]
	if len(files) == 0 {
		files = r.MultipartForm.File["files"]
	}
	if len(files) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "Unggah minimal 1 file PDF."})
		return
	}

	opts := config.DefaultOptions()
	if rawOpts := r.FormValue("options"); rawOpts != "" {
		_ = json.Unmarshal([]byte(rawOpts), &opts)
	}
	opts = config.Sanitize(opts)

	rec, err := s.jm.CreateJobWithIP(session, clientIPFromRequest(r), len(files), opts)
	if err != nil {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"detail": err.Error()})
		return
	}

	clientIP := clientIPFromRequest(r)
	var tasks []pdfTask
	var books []JobBook
	var skippedLogs []string
	lastReason := ""
	addSkipped := func(fname, reason string) {
		lastReason = reason
		logLine := fmt.Sprintf("%s | WARN | Dilewati: %s", nowTS(), reason)
		skippedLogs = append(skippedLogs, logLine)
		books = append(books, JobBook{
			Index:    len(books) + 1,
			Filename: fname,
			Status:   "failed",
			Stage:    "Dilewati",
			Error:    reason,
			Logs:     []string{logLine},
		})
	}
	for idx, fh := range files {
		fname := safeFilename(fh.Filename, fmt.Sprintf("dokumen_%d.pdf", idx+1))
		dst := filepath.Join(rec.dir, "input", fname)
		if err := saveUploadedFile(fh, dst); err != nil {
			addSkipped(fname, fmt.Sprintf("Gagal menyimpan %s: %v", fname, err))
			continue
		}
		pageCount := 0
		if pdf.IsComicArchive(dst) {
			cInfo, err := pdf.InspectComic(dst)
			if err != nil {
				_ = os.Remove(dst)
				addSkipped(fname, fmt.Sprintf("Gagal membaca komik %s: %v", fname, err))
				continue
			}
			pageCount = cInfo.PageCount
			if pageCount <= 0 {
				_ = os.Remove(dst)
				addSkipped(fname, fmt.Sprintf("Arsip komik %s tidak memiliki gambar halaman.", fname))
				continue
			}
		} else {
			if !isPDFFile(dst) {
				_ = os.Remove(dst)
				addSkipped(fname, fmt.Sprintf("File %s bukan PDF/CBZ/CBR/CB7/CBT yang valid.", fname))
				continue
			}
			info, err := pdf.InspectPDF(dst)
			if err != nil {
				_ = os.Remove(dst)
				addSkipped(fname, fmt.Sprintf("Gagal membaca PDF %s: %v", fname, err))
				continue
			}
			pageCount = info.PageCount
			if pageCount <= 0 {
				_ = os.Remove(dst)
				addSkipped(fname, fmt.Sprintf("PDF %s tidak memiliki halaman.", fname))
				continue
			}
		}
		maxPages := s.effectiveMaxPages()
		if pageCount > maxPages {
			_ = os.Remove(dst)
			addSkipped(fname, fmt.Sprintf("Jumlah halaman %s (%d) melebihi batas maksimal %d halaman.", fname, pageCount, maxPages))
			continue
		}
		bookIdx := len(books)
		tasks = append(tasks, pdfTask{bookIdx: bookIdx, path: dst})
		books = append(books, JobBook{
			Index:    bookIdx + 1,
			Filename: fname,
			Status:   "queued",
			Stage:    "Menunggu antrean...",
			Logs:     []string{},
		})
	}
	if len(tasks) == 0 {
		s.jm.Delete(rec.JobID, session)
		s.jm.ClearCooldown(session, clientIP)
		if lastReason == "" {
			lastReason = "Tidak ada file PDF valid yang diterima."
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": lastReason})
		return
	}

	if covFiles := r.MultipartForm.File["cover"]; len(covFiles) > 0 {
		covName := safeFilename(covFiles[0].Filename, "cover.jpg")
		covPath := filepath.Join(rec.dir, "input", "ext_"+covName)
		if err := saveUploadedFile(covFiles[0], covPath); err == nil {
			if rawCov, err := os.ReadFile(covPath); err == nil && isValidImageBytes(rawCov) {
				opts.ExternalCoverPath = covPath
			} else {
				_ = os.Remove(covPath)
			}
		}
	}

	s.jm.Update(rec.JobID, func(jr *JobRecord) {
		jr.Books = books
		jr.Total = len(tasks)
		jr.Options = opts
		if len(skippedLogs) > 0 {
			jr.Logs = append(jr.Logs, skippedLogs...)
		}
	})

	go s.runJob(rec.JobID, tasks, opts)
	writeJSON(w, http.StatusOK, s.jm.Get(rec.JobID, session))
}

type pdfTask struct {
	bookIdx int
	path    string
}

func updateBatchProgressLocked(jr *JobRecord) {
	if len(jr.Books) == 0 {
		return
	}
	total := 0
	skipped := 0
	sumPct := 0
	running := 0
	done := 0
	lastRunning := ""
	for _, b := range jr.Books {
		if b.Status == "failed" && b.Stage == "Dilewati" {
			skipped++
			continue
		}
		total++
		sumPct += b.ProgressPct
		switch b.Status {
		case "running":
			running++
			lastRunning = b.Filename
		case "completed", "failed", "cancelled":
			done++
		}
	}
	if total == 0 {
		return
	}
	jr.Total = total
	jr.ProgressPct = sumPct / total
	jr.Current = done
	if total == 1 && lastRunning != "" {
		jr.Stage = fmt.Sprintf("[1/1] %s", lastRunning)
	} else if total > 1 {
		if skipped > 0 {
			jr.Stage = fmt.Sprintf("Memproses %d/%d PDF paralel (%d selesai, %d dilewati)...", running, total, done, skipped)
		} else {
			jr.Stage = fmt.Sprintf("Memproses %d/%d PDF paralel (%d selesai)...", running, total, done)
		}
	}
}

func (s *Server) runJob(jobID string, tasks []pdfTask, opts models.ConvertOptions) {
	defer func() {
		for _, t := range tasks {
			_ = os.Remove(t.path)
		}
		if opts.ExternalCoverPath != "" {
			_ = os.Remove(opts.ExternalCoverPath)
		}
	}()

	if s.jm.IsCancelled(jobID) {
		return
	}

	totalBooks := len(tasks)
	parallelLimit := s.jm.maxConcurrent
	if parallelLimit < 1 {
		parallelLimit = 1
	}
	if totalBooks < parallelLimit {
		parallelLimit = totalBooks
	}

	s.jm.Update(jobID, func(jr *JobRecord) {
		jr.Status = "running"
		jr.Stage = "Memulai konversi EPUB..."
		jr.Logs = append(jr.Logs, fmt.Sprintf("%s | INFO | Memproses %d file PDF (paralel maks %d job, %d worker/PDF)", nowTS(), totalBooks, parallelLimit, s.workers))
	})

	jobDir := filepath.Join(s.jm.rootDir, jobID)
	outDir := filepath.Join(jobDir, "output")

	var anyOK int32
	var wasCancelled int32
	var nameMu sync.Mutex
	usedNames := make(map[string]int, totalBooks)
	var wg sync.WaitGroup

	for _, t := range tasks {
		wg.Add(1)
		go func(idx int, p string) {
			defer wg.Done()
			if s.jm.IsCancelled(jobID) {
				atomic.StoreInt32(&wasCancelled, 1)
				s.jm.Update(jobID, func(jr *JobRecord) {
					jr.Books[idx].Status = "cancelled"
					jr.Books[idx].Stage = "Dibatalkan"
					updateBatchProgressLocked(jr)
				})
				return
			}

			s.jm.sem <- struct{}{}
			defer func() { <-s.jm.sem }()

			if s.jm.IsCancelled(jobID) {
				atomic.StoreInt32(&wasCancelled, 1)
				s.jm.Update(jobID, func(jr *JobRecord) {
					jr.Books[idx].Status = "cancelled"
					jr.Books[idx].Stage = "Dibatalkan"
					updateBatchProgressLocked(jr)
				})
				return
			}

			baseName := filepath.Base(p)
			s.jm.Update(jobID, func(jr *JobRecord) {
				jr.Books[idx].Status = "running"
				jr.Books[idx].Stage = "Menganalisis PDF..."
				updateBatchProgressLocked(jr)
			})

			bookOpts := opts
			bookOpts.Workers = s.workers
			analyzeFn := pdf.Analyze
			if pdf.IsComicArchive(p) {
				analyzeFn = pdf.AnalyzeComic
			}
			doc, err := analyzeFn(p, bookOpts, func(stage string, cur, tot int) {
				pct := 0
				if tot > 0 {
					pct = int(float64(cur) / float64(tot) * 90.0)
				}
				s.jm.Update(jobID, func(jr *JobRecord) {
					jr.Books[idx].Stage = stage
					jr.Books[idx].Current = cur
					jr.Books[idx].Total = tot
					jr.Books[idx].ProgressPct = pct
					updateBatchProgressLocked(jr)
				})
			}, func() bool {
				return s.jm.IsCancelled(jobID)
			})
			if err != nil {
				if s.jm.IsCancelled(jobID) {
					atomic.StoreInt32(&wasCancelled, 1)
					s.jm.Update(jobID, func(jr *JobRecord) {
						jr.Books[idx].Status = "cancelled"
						jr.Books[idx].Stage = "Dibatalkan"
						updateBatchProgressLocked(jr)
					})
					return
				}
				s.jm.Update(jobID, func(jr *JobRecord) {
					jr.Books[idx].Status = "failed"
					jr.Books[idx].Stage = "Gagal"
					jr.Books[idx].Error = err.Error()
					jr.Logs = append(jr.Logs, fmt.Sprintf("%s | ERROR | %s: %s", nowTS(), baseName, err.Error()))
					updateBatchProgressLocked(jr)
				})
				return
			}

			text.CleanDocument(doc, bookOpts)
			epubStem := sanitizeStem(doc.Metadata.Title, strings.TrimSuffix(baseName, filepath.Ext(baseName)))
			nameMu.Lock()
			cnt := usedNames[epubStem]
			usedNames[epubStem] = cnt + 1
			nameMu.Unlock()
			if cnt > 0 {
				epubStem = fmt.Sprintf("%s_%d", epubStem, cnt+1)
			}
			epubName := epubStem + ".epub"
			epubPath := filepath.Join(outDir, epubName)

			if err := epub.Build(doc, bookOpts, epubPath); err != nil {
				s.jm.Update(jobID, func(jr *JobRecord) {
					jr.Books[idx].Status = "failed"
					jr.Books[idx].Stage = "Gagal membuat EPUB"
					jr.Books[idx].Error = err.Error()
					jr.Logs = append(jr.Logs, fmt.Sprintf("%s | ERROR | Build EPUB %s: %s", nowTS(), baseName, err.Error()))
					updateBatchProgressLocked(jr)
				})
				return
			}

			stat, _ := os.Stat(epubPath)
			var size int64
			if stat != nil {
				size = stat.Size()
			}
			_ = os.Remove(p)
			atomic.StoreInt32(&anyOK, 1)
			s.jm.Update(jobID, func(jr *JobRecord) {
				jr.Books[idx].Status = "completed"
				jr.Books[idx].Stage = "Selesai!"
				jr.Books[idx].ProgressPct = 100
				jr.Outputs = append(jr.Outputs, JobOutput{
					Filename:   epubName,
					Format:     "epub",
					SizeBytes:  size,
					Success:    true,
					Message:    "EPUB 3 berhasil dibuat",
					Download:   fmt.Sprintf("/api/jobs/%s/download/%s", jobID, epubName),
					InspectURL: fmt.Sprintf("/api/jobs/%s/inspect/%s", jobID, epubName),
					CoverURL:   fmt.Sprintf("/api/jobs/%s/cover/%s", jobID, epubName),
				})
				jr.Summaries = append(jr.Summaries, map[string]any{
					"source_file": baseName,
					"title":       doc.Metadata.Title,
					"stats":       doc.Stats,
					"formats": []map[string]any{{
						"format":     "epub",
						"filename":   epubName,
						"size_bytes": size,
						"success":    true,
					}},
				})
				jr.Logs = append(jr.Logs, fmt.Sprintf("%s | INFO | EPUB selesai: %s (%d bytes)", nowTS(), epubName, size))
				updateBatchProgressLocked(jr)
			})
		}(t.bookIdx, t.path)
	}

	wg.Wait()

	s.jm.Update(jobID, func(jr *JobRecord) {
		if atomic.LoadInt32(&anyOK) == 1 {
			jr.Status = "completed"
			jr.Stage = "Selesai!"
			jr.ProgressPct = 100
		} else if atomic.LoadInt32(&wasCancelled) == 1 || jr.CancelFlag {
			jr.Status = "cancelled"
			jr.Stage = "Dibatalkan oleh pengguna."
		} else {
			jr.Status = "failed"
			jr.Stage = "Gagal konversi."
			jr.Error = "Semua file gagal dikonversi ke EPUB."
		}
	})
}

func (s *Server) handlePDFInspect(w http.ResponseWriter, r *http.Request) {
	if !s.acquirePDFSlot(w) {
		return
	}
	defer func() { <-s.pdfSem }()
	tmp, cleanup, err := saveSingleUpload(w, r, "file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
		return
	}
	defer cleanup()
	if !isPDFFile(tmp) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "File bukan PDF yang valid."})
		return
	}
	res, err := pdf.InspectPDF(tmp)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePDFPreview(w http.ResponseWriter, r *http.Request) {
	if !s.acquirePDFSlot(w) {
		return
	}
	defer func() { <-s.pdfSem }()
	tmp, cleanup, err := saveSingleUpload(w, r, "file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
		return
	}
	defer cleanup()
	if !isPDFFile(tmp) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "File bukan PDF yang valid."})
		return
	}
	pageNum, _ := strconv.Atoi(r.FormValue("page"))
	if pageNum < 1 {
		pageNum = 1
	}
	pngData, total, err := pdf.PreviewPagePNG(tmp, pageNum, 110)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("X-PDF-Page-Count", strconv.Itoa(total))
	_, _ = w.Write(pngData)
}

func (s *Server) handlePDFEdit(w http.ResponseWriter, r *http.Request) {
	if !s.acquirePDFSlot(w) {
		return
	}
	defer func() { <-s.pdfSem }()
	tmp, cleanup, err := saveSingleUpload(w, r, "file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
		return
	}
	defer cleanup()
	if !isPDFFile(tmp) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "File bukan PDF yang valid."})
		return
	}
	crop := pdf.CropOptions{
		Scope:  r.FormValue("crop_scope"),
		Pages:  r.FormValue("crop_pages"),
		Unit:   r.FormValue("crop_unit"),
		Top:    parseFloatForm(r.FormValue("crop_top")),
		Right:  parseFloatForm(r.FormValue("crop_right")),
		Bottom: parseFloatForm(r.FormValue("crop_bottom")),
		Left:   parseFloatForm(r.FormValue("crop_left")),
	}
	edited, summary, err := pdf.EditPDFWithCrop(tmp, r.FormValue("delete_pages"), crop)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
		return
	}
	outName := "edited.pdf"
	if fh := r.MultipartForm.File["file"]; len(fh) > 0 {
		outName = strings.TrimSuffix(safeFilename(fh[0].Filename, "document.pdf"), ".pdf") + "_edited.pdf"
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("X-PDF-Filename", asciiHeaderFilename(outName))
	w.Header().Set("X-PDF-Output-Pages", strconv.Itoa(summary.OutputPages))
	w.Header().Set("X-PDF-Deleted-Count", strconv.Itoa(summary.DeletedCount))
	w.Header().Set("X-PDF-Cropped-Count", strconv.Itoa(summary.CroppedCount))
	_, _ = w.Write(edited)
}

func (s *Server) handleJobSubroute(w http.ResponseWriter, r *http.Request, session, rest string) {
	parts := strings.Split(rest, "/")
	jobID := parts[0]
	if jobID == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "Job tidak ditemukan."})
		return
	}
	rec := s.jm.Get(jobID, session)
	if rec == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "Job tidak ditemukan."})
		return
	}

	if len(parts) == 1 {
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, rec)
			return
		}
		if r.Method == http.MethodDelete {
			s.jm.Delete(jobID, session)
			writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
			return
		}
	}

	action := ""
	if len(parts) >= 2 {
		action = parts[1]
	}

	switch action {
	case "cancel":
		if r.Method == http.MethodPost {
			s.jm.Cancel(jobID, session)
			writeJSON(w, http.StatusOK, s.jm.Get(jobID, session))
			return
		}
	case "download":
		if len(parts) == 3 && r.Method == http.MethodGet {
			fp := resolveSafeOutputFile(rec.dir, parts[2])
			if fp == "" {
				writeJSON(w, http.StatusNotFound, map[string]any{"detail": "File tidak ditemukan."})
				return
			}
			if cd := mime.FormatMediaType("attachment", map[string]string{"filename": filepath.Base(fp)}); cd != "" {
				w.Header().Set("Content-Disposition", cd)
			}
			http.ServeFile(w, r, fp)
			return
		}
	case "download-all":
		if r.Method == http.MethodGet {
			s.serveJobZip(w, rec)
			return
		}
	case "inspect":
		if len(parts) == 3 && r.Method == http.MethodGet {
			fp := resolveSafeOutputFile(rec.dir, parts[2])
			if fp == "" {
				writeJSON(w, http.StatusNotFound, map[string]any{"detail": "File tidak ditemukan."})
				return
			}
			info, err := epub.Inspect(fp)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, info)
			return
		}
	case "preview":
		if len(parts) == 3 && r.Method == http.MethodGet {
			fp := resolveSafeOutputFile(rec.dir, parts[2])
			if fp == "" {
				writeJSON(w, http.StatusNotFound, map[string]any{"detail": "File tidak ditemukan."})
				return
			}
			manifest, err := epub.GetPreviewManifest(fp)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, manifest)
			return
		}
		if len(parts) >= 5 && parts[3] == "asset" && r.Method == http.MethodGet {
			fp := resolveSafeOutputFile(rec.dir, parts[2])
			if fp == "" {
				writeJSON(w, http.StatusNotFound, map[string]any{"detail": "File tidak ditemukan."})
				return
			}
			relPath := strings.Join(parts[4:], "/")
			data, mt, err := epub.ReadAsset(fp, relPath)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"detail": "Aset EPUB tidak ditemukan."})
				return
			}
			w.Header().Set("X-Frame-Options", "SAMEORIGIN")
			w.Header().Set("Content-Security-Policy", "default-src 'self' 'unsafe-inline' data:; script-src 'none'; object-src 'none'; base-uri 'self'")
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("Content-Type", mt)
			_, _ = w.Write(data)
			return
		}
	case "cover":
		if len(parts) == 3 && r.Method == http.MethodGet {
			fp := resolveSafeOutputFile(rec.dir, parts[2])
			if fp == "" {
				writeJSON(w, http.StatusNotFound, map[string]any{"detail": "File tidak ditemukan."})
				return
			}
			data, mt, err := epub.ExtractCover(fp)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"detail": "Cover tidak tersedia."})
				return
			}
			w.Header().Set("Content-Type", mt)
			_, _ = w.Write(data)
			return
		}
	case "edit":
		if len(parts) == 3 && r.Method == http.MethodPost {
			fp := resolveSafeOutputFile(rec.dir, parts[2])
			if fp == "" {
				writeJSON(w, http.StatusNotFound, map[string]any{"detail": "File tidak ditemukan."})
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 32<<20)
			if err := r.ParseMultipartForm(multipartMemoryLimit); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "Gagal membaca form edit EPUB."})
				return
			}
			var req epub.UpdateRequest
			if rawPayload := r.FormValue("payload"); rawPayload != "" {
				if err := json.Unmarshal([]byte(rawPayload), &req); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "Payload JSON edit EPUB tidak valid."})
					return
				}
			}
			var coverBytes []byte
			var coverMT string
			if r.MultipartForm != nil {
				if covFiles := r.MultipartForm.File["cover"]; len(covFiles) > 0 {
					if f, err := covFiles[0].Open(); err == nil {
						data, _ := io.ReadAll(io.LimitReader(f, 8<<20))
						_ = f.Close()
						if isValidImageBytes(data) {
							coverBytes = data
							coverMT = http.DetectContentType(data)
						} else {
							writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "Format gambar sampul harus JPEG atau PNG."})
							return
						}
					}
				}
			}
			if err := epub.Update(fp, req, coverBytes, coverMT); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
				return
			}
			info, err := epub.Inspect(fp)
			if err != nil {
				writeJSON(w, http.StatusOK, map[string]any{"updated": true})
				return
			}
			writeJSON(w, http.StatusOK, info)
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"detail": "Endpoint job tidak ditemukan."})
}

func (s *Server) serveJobZip(w http.ResponseWriter, rec *JobRecord) {
	w.Header().Set("Content-Type", "application/zip")
	if cd := mime.FormatMediaType("attachment", map[string]string{"filename": fmt.Sprintf("pdf2epub_%s.zip", rec.JobID)}); cd != "" {
		w.Header().Set("Content-Disposition", cd)
	}
	zw := zip.NewWriter(w)
	defer zw.Close()

	outDir := filepath.Join(rec.dir, "output")
	entries, err := os.ReadDir(outDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		f, err := os.Open(filepath.Join(outDir, e.Name()))
		if err != nil {
			continue
		}
		fw, err := zw.Create(e.Name())
		if err != nil {
			_ = f.Close()
			continue
		}
		_, _ = io.Copy(fw, f)
		_ = f.Close()
	}
}

func resolveSafeOutputFile(jobDir, filename string) string {
	clean := filepath.Base(filename)
	if clean == "" || clean == "." || clean == ".." || strings.Contains(filename, "/") || strings.Contains(filename, "\\") {
		return ""
	}
	full := filepath.Join(jobDir, "output", clean)
	if st, err := os.Stat(full); err == nil && !st.IsDir() {
		return full
	}
	return ""
}

func saveSingleUpload(w http.ResponseWriter, r *http.Request, field string) (string, func(), error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	if err := r.ParseMultipartForm(multipartMemoryLimit); err != nil {
		return "", func() {}, fmt.Errorf("gagal membaca upload")
	}
	files := r.MultipartForm.File[field]
	if len(files) == 0 {
		return "", func() {}, fmt.Errorf("file %s tidak ditemukan", field)
	}
	tmp, err := os.CreateTemp("", "pdf2epub-up-*.pdf")
	if err != nil {
		return "", func() {}, err
	}
	path := tmp.Name()
	tmp.Close()
	if err := saveUploadedFile(files[0], path); err != nil {
		_ = os.Remove(path)
		return "", func() {}, err
	}
	return path, func() { _ = os.Remove(path) }, nil
}

func saveUploadedFile(fh *multipart.FileHeader, dst string) error {
	src, err := fh.Open()
	if err != nil {
		return err
	}
	defer src.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, src)
	return err
}

func safeFilename(raw, fallback string) string {
	base := filepath.Base(strings.TrimSpace(raw))
	base = forbiddenCharsRe.ReplaceAllString(base, "_")
	if base == "" || base == "." || base == ".." {
		return fallback
	}
	return base
}

func sanitizeStem(title, fallback string) string {
	s := strings.TrimSpace(title)
	if s == "" {
		s = strings.TrimSpace(fallback)
	}
	s = forbiddenCharsRe.ReplaceAllString(s, " ")
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		s = "document"
	}
	if len(s) > 100 {
		s = strings.TrimSpace(s[:100])
	}
	return s
}

func isLoopbackAddr(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(strings.TrimSpace(host))
	return ip != nil && ip.IsLoopback()
}

func sessionPeek(r *http.Request) string {
	if c, err := r.Cookie(sessionCookieName); err == nil && len(c.Value) >= 16 {
		return c.Value
	}
	// Trust proxy IP headers only when directly behind local reverse proxy/cloudflared
	ip := ""
	if isLoopbackAddr(r.RemoteAddr) {
		ip = strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))
		if ip == "" {
			xff := r.Header.Get("X-Forwarded-For")
			if idx := strings.Index(xff, ","); idx > 0 {
				ip = strings.TrimSpace(xff[:idx])
			} else {
				ip = strings.TrimSpace(xff)
			}
		}
	}
	if ip == "" {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err == nil {
			ip = host
		} else {
			ip = r.RemoteAddr
		}
	}
	return SessionKey(ip, r.UserAgent())
}

func sessionFromRequest(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(sessionCookieName); err == nil && len(c.Value) >= 16 {
		return c.Value
	}
	// Trust proxy IP headers only when directly behind local reverse proxy/cloudflared
	ip := ""
	if isLoopbackAddr(r.RemoteAddr) {
		ip = strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))
		if ip == "" {
			xff := r.Header.Get("X-Forwarded-For")
			if idx := strings.Index(xff, ","); idx > 0 {
				ip = strings.TrimSpace(xff[:idx])
			} else {
				ip = strings.TrimSpace(xff)
			}
		}
	}
	if ip == "" {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err == nil {
			ip = host
		} else {
			ip = r.RemoteAddr
		}
	}
	sid := SessionKey(ip, r.UserAgent())
	if r.Header.Get("Sec-Fetch-Site") != "" {
		b := make([]byte, 12)
		if _, err := rand.Read(b); err == nil {
			sid = hex.EncodeToString(b)
			isHTTPS := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
			http.SetCookie(w, &http.Cookie{
				Name:     sessionCookieName,
				Value:    sid,
				Path:     "/",
				HttpOnly: true,
				Secure:   isHTTPS,
				SameSite: http.SameSiteLaxMode,
			})
		}
	}
	return sid
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func nowTS() string {
	return time.Now().Format("15:04:05")
}

func parseFloatForm(raw string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil {
		return 0
	}
	return v
}

func (s *Server) acquirePDFSlot(w http.ResponseWriter) bool {
	select {
	case s.pdfSem <- struct{}{}:
		return true
	default:
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"detail": "Server sedang memproses PDF lain, coba beberapa detik lagi."})
		return false
	}
}

func clientIPFromRequest(r *http.Request) string {
	if isLoopbackAddr(r.RemoteAddr) {
		if ip := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); ip != "" {
			return ip
		}
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if idx := strings.Index(xff, ","); idx > 0 {
				return strings.TrimSpace(xff[:idx])
			}
			return strings.TrimSpace(xff)
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func isPDFFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var buf [1024]byte
	n, err := f.Read(buf[:])
	if n < 5 {
		return false
	}
	_ = err
	return bytes.Contains(buf[:n], []byte("%PDF-"))
}

func isValidImageBytes(data []byte) bool {
	if len(data) < 12 {
		return false
	}
	mt := http.DetectContentType(data)
	return mt == "image/jpeg" || mt == "image/png"
}

func asciiHeaderFilename(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r >= 0x20 && r <= 0x7e && r != '"' && r != '\r' && r != '\n' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	res := strings.TrimSpace(b.String())
	if res == "" {
		return "edited.pdf"
	}
	return res
}
