// Package protocol is the contract between the POS and the QR relay: the
// messages sent over the WebSocket the POS opens to the relay. Both sides
// import this package, so the types cannot drift apart.
//
// The POS always dials out; the relay never connects to the POS. Every
// message is a JSON object whose "kind" names its type.
//
//	POS → relay: hello (first, once), menu, open, order
//	relay → POS: submit
//
// A QR order's life:
//
//	relay sends submit ──▶ POS answers order{status: pending, code} or order{status: rejected}
//	cashier takes payment ──▶ POS sends order{status: paid}
//	cashier dismisses it, or it times out ──▶ order{status: dismissed | expired}
//
// Submit is idempotent: the relay resends unanswered submits after a
// reconnect, and the POS answers a submit it already has with that order's
// current state.
package protocol

import (
	"encoding/json"
	"errors"
	"time"
)

// Version is bumped on any change one side cannot read. The relay closes the
// connection when the hello names another version.
const Version = 1

// Path is where the relay accepts the POS's WebSocket.
const Path = "/pos"

// The POS authenticates with "Authorization: Bearer <secret>" when dialling.
const (
	AuthHeader = "Authorization"
	AuthScheme = "Bearer "
)

// Message kinds.
const (
	KindHello  = "hello"
	KindMenu   = "menu"
	KindOpen   = "open"
	KindOrder  = "order"
	KindSubmit = "submit"
)

// Menu is what QR customers can order from. Prices are in cents, GST
// included. Version is the POS's menu version; a submit names the version
// it was priced from.
type Menu struct {
	Version    string     `json:"version"`
	Categories []Category `json:"categories"`
}

type Category struct {
	Name   string `json:"name"`
	NameEn string `json:"nameEn,omitempty"`
	Items  []Item `json:"items"`
}

type Item struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	NameEn  string `json:"nameEn,omitempty"`
	Price   int    `json:"price"`
	SoldOut bool   `json:"soldOut,omitempty"`
	// Image is the URL of a photo of the dish, shown on the customer's
	// page when set. The page only loads images from the relay itself
	// (its Content-Security-Policy), so use a path such as
	// "/images/har-gow.jpg" served from web/.
	Image string `json:"image,omitempty"`
}

// Find returns the item with the given id.
func (m Menu) Find(id string) (Item, bool) {
	for _, c := range m.Categories {
		for _, it := range c.Items {
			if it.ID == id {
				return it, true
			}
		}
	}
	return Item{}, false
}

// Line is one dish and how many of it.
type Line struct {
	ItemID string `json:"itemId"`
	Qty    int    `json:"qty"`
}

// Status is where a QR order is, as the POS reports it.
type Status string

const (
	// StatusPending: on the table in the POS, waiting to be paid at the
	// counter. Nothing has gone to the kitchen.
	StatusPending Status = "pending"
	// StatusPaid: paid at the counter and sent to the kitchen.
	StatusPaid Status = "paid"
	// StatusDismissed: the cashier threw it away.
	StatusDismissed Status = "dismissed"
	// StatusExpired: nobody paid for it in time.
	StatusExpired Status = "expired"
	// StatusRejected: the POS refused it; Reason says why.
	StatusRejected Status = "rejected"
)

// Final reports whether the order can no longer change.
func (s Status) Final() bool { return s != StatusPending }

// Reasons the POS gives with StatusRejected.
const (
	ReasonClosed       = "closed"        // QR ordering is turned off
	ReasonUnknownTable = "unknown-table" // the table is not on the floor
	ReasonSoldOut      = "sold-out"      // a dish ran out
	ReasonUnknownItem  = "unknown-item"  // a dish is not on the menu
	ReasonStaleMenu    = "stale-menu"    // priced from an old menu
	ReasonInvalid      = "invalid"       // anything else wrong with it
)

// OrderState is the POS's view of one QR order.
type OrderState struct {
	ID      string `json:"id"`
	TableID string `json:"tableId"`
	Status  Status `json:"status"`
	// Code is the short number the customer shows at the counter, e.g.
	// "A12". Set from pending on.
	Code string `json:"code,omitempty"`
	// Total is what the POS will charge, in cents, and Lines the dishes it
	// is for, which the cashier may have changed at the customer's request.
	// Set from pending on.
	Total  int         `json:"total,omitempty"`
	Lines  []OrderLine `json:"lines,omitempty"`
	Reason string      `json:"reason,omitempty"`
}

// OrderLine is a dish on an order, with the name and price it was ordered
// at.
type OrderLine struct {
	ItemID string `json:"itemId"`
	Name   string `json:"name"`
	NameEn string `json:"nameEn,omitempty"`
	Price  int    `json:"price"`
	Qty    int    `json:"qty"`
}

// Hello is the POS's first message after connecting: everything the relay
// needs, so it holds no state of its own across reconnects.
type Hello struct {
	Kind     string `json:"kind"` // KindHello
	Protocol int    `json:"protocol"`
	Menu     Menu   `json:"menu"`
	// Tables are the table ids QR codes may name.
	Tables []string `json:"tables"`
	// Open is false while QR ordering is turned off at the POS.
	Open bool `json:"open"`
	// Orders are the QR orders still pending, and those that finished in
	// the last few hours, so a restarted or reconnected relay has their
	// current state even if an update was lost while disconnected.
	Orders []OrderState `json:"orders"`
}

// MenuMsg replaces the menu, e.g. after a dish is marked sold out.
type MenuMsg struct {
	Kind string `json:"kind"` // KindMenu
	Menu Menu   `json:"menu"`
}

// OpenMsg turns QR ordering on or off.
type OpenMsg struct {
	Kind string `json:"kind"` // KindOpen
	Open bool   `json:"open"`
}

// OrderMsg answers a submit, and reports every later change to the order.
type OrderMsg struct {
	Kind  string     `json:"kind"` // KindOrder
	Order OrderState `json:"order"`
}

// Submit is a customer's order, checked by the relay against the menu it
// has. The POS checks it again before accepting it.
type Submit struct {
	Kind string `json:"kind"` // KindSubmit
	// ID is a UUID chosen by the customer's page; the same order sent
	// twice has the same id.
	ID          string    `json:"id"`
	TableID     string    `json:"tableId"`
	MenuVersion string    `json:"menuVersion"`
	Lines       []Line    `json:"lines"`
	At          time.Time `json:"at"`
}

// KindOf reads a message's kind without decoding the rest.
func KindOf(data []byte) (string, error) {
	var env struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return "", err
	}
	if env.Kind == "" {
		return "", errors.New("protocol: message has no kind")
	}
	return env.Kind, nil
}
