package relaytest

import (
	"net/http"
	"testing"
)

// A smoke test: it runs, answers, and keeps its address across a restart.
func TestStartAndRestart(t *testing.T) {
	r := Start(t, NewFakeStripe(t))
	var ok string
	if code := r.Get("/api/health/relay", &ok); code != http.StatusOK {
		t.Fatalf("health %d", code)
	}
	url := r.POSURL()
	r.Restart()
	if r.POSURL() != url {
		t.Fatal("restart moved the relay")
	}
	if code := r.Get("/api/health/relay", &ok); code != http.StatusOK {
		t.Fatalf("health after restart %d", code)
	}
}
