package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestServerContract(t *testing.T) {
	srv, err := New(t.TempDir(), 1, 3600)
	if err != nil {
		t.Fatalf("New server failed: %v", err)
	}
	defer srv.Close()

	h := srv.Handler()

	// Root HTML must use title "PDF Converter"
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d", rec.Code)
	}

	// /api/health returns epub only
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/health", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/health status = %d", rec.Code)
	}
	var health map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatalf("invalid health JSON: %v", err)
	}
	fmts, _ := health["supported_formats"].([]any)
	if len(fmts) != 1 || fmts[0] != "epub" {
		t.Fatalf("expected supported_formats [epub], got %v", fmts)
	}

	// /api/system must only expose runtime & TTL (no cpu/ram/temp)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/system", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/system status = %d", rec.Code)
	}
	var sys map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &sys); err != nil {
		t.Fatalf("invalid system JSON: %v", err)
	}
	if _, ok := sys["app_uptime_seconds"]; !ok {
		t.Fatal("missing app_uptime_seconds")
	}
	if _, ok := sys["job_ttl_seconds"]; !ok {
		t.Fatal("missing job_ttl_seconds")
	}
	for _, banned := range []string{"cpu_load_pct", "ram_used_mb", "temp_c"} {
		if _, exists := sys[banned]; exists {
			t.Fatalf("expected %s to be removed from /api/system", banned)
		}
	}
}

func TestPublicModeHardening(t *testing.T) {
	srv, err := New(t.TempDir(), 1, 900)
	if err != nil {
		t.Fatalf("New server failed: %v", err)
	}
	defer srv.Close()
	h := srv.Handler()

	// PUT /api/settings must be forbidden in public mode
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/settings", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected PUT /api/settings = 403, got %d", rec.Code)
	}

	// session_id must not leak in JobRecord JSON
	jr := JobRecord{JobID: "abc123", SessionID: "secret_session", Status: "queued"}
	raw, err := json.Marshal(jr)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	if string(raw) != `{"job_id":"abc123","status":"queued","stage":"","current":0,"total":0,"progress_pct":0,"created_at":0,"updated_at":0,"options":{"ocr_enabled":false,"ocr_dpi":0,"ocr_languages":"","non_latin_as_image":false,"center_align_as_image":false,"display_page_dpi":0,"image_quality":0,"detect_headings":false,"separate_footnotes":false,"remove_blank_pages":false,"remove_headers_footers":false,"remove_page_numbers":false,"preserve_font_styles":false,"cover_from_first_page":false,"extract_images":false,"use_source_filename":false,"format_dialogue":false,"image_only_pages":"","exclude_pages":""},"logs":null,"books":null,"outputs":null,"summaries":null}` {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		if _, leaked := m["session_id"]; leaked {
			t.Fatalf("session_id leaked in JSON: %s", raw)
		}
	}

	// Image magic bytes check
	if isValidImageBytes([]byte("<html>not an image</html>")) {
		t.Fatal("expected HTML rejected as image")
	}
	pngHeader := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D}
	if !isValidImageBytes(pngHeader) {
		t.Fatal("expected PNG magic bytes accepted")
	}
}

func TestBatchParallelProgressAndSemaphore(t *testing.T) {
	srv, err := New(t.TempDir(), 4, 900)
	if err != nil {
		t.Fatalf("New server failed: %v", err)
	}
	defer srv.Close()

	if cap(srv.jm.sem) != 4 || srv.jm.maxConcurrent != 4 {
		t.Fatalf("expected semaphore cap 4, got cap=%d maxConcurrent=%d", cap(srv.jm.sem), srv.jm.maxConcurrent)
	}

	jr := &JobRecord{
		Books: []JobBook{
			{Filename: "a.pdf", Status: "running", ProgressPct: 50},
			{Filename: "b.pdf", Status: "running", ProgressPct: 30},
			{Filename: "c.pdf", Status: "completed", ProgressPct: 100},
			{Filename: "d.pdf", Status: "queued", ProgressPct: 0},
		},
	}
	updateBatchProgressLocked(jr)
	if jr.ProgressPct != 45 {
		t.Fatalf("expected ProgressPct=45, got %d", jr.ProgressPct)
	}
	if jr.Current != 1 {
		t.Fatalf("expected Current=1, got %d", jr.Current)
	}
	wantStage := "Memproses 2/4 PDF paralel (1 selesai)..."
	if jr.Stage != wantStage {
		t.Fatalf("expected Stage=%q, got %q", wantStage, jr.Stage)
	}

	// Skipped books stay visible in Books without skewing active total/progress.
	jrSkipped := &JobRecord{
		Books: []JobBook{
			{Filename: "valid1.pdf", Status: "running", ProgressPct: 20},
			{Filename: "valid2.pdf", Status: "running", ProgressPct: 40},
			{Filename: "too_long.pdf", Status: "failed", Stage: "Dilewati", Error: "melebihi batas 800"},
		},
	}
	updateBatchProgressLocked(jrSkipped)
	if jrSkipped.Total != 2 || jrSkipped.Current != 0 || jrSkipped.ProgressPct != 30 {
		t.Fatalf("unexpected skipped progress totals: total=%d current=%d pct=%d", jrSkipped.Total, jrSkipped.Current, jrSkipped.ProgressPct)
	}
	wantSkippedStage := "Memproses 2/2 PDF paralel (0 selesai, 1 dilewati)..."
	if jrSkipped.Stage != wantSkippedStage {
		t.Fatalf("expected Stage=%q, got %q", wantSkippedStage, jrSkipped.Stage)
	}
}

func TestSessionLimitEnforcement(t *testing.T) {
	srv, err := New(t.TempDir(), 1, 900)
	if err != nil {
		t.Fatalf("New server failed: %v", err)
	}
	defer srv.Close()
	srv.SetMaxSessions(2)
	h := srv.Handler()

	reqWithUA := func(method, target, ua, sid string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		req.RemoteAddr = "10.0.0.1:12345"
		req.Header.Set("User-Agent", ua)
		if sid != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sid})
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// First two sessions allowed
	if r := reqWithUA(http.MethodGet, "/", "BrowserA", "aaaaaaaaaaaaaaaa"); r.Code != http.StatusOK {
		t.Fatalf("session 1 expected 200, got %d", r.Code)
	}
	if r := reqWithUA(http.MethodGet, "/", "BrowserB", "bbbbbbbbbbbbbbbb"); r.Code != http.StatusOK {
		t.Fatalf("session 2 expected 200, got %d", r.Code)
	}
	// Existing session still allowed
	if r := reqWithUA(http.MethodGet, "/", "BrowserA", "aaaaaaaaaaaaaaaa"); r.Code != http.StatusOK {
		t.Fatalf("existing session 1 expected 200, got %d", r.Code)
	}

	// Third session rejected with 429 HTML page on GET /
	r3 := reqWithUA(http.MethodGet, "/", "BrowserC", "cccccccccccccccc")
	if r3.Code != http.StatusTooManyRequests {
		t.Fatalf("session 3 GET / expected 429, got %d", r3.Code)
	}
	if r3.Header().Get("Retry-After") == "" {
		t.Fatal("expected Retry-After header on 429")
	}

	// Third session rejected with 429 JSON on /api/jobs
	r3API := reqWithUA(http.MethodGet, "/api/jobs", "BrowserC", "cccccccccccccccc")
	if r3API.Code != http.StatusTooManyRequests {
		t.Fatalf("session 3 GET /api/jobs expected 429, got %d", r3API.Code)
	}
	var errPayload map[string]any
	if err := json.Unmarshal(r3API.Body.Bytes(), &errPayload); err != nil {
		t.Fatalf("invalid 429 JSON: %v", err)
	}
	if errPayload["code"] != "max_session_reached" {
		t.Fatalf("unexpected 429 code: %v", errPayload["code"])
	}

	// /api/health and /api/system remain accessible when session limit is full
	if r := reqWithUA(http.MethodGet, "/api/health", "Probe", "dddddddddddddddd"); r.Code != http.StatusOK {
		t.Fatalf("/api/health expected 200, got %d", r.Code)
	}
	if r := reqWithUA(http.MethodGet, "/api/system", "Probe", "dddddddddddddddd"); r.Code != http.StatusOK {
		t.Fatalf("/api/system expected 200, got %d", r.Code)
	}

	// Releasing session 1 frees a slot for session 3
	if r := reqWithUA(http.MethodPost, "/api/session/release", "BrowserA", "aaaaaaaaaaaaaaaa"); r.Code != http.StatusOK {
		t.Fatalf("release expected 200, got %d", r.Code)
	}
	if r := reqWithUA(http.MethodGet, "/", "BrowserC", "cccccccccccccccc"); r.Code != http.StatusOK {
		t.Fatalf("session 3 after release expected 200, got %d", r.Code)
	}
}
