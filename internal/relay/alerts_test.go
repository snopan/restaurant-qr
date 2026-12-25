package relay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/snopan/qr/ntfy"
	"github.com/snopan/qr/protocol"
)

// A charge that keeps failing alerts staff's phones, once.
func TestUnsettledPaymentAlerts(t *testing.T) {
	var mu sync.Mutex
	var titles []string
	phone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		titles = append(titles, m["title"].(string))
		mu.Unlock()
	}))
	defer phone.Close()
	alerts, err := ntfy.New(ntfy.Config{URL: phone.URL + "/topic", Source: "relay"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go alerts.Run(ctx)

	te := newTakeawayEnv(t)
	te.relay.opts.Alerts = alerts
	pos := te.connect(takeawayHello())
	te.placeAndPay(pos)
	te.stripe.setDown(true)
	pos.answer(protocol.OrderState{ID: takeawayID, Takeaway: true, PaymentIntent: "pi_1", Status: protocol.StatusCollected, Code: "T1"})
	te.waitFor(func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(titles) == 1
	})
	// Sweep retries and fails again: no second alert.
	te.relay.Sweep()
	te.waitFor(func() bool {
		te.relay.mu.Lock()
		defer te.relay.mu.Unlock()
		return !te.relay.orders[takeawayID].takeaway.settlingNow
	})
	mu.Lock()
	defer mu.Unlock()
	if len(titles) != 1 || !strings.Contains(titles[0], "not settled") {
		t.Fatalf("alerts %q", titles)
	}
}
