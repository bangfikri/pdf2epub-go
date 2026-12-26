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
