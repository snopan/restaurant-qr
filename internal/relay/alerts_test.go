package relay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/snopan/qr/ntfy"
	"github.com/snopan/qr/protocol"
)

// A charge that keeps failing alerts staff's phones, once.
func TestUnsettledPaymentAlerts(t *testing.T) {
	var mu sync.Mutex
	var titles, bodies []string
	var clicks []any
	phone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		titles = append(titles, m["title"].(string))
		bodies = append(bodies, m["message"].(string))
		clicks = append(clicks, m["click"])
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
	if len(titles) != 1 || !strings.Contains(titles[0], "not charged yet") {
		t.Fatalf("alerts %q", titles)
	}
	if !strings.Contains(bodies[0], "Order T1 · Ada Lovelace · 0412 345 678") || !strings.Contains(bodies[0], "no action is needed now") || !strings.Contains(bodies[0], "press Capture") {
		t.Errorf("body %q", bodies[0])
	}
	if clicks[0] != "https://dashboard.stripe.com/test/payments/pi_1" {
		t.Errorf("click %v", clicks[0])
	}
}

// The POS reports a takeaway order whose payment Stripe does not have, e.g.
// a test order: one alert saying so, then nothing, even as the POS keeps
// reporting the order and the relay forgets and relearns it.
func TestMissingPaymentAlertsOnce(t *testing.T) {
	var mu sync.Mutex
	var got []map[string]any
	phone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		got = append(got, m)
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
	old := protocol.OrderState{ID: "tw-old", Takeaway: true, PaymentIntent: "pi_gone", Status: protocol.StatusCollected, Code: "T1", Total: 2500}
	hello := takeawayHello()
	hello.Orders = []protocol.OrderState{old}
	pos := te.connect(hello)
	te.waitFor(func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(got) == 1
	})
	te.relay.mu.Lock()
	unsettled := te.relay.unsettled(te.relay.orders["tw-old"])
	te.relay.mu.Unlock()
	if unsettled {
		t.Fatal("a payment Stripe does not have is still chased")
	}

	// Long after: the relay forgets the order, then the POS reports it again.
	te.relay.now = func() time.Time { return time.Now().Add(30 * 24 * time.Hour) }
	te.relay.Sweep()
	te.relay.mu.Lock()
	forgotten := te.relay.orders["tw-old"] == nil
	te.relay.mu.Unlock()
	if !forgotten {
		t.Fatal("order with a missing payment was never forgotten")
	}
	hello.Kind = protocol.KindHello
	pos.send(hello)
	te.waitFor(func() bool {
		te.relay.mu.Lock()
		defer te.relay.mu.Unlock()
		return te.relay.orders["tw-old"] != nil
	})
	te.relay.Sweep()
	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("%d alerts, want 1: %v", len(got), got)
	}
	title, body := got[0]["title"].(string), got[0]["message"].(string)
	if !strings.Contains(title, "not in Stripe") || !strings.Contains(body, "Order T1 · $25.00 · collected") || !strings.Contains(body, "pi_gone") {
		t.Fatalf("alert %q: %q", title, body)
	}
}
