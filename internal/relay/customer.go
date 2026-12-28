package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/snopan/qr/protocol"
)

// maxWait caps how long GET /order/api/orders/{id}?wait=N holds a request open.
const maxWait = 25 * time.Second

// Base is the path the API is served under.
const Base = "/order"

// PublicHandler serves the customers' API. The page itself is elsewhere
// (GitHub Pages, the qr-frontend repo) and calls it cross-origin, so the
// answers carry CORS headers for Options.AllowOrigins.
//
//	GET  /order/api/table?t=TOKEN     the table, whether it can order, and the menu
//	POST /order/api/orders            {"token", "id", "lines": [{"itemId", "qty"}]}
//	GET  /order/api/orders/{id}       the order's state; ?wait=N waits up to N
//	                                  seconds for it to change
//	GET  /order/images/{name}         a dish photo the menu names
//
//	GET  /order/api/takeaway          whether takeaway is open, its menu, and the Stripe key
//	POST /order/api/takeaway/orders   {"id", "lines", "name", "phone"}: answers the order
//	                                  and the clientSecret to pay it with
//	POST /order/stripe/webhook        Stripe's calls when a payment changes
func (r *Relay) PublicHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+Base+"/api/table", r.getTable)
	mux.HandleFunc("POST "+Base+"/api/orders", r.placeOrder)
	mux.HandleFunc("GET "+Base+"/api/orders/{id}", r.getOrder)
	mux.HandleFunc("GET "+Base+"/images/{name}", r.getImage)
	mux.HandleFunc("GET "+Base+"/api/takeaway", r.getTakeaway)
	mux.HandleFunc("POST "+Base+"/api/takeaway/orders", r.placeTakeaway)
	mux.HandleFunc("POST "+Base+"/stripe/webhook", r.stripeWebhook)
	mux.HandleFunc("GET "+Base+"/api/health", r.getHealth)
	mux.HandleFunc("GET "+Base+"/api/health/relay", r.getRelayHealth)
	// The browser's preflight for the POST, whose JSON body needs one.
	mux.HandleFunc("OPTIONS "+Base+"/api/", func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	return securityHeaders(r.cors(mux))
}

// cors lets the page's origins read the API's answers. Other origins get
// the answers without the headers, which browsers then refuse to show the
// page that asked.
func (r *Relay) cors(next http.Handler) http.Handler {
	allowed := make(map[string]bool, len(r.opts.AllowOrigins))
	for _, o := range r.opts.AllowOrigins {
		allowed[o] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		h := w.Header()
		h.Add("Vary", "Origin")
		if origin := req.Header.Get("Origin"); allowed[origin] {
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Allow-Methods", "GET, POST")
			h.Set("Access-Control-Allow-Headers", "Content-Type")
			h.Set("Access-Control-Max-Age", "600")
		}
		next.ServeHTTP(w, req)
	})
}

// apiError is every error the API answers with. Code is for the page to
// pick its message from; Message is English, for logs and debugging.
type apiError struct {
	Code    string `json:"error"`
	Message string `json:"message"`
	// Reason says why the table cannot order, with "unavailable".
	Reason string `json:"reason,omitempty"`
	// Item is the dish an "item" error is about.
	Item string `json:"item,omitempty"`
}

func fail(w http.ResponseWriter, status int, e apiError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(e)
}

type tableView struct {
	Table     string `json:"table"`
	Available bool   `json:"available"`
	// Reason is why not: "offline", "closed" or "unknown-table".
	Reason string         `json:"reason,omitempty"`
	Menu   *protocol.Menu `json:"menu,omitempty"`
}

func (r *Relay) getTable(w http.ResponseWriter, req *http.Request) {
	table, ok := r.opts.Signer.Verify(req.URL.Query().Get("t"))
	if !ok {
		fail(w, http.StatusNotFound, apiError{Code: "bad-token", Message: "this QR code is not ours, or is out of date"})
		return
	}
	r.mu.Lock()
	view := tableView{Table: table}
	if reason := r.unavailable(table); reason != "" {
		view.Reason = reason
	} else {
		menu := r.customerMenu(r.menu)
		view.Available, view.Menu = true, &menu
	}
	r.mu.Unlock()
	writeJSON(w, view)
}

// unavailable says why table cannot order now, or "" if it can; the caller
// holds the lock.
func (r *Relay) unavailable(table string) string {
	switch {
	case r.pos == nil:
		return reasonOffline
	case !r.open:
		return protocol.ReasonClosed
	case !r.tables[table]:
		return protocol.ReasonUnknownTable
	}
	return ""
}

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type placeBody struct {
	Token string          `json:"token"`
	ID    string          `json:"id"`
	Lines []protocol.Line `json:"lines"`
}

func (r *Relay) placeOrder(w http.ResponseWriter, req *http.Request) {
	req.Body = http.MaxBytesReader(w, req.Body, 64<<10)
	var body placeBody
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		fail(w, http.StatusBadRequest, apiError{Code: "bad-request", Message: err.Error()})
		return
	}
	table, ok := r.opts.Signer.Verify(body.Token)
	if !ok {
		fail(w, http.StatusNotFound, apiError{Code: "bad-token", Message: "this QR code is not ours, or is out of date"})
		return
	}
	body.ID = strings.ToLower(body.ID)
	if !uuidPattern.MatchString(body.ID) {
		fail(w, http.StatusBadRequest, apiError{Code: "bad-request", Message: "id must be a UUID"})
		return
	}
	o, status, apiErr := r.accept(table, body, clientIP(req, r.opts.ClientIPHeader))
	if status != 0 {
		fail(w, status, apiErr)
		return
	}
	r.wait(req.Context(), o, r.opts.Limits.AckWait.D())
	writeJSON(w, r.view(o))
}

// accept checks an order and passes it to the POS. A repeat of an order
// already placed returns that order. On failure it returns an HTTP status.
func (r *Relay) accept(table string, body placeBody, ip string) (*order, int, apiError) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if o := r.orders[body.ID]; o != nil {
		if o.submit.TableID != table {
			return nil, http.StatusConflict, apiError{Code: "bad-request", Message: "id already used"}
		}
		return o, 0, apiError{}
	}
	if reason := r.unavailable(table); reason != "" {
		return nil, http.StatusServiceUnavailable, apiError{Code: "unavailable", Reason: reason, Message: "ordering is not available: " + reason}
	}
	lines, total, status, apiErr := r.price(r.menu, body.Lines)
	if status != 0 {
		return nil, status, apiErr
	}
	now := r.now()
	if !r.tableLimit.allow(table, now) || !r.ipLimit.allow(ip, now) {
		log.Printf("orders: rate limited table %s from %s", table, ip)
		return nil, http.StatusTooManyRequests, apiError{Code: "rate-limited", Message: "too many orders, please ask at the counter"}
	}
	submit := protocol.Submit{
		Kind: protocol.KindSubmit, ID: body.ID, TableID: table,
		MenuVersion: r.menu.Version, At: now,
	}
	for _, l := range lines {
		submit.Lines = append(submit.Lines, protocol.Line{ItemID: l.ItemID, Options: picks(l.Options), Qty: l.Qty})
	}
	o := &order{
		submit: submit, lines: lines, total: total,
		state:     protocol.OrderState{ID: body.ID, TableID: table},
		submitted: now, updated: now, changed: make(chan struct{}),
	}
	r.orders[body.ID] = o
	r.sendToPOS(submit)
	log.Printf("orders: %s table %s, %d dishes, %s, from %s", body.ID, table, len(lines), money(total), ip)
	return o, 0, apiError{}
}

// price checks the lines against menu, adding up repeats of a dish with
// the same choices; the caller holds the lock.
func (r *Relay) price(menu protocol.Menu, in []protocol.Line) ([]protocol.OrderLine, int, int, apiError) {
	l := r.opts.Limits
	var lines []protocol.OrderLine
	at := map[string]int{}
	total := 0
	for _, line := range in {
		item, ok := menu.Orderable(line.ItemID)
		if !ok {
			return nil, 0, http.StatusConflict, apiError{Code: "unknown-item", Item: line.ItemID, Message: "not on the menu: " + line.ItemID}
		}
		if item.SoldOut {
			return nil, 0, http.StatusConflict, apiError{Code: "sold-out", Item: item.ID, Message: "sold out: " + item.ID}
		}
		if line.Qty <= 0 {
			return nil, 0, http.StatusBadRequest, apiError{Code: "bad-request", Item: item.ID, Message: "quantity must be at least 1"}
		}
		// A cart saved before the dish's options (or a set meal's dishes)
		// changed gets this, so the page can ask again.
		chosen, err := menu.ResolveOrderable(item, line.Options)
		if err != nil {
			return nil, 0, http.StatusConflict, apiError{Code: "bad-options", Item: item.ID, Message: err.Error()}
		}
		unit := item.Price
		for _, c := range chosen {
			unit += c.Price
		}
		k := lineKey(item.ID, chosen)
		i, seen := at[k]
		if !seen {
			i = len(lines)
			at[k] = i
			lines = append(lines, protocol.OrderLine{ItemID: item.ID, Name: item.Name, NameEn: item.NameEn, Options: chosen, Price: unit})
		}
		lines[i].Qty += line.Qty
		if lines[i].Qty > l.MaxQty {
			return nil, 0, http.StatusBadRequest, apiError{Code: "too-large", Item: item.ID, Message: fmt.Sprintf("at most %d of one dish", l.MaxQty)}
		}
		total += unit * line.Qty
	}
	switch {
	case len(lines) == 0:
		return nil, 0, http.StatusBadRequest, apiError{Code: "bad-request", Message: "the order is empty"}
	case len(lines) > l.MaxLines:
		return nil, 0, http.StatusBadRequest, apiError{Code: "too-large", Message: fmt.Sprintf("at most %d different dishes", l.MaxLines)}
	case total > l.MaxTotal:
		return nil, 0, http.StatusBadRequest, apiError{Code: "too-large", Message: "order is over " + money(l.MaxTotal)}
	}
	return lines, total, 0, apiError{}
}

// picks names the choices again, a set meal's dishes picked with their own.
func picks(chosen []protocol.Chosen) []protocol.Picked {
	var out []protocol.Picked
	for _, c := range chosen {
		out = append(out, protocol.Picked{Group: c.Group, Name: c.Name, Item: c.Item, Options: picks(c.Options)})
	}
	return out
}

// lineKey tells lines apart by dish and choices; Resolve gives the choices
// in a fixed order. A set meal's dish picked adds its id and its own
// choices, set apart by other separators.
func lineKey(itemID string, chosen []protocol.Chosen) string {
	k := itemID
	for _, c := range chosen {
		k += "\x1e" + c.Group + "\x1f" + c.Name
		if c.Item != "" || len(c.Options) > 0 {
			k += "\x1f" + c.Item + "\x1c" + lineKey("", c.Options) + "\x1d"
		}
	}
	return k
}

func (r *Relay) getOrder(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	o := r.orders[strings.ToLower(req.PathValue("id"))]
	r.mu.Unlock()
	if o == nil {
		fail(w, http.StatusNotFound, apiError{Code: "not-found", Message: "no such order"})
		return
	}
	// status is what the page last saw: if the order has moved on since,
	// it answers at once rather than waiting for the next change.
	secs, err := strconv.Atoi(req.URL.Query().Get("wait"))
	seen := req.URL.Query().Get("status")
	if err == nil && secs > 0 && (seen == "" || seen == r.view(o).Status) {
		r.wait(req.Context(), o, min(time.Duration(secs)*time.Second, maxWait))
	}
	writeJSON(w, r.view(o))
}

// wait returns when the order changes, or after d. An order the POS has
// answered only waits for its next change if it is still pending.
func (r *Relay) wait(ctx context.Context, o *order, d time.Duration) {
	r.mu.Lock()
	changed, final := o.changed, o.state.Status != "" && o.state.Final()
	r.mu.Unlock()
	if final {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-changed:
	case <-t.C:
	case <-ctx.Done():
	}
}

// orderView is what the customer's page sees of an order.
type orderView struct {
	ID     string `json:"id"`
	Table  string `json:"table"`
	Status string `json:"status"` // "sending", or a protocol.Status
	Code   string `json:"code,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Total and Lines are the POS's once it has answered (the cashier may
	// change the order), the relay's before.
	Total       int                  `json:"total"`
	Lines       []protocol.OrderLine `json:"lines"`
	SubmittedAt time.Time            `json:"submittedAt"`
	// Takeaway orders: who it is for, and, until it is paid, the secret
	// the page pays it with.
	Takeaway     bool   `json:"takeaway,omitempty"`
	Name         string `json:"name,omitempty"`
	ClientSecret string `json:"clientSecret,omitempty"`
}

func (r *Relay) view(o *order) orderView {
	r.mu.Lock()
	defer r.mu.Unlock()
	v := orderView{
		ID: o.submit.ID, Table: o.submit.TableID, Status: string(o.state.Status),
		Code: o.state.Code, Reason: o.state.Reason, Total: o.total,
		Lines: append([]protocol.OrderLine{}, o.lines...), SubmittedAt: o.submitted,
	}
	if v.Status == "" {
		v.Status = statusSending
	}
	if t := o.takeaway; t != nil {
		v.Takeaway, v.Name = true, t.name
		if !t.authorized && o.state.Status == "" {
			v.Status, v.ClientSecret = statusAwaitingPayment, t.clientSecret
		}
	}
	if len(o.state.Lines) > 0 {
		v.Total, v.Lines = o.state.Total, append([]protocol.OrderLine{}, o.state.Lines...)
	}
	return v
}

// clientIP is the customer's address: the last entry of header if set (the
// one the proxy in front of the relay added), else the connection's.
func clientIP(req *http.Request, header string) string {
	if header != "" {
		if v := req.Header.Get(header); v != "" {
			parts := strings.Split(v, ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	host, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil {
		return req.RemoteAddr
	}
	return host
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, req)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func money(cents int) string { return fmt.Sprintf("$%d.%02d", cents/100, cents%100) }
