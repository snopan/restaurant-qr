package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/snopan/qr/internal/tables"
	"github.com/snopan/qr/protocol"
)

const secret = "0123456789abcdef0123456789abcdef"

var testMenu = protocol.Menu{Version: "v1", Categories: []protocol.Category{{
	Name: "主食",
	Items: []protocol.Item{
		{ID: "rice", Name: "饭", Price: 3_00},
		{ID: "noodles", Name: "面", Price: 12_50},
		{ID: "duck", Name: "鸭", Price: 30_00, SoldOut: true},
	},
}}}

type env struct {
	t      *testing.T
	relay  *Relay
	pos    *httptest.Server
	public *httptest.Server
	signer *tables.Signer
}

func newEnv(t *testing.T, tweak func(*Limits)) *env {
	t.Helper()
	signer, _ := tables.NewSigner([]byte("table-key-table-key-table-key!!!"))
	limits := DefaultLimits()
	limits.AckWait = Duration(time.Second)
	if tweak != nil {
		tweak(&limits)
	}
	r := New(Options{
		Secret: secret, Signer: signer, Limits: limits,
		AllowOrigins: []string{pageOrigin},
	})
	e := &env{t: t, relay: r, signer: signer, pos: httptest.NewServer(r.POSHandler()), public: httptest.NewServer(r.PublicHandler())}
	t.Cleanup(func() { e.pos.Close(); e.public.Close() })
	return e
}

// fakePOS is the POS end of the WebSocket.
type fakePOS struct {
	t    *testing.T
	conn *websocket.Conn
}

func (e *env) dial(auth string) (*websocket.Conn, *http.Response, error) {
	h := http.Header{}
	if auth != "" {
		h.Set(protocol.AuthHeader, protocol.AuthScheme+auth)
	}
	url := "ws" + strings.TrimPrefix(e.pos.URL, "http") + protocol.Path
	return websocket.Dial(context.Background(), url, &websocket.DialOptions{HTTPHeader: h})
}

func (e *env) connect(hello protocol.Hello) *fakePOS {
	e.t.Helper()
	conn, _, err := e.dial(secret)
	if err != nil {
		e.t.Fatalf("dial: %v", err)
	}
	p := &fakePOS{t: e.t, conn: conn}
	e.t.Cleanup(func() { conn.CloseNow() })
	hello.Kind, hello.Protocol = protocol.KindHello, protocol.Version
	p.send(hello)
	// The relay takes the hello before it serves anything else.
	e.waitFor(func() bool { e.relay.mu.Lock(); defer e.relay.mu.Unlock(); return e.relay.pos != nil })
	return p
}

func defaultHello() protocol.Hello {
	return protocol.Hello{Menu: testMenu, Tables: []string{"A1", "A2"}, Open: true}
}

func (p *fakePOS) send(msg any) {
	p.t.Helper()
	data, _ := json.Marshal(msg)
	if err := p.conn.Write(context.Background(), websocket.MessageText, data); err != nil {
		p.t.Fatalf("pos write: %v", err)
	}
}

func (p *fakePOS) readSubmit() protocol.Submit {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, data, err := p.conn.Read(ctx)
	if err != nil {
		p.t.Fatalf("pos read: %v", err)
	}
	var s protocol.Submit
	json.Unmarshal(data, &s)
	if s.Kind != protocol.KindSubmit {
		p.t.Fatalf("pos got %s, want a submit", data)
	}
	return s
}

func (p *fakePOS) answer(st protocol.OrderState) {
	p.send(protocol.OrderMsg{Kind: protocol.KindOrder, Order: st})
}

func (e *env) waitFor(cond func() bool) {
	e.t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	e.t.Fatal("timed out")
}

func (e *env) get(path string, out any) int {
	e.t.Helper()
	res, err := http.Get(e.public.URL + Base + path)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	json.NewDecoder(res.Body).Decode(out)
	return res.StatusCode
}

func (e *env) place(body placeBody, out any) int {
	e.t.Helper()
	data, _ := json.Marshal(body)
	res, err := http.Post(e.public.URL+Base+"/api/orders", "application/json", bytes.NewReader(data))
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	json.NewDecoder(res.Body).Decode(out)
	return res.StatusCode
}

const id1 = "11111111-1111-4111-8111-111111111111"

func (e *env) order(id, table string, lines ...protocol.Line) placeBody {
	return placeBody{Token: e.signer.Token(table), ID: id, Lines: lines}
}

func TestOrderFlow(t *testing.T) {
	e := newEnv(t, nil)
	pos := e.connect(defaultHello())

	var tv tableView
	if code := e.get("/api/table?t="+e.signer.Token("A1"), &tv); code != 200 || !tv.Available || tv.Menu == nil {
		t.Fatalf("table: %d %+v", code, tv)
	}

	// The POS answers while the customer's request is waiting.
	go func() {
		s := pos.readSubmit()
		if s.TableID != "A1" || s.MenuVersion != "v1" || len(s.Lines) != 2 || s.Lines[0].Qty != 3 {
			t.Errorf("submit: %+v", s)
		}
		pos.answer(protocol.OrderState{ID: s.ID, TableID: "A1", Status: protocol.StatusPending, Code: "A12", Total: 21_50})
	}()
	// (The POS's lines are left out here, so the relay's own show.)
	var v orderView
	code := e.place(e.order(id1, "A1",
		protocol.Line{ItemID: "rice", Qty: 2}, protocol.Line{ItemID: "noodles", Qty: 1}, protocol.Line{ItemID: "rice", Qty: 1},
	), &v)
	if code != 200 || v.Status != "pending" || v.Code != "A12" || v.Total != 21_50 || len(v.Lines) != 2 {
		t.Fatalf("place: %d %+v", code, v)
	}

	// Paying at the counter wakes a customer waiting on the order. The
	// cashier took a rice off first: the customer sees the POS's lines.
	go func() {
		time.Sleep(50 * time.Millisecond)
		pos.answer(protocol.OrderState{
			ID: id1, TableID: "A1", Status: protocol.StatusPaid, Code: "A12", Total: 18_50,
			Lines: []protocol.OrderLine{{ItemID: "rice", Name: "饭", Price: 3_00, Qty: 2}, {ItemID: "noodles", Name: "面", Price: 12_50, Qty: 1}},
		})
	}()
	if code := e.get("/api/orders/"+id1+"?wait=5", &v); code != 200 || v.Status != "paid" || v.Total != 18_50 || v.Lines[0].Qty != 2 {
		t.Fatalf("after paying: %d %+v", code, v)
	}

	// Sending the same order again returns it rather than ordering twice.
	if code := e.place(e.order(id1, "A1", protocol.Line{ItemID: "rice", Qty: 1}), &v); code != 200 || v.Status != "paid" {
		t.Fatalf("repeat: %d %+v", code, v)
	}
	// Another table cannot reuse its id.
	var ae apiError
	if code := e.place(e.order(id1, "A2", protocol.Line{ItemID: "rice", Qty: 1}), &ae); code != http.StatusConflict {
		t.Fatalf("id on another table: %d %+v", code, ae)
	}
}

func TestUnavailable(t *testing.T) {
	e := newEnv(t, nil)
	var tv tableView
	e.get("/api/table?t="+e.signer.Token("A1"), &tv)
	if tv.Available || tv.Reason != reasonOffline {
		t.Errorf("no POS: %+v", tv)
	}
	var ae apiError
	if code := e.place(e.order(id1, "A1", protocol.Line{ItemID: "rice", Qty: 1}), &ae); code != 503 || ae.Reason != reasonOffline {
		t.Errorf("order with no POS: %d %+v", code, ae)
	}

	hello := defaultHello()
	hello.Open = false
	pos := e.connect(hello)
	e.get("/api/table?t="+e.signer.Token("A1"), &tv)
	if tv.Available || tv.Reason != protocol.ReasonClosed || tv.Menu != nil {
		t.Errorf("closed: %+v", tv)
	}
	pos.send(protocol.OpenMsg{Kind: protocol.KindOpen, Open: true})
	e.waitFor(func() bool { e.get("/api/table?t="+e.signer.Token("A1"), &tv); return tv.Available })

	e.get("/api/table?t="+e.signer.Token("Z9"), &tv)
	if tv.Available || tv.Reason != protocol.ReasonUnknownTable {
		t.Errorf("table not on the floor: %+v", tv)
	}
	if code := e.get("/api/table?t=A1", &ae); code != 404 || ae.Code != "bad-token" {
		t.Errorf("unsigned table: %d %+v", code, ae)
	}
}

func TestPOSAuth(t *testing.T) {
	e := newEnv(t, nil)
	for _, auth := range []string{"", "wrong"} {
		if _, res, err := e.dial(auth); err == nil || res == nil || res.StatusCode != 401 {
			t.Errorf("secret %q: err %v", auth, err)
		}
	}

	for _, version := range []int{protocol.MinVersion - 1, protocol.Version + 1} {
		conn, _, err := e.dial(secret)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		data, _ := json.Marshal(protocol.Hello{Kind: protocol.KindHello, Protocol: version})
		conn.Write(context.Background(), websocket.MessageText, data)
		_, _, err = conn.Read(context.Background())
		if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
			t.Errorf("protocol %d: %v", version, err)
		}
	}
}

// A POS still on the oldest protocol the relay reads is taken, so the
// relay can be deployed before the POS is updated.
func TestOldestProtocolIsTaken(t *testing.T) {
	e := newEnv(t, nil)
	conn, _, err := e.dial(secret)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	hello := defaultHello()
	hello.Kind, hello.Protocol = protocol.KindHello, protocol.MinVersion
	data, _ := json.Marshal(hello)
	conn.Write(context.Background(), websocket.MessageText, data)
	e.waitFor(func() bool { e.relay.mu.Lock(); defer e.relay.mu.Unlock(); return e.relay.pos != nil })
}

func TestResendAfterReconnect(t *testing.T) {
	e := newEnv(t, func(l *Limits) { l.AckWait = Duration(50 * time.Millisecond) })
	pos := e.connect(defaultHello())

	var v orderView
	if code := e.place(e.order(id1, "A1", protocol.Line{ItemID: "rice", Qty: 1}), &v); code != 200 || v.Status != statusSending {
		t.Fatalf("unanswered: %d %+v", code, v)
	}
	pos.readSubmit()
	pos.conn.Close(websocket.StatusNormalClosure, "")
	e.waitFor(func() bool { e.relay.mu.Lock(); defer e.relay.mu.Unlock(); return e.relay.pos == nil })

	pos = e.connect(defaultHello())
	if s := pos.readSubmit(); s.ID != id1 {
		t.Fatalf("resent %+v", s)
	}
	pos.answer(protocol.OrderState{ID: id1, TableID: "A1", Status: protocol.StatusPending, Code: "A1"})
	e.waitFor(func() bool { e.get("/api/orders/"+id1, &v); return v.Status == "pending" })
}

// A hello on an open connection is a resync: the relay takes the POS's
// state from it and sends again what the POS has not answered.
const id2 = "55555555-5555-4555-8555-555555555555"

func TestHelloOnOpenConnectionResyncs(t *testing.T) {
	e := newEnv(t, func(l *Limits) { l.AckWait = Duration(50 * time.Millisecond) })
	pos := e.connect(defaultHello())
	var v orderView
	e.place(e.order(id1, "A1", protocol.Line{ItemID: "rice", Qty: 1}), &v)
	pos.readSubmit() // and the answer is lost

	hello := defaultHello()
	hello.Kind, hello.Protocol = protocol.KindHello, protocol.Version
	hello.Open = false
	hello.Orders = []protocol.OrderState{{ID: id2, TableID: "A2", Status: protocol.StatusPending, Code: "Q7"}}
	pos.send(hello)

	if s := pos.readSubmit(); s.ID != id1 {
		t.Fatalf("resent %+v, want %s", s, id1)
	}
	e.waitFor(func() bool { e.relay.mu.Lock(); defer e.relay.mu.Unlock(); return !e.relay.open })
	if code := e.get("/api/orders/"+id2, &v); code != 200 || v.Code != "Q7" {
		t.Fatalf("order from the resync: %d %+v", code, v)
	}
}

func TestHelloRestoresOrders(t *testing.T) {
	e := newEnv(t, nil)
	hello := defaultHello()
	hello.Orders = []protocol.OrderState{{ID: id1, TableID: "A2", Status: protocol.StatusPending, Code: "B3", Total: 9_00}}
	e.connect(hello)
	var v orderView
	if code := e.get("/api/orders/"+id1, &v); code != 200 || v.Status != "pending" || v.Code != "B3" || v.Table != "A2" {
		t.Fatalf("%d %+v", code, v)
	}
}

func TestChecks(t *testing.T) {
	e := newEnv(t, func(l *Limits) { l.MaxQty = 5; l.MaxTotal = 50_00; l.TableOrders = 2 })
	e.connect(defaultHello())
	ids := []string{
		"22222222-2222-4222-8222-222222222222",
		"33333333-3333-4333-8333-333333333333",
		"44444444-4444-4444-8444-444444444444",
	}
	for name, c := range map[string]struct {
		body placeBody
		code int
		err  string
	}{
		"sold out":     {e.order(id1, "A1", protocol.Line{ItemID: "duck", Qty: 1}), 409, "sold-out"},
		"unknown dish": {e.order(id1, "A1", protocol.Line{ItemID: "pizza", Qty: 1}), 409, "unknown-item"},
		"empty":        {e.order(id1, "A1"), 400, "bad-request"},
		"zero qty":     {e.order(id1, "A1", protocol.Line{ItemID: "rice", Qty: 0}), 400, "bad-request"},
		"too many":     {e.order(id1, "A1", protocol.Line{ItemID: "rice", Qty: 3}, protocol.Line{ItemID: "rice", Qty: 3}), 400, "too-large"},
		"too much":     {e.order(id1, "A1", protocol.Line{ItemID: "noodles", Qty: 5}), 400, "too-large"},
		"bad id":       {e.order("order-1", "A1", protocol.Line{ItemID: "rice", Qty: 1}), 400, "bad-request"},
		"bad token":    {placeBody{Token: "A1.forged", ID: id1, Lines: []protocol.Line{{ItemID: "rice", Qty: 1}}}, 404, "bad-token"},
	} {
		var ae apiError
		if code := e.place(c.body, &ae); code != c.code || ae.Code != c.err {
			t.Errorf("%s: %d %+v, want %d %s", name, code, ae, c.code, c.err)
		}
	}

	// Two orders per table per window, then it is refused; the rejected
	// orders above did not count.
	for i, id := range ids {
		var ae apiError
		code := e.place(e.order(id, "A1", protocol.Line{ItemID: "rice", Qty: 1}), &ae)
		if want := map[bool]int{true: 200, false: 429}[i < 2]; code != want {
			t.Errorf("order %d: %d %+v, want %d", i+1, code, ae, want)
		}
	}
}

func TestSweep(t *testing.T) {
	e := newEnv(t, func(l *Limits) { l.AckWait = Duration(0) })
	e.connect(defaultHello())
	var v orderView
	e.place(e.order(id1, "A1", protocol.Line{ItemID: "rice", Qty: 1}), &v)

	now := time.Now()
	e.relay.now = func() time.Time { return now.Add(3 * time.Minute) }
	e.relay.Sweep()
	e.get("/api/orders/"+id1, &v)
	if v.Status != "rejected" || v.Reason != reasonUnreachable {
		t.Fatalf("unanswered for 3 minutes: %+v", v)
	}
	e.relay.now = func() time.Time { return now.Add(7 * time.Hour) }
	e.relay.Sweep()
	if code := e.get("/api/orders/"+id1, &v); code != 404 {
		t.Fatalf("finished 7 hours ago: %d %+v", code, v)
	}
}

const pageOrigin = "https://page.example"

func TestCORS(t *testing.T) {
	e := newEnv(t, nil)
	do := func(method, path, origin string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(method, e.public.URL+path, nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res
	}
	// The browser's preflight for POST /api/orders.
	res := do(http.MethodOptions, Base+"/api/orders", pageOrigin)
	if res.StatusCode != http.StatusNoContent || res.Header.Get("Access-Control-Allow-Origin") != pageOrigin ||
		res.Header.Get("Access-Control-Allow-Headers") != "Content-Type" {
		t.Errorf("preflight: %d %v", res.StatusCode, res.Header)
	}
	// Answers, errors included, carry the header for the page's origin only.
	tablePath := Base + "/api/table?t=" + e.signer.Token("A1")
	if res := do(http.MethodGet, tablePath, pageOrigin); res.Header.Get("Access-Control-Allow-Origin") != pageOrigin ||
		res.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("table from the page: %d %v", res.StatusCode, res.Header)
	}
	if res := do(http.MethodGet, Base+"/api/table?t=bad", pageOrigin); res.StatusCode != 404 || res.Header.Get("Access-Control-Allow-Origin") != pageOrigin {
		t.Errorf("error from the page: %d %v", res.StatusCode, res.Header)
	}
	if res := do(http.MethodGet, tablePath, "https://evil.example"); res.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("table from another origin: %v", res.Header)
	}
	// The relay serves no page, and the POS's socket is not on the public listener.
	for _, path := range []string{"/", Base + "/", protocol.Path} {
		if res := do(http.MethodGet, path, ""); res.StatusCode != 404 {
			t.Errorf("public %s: %d", path, res.StatusCode)
		}
	}
}

func TestPriceWithOptions(t *testing.T) {
	m := protocol.Menu{
		Categories: []protocol.Category{{Name: "麵", Items: []protocol.Item{
			{ID: "soup", Name: "湯麵", Price: 15_80, Options: []string{"noodle", "extras"}},
		}}},
		Options: []protocol.OptionGroup{
			{ID: "noodle", Name: "粉麵", Required: true, Choices: []protocol.Choice{{Name: "米線"}, {Name: "麵"}}},
			{ID: "extras", Name: "加料", Multiple: true, Choices: []protocol.Choice{{Name: "加蛋", Price: 2_00}}},
		},
	}
	r := &Relay{opts: Options{Limits: DefaultLimits()}, menu: m}
	vermicelli := protocol.Picked{Group: "noodle", Name: "米線"}
	egg := protocol.Picked{Group: "extras", Name: "加蛋"}
	lines, total, status, _ := r.price(m, []protocol.Line{
		{ItemID: "soup", Options: []protocol.Picked{vermicelli}, Qty: 1},
		{ItemID: "soup", Options: []protocol.Picked{egg, vermicelli}, Qty: 2},
		{ItemID: "soup", Options: []protocol.Picked{vermicelli}, Qty: 1},
	})
	if status != 0 || total != 2*15_80+2*17_80 || len(lines) != 2 {
		t.Fatalf("price = %+v, %d, %d", lines, total, status)
	}
	if lines[0].Qty != 2 || lines[0].Price != 15_80 || lines[1].Qty != 2 || lines[1].Price != 17_80 || len(lines[1].Options) != 2 {
		t.Fatalf("lines = %+v", lines)
	}
	for name, picked := range map[string][]protocol.Picked{
		"none":           nil,
		"two noodles":    {vermicelli, {Group: "noodle", Name: "麵"}},
		"unknown choice": {{Group: "noodle", Name: "河粉"}},
	} {
		_, _, status, ae := r.price(m, []protocol.Line{{ItemID: "soup", Options: picked, Qty: 1}})
		if status != 409 || ae.Code != "bad-options" {
			t.Errorf("%s: %d %+v, want 409 bad-options", name, status, ae)
		}
	}
}

// A set meal is priced at the set's price plus its dishes' extras; repeats
// with the same dishes add up, other dishes make another line.
func TestPriceSetMeal(t *testing.T) {
	m := protocol.Menu{
		Categories: []protocol.Category{{Name: "麵", Items: []protocol.Item{
			{ID: "soup", Name: "湯麵", Price: 15_80, Options: []string{"noodle"}},
			{ID: "rice", Name: "飯", Price: 14_80},
			{ID: "tea", Name: "奶茶", Price: 5_00, SoldOut: true},
		}}},
		Options: []protocol.OptionGroup{
			{ID: "noodle", Name: "粉麵", Required: true, Choices: []protocol.Choice{{Name: "米線"}, {Name: "麵", Price: 1_00}}},
		},
		Sets: []protocol.SetMeal{{ID: "s-1", Name: "午市套餐", Price: 18_00, Slots: []protocol.SetSlot{
			{ID: "main", Min: 1, Max: 2, Items: []string{"soup", "rice"}},
			{ID: "drink", Min: 0, Max: 1, Items: []string{"tea"}},
		}}},
	}
	r := &Relay{opts: Options{Limits: DefaultLimits()}, menu: m}
	soup := func(noodle string) protocol.Picked {
		return protocol.Picked{Group: "main", Item: "soup", Options: []protocol.Picked{{Group: "noodle", Name: noodle}}}
	}
	rice := protocol.Picked{Group: "main", Item: "rice"}
	lines, total, status, _ := r.price(m, []protocol.Line{
		{ItemID: "s-1", Options: []protocol.Picked{soup("麵")}, Qty: 1},
		{ItemID: "s-1", Options: []protocol.Picked{soup("米線"), rice}, Qty: 1},
		{ItemID: "s-1", Options: []protocol.Picked{soup("麵")}, Qty: 1},
	})
	if status != 0 || total != 2*19_00+18_00 || len(lines) != 2 || lines[0].Qty != 2 || lines[0].Price != 19_00 {
		t.Fatalf("price = %+v, %d, %d", lines, total, status)
	}
	if got := picks(lines[0].Options); got[0].Item != "soup" || got[0].Options[0].Name != "麵" {
		t.Fatalf("picks = %+v", got)
	}
	for name, picked := range map[string][]protocol.Picked{
		"nothing":      nil,
		"three mains":  {rice, rice, rice},
		"not allowed":  {{Group: "main", Item: "tea"}},
		"sold out":     {rice, {Group: "drink", Item: "tea"}},
		"noodle unset": {{Group: "main", Item: "soup"}},
	} {
		_, _, status, ae := r.price(m, []protocol.Line{{ItemID: "s-1", Options: picked, Qty: 1}})
		if status != 409 || ae.Code != "bad-options" {
			t.Errorf("%s: %d %+v, want 409 bad-options", name, status, ae)
		}
	}
}
