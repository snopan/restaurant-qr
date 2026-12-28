package relay

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/snopan/qr/internal/stripe"
	"github.com/snopan/qr/protocol"
)

// Takeaway orders are ordered on the restaurant's website and paid online.
//
//  1. The page sends the order. The relay prices it from the takeaway menu
//     and creates a Stripe PaymentIntent that only holds the amount on the
//     card. Everything the POS needs is in the intent's metadata.
//  2. The customer pays on the page. Stripe calls the webhook once the
//     amount is held, and the relay sends the order to the POS.
//  3. The POS takes it (paid, with a code; it prints in the kitchen) and the
//     relay charges the card, or refuses it and the relay releases the hold.
//     If the cashier cancels it later, the relay refunds it.
//
// The relay keeps nothing on disk. A relay that restarts between 1 and 3
// rebuilds the order from the intent's metadata when Stripe calls again
// (Stripe retries until the webhook answers 2xx, and the webhook answers 503
// while the POS is not connected), and one that restarts after 3 hears the
// order and its intent from the POS's hello.

// takeawayOrder is what a takeaway order adds to an order.
type takeawayOrder struct {
	name, phone  string
	intent       string
	clientSecret string
	// authorized: Stripe holds the amount. Only then is the order sent to
	// the POS. authorizedAt is when Stripe said so.
	authorized   bool
	authorizedAt time.Time
	// settled is what was last done with the money: "" (nothing), "charged",
	// "released", or "missing" when Stripe has no such payment; settlingNow
	// is set while a call to Stripe is running.
	settled     string
	settlingNow bool
}

const (
	settledCharged  = "charged"
	settledReleased = "released"
	// settledMissing: Stripe has no such payment in this account, e.g. a
	// test order, or one paid while the relay had other keys. Nothing can
	// be charged or refunded, so nothing is tried.
	settledMissing = "missing"
)

// done reports whether nothing is left to do with the money for want.
func (t *takeawayOrder) done(want string) bool {
	return want == "" || want == t.settled || t.settled == settledMissing
}

// Limits on what the customer types.
const (
	maxNameRunes = 40
	minPhone     = 6
	maxPhone     = 20
)

// Metadata keys on the PaymentIntent.
const (
	mdOrderID     = "order_id"
	mdName        = "name"
	mdPhone       = "phone"
	mdMenuVersion = "menu_version"
	mdLines       = "lines"
)

type takeawayView struct {
	Available bool `json:"available"`
	// Reason is why not: "offline", "closed" or "no-payments".
	Reason string         `json:"reason,omitempty"`
	Menu   *protocol.Menu `json:"menu,omitempty"`
	// PublishableKey is the Stripe key the page pays with.
	PublishableKey string `json:"publishableKey,omitempty"`
}

func (r *Relay) getTakeaway(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	view := takeawayView{}
	if reason := r.takeawayUnavailable(); reason != "" {
		view.Reason = reason
	} else {
		menu := r.customerMenu(r.takeaway.Menu)
		view.Available, view.Menu, view.PublishableKey = true, &menu, r.opts.StripePublishableKey
	}
	r.mu.Unlock()
	writeJSON(w, view)
}

// takeawayUnavailable says why takeaway cannot be ordered now, or "" if it
// can; the caller holds the lock.
func (r *Relay) takeawayUnavailable() string {
	switch {
	case r.opts.Stripe == nil || r.opts.StripePublishableKey == "":
		return reasonNoPayments
	case r.pos == nil:
		return reasonOffline
	case !r.takeaway.Open:
		return protocol.ReasonClosed
	}
	return ""
}

type takeawayBody struct {
	ID    string          `json:"id"`
	Lines []protocol.Line `json:"lines"`
	Name  string          `json:"name"`
	Phone string          `json:"phone"`
}

func (r *Relay) placeTakeaway(w http.ResponseWriter, req *http.Request) {
	req.Body = http.MaxBytesReader(w, req.Body, 64<<10)
	var body takeawayBody
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		fail(w, http.StatusBadRequest, apiError{Code: "bad-request", Message: err.Error()})
		return
	}
	body.ID = strings.ToLower(body.ID)
	if !uuidPattern.MatchString(body.ID) {
		fail(w, http.StatusBadRequest, apiError{Code: "bad-request", Message: "id must be a UUID"})
		return
	}
	name, phone, ok := cleanContact(body.Name, body.Phone)
	if !ok {
		fail(w, http.StatusBadRequest, apiError{Code: "bad-contact", Message: "a name and a phone number are needed"})
		return
	}
	body.Name, body.Phone = name, phone
	o, status, apiErr := r.acceptTakeaway(req.Context(), body, clientIP(req, r.opts.ClientIPHeader))
	if status != 0 {
		fail(w, status, apiErr)
		return
	}
	writeJSON(w, r.view(o))
}

// acceptTakeaway prices the order and creates its payment. The same id
// again returns the order already there.
func (r *Relay) acceptTakeaway(ctx context.Context, body takeawayBody, ip string) (*order, int, apiError) {
	r.mu.Lock()
	if o := r.orders[body.ID]; o != nil {
		r.mu.Unlock()
		if o.takeaway == nil {
			return nil, http.StatusConflict, apiError{Code: "bad-request", Message: "id already used"}
		}
		return o, 0, apiError{}
	}
	if reason := r.takeawayUnavailable(); reason != "" {
		r.mu.Unlock()
		return nil, http.StatusServiceUnavailable, apiError{Code: "unavailable", Reason: reason, Message: "takeaway is not available: " + reason}
	}
	lines, total, status, apiErr := r.price(r.takeaway.Menu, body.Lines)
	if status != 0 {
		r.mu.Unlock()
		return nil, status, apiErr
	}
	now := r.now()
	if !r.ipLimit.allow(ip, now) {
		r.mu.Unlock()
		log.Printf("takeaway: rate limited %s", ip)
		return nil, http.StatusTooManyRequests, apiError{Code: "rate-limited", Message: "too many orders, please call the restaurant"}
	}
	submit := protocol.Submit{
		Kind: protocol.KindSubmit, ID: body.ID, MenuVersion: r.takeaway.Menu.Version, At: now,
		Takeaway: &protocol.TakeawayOrder{Name: body.Name, Phone: body.Phone, Amount: total},
	}
	for _, l := range lines {
		submit.Lines = append(submit.Lines, protocol.Line{ItemID: l.ItemID, Options: picks(l.Options), Qty: l.Qty})
	}
	r.mu.Unlock()

	// Stripe is called without the lock. Two requests for the same id get
	// the same intent, by its idempotency key.
	intent, err := r.opts.Stripe.CreateIntent(ctx, "takeaway-"+body.ID, stripe.NewIntent{
		Amount: total, Currency: "aud", Description: "Takeaway · " + body.Name, Metadata: intentMetadata(submit),
	})
	if err != nil {
		log.Printf("takeaway: %s: create payment: %v", body.ID, err)
		return nil, http.StatusBadGateway, apiError{Code: "payment-failed", Message: "could not start the payment"}
	}
	submit.Takeaway.PaymentIntent = intent.ID

	r.mu.Lock()
	defer r.mu.Unlock()
	if o := r.orders[body.ID]; o != nil {
		return o, 0, apiError{}
	}
	o := &order{
		submit: submit, lines: lines, total: total,
		state:     protocol.OrderState{ID: body.ID, Takeaway: true, PaymentIntent: intent.ID},
		submitted: now, updated: now, changed: make(chan struct{}),
		takeaway: &takeawayOrder{name: body.Name, phone: body.Phone, intent: intent.ID, clientSecret: intent.ClientSecret},
	}
	r.orders[body.ID] = o
	log.Printf("takeaway: %s awaiting payment %s, %d dishes, %s, from %s", body.ID, intent.ID, len(lines), money(total), ip)
	return o, 0, apiError{}
}

// cleanContact trims the name and phone number and checks they are
// sensible: a name without control characters, and a phone number of
// digits, spaces and + - ( ).
func cleanContact(name, phone string) (string, string, bool) {
	name = strings.Join(strings.Fields(name), " ")
	phone = strings.TrimSpace(phone)
	if name == "" || utf8.RuneCountInString(name) > maxNameRunes {
		return "", "", false
	}
	for _, c := range name {
		if !unicode.IsPrint(c) {
			return "", "", false
		}
	}
	digits := 0
	for _, c := range phone {
		switch {
		case c >= '0' && c <= '9':
			digits++
		case strings.ContainsRune(" +-()", c):
		default:
			return "", "", false
		}
	}
	if digits < minPhone || len(phone) > maxPhone {
		return "", "", false
	}
	return name, phone, true
}

// intentMetadata is everything needed to send the order to the POS again,
// should the relay restart before Stripe calls.
func intentMetadata(s protocol.Submit) map[string]string {
	md := map[string]string{
		mdOrderID: s.ID, mdName: s.Takeaway.Name, mdPhone: s.Takeaway.Phone, mdMenuVersion: s.MenuVersion,
	}
	lines, _ := json.Marshal(s.Lines)
	stripe.Split(md, mdLines, string(lines))
	return md
}

// orderFromIntent rebuilds a takeaway order from its intent's metadata.
func (r *Relay) orderFromIntent(in stripe.Intent) (*order, error) {
	md := in.Metadata
	id := md[mdOrderID]
	if !uuidPattern.MatchString(id) {
		return nil, errors.New("no order id in the payment's metadata")
	}
	var lines []protocol.Line
	if err := json.Unmarshal([]byte(stripe.Join(md, mdLines)), &lines); err != nil {
		return nil, err
	}
	now := r.now()
	submit := protocol.Submit{
		Kind: protocol.KindSubmit, ID: id, MenuVersion: md[mdMenuVersion], Lines: lines, At: now,
		Takeaway: &protocol.TakeawayOrder{Name: md[mdName], Phone: md[mdPhone], PaymentIntent: in.ID, Amount: in.Amount},
	}
	return &order{
		submit: submit, total: in.Amount,
		state:     protocol.OrderState{ID: id, Takeaway: true, PaymentIntent: in.ID},
		submitted: now, updated: now, changed: make(chan struct{}),
		takeaway: &takeawayOrder{name: md[mdName], phone: md[mdPhone], intent: in.ID},
	}, nil
}

// Webhook events the relay acts on.
const (
	eventAuthorized = "payment_intent.amount_capturable_updated"
	eventCanceled   = "payment_intent.canceled"
)

// errRetry asks Stripe to call again later.
var errRetry = errors.New("not now")

func (r *Relay) stripeWebhook(w http.ResponseWriter, req *http.Request) {
	payload, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 256<<10))
	if err != nil {
		http.Error(w, "too big", http.StatusRequestEntityTooLarge)
		return
	}
	e, err := stripe.VerifyEvent(payload, req.Header.Get(stripe.SignatureHeader), r.opts.StripeWebhookSecret, r.now())
	if err != nil {
		log.Printf("stripe: webhook refused: %v", err)
		http.Error(w, "bad signature", http.StatusBadRequest)
		return
	}
	if e.Type == eventAuthorized || e.Type == eventCanceled {
		err = r.paymentEvent(req.Context(), e)
	}
	switch {
	case errors.Is(err, errRetry):
		http.Error(w, "the POS is not connected", http.StatusServiceUnavailable)
	case err != nil:
		// Retrying will not help: say so, and keep it in the log.
		log.Printf("stripe: %s %s: %v", e.Type, e.ID, err)
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusOK)
	}
}

// paymentEvent acts on the payment an event is about, as Stripe has it
// now rather than as the event saw it: events can come late, twice or out
// of order. If Stripe cannot be asked, Stripe is asked to call again.
func (r *Relay) paymentEvent(ctx context.Context, e stripe.Event) error {
	in, err := e.Intent()
	if err != nil {
		return err
	}
	fresh, err := r.opts.Stripe.GetIntent(ctx, in.ID)
	if err != nil {
		log.Printf("stripe: %s %s: get payment %s: %v", e.Type, e.ID, in.ID, err)
		return errRetry
	}
	switch fresh.Status {
	case stripe.StatusRequiresCapture:
		return r.paymentHeld(fresh, e.CreatedAt())
	case stripe.StatusCanceled:
		return r.paymentCanceled(fresh)
	}
	return nil // not held, or already captured: nothing to do
}

// paymentHeld sends a paid takeaway order to the POS. It asks Stripe to
// call again while the POS is not connected, until the order is too old to
// still be made, when the hold is released. heldAt is when Stripe said so.
func (r *Relay) paymentHeld(in stripe.Intent, heldAt time.Time) error {
	var err error
	r.mu.Lock()
	defer r.mu.Unlock()
	id := in.Metadata[mdOrderID]
	o := r.orders[id]
	if o == nil {
		if o, err = r.orderFromIntent(in); err != nil {
			return err
		}
		r.orders[o.submit.ID] = o
		log.Printf("takeaway: %s rebuilt from payment %s", id, in.ID)
	}
	t := o.takeaway
	if t == nil || t.intent != in.ID {
		return errors.New("payment is not this order's")
	}
	if o.state.Status != "" {
		return nil // the POS has answered; a repeated call
	}
	if in.Amount != o.total {
		log.Printf("takeaway: %s: payment %s holds %s, the order is %s", id, in.ID, money(in.Amount), money(o.total))
		r.reject(o, protocol.ReasonAmount)
		return nil
	}
	if !t.authorized {
		t.authorized, t.authorizedAt = true, heldAt
		r.touch(o)
		log.Printf("takeaway: %s paid %s, held", id, money(in.Amount))
	}
	if r.now().Sub(t.authorizedAt) > r.opts.Limits.SendTimeout.D() {
		r.reject(o, reasonUnreachable)
		r.alertUnreachable(o)
		return nil
	}
	if !r.sendToPOS(o.submit) {
		return errRetry
	}
	return nil
}

// paymentCanceled ends an order whose payment was cancelled before the
// POS answered, e.g. from Stripe's dashboard.
func (r *Relay) paymentCanceled(in stripe.Intent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	o := r.orders[in.Metadata[mdOrderID]]
	if o == nil || o.takeaway == nil || o.takeaway.intent != in.ID || o.state.Status != "" {
		return nil
	}
	o.takeaway.settled = settledReleased
	r.reject(o, reasonPaymentCancelled)
	return nil
}

// reject ends an order the POS did not take; the caller holds the lock.
// A takeaway order's payment is released.
func (r *Relay) reject(o *order, reason string) {
	st := protocol.OrderState{ID: o.submit.ID, TableID: o.submit.TableID, Status: protocol.StatusRejected, Reason: reason}
	if o.takeaway != nil {
		st.Takeaway, st.PaymentIntent = true, o.takeaway.intent
	}
	r.setState(o, st)
}

// sentAt is when the order was sent to the POS: when it was placed, or for
// a takeaway order when it was paid.
func (o *order) sentAt() time.Time {
	if o.takeaway != nil && o.takeaway.authorized {
		return o.takeaway.authorizedAt
	}
	return o.submitted
}

// wantSettled is what should happen to a takeaway order's money in its
// state: charged once the POS took it, released if it did not or the
// cashier cancelled it (a refund, if it was charged).
func wantSettled(st protocol.OrderState) string {
	switch st.Status {
	case protocol.StatusPaid, protocol.StatusReady, protocol.StatusCollected:
		return settledCharged
	case protocol.StatusRejected, protocol.StatusDismissed, protocol.StatusExpired:
		return settledReleased
	}
	return ""
}

// settle starts making the money match the order's state, if it does not;
// the caller holds the lock. One call to Stripe runs at a time per order.
func (r *Relay) settle(o *order) {
	t := o.takeaway
	if t == nil || t.intent == "" || t.settlingNow || r.opts.Stripe == nil {
		return
	}
	if t.done(wantSettled(o.state)) {
		return
	}
	t.settlingNow = true
	go r.settleLoop(o)
}

// settling reports whether a call to Stripe is still running for o; the
// caller holds the lock.
func (r *Relay) settling(o *order) bool {
	return o.takeaway != nil && o.takeaway.settlingNow
}

// unsettled reports whether o's money does not match its state yet: a charge
// or release still to be done. The caller holds the lock.
func (r *Relay) unsettled(o *order) bool {
	t := o.takeaway
	if t == nil || t.intent == "" || r.opts.Stripe == nil {
		return false
	}
	return !t.done(wantSettled(o.state))
}

// retryDelays are the pauses between attempts to charge or release, after
// which settleLoop gives up and leaves it to Sweep, which starts it again.
var retryDelays = []time.Duration{time.Second, 5 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute}

func (r *Relay) settleLoop(o *order) {
	for attempt := 0; ; {
		r.mu.Lock()
		t := o.takeaway
		want, id, intent := wantSettled(o.state), o.submit.ID, t.intent
		if t.done(want) {
			t.settlingNow = false
			r.mu.Unlock()
			return
		}
		r.mu.Unlock()

		err := r.move(intent, want)

		r.mu.Lock()
		if err == nil {
			t.settled = want
			r.opts.Alerts.Clear(unsettledKey(id))
			log.Printf("takeaway: %s payment %s %s", id, intent, want)
			r.mu.Unlock()
			attempt = 0
			continue
		}
		if stripe.IsMissing(err) {
			// Asking again cannot help: say so once, and stop.
			t.settled, t.settlingNow = settledMissing, false
			r.missing[intent] = true
			r.opts.Alerts.Clear(unsettledKey(id))
			r.alertMissing(o, intent)
			r.mu.Unlock()
			log.Printf("takeaway: %s payment %s does not exist in Stripe: not %s, not retrying: %v", id, intent, want, err)
			return
		}
		delays := retryDelays
		if r.opts.SettleRetries != nil {
			delays = r.opts.SettleRetries
		}
		if attempt >= len(delays) {
			t.settlingNow = false
			r.alertUnsettled(o, want, err)
			r.mu.Unlock()
			log.Printf("takeaway: UNSETTLED %s payment %s: giving up on %s for now, Sweep will retry: %v", id, intent, want, err)
			return
		}
		r.mu.Unlock()
		log.Printf("takeaway: %s payment %s: %s: %v (retrying)", id, intent, want, err)
		time.Sleep(delays[attempt])
		attempt++
	}
}

// move charges or releases the intent. Releasing one already charged
// refunds it.
func (r *Relay) move(intent, want string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := r.opts.Stripe
	if want == settledCharged {
		return c.Capture(ctx, intent)
	}
	in, err := c.GetIntent(ctx, intent)
	if err != nil {
		return err
	}
	switch in.Status {
	case stripe.StatusCanceled:
		return nil
	case stripe.StatusSucceeded:
		return c.Refund(ctx, intent)
	}
	return c.Cancel(ctx, intent)
}
