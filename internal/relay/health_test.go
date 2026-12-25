package relay

import (
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/snopan/qr/protocol"
)

func TestHealth(t *testing.T) {
	e := newEnv(t, nil)
	health := func() (int, healthView) {
		var v healthView
		return e.get("/api/health", &v), v
	}

	// Just started, no POS yet: within the grace.
	if code, v := health(); code != http.StatusOK || v.POS != "offline" {
		t.Fatalf("at start: %d %+v", code, v)
	}
	pos := e.connect(defaultHello())
	if code, v := health(); code != http.StatusOK || v.POS != "connected" {
		t.Fatalf("connected: %d %+v", code, v)
	}

	pos.conn.Close(websocket.StatusNormalClosure, "")
	e.waitFor(func() bool { e.relay.mu.Lock(); defer e.relay.mu.Unlock(); return e.relay.pos == nil })
	if code, _ := health(); code != http.StatusOK {
		t.Fatalf("a reconnect is not an outage: %d", code)
	}
	e.relay.mu.Lock()
	e.relay.now = func() time.Time { return time.Now().Add(healthGrace + time.Minute) }
	e.relay.mu.Unlock()
	if code, v := health(); code != http.StatusServiceUnavailable || v.POS != "offline" || v.POSAwayFor == "" {
		t.Fatalf("away too long: %d %+v", code, v)
	}
	var ok string
	if code := e.get("/api/health/relay", &ok); code != http.StatusOK {
		t.Fatalf("relay health with the POS away: %d", code)
	}
}

// A charge that is still not done after the retries makes the check fail.
func TestHealthUnsettled(t *testing.T) {
	te := newTakeawayEnv(t)
	pos := te.connect(takeawayHello())
	te.placeAndPay(pos)
	te.stripe.setDown(true)
	pos.answer(protocol.OrderState{ID: takeawayID, Takeaway: true, PaymentIntent: "pi_1", Status: protocol.StatusCollected, Code: "T1"})
	te.waitFor(func() bool {
		te.relay.mu.Lock()
		defer te.relay.mu.Unlock()
		return te.stripe.failedCalls() >= 2 && !te.relay.orders[takeawayID].takeaway.settlingNow
	})
	var v healthView
	if code := te.get("/api/health", &v); code != http.StatusServiceUnavailable || v.Unsettled != 1 {
		t.Fatalf("unsettled: %d %+v", code, v)
	}
}
