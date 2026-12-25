package stripe

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// fake answers like Stripe for the calls the relay makes.
type fake struct {
	mu       sync.Mutex
	requests []*http.Request
	forms    []map[string]string
	status   string // the intent's status
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	form := map[string]string{}
	for k := range r.PostForm {
		form[k] = r.PostForm.Get(k)
	}
	f.mu.Lock()
	f.requests = append(f.requests, r)
	f.forms = append(f.forms, form)
	status := f.status
	f.mu.Unlock()
	if user, _, _ := r.BasicAuth(); user != "sk_test_x" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/payment_intents":
		json.NewEncoder(w).Encode(Intent{ID: "pi_1", ClientSecret: "pi_1_secret", Status: "requires_payment_method", Amount: 1250})
	case strings.HasSuffix(r.URL.Path, "/capture") && status != "" && status != StatusRequiresCapture,
		strings.HasSuffix(r.URL.Path, "/cancel") && status == StatusCanceled:
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":{"type":"invalid_request_error","code":"payment_intent_unexpected_state","message":"already"}}`))
	case r.Method == http.MethodGet:
		json.NewEncoder(w).Encode(Intent{ID: "pi_1", Status: status})
	case r.URL.Path == "/v1/refunds" && status == "refunded":
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":{"type":"invalid_request_error","code":"charge_already_refunded","message":"already"}}`))
	default:
		w.Write([]byte(`{}`))
	}
}

func client(t *testing.T, f *fake) *Client {
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := New("sk_test_x")
	c.BaseURL = srv.URL
	return c
}

func TestCreateIntentHoldsOnly(t *testing.T) {
	f := &fake{}
	c := client(t, f)
	in, err := c.CreateIntent(context.Background(), "takeaway-abc", NewIntent{
		Amount: 1250, Currency: "aud", Description: "Takeaway", Metadata: map[string]string{"order_id": "abc"},
	})
	if err != nil || in.ClientSecret != "pi_1_secret" {
		t.Fatalf("CreateIntent = %+v, %v", in, err)
	}
	form, req := f.forms[0], f.requests[0]
	for k, want := range map[string]string{
		"amount": "1250", "currency": "aud", "capture_method": "manual",
		"automatic_payment_methods[enabled]": "true", "metadata[order_id]": "abc",
	} {
		if form[k] != want {
			t.Errorf("%s = %q, want %q", k, form[k], want)
		}
	}
	if req.Header.Get("Idempotency-Key") != "takeaway-abc" {
		t.Errorf("idempotency key %q", req.Header.Get("Idempotency-Key"))
	}
}

func TestRepeatedCallsAreNotErrors(t *testing.T) {
	ctx := context.Background()
	f := &fake{status: StatusSucceeded}
	if err := client(t, f).Capture(ctx, "pi_1"); err != nil {
		t.Errorf("capture of a charged intent: %v", err)
	}
	f = &fake{status: StatusCanceled}
	if err := client(t, f).Cancel(ctx, "pi_1"); err != nil {
		t.Errorf("cancel of a cancelled intent: %v", err)
	}
	f = &fake{status: "refunded"}
	if err := client(t, f).Refund(ctx, "pi_1"); err != nil {
		t.Errorf("refund of a refunded intent: %v", err)
	}
	// A capture refused for another reason is still an error.
	f = &fake{status: StatusCanceled}
	if err := client(t, f).Capture(ctx, "pi_1"); err == nil {
		t.Error("capture of a cancelled intent succeeded")
	}
}

func TestRefusedCallIsAnError(t *testing.T) {
	c := client(t, &fake{})
	c.Key = "sk_test_wrong"
	if _, err := c.CreateIntent(context.Background(), "k", NewIntent{Amount: 1}); err == nil {
		t.Fatal("no error with a wrong key")
	}
}

func TestVerifyEvent(t *testing.T) {
	payload := []byte(`{"id":"evt_1","type":"payment_intent.amount_capturable_updated","created":1700000000,"data":{"object":{"id":"pi_1","status":"requires_capture","amount":1250,"metadata":{"order_id":"abc"}}}}`)
	now := time.Unix(1700000100, 0)
	good := "t=1700000090,v1=" + Sign(payload, "whsec_x", 1700000090)
	e, err := VerifyEvent(payload, good, "whsec_x", now)
	if err != nil {
		t.Fatal(err)
	}
	in, err := e.Intent()
	if err != nil || in.ID != "pi_1" || in.Metadata["order_id"] != "abc" || in.Status != StatusRequiresCapture {
		t.Fatalf("intent = %+v, %v", in, err)
	}
	bad := map[string]string{
		"wrong secret":  "t=1700000090,v1=" + Sign(payload, "whsec_y", 1700000090),
		"too old":       "t=1699999000,v1=" + Sign(payload, "whsec_x", 1699999000),
		"no signature":  "t=1700000090",
		"no timestamp":  "v1=" + Sign(payload, "whsec_x", 1700000090),
		"other payload": "t=1700000090,v1=" + Sign([]byte(`{}`), "whsec_x", 1700000090),
	}
	for name, header := range bad {
		if _, err := VerifyEvent(payload, header, "whsec_x", now); err != ErrSignature {
			t.Errorf("%s: %v, want ErrSignature", name, err)
		}
	}
	// Stripe sends several v1 signatures while a secret is being rolled.
	rolled := "t=1700000090,v1=deadbeef,v1=" + Sign(payload, "whsec_x", 1700000090)
	if _, err := VerifyEvent(payload, rolled, "whsec_x", now); err != nil {
		t.Errorf("rolled secret: %v", err)
	}
}

func TestSplitJoin(t *testing.T) {
	long := strings.Repeat("湯麵", 400) + "end" // 2403 bytes
	md := map[string]string{"order_id": "abc"}
	Split(md, "lines", long)
	for k, v := range md {
		if len(v) > MaxValue || !utf8.ValidString(v) {
			t.Errorf("%s: %d bytes, valid %v", k, len(v), utf8.ValidString(v))
		}
	}
	if got := Join(md, "lines"); got != long {
		t.Fatalf("joined %d bytes, want %d", len(got), len(long))
	}
	empty := map[string]string{}
	Split(empty, "lines", "")
	if Join(empty, "lines") != "" || len(empty) != 1 {
		t.Errorf("empty: %v", empty)
	}
}
