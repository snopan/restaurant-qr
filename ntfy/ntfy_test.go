package ntfy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type fakeServer struct {
	mu   sync.Mutex
	got  []map[string]any
	auth []string
	fail int // answer this many requests with 500 first
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail > 0 {
		f.fail--
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	var m map[string]any
	json.NewDecoder(r.Body).Decode(&m)
	f.got = append(f.got, m)
	f.auth = append(f.auth, r.Header.Get("Authorization"))
}

func (f *fakeServer) messages() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any{}, f.got...)
}

func start(t *testing.T, f *fakeServer, token string) *Notifier {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	n, err := New(Config{URL: srv.URL + "/first-taste", Token: token, Source: "POS"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go n.Run(ctx)
	return n
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatal("timed out")
}

func TestNotifySends(t *testing.T) {
	f := &fakeServer{}
	n := start(t, f, "tk_abc")
	n.Notify(Message{Title: "厨房单未打印 T3", Body: "out of paper", Priority: Urgent, Tags: []string{"warning"}})
	waitFor(t, func() bool { return len(f.messages()) == 1 })
	m := f.messages()[0]
	if m["topic"] != "first-taste" || m["title"] != "POS: 厨房单未打印 T3" || m["message"] != "out of paper" || m["priority"] != float64(5) {
		t.Fatalf("sent %+v", m)
	}
	if f.auth[0] != "Bearer tk_abc" {
		t.Fatalf("auth %q", f.auth[0])
	}
}

func TestSameKeyIsHeldBack(t *testing.T) {
	f := &fakeServer{}
	n := start(t, f, "")
	now := time.Now()
	n.mu.Lock()
	n.now = func() time.Time { return now }
	n.mu.Unlock()

	n.Notify(Message{Key: "kitchen-1", Title: "first"})
	n.Notify(Message{Key: "kitchen-1", Title: "again"})
	n.Notify(Message{Key: "kitchen-2", Title: "other"})
	waitFor(t, func() bool { return len(f.messages()) == 2 })

	n.Clear("kitchen-1")
	n.Notify(Message{Key: "kitchen-1", Title: "after clear"})
	waitFor(t, func() bool { return len(f.messages()) == 3 })

	n.mu.Lock()
	n.now = func() time.Time { return now.Add(RepeatAfter + time.Minute) }
	n.mu.Unlock()
	n.Notify(Message{Key: "kitchen-2", Title: "later"})
	waitFor(t, func() bool { return len(f.messages()) == 4 })
	if f.auth[0] != "" {
		t.Fatalf("sent a token with none set: %q", f.auth[0])
	}
}

func TestRetries(t *testing.T) {
	saved := retryDelays
	retryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { retryDelays = saved })
	f := &fakeServer{fail: 2}
	n := start(t, f, "")
	n.Notify(Message{Title: "x"})
	waitFor(t, func() bool { return len(f.messages()) == 1 })
}

func TestNilNotifierDropsEverything(t *testing.T) {
	var n *Notifier
	n.Notify(Message{Title: "x"})
	n.Clear("x")
	n.Run(context.Background())
}

func TestConfig(t *testing.T) {
	for _, bad := range []string{"ntfy.sh/topic", "https://ntfy.sh", "https://ntfy.sh/a/b", "ftp://x/t"} {
		if _, err := New(Config{URL: bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	file := filepath.Join(t.TempDir(), "ntfy.env")
	os.WriteFile(file, []byte("# alerts\nNTFY_URL=https://ntfy.sh/from-file\nNTFY_TOKEN=tk_file\n"), 0o600)
	t.Setenv(EnvURL, "https://ntfy.sh/from-env")
	t.Setenv(EnvToken, "")
	cfg, ok, err := Load(file)
	if err != nil || !ok || cfg.URL != "https://ntfy.sh/from-env" || cfg.Token != "tk_file" {
		t.Fatalf("%+v %v %v", cfg, ok, err)
	}
	t.Setenv(EnvURL, "")
	if _, ok, _ := Load(""); ok {
		t.Fatal("on with nothing set")
	}
}
