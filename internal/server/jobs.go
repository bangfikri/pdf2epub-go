package server

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"pdf2epub-go/internal/config"
	"pdf2epub-go/internal/models"
)

const (
	MaxHistoryPerSession = 10
	MaxActivePDFs        = 5
	MaxGlobalActivePDFs  = 15
	MaxPDFPages          = 800
	SubmitCooldown       = 60 * time.Second
)

// JobOutput describes a generated EPUB file inside a job.
type JobOutput struct {
	Filename   string `json:"filename"`
	Format     string `json:"format"`
	SizeBytes  int64  `json:"size_bytes"`
	Success    bool   `json:"success"`
	Message    string `json:"message,omitempty"`
	Download   string `json:"download_url"`
	InspectURL string `json:"inspect_url,omitempty"`
	CoverURL   string `json:"cover_url,omitempty"`
}

// JobBook tracks per-book progress inside a job.
type JobBook struct {
	Index       int      `json:"index"`
	Filename    string   `json:"filename"`
	Status      string   `json:"status"`
	Stage       string   `json:"stage"`
	Current     int      `json:"current"`
	Total       int      `json:"total"`
	ProgressPct int      `json:"progress_pct"`
	Error       string   `json:"error,omitempty"`
	Logs        []string `json:"logs"`
}

// JobRecord represents a persisted conversion job on disk.
type JobRecord struct {
	JobID       string                 `json:"job_id"`
	SessionID   string                 `json:"-"`
	Status      string                 `json:"status"` // queued | running | completed | failed | cancelled
	Stage       string                 `json:"stage"`
	Current     int                    `json:"current"`
	Total       int                    `json:"total"`
	ProgressPct int                    `json:"progress_pct"`
	CreatedAt   float64                `json:"created_at"`
	UpdatedAt   float64                `json:"updated_at"`
	Options     models.ConvertOptions  `json:"options"`
	Logs        []string               `json:"logs"`
	Error       string                 `json:"error,omitempty"`
	Books       []JobBook              `json:"books"`
	Outputs     []JobOutput            `json:"outputs"`
	Summaries   []map[string]any       `json:"summaries"`
	CancelFlag  bool                   `json:"cancel_requested,omitempty"`
	dir         string
}

// JobManager manages job persistence, session limits, concurrency, and TTL cleanup.
type JobManager struct {
	mu            sync.Mutex
	rootDir       string
	ttlSeconds    int
	maxConcurrent int
	sem           chan struct{}
	jobs          map[string]*JobRecord
	lastSubmit    map[string]time.Time
	ipLastSubmit  map[string]time.Time
	settingsPath  string
	appStartTime  time.Time
}

// NewJobManager initializes a disk-backed JobManager.
func NewJobManager(rootDir string, maxConcurrent, ttlSeconds int) (*JobManager, error) {
	if maxConcurrent < 1 {
		maxConcurrent = 1
	}
	if ttlSeconds < 0 {
		ttlSeconds = 0
	}
	if err := os.MkdirAll(rootDir, 0o700); err != nil {
		return nil, err
	}
	jm := &JobManager{
		rootDir:       rootDir,
		ttlSeconds:    ttlSeconds,
		maxConcurrent: maxConcurrent,
		sem:           make(chan struct{}, maxConcurrent),
		jobs:          make(map[string]*JobRecord),
		lastSubmit:    make(map[string]time.Time),
		ipLastSubmit:  make(map[string]time.Time),
		settingsPath:  filepath.Join(rootDir, "_layout_settings.json"),
		appStartTime:  time.Now(),
	}
	jm.loadExisting()
	jm.CleanupExpired()
	return jm, nil
}

// SessionKey computes a deterministic per-client key from IP and User-Agent.
func SessionKey(ip, ua string) string {
	sum := sha256.Sum256([]byte(ip + "|" + ua))
	return hex.EncodeToString(sum[:8])
}

func (jm *JobManager) loadExisting() {
	entries, err := os.ReadDir(jm.rootDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), "_") {
			continue
		}
		sp := filepath.Join(jm.rootDir, e.Name(), "status.json")
		raw, err := os.ReadFile(sp)
		if err != nil {
			continue
		}
		var rec JobRecord
		if err := json.Unmarshal(raw, &rec); err != nil || rec.JobID == "" {
			continue
		}
		rec.dir = filepath.Join(jm.rootDir, e.Name())
		jm.jobs[rec.JobID] = &rec
	}
}

func (jm *JobManager) saveLocked(rec *JobRecord) {
	rec.UpdatedAt = float64(time.Now().UnixNano()) / 1e9
	if rec.dir == "" {
		rec.dir = filepath.Join(jm.rootDir, rec.JobID)
	}
	_ = os.MkdirAll(rec.dir, 0o700)
	raw, err := json.Marshal(rec)
	if err != nil {
		return
	}
	tmp := filepath.Join(rec.dir, ".status.tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err == nil {
		_ = os.Rename(tmp, filepath.Join(rec.dir, "status.json"))
	}
}

// CreateJob allocates a new job directory and enforces per-session rate/concurrency limits.
func (jm *JobManager) CreateJob(sessionID string, pdfCount int, opts models.ConvertOptions) (*JobRecord, error) {
	return jm.CreateJobWithIP(sessionID, "", pdfCount, opts)
}

func (jm *JobManager) CreateJobWithIP(sessionID, clientIP string, pdfCount int, opts models.ConvertOptions) (*JobRecord, error) {
	jm.mu.Lock()
	defer jm.mu.Unlock()

	if prev, ok := jm.lastSubmit[sessionID]; ok {
		if wait := SubmitCooldown - time.Since(prev); wait > 0 {
			return nil, fmt.Errorf("mohon tunggu %d detik sebelum memulai konversi baru", int(wait.Seconds())+1)
		}
	}
	if clientIP != "" {
		if prev, ok := jm.ipLastSubmit[clientIP]; ok {
			if wait := SubmitCooldown - time.Since(prev); wait > 0 {
				return nil, fmt.Errorf("mohon tunggu %d detik sebelum memulai konversi baru dari jaringan ini", int(wait.Seconds())+1)
			}
		}
	}

	activePDFs := 0
	globalActivePDFs := 0
	for _, rec := range jm.jobs {
		if rec.Status == "queued" || rec.Status == "running" {
			globalActivePDFs += len(rec.Books)
			if rec.SessionID == sessionID {
				activePDFs += len(rec.Books)
			}
		}
	}
	if activePDFs+pdfCount > MaxActivePDFs {
		return nil, fmt.Errorf("batas maksimal %d PDF aktif per sesi tercapai", MaxActivePDFs)
	}
	if globalActivePDFs+pdfCount > MaxGlobalActivePDFs {
		return nil, fmt.Errorf("antrean server sedang penuh, coba lagi beberapa saat")
	}

	b := make([]byte, 8)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	dir := filepath.Join(jm.rootDir, id)
	_ = os.MkdirAll(filepath.Join(dir, "input"), 0o700)
	_ = os.MkdirAll(filepath.Join(dir, "output"), 0o700)

	now := float64(time.Now().UnixNano()) / 1e9
	rec := &JobRecord{
		JobID:       id,
		SessionID:   sessionID,
		Status:      "queued",
		Stage:       "Menunggu antrean...",
		CreatedAt:   now,
		UpdatedAt:   now,
		Options:     opts,
		Logs:        []string{},
		Books:       []JobBook{},
		Outputs:     []JobOutput{},
		Summaries:   []map[string]any{},
		dir:         dir,
	}
	jm.jobs[id] = rec
	nowTime := time.Now()
	jm.lastSubmit[sessionID] = nowTime
	if clientIP != "" {
		jm.ipLastSubmit[clientIP] = nowTime
	}
	jm.saveLocked(rec)
	return rec, nil
}

// Get returns a copy of a job record if owned by sessionID.
func (jm *JobManager) Get(id, sessionID string) *JobRecord {
	jm.mu.Lock()
	defer jm.mu.Unlock()
	rec, ok := jm.jobs[id]
	if !ok || (sessionID != "" && rec.SessionID != sessionID) {
		return nil
	}
	cp := *rec
	return &cp
}

// List returns recent jobs owned by sessionID (newest first, capped at MaxHistoryPerSession).
func (jm *JobManager) List(sessionID string) []*JobRecord {
	jm.mu.Lock()
	defer jm.mu.Unlock()
	var list []*JobRecord
	for _, rec := range jm.jobs {
		if rec.SessionID == sessionID {
			cp := *rec
			list = append(list, &cp)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt > list[j].CreatedAt
	})
	if len(list) > MaxHistoryPerSession {
		list = list[:MaxHistoryPerSession]
	}
	return list
}

// ActiveCounts returns running and queued job counts across the server.
func (jm *JobManager) ActiveCounts() (active, queued int) {
	jm.mu.Lock()
	defer jm.mu.Unlock()
	for _, rec := range jm.jobs {
		if rec.Status == "running" {
			active++
		} else if rec.Status == "queued" {
			queued++
		}
	}
	return
}

// Cancel marks a job cancelled.
func (jm *JobManager) Cancel(id, sessionID string) bool {
	jm.mu.Lock()
	defer jm.mu.Unlock()
	rec, ok := jm.jobs[id]
	if !ok || rec.SessionID != sessionID {
		return false
	}
	rec.CancelFlag = true
	if rec.Status == "queued" {
		rec.Status = "cancelled"
		rec.Stage = "Dibatalkan oleh pengguna."
	}
	jm.saveLocked(rec)
	return true
}

// Delete removes a single job folder owned by sessionID.
func (jm *JobManager) Delete(id, sessionID string) bool {
	jm.mu.Lock()
	defer jm.mu.Unlock()
	rec, ok := jm.jobs[id]
	if !ok || rec.SessionID != sessionID {
		return false
	}
	_ = os.RemoveAll(rec.dir)
	delete(jm.jobs, id)
	return true
}

// CleanupSession removes finished/failed/cancelled jobs owned by sessionID.
func (jm *JobManager) CleanupSession(sessionID string) int {
	jm.mu.Lock()
	defer jm.mu.Unlock()
	removed := 0
	for id, rec := range jm.jobs {
		if rec.SessionID != sessionID {
			continue
		}
		if rec.Status == "queued" || rec.Status == "running" {
			continue
		}
		_ = os.RemoveAll(rec.dir)
		delete(jm.jobs, id)
		removed++
	}
	return removed
}

// CleanupExpired deletes finished jobs older than ttlSeconds.
func (jm *JobManager) CleanupExpired() int {
	if jm.ttlSeconds <= 0 {
		return 0
	}
	jm.mu.Lock()
	defer jm.mu.Unlock()
	cutoff := float64(time.Now().Unix()) - float64(jm.ttlSeconds)
	removed := 0
	for id, rec := range jm.jobs {
		if rec.Status == "queued" || rec.Status == "running" {
			continue
		}
		if rec.UpdatedAt < cutoff {
			_ = os.RemoveAll(rec.dir)
			delete(jm.jobs, id)
			removed++
		}
	}
	for sid, ts := range jm.lastSubmit {
		if time.Since(ts) > SubmitCooldown*10 {
			delete(jm.lastSubmit, sid)
		}
	}
	for ip, ts := range jm.ipLastSubmit {
		if time.Since(ts) > SubmitCooldown*10 {
			delete(jm.ipLastSubmit, ip)
		}
	}
	return removed
}

// LoadSettings reads persisted Section 3 defaults.
func (jm *JobManager) LoadSettings() models.ConvertOptions {
	jm.mu.Lock()
	defer jm.mu.Unlock()
	opts := config.DefaultOptions()
	raw, err := os.ReadFile(jm.settingsPath)
	if err == nil {
		_ = json.Unmarshal(raw, &opts)
	}
	return config.Sanitize(opts)
}

// SaveSettings persists sanitized Section 3 defaults.
func (jm *JobManager) SaveSettings(opts models.ConvertOptions) models.ConvertOptions {
	jm.mu.Lock()
	defer jm.mu.Unlock()
	opts = config.Sanitize(opts)
	if raw, err := json.MarshalIndent(opts, "", "  "); err == nil {
		_ = os.WriteFile(jm.settingsPath, raw, 0o600)
	}
	return opts
}

// Update mutates a job safely and writes status.json atomically.
func (jm *JobManager) Update(id string, fn func(rec *JobRecord)) {
	jm.mu.Lock()
	defer jm.mu.Unlock()
	rec, ok := jm.jobs[id]
	if !ok {
		return
	}
	fn(rec)
	jm.saveLocked(rec)
}

// IsCancelled checks whether cancel was requested on a job.
func (jm *JobManager) IsCancelled(id string) bool {
	jm.mu.Lock()
	defer jm.mu.Unlock()
	rec, ok := jm.jobs[id]
	return ok && rec.CancelFlag
}

// ClearCooldown clears submit cooldown when an upload fails pre-validation before any work starts.
func (jm *JobManager) ClearCooldown(sessionID, clientIP string) {
	jm.mu.Lock()
	defer jm.mu.Unlock()
	delete(jm.lastSubmit, sessionID)
	if clientIP != "" {
		delete(jm.ipLastSubmit, clientIP)
	}
}
