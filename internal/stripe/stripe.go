// Package stripe is the little of Stripe's API the relay uses for takeaway
// orders: a PaymentIntent that only holds the amount on the card, charging
// (capturing) it once the POS takes the order or releasing (cancelling) it
// if not, refunding it if the cashier cancels a paid order, and checking the
// signature on Stripe's webhook calls.
//
// Every call that changes money carries an idempotency key, so calling it
// twice for the same order does it once.
package stripe

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// DefaultBaseURL is Stripe's API.
const DefaultBaseURL = "https://api.stripe.com"

type Client struct {
	// Key is the secret key, sk_live_… or sk_test_….
	Key string
	// BaseURL is DefaultBaseURL except in tests.
	BaseURL string
	HTTP    *http.Client
}

func New(key string) *Client {
	return &Client{Key: key, BaseURL: DefaultBaseURL, HTTP: &http.Client{Timeout: 20 * time.Second}}
}

// Intent is the part of a PaymentIntent the relay reads.
type Intent struct {
	ID           string            `json:"id"`
	ClientSecret string            `json:"client_secret"`
	Status       string            `json:"status"`
	Amount       int               `json:"amount"`
	Metadata     map[string]string `json:"metadata"`
}

// PaymentIntent statuses the relay acts on.
const (
	StatusRequiresCapture = "requires_capture"
	StatusSucceeded       = "succeeded"
	StatusCanceled        = "canceled"
)

// NewIntent is a PaymentIntent to create.
type NewIntent struct {
	Amount      int // cents
	Currency    string
	Description string
	Metadata    map[string]string
}

// CreateIntent creates a PaymentIntent that only holds the amount until it
// is captured, offering whatever payment methods the Stripe account has
// turned on (cards, Apple Pay, Google Pay). The same key returns the same
// intent for 24 hours.
func (c *Client) CreateIntent(ctx context.Context, key string, in NewIntent) (Intent, error) {
	form := url.Values{
		"amount":                             {strconv.Itoa(in.Amount)},
		"currency":                           {in.Currency},
		"capture_method":                     {"manual"},
		"automatic_payment_methods[enabled]": {"true"},
		"description":                        {in.Description},
	}
	for k, v := range in.Metadata {
		form.Set("metadata["+k+"]", v)
	}
	var out Intent
	err := c.post(ctx, "/v1/payment_intents", key, form, &out)
	return out, err
}

// GetIntent reads a PaymentIntent.
func (c *Client) GetIntent(ctx context.Context, id string) (Intent, error) {
	var out Intent
	err := c.do(ctx, http.MethodGet, "/v1/payment_intents/"+url.PathEscape(id), "", nil, &out)
	return out, err
}

// Capture charges a held PaymentIntent. One already charged is not an error.
func (c *Client) Capture(ctx context.Context, id string) error {
	err := c.post(ctx, "/v1/payment_intents/"+url.PathEscape(id)+"/capture", "capture-"+id, url.Values{}, nil)
	return c.unlessAlready(ctx, err, id, StatusSucceeded)
}

// Cancel releases a held PaymentIntent, or one never paid. One already
// cancelled is not an error.
func (c *Client) Cancel(ctx context.Context, id string) error {
	err := c.post(ctx, "/v1/payment_intents/"+url.PathEscape(id)+"/cancel", "cancel-"+id, url.Values{}, nil)
	return c.unlessAlready(ctx, err, id, StatusCanceled)
}

// Refund gives back the whole of a charged PaymentIntent. One already
// refunded is not an error.
func (c *Client) Refund(ctx context.Context, id string) error {
	err := c.post(ctx, "/v1/refunds", "refund-"+id, url.Values{"payment_intent": {id}}, nil)
	var apiErr *Error
	if errors.As(err, &apiErr) && apiErr.Code == "charge_already_refunded" {
		return nil
	}
	return err
}

// unlessAlready turns a refusal into success when the intent is already in
// the state the call wanted, e.g. a capture repeated after the idempotency
// key expired.
func (c *Client) unlessAlready(ctx context.Context, err error, id, want string) error {
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != "payment_intent_unexpected_state" {
		return err
	}
	in, getErr := c.GetIntent(ctx, id)
	if getErr == nil && in.Status == want {
		return nil
	}
	return err
}

// Error is Stripe's answer to a call it refused.
type Error struct {
	Status  int
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("stripe: %d %s %s: %s", e.Status, e.Type, e.Code, e.Message)
}

// IsMissing reports whether err is Stripe saying the object does not exist
// in this account, e.g. a payment made with other keys or in test mode.
// Asking again cannot help.
func IsMissing(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// Reason is err as staff can read it: Stripe's own message when Stripe
// refused the call.
func Reason(err error) string {
	var e *Error
	if errors.As(err, &e) && e.Message != "" {
		return e.Message
	}
	return err.Error()
}

// DashboardURL is the payment's page in Stripe's dashboard, in test mode
// when the client's key is a test key.
func (c *Client) DashboardURL(intent string) string {
	if strings.Contains(c.Key, "_test_") {
		return "https://dashboard.stripe.com/test/payments/" + intent
	}
	return "https://dashboard.stripe.com/payments/" + intent
}

func (c *Client) post(ctx context.Context, path, key string, form url.Values, out any) error {
	return c.do(ctx, http.MethodPost, path, key, form, out)
}

func (c *Client) do(ctx context.Context, method, path, key string, form url.Values, out any) error {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.Key, "")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		var wrapped struct {
			Error Error `json:"error"`
		}
		json.Unmarshal(data, &wrapped)
		wrapped.Error.Status = res.StatusCode
		return &wrapped.Error
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

// Event is a webhook call: what happened, to which object.
type Event struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Created int64  `json:"created"`
	Data    struct {
		Object json.RawMessage `json:"object"`
	} `json:"data"`
}

// CreatedAt is when Stripe made the event.
func (e Event) CreatedAt() time.Time { return time.Unix(e.Created, 0) }

// Intent decodes the event's object as a PaymentIntent.
func (e Event) Intent() (Intent, error) {
	var in Intent
	err := json.Unmarshal(e.Data.Object, &in)
	return in, err
}

// SignatureHeader is where Stripe signs a webhook call.
const SignatureHeader = "Stripe-Signature"

// Tolerance is how old a signed call may be, against replays.
const Tolerance = 5 * time.Minute

// ErrSignature is a webhook call Stripe did not sign with the secret.
var ErrSignature = errors.New("stripe: bad webhook signature")

// VerifyEvent checks payload against the Stripe-Signature header,
// "t=<unix>,v1=<hex hmac>[,v1=…]", signed with the endpoint's secret
// (whsec_…), and decodes it.
func VerifyEvent(payload []byte, header, secret string, now time.Time) (Event, error) {
	var ts string
	var sigs []string
	for _, part := range strings.Split(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "t":
			ts = v
		case "v1":
			sigs = append(sigs, v)
		}
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || len(sigs) == 0 || secret == "" {
		return Event{}, ErrSignature
	}
	if d := now.Sub(time.Unix(sec, 0)); d > Tolerance || d < -Tolerance {
		return Event{}, ErrSignature
	}
	want := Sign(payload, secret, sec)
	if !anyEqual(sigs, want) {
		return Event{}, ErrSignature
	}
	var e Event
	if err := json.Unmarshal(payload, &e); err != nil {
		return Event{}, fmt.Errorf("stripe: webhook: %w", err)
	}
	return e, nil
}

// Sign is the v1 signature of payload at unix time t.
func Sign(payload []byte, secret string, t int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.", t)
	mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}

func anyEqual(sigs []string, want string) bool {
	for _, s := range sigs {
		if hmac.Equal([]byte(s), []byte(want)) {
			return true
		}
	}
	return false
}

// Metadata values are at most this long. A PaymentIntent has at most 50
// keys.
const (
	MaxValue = 500
	MaxKeys  = 50
)

// Split puts a long value under prefix0, prefix1… in pieces Stripe accepts,
// and Join reads it back.
func Split(md map[string]string, prefix, value string) {
	for i := 0; value != "" || i == 0; i++ {
		n := min(len(value), MaxValue)
		// Never cut a character in two.
		for n < len(value) && !utf8.RuneStart(value[n]) {
			n--
		}
		md[prefix+strconv.Itoa(i)] = value[:n]
		value = value[n:]
	}
}

func Join(md map[string]string, prefix string) string {
	var keys []string
	for k := range md {
		if rest, ok := strings.CutPrefix(k, prefix); ok {
			if _, err := strconv.Atoi(rest); err == nil {
				keys = append(keys, k)
			}
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		a, _ := strconv.Atoi(strings.TrimPrefix(keys[i], prefix))
		b, _ := strconv.Atoi(strings.TrimPrefix(keys[j], prefix))
		return a < b
	})
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(md[k])
	}
	return b.String()
}
