package relay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/snopan/qr/internal/stripe"
	"github.com/snopan/qr/internal/tables"
	"github.com/snopan/qr/protocol"
)

const (
	webhookSecret = "whsec_test"
	takeawayID    = "22222222-2222-4222-8222-222222222222"
)

var takeawayMenu = protocol.Menu{Version: "t1", Categories: []protocol.Category{{
	Name: "主食",
	Items: []protocol.Item{
		{ID: "rice", Name: "饭", Price: 3_10},
		{ID: "noodles", Name: "面", Price: 13_10},
	},
}}}

// fakeStripe keeps PaymentIntents like Stripe does, for the calls the relay
// makes.
type fakeStripe struct {
	mu      sync.Mutex
	intents map[string]*stripe.Intent
	calls   []string // "capture pi_1", "cancel pi_1", "refund pi_1"
	n       int
	down    bool // capture, cancel and refund fail, as in an outage
	failed  int  // calls that failed while down
}

func (f *fakeStripe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.Path
	if f.down && (path == "/v1/refunds" || strings.Count(path, "/") == 4) {
		f.failed++
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":{"message":"down"}}`))
		return
	}
	switch {
	case path == "/v1/payment_intents":
		// The same idempotency key is the same intent.
		for _, in := range f.intents {
			if in.Metadata["key"] == r.Header.Get("Idempotency-Key") {
				json.NewEncoder(w).Encode(in)
				return
			}
		}
		f.n++
		in := &stripe.Intent{ID: fmt.Sprintf("pi_%d", f.n), Status: "requires_payment_method", Metadata: map[string]string{"key": r.Header.Get("Idempotency-Key")}}
		in.ClientSecret = in.ID + "_secret"
		fmt.Sscan(r.PostForm.Get("amount"), &in.Amount)
		for k := range r.PostForm {
			if name, ok := strings.CutPrefix(k, "metadata["); ok {
				in.Metadata[strings.TrimSuffix(name, "]")] = r.PostForm.Get(k)
			}
		}
		f.intents[in.ID] = in
		json.NewEncoder(w).Encode(in)
	case path == "/v1/refunds":
		f.calls = append(f.calls, "refund "+r.PostForm.Get("payment_intent"))
		w.Write([]byte(`{}`))
	default:
		parts := strings.Split(strings.TrimPrefix(path, "/v1/payment_intents/"), "/")
		in := f.intents[parts[0]]
		if in == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if len(parts) == 2 {
			f.calls = append(f.calls, parts[1]+" "+in.ID)
			in.Status = map[string]string{"capture": stripe.StatusSucceeded, "cancel": stripe.StatusCanceled}[parts[1]]
		}
		json.NewEncoder(w).Encode(in)
	}
}

// hold is the customer paying: Stripe now holds the amount.
func (f *fakeStripe) hold(id string) stripe.Intent {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.intents[id].Status = stripe.StatusRequiresCapture
	return *f.intents[id]
}

func (f *fakeStripe) setDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

func (f *fakeStripe) failedCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failed
}

func (f *fakeStripe) callList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.calls...)
}

type takeawayEnv struct {
	*env
	stripe *fakeStripe
	srv    *httptest.Server
}

func newTakeawayEnv(t *testing.T) *takeawayEnv {
	t.Helper()
	saved := retryDelays
	retryDelays = []time.Duration{10 * time.Millisecond}
	t.Cleanup(func() { retryDelays = saved })
	f := &fakeStripe{intents: map[string]*stripe.Intent{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	te := &takeawayEnv{stripe: f, srv: srv}
	te.env = te.relayEnv(t)
	return te
}

// relayEnv is a relay with Stripe; called again, it is the relay after a
// restart, knowing nothing.
func (te *takeawayEnv) relayEnv(t *testing.T) *env {
	signer, _ := tables.NewSigner([]byte("table-key-table-key-table-key!!!"))
	limits := DefaultLimits()
	limits.AckWait = Duration(time.Second)
	client := stripe.New("sk_test_x")
	client.BaseURL = te.srv.URL
	r := New(Options{
		Secret: secret, Signer: signer, Limits: limits, AllowOrigins: []string{pageOrigin},
		Stripe: client, StripePublishableKey: "pk_test_x", StripeWebhookSecret: webhookSecret,
	})
	e := &env{t: t, relay: r, signer: signer, pos: httptest.NewServer(r.POSHandler()), public: httptest.NewServer(r.PublicHandler())}
	t.Cleanup(func() { e.pos.Close(); e.public.Close() })
	return e
}

func takeawayHello() protocol.Hello {
	h := defaultHello()
	h.Takeaway = protocol.Takeaway{Open: true, Menu: takeawayMenu}
	return h
}

func (e *env) post(path string, body any, out any) int {
	e.t.Helper()
	data, _ := json.Marshal(body)
	res, err := http.Post(e.public.URL+Base+path, "application/json", bytes.NewReader(data))
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	json.NewDecoder(res.Body).Decode(out)
	return res.StatusCode
}

// webhook calls the relay as Stripe would, signed with secret.
func (e *env) webhook(eventType string, in stripe.Intent, created time.Time, secret string) int {
	e.t.Helper()
	obj, _ := json.Marshal(in)
	payload, _ := json.Marshal(map[string]any{
		"id": "evt_1", "type": eventType, "created": created.Unix(), "data": map[string]json.RawMessage{"object": obj},
	})
	now := time.Now().Unix()
	req, _ := http.NewRequest(http.MethodPost, e.public.URL+Base+"/stripe/webhook", bytes.NewReader(payload))
	req.Header.Set(stripe.SignatureHeader, fmt.Sprintf("t=%d,v1=%s", now, stripe.Sign(payload, secret, now)))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

func noodlesFor(name string) takeawayBody {
	return takeawayBody{ID: takeawayID, Name: name, Phone: "0412 345 678", Lines: []protocol.Line{{ItemID: "noodles", Qty: 2}}}
}

// placeAndPay places the takeaway order and pays for it, and returns the
// submit the POS gets.
func (te *takeawayEnv) placeAndPay(pos *fakePOS) (orderView, protocol.Submit) {
	te.t.Helper()
	var v orderView
	if code := te.post("/api/takeaway/orders", noodlesFor("  Ada   Lovelace "), &v); code != 200 {
		te.t.Fatalf("place: %d %+v", code, v)
	}
	in := te.stripe.hold("pi_1")
	if code := te.webhook(eventAuthorized, in, time.Now(), webhookSecret); code != 200 {
		te.t.Fatalf("webhook: %d", code)
	}
	return v, pos.readSubmit()
}

func (te *takeawayEnv) waitForCalls(want ...string) {
	te.t.Helper()
	te.waitFor(func() bool { return strings.Join(te.stripe.callList(), ",") == strings.Join(want, ",") })
}

func TestTakeawayFlow(t *testing.T) {
	te := newTakeawayEnv(t)
	pos := te.connect(takeawayHello())

	var tv takeawayView
	if code := te.get("/api/takeaway", &tv); code != 200 || !tv.Available || tv.PublishableKey != "pk_test_x" || tv.Menu.Version != "t1" {
		t.Fatalf("takeaway: %d %+v", code, tv)
	}

	v, s := te.placeAndPay(pos)
	if v.Status != statusAwaitingPayment || v.ClientSecret != "pi_1_secret" || v.Total != 26_20 || v.Name != "Ada Lovelace" {
		t.Fatalf("placed: %+v", v)
	}
	if s.TableID != "" || s.MenuVersion != "t1" || s.Takeaway == nil || s.Takeaway.PaymentIntent != "pi_1" ||
		s.Takeaway.Amount != 26_20 || s.Takeaway.Name != "Ada Lovelace" || s.Takeaway.Phone != "0412 345 678" {
		t.Fatalf("submit: %+v %+v", s, s.Takeaway)
	}
	// Paid, waiting for the POS: the page no longer gets the secret.
	var held orderView
	if te.get("/api/orders/"+takeawayID, &held); held.Status != statusSending || held.ClientSecret != "" {
		t.Fatalf("held: %+v", held)
	}
	if calls := te.stripe.callList(); len(calls) != 0 {
		t.Fatalf("Stripe called before the POS answered: %v", calls)
	}

	// The POS takes it: the card is charged.
	pos.answer(protocol.OrderState{ID: takeawayID, Takeaway: true, PaymentIntent: "pi_1", Status: protocol.StatusPaid, Code: "T1", Total: 26_20})
	te.waitForCalls("capture pi_1")
	if te.get("/api/orders/"+takeawayID, &v); v.Status != "paid" || v.Code != "T1" {
		t.Fatalf("paid: %+v", v)
	}
	// Ready, then collected, charge nothing more.
	pos.answer(protocol.OrderState{ID: takeawayID, Takeaway: true, PaymentIntent: "pi_1", Status: protocol.StatusReady, Code: "T1"})
	if te.get("/api/orders/"+takeawayID+"?wait=1", &v); v.Status != "ready" {
		t.Fatalf("ready: %+v", v)
	}
	pos.answer(protocol.OrderState{ID: takeawayID, Takeaway: true, PaymentIntent: "pi_1", Status: protocol.StatusCollected, Code: "T1"})
	te.waitFor(func() bool { te.get("/api/orders/"+takeawayID, &v); return v.Status == "collected" })
	if calls := te.stripe.callList(); len(calls) != 1 {
		t.Fatalf("calls: %v", calls)
	}
}

func TestTakeawayRejectedReleasesHold(t *testing.T) {
	te := newTakeawayEnv(t)
	pos := te.connect(takeawayHello())
	te.placeAndPay(pos)
	pos.answer(protocol.OrderState{ID: takeawayID, Takeaway: true, PaymentIntent: "pi_1", Status: protocol.StatusRejected, Reason: protocol.ReasonSoldOut})
	te.waitForCalls("cancel pi_1")
}

func TestTakeawayCancelledAfterPaidIsRefunded(t *testing.T) {
	te := newTakeawayEnv(t)
	pos := te.connect(takeawayHello())
	te.placeAndPay(pos)
	pos.answer(protocol.OrderState{ID: takeawayID, Takeaway: true, PaymentIntent: "pi_1", Status: protocol.StatusPaid, Code: "T1"})
	te.waitForCalls("capture pi_1")
	pos.answer(protocol.OrderState{ID: takeawayID, Takeaway: true, PaymentIntent: "pi_1", Status: protocol.StatusDismissed, Code: "T1"})
	te.waitForCalls("capture pi_1", "refund pi_1")
}

// The relay restarts after the customer paid, while the POS is offline:
// Stripe keeps calling until the POS is back, and the order is rebuilt from
// the payment.
func TestTakeawaySurvivesRelayRestart(t *testing.T) {
	te := newTakeawayEnv(t)
	te.connect(takeawayHello())
	var v orderView
	te.post("/api/takeaway/orders", noodlesFor("Ada"), &v)
	in := te.stripe.hold("pi_1")

	te.env = te.relayEnv(t) // restarted, no POS yet
	if code := te.webhook(eventAuthorized, in, time.Now(), webhookSecret); code != http.StatusServiceUnavailable {
		t.Fatalf("with no POS: %d, want 503", code)
	}
	pos := te.connect(takeawayHello())
	if code := te.webhook(eventAuthorized, in, time.Now(), webhookSecret); code != 200 {
		t.Fatalf("retried: %d", code)
	}
	s := pos.readSubmit()
	if s.ID != takeawayID || s.Takeaway.PaymentIntent != "pi_1" || s.Takeaway.Amount != 26_20 || len(s.Lines) != 1 || s.Lines[0].Qty != 2 || s.MenuVersion != "t1" {
		t.Fatalf("rebuilt submit: %+v %+v", s, s.Takeaway)
	}
	pos.answer(protocol.OrderState{ID: takeawayID, Takeaway: true, PaymentIntent: "pi_1", Status: protocol.StatusPaid, Code: "T1"})
	te.waitForCalls("capture pi_1")
}

// Paid too long ago for the order to be made: the hold is released.
func TestTakeawayTooLateIsReleased(t *testing.T) {
	te := newTakeawayEnv(t)
	te.connect(takeawayHello())
	var v orderView
	te.post("/api/takeaway/orders", noodlesFor("Ada"), &v)
	in := te.stripe.hold("pi_1")
	if code := te.webhook(eventAuthorized, in, time.Now().Add(-time.Hour), webhookSecret); code != 200 {
		t.Fatalf("webhook: %d", code)
	}
	te.waitForCalls("cancel pi_1")
	if te.get("/api/orders/"+takeawayID, &v); v.Status != "rejected" || v.Reason != reasonUnreachable {
		t.Fatalf("late: %+v", v)
	}
}

// A relay that restarted after the POS took the order hears of it in the
// hello, and still charges the card.
func TestTakeawayHelloCharges(t *testing.T) {
	te := newTakeawayEnv(t)
	h := takeawayHello()
	h.Orders = []protocol.OrderState{{ID: takeawayID, Takeaway: true, PaymentIntent: "pi_9", Status: protocol.StatusPaid, Code: "T3"}}
	te.stripe.intents["pi_9"] = &stripe.Intent{ID: "pi_9", Status: stripe.StatusRequiresCapture}
	te.connect(h)
	te.waitForCalls("capture pi_9")
}

func TestTakeawayChecks(t *testing.T) {
	te := newTakeawayEnv(t)
	te.connect(takeawayHello())
	var ae apiError
	for name, body := range map[string]takeawayBody{
		"no name":     {ID: takeawayID, Phone: "0412345678", Lines: []protocol.Line{{ItemID: "rice", Qty: 1}}},
		"short phone": {ID: takeawayID, Name: "Ada", Phone: "123", Lines: []protocol.Line{{ItemID: "rice", Qty: 1}}},
		"bad phone":   {ID: takeawayID, Name: "Ada", Phone: "0412<b>345678", Lines: []protocol.Line{{ItemID: "rice", Qty: 1}}},
		"long name":   {ID: takeawayID, Name: strings.Repeat("a", 41), Phone: "0412345678", Lines: []protocol.Line{{ItemID: "rice", Qty: 1}}},
	} {
		if code := te.post("/api/takeaway/orders", body, &ae); code != 400 || ae.Code != "bad-contact" {
			t.Errorf("%s: %d %+v", name, code, ae)
		}
	}
	// Priced from the takeaway menu, not the table one.
	var v orderView
	body := noodlesFor("Ada")
	body.Lines = []protocol.Line{{ItemID: "rice", Qty: 1}}
	if te.post("/api/takeaway/orders", body, &v); v.Total != 3_10 {
		t.Errorf("total %d, want the takeaway price", v.Total)
	}
	// A forged webhook call is refused.
	if code := te.webhook(eventAuthorized, te.stripe.hold("pi_1"), time.Now(), "whsec_wrong"); code != 400 {
		t.Errorf("forged webhook: %d", code)
	}
}

func TestTakeawayUnavailable(t *testing.T) {
	te := newTakeawayEnv(t)
	var tv takeawayView
	if te.get("/api/takeaway", &tv); tv.Available || tv.Reason != reasonOffline {
		t.Errorf("no POS: %+v", tv)
	}
	h := takeawayHello()
	h.Takeaway.Open = false
	pos := te.connect(h)
	if te.get("/api/takeaway", &tv); tv.Available || tv.Reason != protocol.ReasonClosed {
		t.Errorf("closed: %+v", tv)
	}
	pos.send(protocol.TakeawayMsg{Kind: protocol.KindTakeaway, Takeaway: protocol.Takeaway{Open: true, Menu: takeawayMenu}})
	te.waitFor(func() bool { te.get("/api/takeaway", &tv); return tv.Available })

	// Without Stripe keys there is no takeaway.
	e := newEnv(t, nil)
	e.connect(takeawayHello())
	if e.get("/api/takeaway", &tv); tv.Available || tv.Reason != reasonNoPayments {
		t.Errorf("no Stripe: %+v", tv)
	}
}

// Stripe is down for longer than the relay retries a capture: the order is
// not forgotten, and Sweep captures it once Stripe is back.
func TestTakeawayCaptureRetriedAfterGivingUp(t *testing.T) {
	te := newTakeawayEnv(t)
	pos := te.connect(takeawayHello())
	te.placeAndPay(pos)
	te.stripe.setDown(true)
	pos.answer(protocol.OrderState{ID: takeawayID, Takeaway: true, PaymentIntent: "pi_1", Status: protocol.StatusCollected, Code: "T1"})
	// One attempt, one retry, then settleLoop gives up.
	te.waitFor(func() bool {
		te.relay.mu.Lock()
		defer te.relay.mu.Unlock()
		return te.stripe.failedCalls() >= 2 && !te.relay.orders[takeawayID].takeaway.settlingNow
	})

	// Long past every limit: an order whose money is done would be forgotten.
	te.relay.now = func() time.Time { return time.Now().Add(30 * 24 * time.Hour) }
	te.relay.Sweep()
	te.relay.mu.Lock()
	kept := te.relay.orders[takeawayID] != nil
	te.relay.mu.Unlock()
	if !kept {
		t.Fatal("unsettled order was forgotten")
	}

	te.stripe.setDown(false)
	te.waitFor(func() bool { te.relay.Sweep(); return len(te.stripe.callList()) == 1 })
	te.waitForCalls("capture pi_1")
	// Settled now, so forgotten like any other.
	te.waitFor(func() bool {
		te.relay.Sweep()
		te.relay.mu.Lock()
		defer te.relay.mu.Unlock()
		return te.relay.orders[takeawayID] == nil
	})
}

// Never paid: forgotten after a while, and its payment cancelled so a late
// one cannot go through.
func TestTakeawayUnpaidIsForgotten(t *testing.T) {
	te := newTakeawayEnv(t)
	te.connect(takeawayHello())
	var v orderView
	te.post("/api/takeaway/orders", noodlesFor("Ada"), &v)
	te.relay.now = func() time.Time { return time.Now().Add(time.Hour) }
	te.relay.Sweep()
	te.waitForCalls("cancel pi_1")
}

// A page that saw "sending" and asks again after the POS has answered gets
// the answer at once, not after the next change.
func TestWaitAnswersAtOnceWhenStatusMovedOn(t *testing.T) {
	te := newTakeawayEnv(t)
	pos := te.connect(takeawayHello())
	te.placeAndPay(pos)
	pos.answer(protocol.OrderState{ID: takeawayID, Takeaway: true, PaymentIntent: "pi_1", Status: protocol.StatusPaid, Code: "T1"})
	te.waitForCalls("capture pi_1")

	start := time.Now()
	var v orderView
	if te.get("/api/orders/"+takeawayID+"?wait=5&status=sending", &v); v.Status != "paid" {
		t.Fatalf("got %+v", v)
	}
	if waited := time.Since(start); waited > time.Second {
		t.Fatalf("waited %v", waited)
	}
	// Seen as paid, it waits for the next change.
	start = time.Now()
	if te.get("/api/orders/"+takeawayID+"?wait=1&status=paid", &v); time.Since(start) < 900*time.Millisecond {
		t.Fatalf("answered after %v without a change", time.Since(start))
	}
}

// An event saying the money is held is checked with Stripe: a stale one,
// for a payment not held now, sends nothing to the kitchen.
func TestWebhookChecksThePaymentWithStripe(t *testing.T) {
	te := newTakeawayEnv(t)
	te.connect(takeawayHello())
	var v orderView
	te.post("/api/takeaway/orders", noodlesFor("Ada"), &v)
	te.stripe.mu.Lock()
	in := *te.stripe.intents["pi_1"]
	te.stripe.mu.Unlock()
	in.Status = stripe.StatusRequiresCapture // what the event says, not what Stripe has
	if code := te.webhook(eventAuthorized, in, time.Now(), webhookSecret); code != 200 {
		t.Fatalf("webhook: %d", code)
	}
	if te.get("/api/orders/"+takeawayID, &v); v.Status != statusAwaitingPayment {
		t.Fatalf("sent without a hold: %+v", v)
	}
}

// A hold for another amount than the order's is let go, not sent.
func TestWebhookRefusesTheWrongAmount(t *testing.T) {
	te := newTakeawayEnv(t)
	te.connect(takeawayHello())
	var v orderView
	te.post("/api/takeaway/orders", noodlesFor("Ada"), &v)
	te.stripe.mu.Lock()
	te.stripe.intents["pi_1"].Amount = 1_00
	te.stripe.mu.Unlock()
	te.webhook(eventAuthorized, te.stripe.hold("pi_1"), time.Now(), webhookSecret)
	te.waitForCalls("cancel pi_1")
	if te.get("/api/orders/"+takeawayID, &v); v.Status != "rejected" || v.Reason != protocol.ReasonAmount {
		t.Fatalf("got %+v", v)
	}
}

// When Stripe cannot be asked, Stripe is asked to call again.
func TestWebhookRetriesWhenStripeIsDown(t *testing.T) {
	te := newTakeawayEnv(t)
	te.connect(takeawayHello())
	var v orderView
	te.post("/api/takeaway/orders", noodlesFor("Ada"), &v)
	in := te.stripe.hold("pi_1")
	te.srv.Close()
	if code := te.webhook(eventAuthorized, in, time.Now(), webhookSecret); code != http.StatusServiceUnavailable {
		t.Fatalf("webhook: %d, want 503", code)
	}
}
