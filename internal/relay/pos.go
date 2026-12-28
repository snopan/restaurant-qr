package relay

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/snopan/qr/protocol"
)

const (
	helloTimeout = 10 * time.Second
	pingEvery    = 15 * time.Second
	pingTimeout  = 10 * time.Second
	writeTimeout = 10 * time.Second
	// sendBuffer is how many messages may queue for the POS; a POS that
	// falls this far behind is dropped and resent everything on reconnect.
	sendBuffer = 64
)

// posConn is the connected POS.
type posConn struct {
	send   chan []byte
	cancel context.CancelFunc
}

// POSHandler serves the POS's WebSocket. Put it only on the tailnet
// listener.
func (r *Relay) POSHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+protocol.Path, r.servePOS)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	return mux
}

func (r *Relay) servePOS(w http.ResponseWriter, req *http.Request) {
	if !r.authorized(req) {
		log.Printf("pos: refused %s: bad secret", req.RemoteAddr)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	conn, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(4 << 20)
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()

	hello, err := readHello(ctx, conn)
	if err != nil {
		log.Printf("pos: %s: %v", req.RemoteAddr, err)
		conn.Close(websocket.StatusPolicyViolation, err.Error())
		return
	}
	pc := &posConn{send: make(chan []byte, sendBuffer), cancel: cancel}
	resend := r.attach(pc, hello)
	defer r.detach(pc)
	log.Printf("pos: connected from %s, protocol %d: %d tables, open %v, %d orders, resending %d",
		req.RemoteAddr, hello.Protocol, len(hello.Tables), hello.Open, len(hello.Orders), len(resend))

	go func() {
		defer cancel()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if err := r.handle(data); err != nil {
				log.Printf("pos: %v", err)
			}
		}
	}()
	err = r.writeLoop(ctx, conn, pc, resend)
	log.Printf("pos: disconnected: %v", err)
	conn.Close(websocket.StatusGoingAway, "")
}

func (r *Relay) writeLoop(ctx context.Context, conn *websocket.Conn, pc *posConn, resend [][]byte) error {
	write := func(data []byte) error {
		wctx, cancel := context.WithTimeout(ctx, writeTimeout)
		defer cancel()
		return conn.Write(wctx, websocket.MessageText, data)
	}
	for _, data := range resend {
		if err := write(data); err != nil {
			return err
		}
	}
	ping := time.NewTicker(pingEvery)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case data := <-pc.send:
			if err := write(data); err != nil {
				return err
			}
		case <-ping.C:
			pctx, cancel := context.WithTimeout(ctx, pingTimeout)
			err := conn.Ping(pctx)
			cancel()
			if err != nil {
				return fmt.Errorf("ping: %w", err)
			}
		}
	}
}

func (r *Relay) authorized(req *http.Request) bool {
	got, ok := strings.CutPrefix(req.Header.Get(protocol.AuthHeader), protocol.AuthScheme)
	return ok && r.opts.Secret != "" && subtle.ConstantTimeCompare([]byte(got), []byte(r.opts.Secret)) == 1
}

func readHello(ctx context.Context, conn *websocket.Conn) (protocol.Hello, error) {
	ctx, cancel := context.WithTimeout(ctx, helloTimeout)
	defer cancel()
	var hello protocol.Hello
	_, data, err := conn.Read(ctx)
	if err != nil {
		return hello, fmt.Errorf("waiting for hello: %w", err)
	}
	if err := json.Unmarshal(data, &hello); err != nil || hello.Kind != protocol.KindHello {
		return hello, errors.New("first message must be hello")
	}
	if !protocol.Speaks(hello.Protocol) {
		return hello, fmt.Errorf("protocol %d, relay speaks %d to %d", hello.Protocol, protocol.MinVersion, protocol.Version)
	}
	return hello, nil
}

// attach makes pc the POS, dropping any older connection, and takes the
// state in hello. It returns the submits the POS has not answered yet.
func (r *Relay) attach(pc *posConn, hello protocol.Hello) [][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pos != nil {
		r.pos.cancel()
	}
	r.pos = pc
	// A new connection has not been asked for anything yet.
	r.asked = map[string]bool{}
	var resend [][]byte
	for _, s := range r.takeHello(hello) {
		data, _ := json.Marshal(s)
		resend = append(resend, data)
	}
	return resend
}

// takeHello takes the POS's whole state from a hello, and returns the
// submits it has not answered yet; the caller holds the lock. The POS
// sends a hello as the first message of each connection and again every
// few minutes (see the POS's qrlink), so anything lost on the way is put right.
func (r *Relay) takeHello(hello protocol.Hello) []protocol.Submit {
	r.setMenu(hello.Menu)
	r.open = hello.Open
	r.takeaway = hello.Takeaway
	r.tables = map[string]bool{}
	for _, t := range hello.Tables {
		r.tables[t] = true
	}
	for _, st := range hello.Orders {
		r.learn(st)
	}
	var resend []protocol.Submit
	for _, o := range r.orders {
		if o.state.Status == "" && (o.takeaway == nil || o.takeaway.authorized) {
			resend = append(resend, o.submit)
		}
	}
	return resend
}

// resync takes a hello sent on an open connection; the caller holds the
// lock. A submit the POS has not answered is sent again: the POS answers a
// repeated one with the order's current state.
func (r *Relay) resync(data []byte) error {
	var hello protocol.Hello
	if err := json.Unmarshal(data, &hello); err != nil {
		return fmt.Errorf("hello: %w", err)
	}
	for _, s := range r.takeHello(hello) {
		r.sendToPOS(s)
	}
	return nil
}

func (r *Relay) detach(pc *posConn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pos == pc {
		r.pos, r.posGone = nil, r.now()
	}
}

// handle takes one message from the POS.
func (r *Relay) handle(data []byte) error {
	kind, err := protocol.KindOf(data)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch kind {
	case protocol.KindHello:
		return r.resync(data)
	case protocol.KindMenu:
		var m protocol.MenuMsg
		if err := json.Unmarshal(data, &m); err != nil {
			return fmt.Errorf("menu: %w", err)
		}
		r.setMenu(m.Menu)
	case protocol.KindImage:
		return r.takeImage(data)
	case protocol.KindOpen:
		var m protocol.OpenMsg
		if err := json.Unmarshal(data, &m); err != nil {
			return fmt.Errorf("open: %w", err)
		}
		r.open = m.Open
		log.Printf("pos: QR ordering open %v", m.Open)
	case protocol.KindTakeaway:
		var m protocol.TakeawayMsg
		if err := json.Unmarshal(data, &m); err != nil {
			return fmt.Errorf("takeaway: %w", err)
		}
		if m.Takeaway.Open != r.takeaway.Open {
			log.Printf("pos: takeaway open %v", m.Takeaway.Open)
		}
		r.takeaway = m.Takeaway
	case protocol.KindOrder:
		var m protocol.OrderMsg
		if err := json.Unmarshal(data, &m); err != nil {
			return fmt.Errorf("order: %w", err)
		}
		r.learn(m.Order)
	default:
		// A newer POS may send kinds this relay does not know yet.
		log.Printf("pos: ignoring %q message", kind)
	}
	return nil
}

// learn records the POS's state for an order; the caller holds the lock.
// The POS is the source of truth, so its state always wins.
func (r *Relay) learn(st protocol.OrderState) {
	if st.ID == "" || st.Status == "" {
		return
	}
	o := r.orders[st.ID]
	if o == nil {
		now := r.now()
		o = &order{
			submit:    protocol.Submit{ID: st.ID, TableID: st.TableID},
			submitted: now, changed: make(chan struct{}),
		}
		if st.Takeaway {
			// A relay that restarted hears of the order from the POS:
			// the payment it names is what to charge or release.
			o.takeaway = &takeawayOrder{intent: st.PaymentIntent, authorized: true}
			if r.missing[st.PaymentIntent] {
				o.takeaway.settled = settledMissing
			}
		}
		r.orders[st.ID] = o
	}
	if o.submit.TableID != st.TableID {
		log.Printf("pos: order %s is for table %s, POS says %s: ignored", st.ID, o.submit.TableID, st.TableID)
		return
	}
	if reflect.DeepEqual(o.state, st) {
		return
	}
	r.setState(o, st)
}

// sendToPOS queues a message for the POS; the caller holds the lock. It
// reports false if no POS is connected. A POS too far behind is dropped:
// it reconnects and the relay resends what it has not answered.
func (r *Relay) sendToPOS(msg any) bool {
	if r.pos == nil {
		return false
	}
	data, err := json.Marshal(msg)
	if err != nil {
		log.Printf("pos: marshal: %v", err)
		return false
	}
	select {
	case r.pos.send <- data:
	default:
		log.Printf("pos: send queue full, dropping the connection")
		r.pos.cancel()
		r.pos, r.posGone = nil, r.now()
	}
	return true
}
