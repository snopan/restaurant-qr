package relay

import (
	"encoding/json"
	"net/http"
	"time"
)

// The health endpoints are for an outside uptime monitor (UptimeRobot), so
// someone hears when ordering is down without reading the logs:
//
//   - GET /order/api/health answers 200 while customers can order and
//     every takeaway payment is settled, and 503 otherwise: the POS has been
//     away for longer than healthGrace (its PC off, Tailscale down), or a
//     charge or refund is still not done after settleLoop's retries.
//   - GET /order/api/health/relay answers 200 whenever the relay is up, to
//     monitor through the night while the POS is off.
//
// They say only what a customer could already tell from the order page.

// healthGrace is how long the POS may be away before it counts: a
// reconnect takes a second or two, and a monitor should not page for it.
const healthGrace = 90 * time.Second

type healthView struct {
	POS string `json:"pos"` // "connected" or "offline"
	// POSAwayFor is how long the POS has been away, e.g. "12m0s".
	POSAwayFor string `json:"posAwayFor,omitempty"`
	// Unsettled are takeaway payments whose charge or refund is still not
	// done after retrying; the log has them as UNSETTLED.
	Unsettled int `json:"unsettled"`
}

func (r *Relay) getHealth(w http.ResponseWriter, _ *http.Request) {
	view, ok := r.health()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if !ok {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	json.NewEncoder(w).Encode(view)
}

func (r *Relay) getRelayHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte("ok\n"))
}

// health is the state the monitor checks, and whether it is healthy.
func (r *Relay) health() (healthView, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	view := healthView{POS: "connected"}
	ok := true
	if r.pos == nil {
		view.POS = "offline"
		away := r.now().Sub(r.posGone).Round(time.Second)
		view.POSAwayFor = away.String()
		ok = away <= healthGrace
	}
	for _, o := range r.orders {
		if r.unsettled(o) && !o.takeaway.settlingNow {
			view.Unsettled++
		}
	}
	return view, ok && view.Unsettled == 0
}
