// Package relay passes QR orders between customers' phones and the POS.
//
// It serves two handlers on two listeners: POSHandler, for the WebSocket the
// POS opens over the tailnet, and PublicHandler, for customers. The relay
// never connects to the POS, and it keeps nothing on disk: the POS sends its
// menu, tables and pending orders every time it connects, and the dish
// photos the relay asks for.
package relay

import (
	"sync"
	"time"

	"github.com/snopan/qr/internal/tables"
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
}

func DefaultLimits() Limits {
	return Limits{
		MaxLines: 30, MaxQty: 20, MaxTotal: 500_00,
		TableOrders: 6, IPOrders: 10, Window: Duration(10 * time.Minute),
		AckWait: Duration(5 * time.Second), SendTimeout: Duration(2 * time.Minute),
		Keep: Duration(6 * time.Hour), MaxPending: Duration(12 * time.Hour),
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
}

// Reasons the relay gives on its own, alongside protocol.Reason*.
const (
	reasonOffline     = "offline"     // the POS is not connected
	reasonUnreachable = "unreachable" // the POS never answered the order
)

// statusSending is shown while the POS has not answered yet; it is the
// zero protocol.Status inside the relay.
const statusSending = "sending"

type Relay struct {
	opts Options
	now  func() time.Time

	mu     sync.Mutex
	pos    *posConn // nil while the POS is disconnected
	menu   protocol.Menu
	tables map[string]bool
	open   bool
	orders map[string]*order
	// images are the dish photos the menu names that the POS has sent, by
	// name; asked are those asked for and not sent yet.
	images map[string][]byte
	asked  map[string]bool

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
}

func New(opts Options) *Relay {
	l := opts.Limits
	return &Relay{
		opts:       opts,
		now:        time.Now,
		orders:     map[string]*order{},
		images:     map[string][]byte{},
		asked:      map[string]bool{},
		tableLimit: newLimiter(l.TableOrders, l.Window.D()),
		ipLimit:    newLimiter(l.IPOrders, l.Window.D()),
	}
}

// setState records what the POS said about an order; the caller holds the
// lock.
func (r *Relay) setState(o *order, st protocol.OrderState) {
	o.state = st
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
		switch {
		case o.state.Status == "" && now.Sub(o.submitted) > l.SendTimeout.D():
			r.setState(o, protocol.OrderState{
				ID: id, TableID: o.submit.TableID, Status: protocol.StatusRejected, Reason: reasonUnreachable,
			})
		case o.state.Status == protocol.StatusPending && now.Sub(o.submitted) > l.MaxPending.D():
			delete(r.orders, id)
		case o.state.Status != "" && o.state.Status.Final() && now.Sub(o.updated) > l.Keep.D():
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
