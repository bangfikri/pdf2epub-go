package server

import (
	"fmt"
	"sync"
	"time"
)

const (
	// DefaultMaxSessions limits concurrent active browser/API sessions.
	DefaultMaxSessions = 10
	// DefaultSessionIdleTTL expires inactive sessions so slots free up automatically.
	DefaultSessionIdleTTL = 15 * time.Minute
)

// SessionTracker enforces a cap on concurrent active sessions.
type SessionTracker struct {
	mu       sync.Mutex
	max      int
	idleTTL  time.Duration
	sessions map[string]time.Time
	nowFn    func() time.Time
}

// NewSessionTracker constructs a SessionTracker with the given limit and idle TTL.
func NewSessionTracker(maxSessions int, idleTTL time.Duration) *SessionTracker {
	if maxSessions < 0 {
		maxSessions = DefaultMaxSessions
	}
	if idleTTL <= 0 {
		idleTTL = DefaultSessionIdleTTL
	}
	return &SessionTracker{
		max:      maxSessions,
		idleTTL:  idleTTL,
		sessions: make(map[string]time.Time),
		nowFn:    time.Now,
	}
}

// SetMax updates the maximum allowed concurrent active sessions (0 = unlimited).
func (st *SessionTracker) SetMax(n int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if n < 0 {
		n = DefaultMaxSessions
	}
	st.max = n
}

// SetIdleTTL updates how long an inactive session holds its slot.
func (st *SessionTracker) SetIdleTTL(d time.Duration) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if d <= 0 {
		d = DefaultSessionIdleTTL
	} else if d < time.Minute {
		d = time.Minute
	}
	st.idleTTL = d
}

// Allow checks whether sid may access the application and refreshes its last-seen time.
func (st *SessionTracker) Allow(sid string) (allowed bool, active, maxLimit, retryAfterSec int) {
	st.mu.Lock()
	defer st.mu.Unlock()

	now := st.nowFn()
	st.pruneLocked(now)

	if sid == "" {
		return true, len(st.sessions), st.max, 0
	}
	if _, exists := st.sessions[sid]; exists {
		st.sessions[sid] = now
		return true, len(st.sessions), st.max, 0
	}
	if st.max <= 0 || len(st.sessions) < st.max {
		st.sessions[sid] = now
		return true, len(st.sessions), st.max, 0
	}

	// Estimate wait time from the oldest active session expiring.
	var oldest time.Time
	for _, ts := range st.sessions {
		if oldest.IsZero() || ts.Before(oldest) {
			oldest = ts
		}
	}
	wait := int(oldest.Add(st.idleTTL).Sub(now).Seconds())
	if wait < 15 {
		wait = 15
	}
	return false, len(st.sessions), st.max, wait
}

// Release frees a session slot immediately.
func (st *SessionTracker) Release(sid string) bool {
	if sid == "" {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if _, ok := st.sessions[sid]; ok {
		delete(st.sessions, sid)
		return true
	}
	return false
}

// Prune removes expired sessions.
func (st *SessionTracker) Prune() {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(st.nowFn())
}

// Stats returns active count, max limit, and idle TTL in seconds.
func (st *SessionTracker) Stats() (active, maxLimit, idleTTLSec int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(st.nowFn())
	return len(st.sessions), st.max, int(st.idleTTL.Seconds())
}

func (st *SessionTracker) pruneLocked(now time.Time) {
	for sid, last := range st.sessions {
		if now.Sub(last) > st.idleTTL {
			delete(st.sessions, sid)
		}
	}
}

func formatWaitLabel(sec int) string {
	if sec < 60 {
		return fmt.Sprintf("%d detik", sec)
	}
	min := (sec + 59) / 60
	return fmt.Sprintf("%d menit", min)
}

func renderSessionLimitPage(active, maxLimit, retryAfterSec int) []byte {
	waitLabel := formatWaitLabel(retryAfterSec)
	html := fmt.Sprintf(`<!DOCTYPE html>
<html lang="id">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>PDF Converter — Batas Akses Tercapai</title>
  <style>
    :root {
      color-scheme: light dark;
      --bg: #f4f6f9;
      --card: #ffffff;
      --text: #1b2430;
      --muted: #5a6778;
      --border: #dde3ec;
      --accent: #2563eb;
      --warn-bg: #fff7ed;
      --warn-border: #fdba74;
      --warn-text: #9a3412;
    }
    @media (prefers-color-scheme: dark) {
      :root {
        --bg: #0f172a;
        --card: #1e293b;
        --text: #f1f5f9;
        --muted: #94a3b8;
        --border: #334155;
        --accent: #3b82f6;
        --warn-bg: #431407;
        --warn-border: #c2410c;
        --warn-text: #fdba74;
      }
    }
    * { box-sizing: border-box; }
    body {
      margin: 0;
      min-height: 100vh;
      display: flex;
      align-items: center;
      justify-content: center;
      padding: 1.5rem;
      background: var(--bg);
      color: var(--text);
      font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
    }
    .card {
      width: 100%%;
      max-width: 480px;
      background: var(--card);
      border: 1px solid var(--border);
      border-radius: 14px;
      padding: 1.75rem;
      box-shadow: 0 10px 30px rgba(0, 0, 0, 0.08);
      text-align: center;
    }
    .badge {
      display: inline-block;
      padding: 0.3rem 0.75rem;
      border-radius: 999px;
      font-size: 0.78rem;
      font-weight: 700;
      background: var(--warn-bg);
      color: var(--warn-text);
      border: 1px solid var(--warn-border);
      margin-bottom: 1rem;
    }
    h1 {
      margin: 0 0 0.6rem;
      font-size: 1.35rem;
      line-height: 1.3;
    }
    p {
      margin: 0 0 1rem;
      font-size: 0.94rem;
      line-height: 1.55;
      color: var(--muted);
    }
    .stats {
      display: flex;
      justify-content: center;
      gap: 0.75rem;
      margin: 1rem 0 1.25rem;
      flex-wrap: wrap;
    }
    .stat {
      padding: 0.55rem 0.9rem;
      border-radius: 10px;
      background: var(--bg);
      border: 1px solid var(--border);
      font-size: 0.85rem;
    }
    .stat strong {
      color: var(--text);
    }
    .btn {
      display: inline-block;
      padding: 0.65rem 1.25rem;
      border-radius: 8px;
      border: none;
      background: var(--accent);
      color: #fff;
      font-weight: 600;
      font-size: 0.92rem;
      cursor: pointer;
      text-decoration: none;
    }
    .btn:hover { opacity: 0.92; }
    .hint {
      margin-top: 1rem;
      font-size: 0.8rem;
      color: var(--muted);
    }
  </style>
</head>
<body>
  <main class="card">
    <div class="badge">HTTP 429 • Limit Akses</div>
    <h1>Akses Sementara Dibatasi</h1>
    <p>
      Aplikasi <strong>PDF Converter</strong> sedang melayani batas maksimal sesi aktif secara bersamaan.
      Permintaanmu ditolak sementara untuk menjaga performa server. Silakan tunggu hingga salah satu
      sesi pengguna lain selesai atau tidak aktif.
    </p>
    <div class="stats">
      <div class="stat">Sesi aktif: <strong>%d / %d</strong></div>
      <div class="stat">Perkiraan tunggu: <strong>~%s</strong></div>
    </div>
    <button class="btn" type="button" onclick="window.location.reload()">Coba Lagi Sekarang</button>
    <div class="hint" id="countdownHint">Halaman akan mencoba memuat ulang otomatis dalam <span id="cd">30</span> detik.</div>
  </main>
  <script>
    (function () {
      var left = 30;
      var el = document.getElementById("cd");
      var timer = setInterval(function () {
        left -= 1;
        if (el) el.textContent = String(Math.max(0, left));
        if (left <= 0) {
          clearInterval(timer);
          window.location.reload();
        }
      }, 1000);
    })();
  </script>
</body>
</html>`, active, maxLimit, waitLabel)
	return []byte(html)
}
