// Package relay passes QR orders between customers' phones and the POS.
//
// It serves two handlers on two listeners: POSHandler, for the WebSocket the
// POS opens over the tailnet, and PublicHandler, for customers. The relay
// never connects to the POS, and it keeps nothing on disk: the POS sends its
// menu, tables and pending orders every time it connects, and the dish
// photos the relay asks for.
package relay

import (
	"log"
	"sync"
	"time"

	"github.com/snopan/qr/internal/stripe"
	"github.com/snopan/qr/internal/tables"
	"github.com/snopan/qr/ntfy"
	"github.com/snopan/qr/protocol"
)

// Limits keep one table, or one phone, from flooding the counter.
type Limits struct {
	// MaxLines is how many different dishes one order may have.
	MaxLines int `json:"maxLines"`
	// MaxQty is how many of one dish one order may have.
	MaxQty int `json:"maxQty"`
	// MaxTotal is the largest order, in cents.
	MaxTotal int `json:"maxTotal"`
	// TableOrders and IPOrders are how many orders one table, or one
	// address, may send per Window.
	TableOrders int      `json:"tableOrders"`
	IPOrders    int      `json:"ipOrders"`
	Window      Duration `json:"window"`
	// AckWait is how long placing an order waits for the POS to answer
	// before telling the page "sending".
	AckWait Duration `json:"ackWait"`
	// SendTimeout is how long an order the POS has not answered (it may be
	// offline) is kept before the customer is told to order at the counter.
	SendTimeout Duration `json:"sendTimeout"`
	// Keep is how long a finished order can still be looked up, and
	// MaxPending how long a pending one is remembered.
	Keep       Duration `json:"keep"`
	MaxPending Duration `json:"maxPending"`
	// PayWait is how long a takeaway order waits for the customer to pay
	// before it is forgotten.
	PayWait Duration `json:"payWait"`
}

func DefaultLimits() Limits {
	return Limits{
		MaxLines: 30, MaxQty: 20, MaxTotal: 500_00,
		TableOrders: 6, IPOrders: 10, Window: Duration(10 * time.Minute),
		AckWait: Duration(5 * time.Second), SendTimeout: Duration(2 * time.Minute),
		Keep: Duration(6 * time.Hour), MaxPending: Duration(12 * time.Hour),
		PayWait: Duration(30 * time.Minute),
	}
}

type Options struct {
	// Secret is what the POS must send as its bearer token.
	Secret string
	Signer *tables.Signer
	Limits Limits
	// ClientIPHeader names the header a reverse proxy puts the customer's
	// address in, e.g. "X-Forwarded-For". Empty uses the connection's
	// address. Only set it when the proxy is the only way in.
	ClientIPHeader string
	// AllowOrigins are the origins the customer page is served from, e.g.
	// "https://firsttaste.com.au", which may read the API's answers.
	AllowOrigins []string
	// Takeaway orders are paid online with Stripe. Without Stripe the
	// takeaway page says takeaway is unavailable.
	Stripe *stripe.Client
	// StripePublishableKey (pk_…) is what the page pays with, and
	// StripeWebhookSecret (whsec_…) signs Stripe's calls to the webhook.
	StripePublishableKey string
	StripeWebhookSecret  string
	// Alerts go to staff's phones; nil sends none.
	Alerts *ntfy.Notifier

	// For tests (see package relaytest), left zero in production: Now is
	// the clock, and SettleRetries the pauses between tries to charge or
	// release a payment.
	Now           func() time.Time
	SettleRetries []time.Duration
}

// Reasons the relay gives on its own, alongside protocol.Reason*.
const (
	reasonOffline     = "offline"     // the POS is not connected
	reasonUnreachable = "unreachable" // the POS never answered the order
	// reasonNoPayments: the relay has no Stripe keys.
	reasonNoPayments = "no-payments"
	// reasonPaymentCancelled: the payment was cancelled before the POS
	// took the order.
	reasonPaymentCancelled = "payment-cancelled"
)

// statusSending is shown while the POS has not answered yet; it is the
// zero protocol.Status inside the relay. A takeaway order not paid yet is
// statusAwaitingPayment instead.
const (
	statusSending         = "sending"
	statusAwaitingPayment = "awaiting-payment"
)

type Relay struct {
	opts Options
	now  func() time.Time

	mu  sync.Mutex
	pos *posConn // nil while the POS is disconnected
	// posGone is when the POS went away, or the relay started.
	posGone time.Time
	menu    protocol.Menu
	tables  map[string]bool
	open    bool
	// takeaway is the takeaway menu and whether it is open, as the POS
	// last said.
	takeaway protocol.Takeaway
	orders   map[string]*order
	// images are the dish photos the menu names that the POS has sent, by
	// name; asked are those asked for and not sent yet.
	images map[string][]byte
	asked  map[string]bool
	// missing are payments Stripe said it does not have, so an order the
	// POS keeps reporting with one is not chased again.
	missing map[string]bool

	tableLimit *limiter
	ipLimit    *limiter
}

// order is one QR order as the relay knows it.
type order struct {
	submit protocol.Submit
	lines  []protocol.OrderLine // the relay's pricing, before the POS answers
	total  int
	// state.Status is "" until the POS answers.
	state     protocol.OrderState
	submitted time.Time
	updated   time.Time
	// changed is closed and replaced whenever state changes, waking
	// requests waiting on it.
	changed chan struct{}
	// takeaway is set on takeaway orders.
	takeaway *takeawayOrder
}

func New(opts Options) *Relay {
	l := opts.Limits
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}
	return &Relay{
		opts:       opts,
		now:        now,
		posGone:    now(),
		orders:     map[string]*order{},
		images:     map[string][]byte{},
		asked:      map[string]bool{},
		missing:    map[string]bool{},
		tableLimit: newLimiter(l.TableOrders, l.Window.D()),
		ipLimit:    newLimiter(l.IPOrders, l.Window.D()),
	}
}

// setState records what the POS said about an order; the caller holds the
// lock.
func (r *Relay) setState(o *order, st protocol.OrderState) {
	o.state = st
	r.touch(o)
	r.settle(o)
}

// touch wakes requests waiting on o; the caller holds the lock.
func (r *Relay) touch(o *order) {
	o.updated = r.now()
	close(o.changed)
	o.changed = make(chan struct{})
}

// Sweep forgets old orders and gives up on ones the POS never answered.
// Run it every half minute or so.
func (r *Relay) Sweep() {
	now := r.now()
	l := r.opts.Limits
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, o := range r.orders {
		t := o.takeaway
		if r.unsettled(o) {
			// The money does not match the order yet, most likely because
			// Stripe was down for longer than settleLoop retries. Nothing
			// else would try again, so try from here, and never forget the
			// order until it is done: a hold not captured lapses and the
			// food was free; a refund not made is the customer's money.
			if !t.settlingNow {
				log.Printf("takeaway: UNSETTLED %s payment %s is still not %s (order %s): retrying", o.submit.ID, t.intent, wantSettled(o.state), o.state.Status)
				r.settle(o)
			}
			continue
		}
		switch {
		case t != nil && !t.authorized && o.state.Status == "" && now.Sub(o.submitted) > l.PayWait.D():
			// Never paid: nothing is held on the card, but cancel the
			// intent so a late payment cannot go through.
			r.reject(o, reasonPaymentCancelled)
		case t != nil && !t.authorized:
		case o.state.Status == "" && now.Sub(o.sentAt()) > l.SendTimeout.D():
			r.reject(o, reasonUnreachable)
			if t != nil {
				r.alertUnreachable(o)
			}
		case o.state.Status == protocol.StatusPending && now.Sub(o.submitted) > l.MaxPending.D():
			delete(r.orders, id)
		case t != nil && !o.state.Final() && now.Sub(o.updated) > l.MaxPending.D():
			delete(r.orders, id)
		case o.state.Status != "" && o.state.Final() && now.Sub(o.updated) > l.Keep.D() && !r.settling(o):
			delete(r.orders, id)
		}
	}
	r.tableLimit.sweep(now)
	r.ipLimit.sweep(now)
}

// Duration reads "10m" or "5s" from JSON.
type Duration time.Duration

func (d Duration) D() time.Duration { return time.Duration(d) }

func (d Duration) MarshalText() ([]byte, error) { return []byte(time.Duration(d).String()), nil }

func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	*d = Duration(v)
	return err
}
