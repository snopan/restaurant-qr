// Package relaytest runs a real relay in-process, with a fake Stripe, for
// tests that drive the relay and the POS together through their failures:
// a link that drops mid-order, a relay that restarts between a payment and
// the POS's answer, Stripe down for half an hour.
//
// It is in this module so it can build the relay from its internal
// packages; the POS's tests import it (the POS's go.mod points at this
// folder). Nothing in production uses it.
package relaytest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/snopan/qr/internal/relay"
	"github.com/snopan/qr/internal/stripe"
	"github.com/snopan/qr/internal/tables"
	"github.com/snopan/qr/protocol"
)

// Secret is the POS's secret; WebhookSecret signs the fake Stripe's calls.
const (
	Secret        = "0123456789abcdef0123456789abcdef"
	WebhookSecret = "whsec_relaytest"
	tableKey      = "table-key-table-key-table-key!!!"
)

// Relay is a relay on two local ports, which keep their addresses across
// Restart.
type Relay struct {
	t      testing.TB
	stripe *FakeStripe
	signer *tables.Signer
	pos    *front
	public *front
	clock  *clock

	mu    sync.Mutex
	relay *relay.Relay
}

// Start runs a relay until the test ends. With stripe nil, takeaway is
// off.
func Start(t testing.TB, stripe *FakeStripe) *Relay {
	t.Helper()
	signer, err := tables.NewSigner([]byte(tableKey))
	if err != nil {
		t.Fatal(err)
	}
	r := &Relay{t: t, stripe: stripe, signer: signer, clock: &clock{}, pos: newFront(t), public: newFront(t)}
	r.Restart()
	return r
}

// Restart replaces the relay with a new one that knows nothing, as after a
// crash or a deploy, dropping every connection to the old one.
func (r *Relay) Restart() {
	limits := relay.DefaultLimits()
	limits.AckWait = relay.Duration(300 * time.Millisecond)
	opts := relay.Options{
		Secret: Secret, Signer: r.signer, Limits: limits,
		Now: r.clock.now, SettleRetries: []time.Duration{time.Millisecond, time.Millisecond},
	}
	if r.stripe != nil {
		client := stripe.New("sk_test_relaytest")
		client.BaseURL = r.stripe.URL()
		opts.Stripe, opts.StripePublishableKey, opts.StripeWebhookSecret = client, "pk_test_relaytest", WebhookSecret
	}
	next := relay.New(opts)
	r.mu.Lock()
	r.relay = next
	r.mu.Unlock()
	r.pos.serve(next.POSHandler())
	r.public.serve(next.PublicHandler())
}

// DropPOS cuts the POS's connection, as a network blip would. The POS
// reconnects by itself.
func (r *Relay) DropPOS() { r.pos.dropConnections() }

// Sweep runs the relay's sweep, which production runs every 30 seconds.
func (r *Relay) Sweep() {
	r.mu.Lock()
	cur := r.relay
	r.mu.Unlock()
	cur.Sweep()
}

// Advance moves the relay's clock on.
func (r *Relay) Advance(d time.Duration) { r.clock.advance(d) }

// POSURL is the WebSocket the POS dials.
func (r *Relay) POSURL() string { return "ws://" + r.pos.addr() + protocol.Path }

// TableToken is the token table's QR code carries.
func (r *Relay) TableToken(table string) string { return r.signer.Token(table) }

// Get calls the customer API, e.g. Get("/api/table?t=…", &v), and returns
// the status code.
func (r *Relay) Get(path string, out any) int {
	r.t.Helper()
	res, err := http.Get(r.apiURL(path))
	if err != nil {
		r.t.Fatal(err)
	}
	return decode(r.t, res, out)
}

// Post calls the customer API with body as JSON.
func (r *Relay) Post(path string, body, out any) int {
	r.t.Helper()
	data, _ := json.Marshal(body)
	res, err := http.Post(r.apiURL(path), "application/json", bytes.NewReader(data))
	if err != nil {
		r.t.Fatal(err)
	}
	return decode(r.t, res, out)
}

// Webhook calls the relay as Stripe does about intent id, e.g. once the
// customer has paid (Hold): "payment_intent.amount_capturable_updated".
// Stripe calls again, later, until it gets a 2xx.
func (r *Relay) Webhook(eventType, id string) int {
	r.t.Helper()
	in := r.stripe.Intent(id)
	obj, _ := json.Marshal(in)
	payload, _ := json.Marshal(map[string]any{
		"id": "evt_" + id, "type": eventType, "created": time.Now().Unix(), "data": map[string]json.RawMessage{"object": obj},
	})
	now := time.Now().Unix()
	req, _ := http.NewRequest(http.MethodPost, "http://"+r.public.addr()+relay.Base+"/stripe/webhook", bytes.NewReader(payload))
	req.Header.Set(stripe.SignatureHeader, fmt.Sprintf("t=%d,v1=%s", now, stripe.Sign(payload, WebhookSecret, now)))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

func (r *Relay) apiURL(path string) string { return "http://" + r.public.addr() + relay.Base + path }

func decode(t testing.TB, res *http.Response, out any) int {
	t.Helper()
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			if s, ok := out.(*string); ok {
				*s = string(data)
			} else {
				t.Fatalf("%s: %s", err, data)
			}
		}
	}
	return res.StatusCode
}

// clock is the relay's: real time, plus what tests advanced it by.
type clock struct{ offset atomic.Int64 }

func (c *clock) now() time.Time          { return time.Now().Add(time.Duration(c.offset.Load())) }
func (c *clock) advance(d time.Duration) { c.offset.Add(int64(d)) }

// front is one listener whose handler can be swapped, and whose
// connections, WebSockets included, can all be cut.
type front struct {
	ln      net.Listener
	handler atomic.Pointer[http.Handler]

	mu    sync.Mutex
	conns map[net.Conn]bool
}

func newFront(t testing.TB) *front {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &front{conns: map[net.Conn]bool{}}
	f.ln = &trackingListener{Listener: ln, f: f}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		(*f.handler.Load()).ServeHTTP(w, req)
	})}
	go srv.Serve(f.ln)
	t.Cleanup(func() { srv.Close(); f.dropConnections() })
	return f
}

func (f *front) addr() string { return f.ln.Addr().String() }

// serve swaps in h, dropping the connections to the old one.
func (f *front) serve(h http.Handler) {
	f.dropConnections()
	f.handler.Store(&h)
}

func (f *front) dropConnections() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for c := range f.conns {
		c.Close()
	}
	clear(f.conns)
}

type trackingListener struct {
	net.Listener
	f *front
}

func (l *trackingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.f.mu.Lock()
		l.f.conns[c] = true
		l.f.mu.Unlock()
	}
	return c, err
}

// FakeStripe keeps PaymentIntents as Stripe does, for the calls the relay
// makes. Intents are pi_1, pi_2… in the order they are created.
type FakeStripe struct {
	t   testing.TB
	srv *http.Server
	ln  net.Listener

	mu      sync.Mutex
	intents map[string]*stripe.Intent
	calls   []string // "capture pi_1", "cancel pi_1", "refund pi_1"
	n       int
	down    bool
}

// NewFakeStripe serves a fake Stripe until the test ends.
func NewFakeStripe(t testing.TB) *FakeStripe {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &FakeStripe{t: t, ln: ln, intents: map[string]*stripe.Intent{}}
	f.srv = &http.Server{Handler: f}
	go f.srv.Serve(ln)
	t.Cleanup(func() { f.srv.Close() })
	return f
}

// URL is where the relay's Stripe client calls.
func (f *FakeStripe) URL() string { return "http://" + f.ln.Addr().String() }

// Hold is the customer paying: Stripe now holds the amount.
func (f *FakeStripe) Hold(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	in := f.intents[id]
	if in == nil {
		f.t.Fatalf("no intent %s", id)
	}
	in.Status = stripe.StatusRequiresCapture
}

// SetDown makes capture, cancel and refund fail with a 500, as in an
// outage, or work again.
func (f *FakeStripe) SetDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

// Calls are the money calls made so far, e.g. ["capture pi_1"].
func (f *FakeStripe) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.calls...)
}

// Intent is the intent as Stripe has it now.
func (f *FakeStripe) Intent(id string) stripe.Intent {
	f.mu.Lock()
	defer f.mu.Unlock()
	in := f.intents[id]
	if in == nil {
		f.t.Fatalf("no intent %s", id)
	}
	return *in
}

func (f *FakeStripe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.Path
	if f.down && (path == "/v1/refunds" || strings.Count(path, "/") == 4) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":{"message":"down"}}`))
		return
	}
	switch {
	case path == "/v1/payment_intents":
		f.create(w, r)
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

// create makes an intent; the same idempotency key is the same intent. The
// caller holds the lock.
func (f *FakeStripe) create(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Idempotency-Key")
	for _, in := range f.intents {
		if in.Metadata["idempotency_key"] == key {
			json.NewEncoder(w).Encode(in)
			return
		}
	}
	f.n++
	in := &stripe.Intent{ID: fmt.Sprintf("pi_%d", f.n), Status: "requires_payment_method", Metadata: map[string]string{"idempotency_key": key}}
	in.ClientSecret = in.ID + "_secret"
	fmt.Sscan(r.PostForm.Get("amount"), &in.Amount)
	for k := range r.PostForm {
		if name, ok := strings.CutPrefix(k, "metadata["); ok {
			in.Metadata[strings.TrimSuffix(name, "]")] = r.PostForm.Get(k)
		}
	}
	f.intents[in.ID] = in
	json.NewEncoder(w).Encode(in)
}
