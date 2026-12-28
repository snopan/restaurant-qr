// Package protocol is the contract between the POS and the QR relay: the
// messages sent over the WebSocket the POS opens to the relay. Both sides
// import this package, so the types cannot drift apart.
//
// The POS always dials out; the relay never connects to the POS. Every
// message is a JSON object whose "kind" names its type.
//
//	POS → relay: hello (first, once), menu, open, takeaway, order, image
//	relay → POS: submit, image-want
//
// Dish photos: the menu names each dish's photo. The relay asks for the
// photos it does not have (image-want) and the POS sends each one (image),
// after every hello and menu. The relay keeps them in memory and serves
// them to customers under the public API.
//
// A QR order's life:
//
//	relay sends submit ──▶ POS answers order{status: pending, code} or order{status: rejected}
//	cashier takes payment ──▶ POS sends order{status: paid}
//	cashier dismisses it, or it times out ──▶ order{status: dismissed | expired}
//
// A takeaway order's life (ordered on the restaurant's website, paid online,
// collected at the counter):
//
//	customer pays ──▶ Stripe holds the amount on the card ──▶ relay sends submit{takeaway}
//	POS answers order{status: paid, code} ──▶ relay charges the card (capture)
//	   or order{status: rejected}        ──▶ relay releases the hold
//	cashier marks it ready, then collected ──▶ order{status: ready}, order{status: collected}
//	cashier cancels it after it was paid ──▶ order{status: dismissed} ──▶ relay refunds it
//
// Submit is idempotent: the relay resends unanswered submits after a
// reconnect, and the POS answers a submit it already has with that order's
// current state.
package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Version is bumped on any change one side cannot read. The relay takes a
// POS speaking MinVersion up to Version and closes the connection on any
// other.
//
// The relay deploys on every push, while the POS is installed by hand on
// the restaurant's PC, so they are updated minutes or days apart. To change
// the protocol without an outage: make the relay read both the old and the
// new form, bump Version and keep MinVersion at the old one; deploy the
// relay; then install the POS. Once the POS is updated, MinVersion can go up
// and the old form's code can go.
const (
	Version    = 4
	MinVersion = 4
)

// Speaks reports whether a relay of this Version can talk to a POS that
// says it speaks pos.
func Speaks(pos int) bool { return pos >= MinVersion && pos <= Version }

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
	KindImage  = "image"
	// KindTakeaway updates the takeaway menu and whether takeaway is open.
	KindTakeaway = "takeaway"
	// KindImageWant is "image-want".
	KindImageWant = "image-want"
)

// MaxImageBytes is the largest dish photo the POS keeps or sends. It keeps
// an image message, base64 in JSON, well inside the relay's read limit.
const MaxImageBytes = 2 << 20

// Menu is what QR customers can order from. Prices are in cents, GST
// included. Version is the POS's menu version; a submit names the version
// it was priced from.
type Menu struct {
	Version    string     `json:"version"`
	Categories []Category `json:"categories"`
	// Options are the option groups items may offer (see Item.Options).
	Options []OptionGroup `json:"options,omitempty"`
	// Sets are the set meals, ordered like dishes by their id (see SetMeal).
	// A POS from before set meals sends none.
	Sets []SetMeal `json:"sets,omitempty"`
}

// SetMeal is a combination sold at one price: the customer picks dishes for
// each slot. Its line's options are the dishes picked (see Picked.Item).
type SetMeal struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	NameEn  string    `json:"nameEn,omitempty"`
	Price   int       `json:"price"`
	SoldOut bool      `json:"soldOut,omitempty"`
	Slots   []SetSlot `json:"slots"`
}

// SetSlot is one pick in a set meal: between Min and Max of Items, the ids
// of the dishes it allows, in menu order. The same dish may be picked more
// than once. Min 0 makes it optional.
type SetSlot struct {
	ID     string   `json:"id"`
	Name   string   `json:"name,omitempty"`
	NameEn string   `json:"nameEn,omitempty"`
	Min    int      `json:"min"`
	Max    int      `json:"max"`
	Items  []string `json:"items"`
}

// OptionGroup is a choice that comes with some dishes, e.g. 粉麵 (pick one of
// 米線 or 麵) or 加料 (add any of egg, sausage). Required asks for at least
// one choice; Multiple allows more than one.
type OptionGroup struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	NameEn   string   `json:"nameEn,omitempty"`
	Required bool     `json:"required,omitempty"`
	Multiple bool     `json:"multiple,omitempty"`
	Choices  []Choice `json:"choices"`
}

// Choice is one answer to an option group. Price, in cents, is added to the
// dish's.
type Choice struct {
	Name   string `json:"name"`
	NameEn string `json:"nameEn,omitempty"`
	Price  int    `json:"price,omitempty"`
}

// Picked names a choice made for a dish by its group's id and its name.
// For a set meal it is a dish picked instead: Group is the slot's id, Item
// the dish's id and Options the dish's own choices.
type Picked struct {
	Group   string   `json:"group"`
	Name    string   `json:"name"`
	Item    string   `json:"item,omitempty"`
	Options []Picked `json:"options,omitempty"`
}

// Chosen is a choice made for a dish, with the names and price it was
// ordered at. For a set meal it is a dish picked, named as the dish, with
// its own choices in Options and their prices added up in Price.
type Chosen struct {
	Group   string   `json:"group"`
	Name    string   `json:"name"`
	NameEn  string   `json:"nameEn,omitempty"`
	Price   int      `json:"price"`
	Item    string   `json:"item,omitempty"`
	Options []Chosen `json:"options,omitempty"`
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
	// Image is the file name of the dish's photo (see ImageName), or
	// empty. The relay serves it to customers at /order/images/<name>.
	Image string `json:"image,omitempty"`
	// Options are the ids of the menu's option groups the dish offers, in
	// the order they are asked.
	Options []string `json:"options,omitempty"`
}

// Group returns the option group with the given id.
func (m Menu) Group(id string) (OptionGroup, bool) {
	for _, g := range m.Options {
		if g.ID == id {
			return g, true
		}
	}
	return OptionGroup{}, false
}

// Resolve checks the choices picked for item against its option groups and
// returns them with their names and prices, in the order the item asks its
// groups and each group lists its choices. It mirrors menu.Menu.Resolve in
// the POS.
func (m Menu) Resolve(item Item, picked []Picked) ([]Chosen, error) {
	for _, p := range picked {
		if !slices.Contains(item.Options, p.Group) {
			return nil, fmt.Errorf("%s has no option %s", item.ID, p.Group)
		}
	}
	var out []Chosen
	for _, id := range item.Options {
		g, ok := m.Group(id)
		if !ok {
			return nil, fmt.Errorf("option %s is not on the menu", id)
		}
		var names []string
		for _, p := range picked {
			if p.Group == id {
				names = append(names, p.Name)
			}
		}
		switch {
		case g.Required && len(names) == 0:
			return nil, fmt.Errorf("%s: choose %s", item.ID, id)
		case !g.Multiple && len(names) > 1:
			return nil, fmt.Errorf("%s: choose one %s only", item.ID, id)
		}
		for i, name := range names {
			if slices.Contains(names[:i], name) {
				return nil, fmt.Errorf("%s: %s is chosen twice", item.ID, name)
			}
			if !slices.ContainsFunc(g.Choices, func(c Choice) bool { return c.Name == name }) {
				return nil, fmt.Errorf("%s: %s has no %s", item.ID, id, name)
			}
		}
		for _, c := range g.Choices {
			if slices.Contains(names, c.Name) {
				out = append(out, Chosen{Group: g.ID, Name: c.Name, NameEn: c.NameEn, Price: c.Price})
			}
		}
	}
	return out, nil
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

// Set returns the set meal with the given id.
func (m Menu) Set(id string) (SetMeal, bool) {
	for _, s := range m.Sets {
		if s.ID == id {
			return s, true
		}
	}
	return SetMeal{}, false
}

// Orderable returns the dish or set meal with the given id, a set meal as an
// Item with its names and price.
func (m Menu) Orderable(id string) (Item, bool) {
	if it, ok := m.Find(id); ok {
		return it, true
	}
	if s, ok := m.Set(id); ok {
		return Item{ID: s.ID, Name: s.Name, NameEn: s.NameEn, Price: s.Price, SoldOut: s.SoldOut}, true
	}
	return Item{}, false
}

// ResolveOrderable checks what was picked for an item from Orderable: the
// dishes for a set meal's slots (see ResolveSet), or a dish's choices.
func (m Menu) ResolveOrderable(item Item, picked []Picked) ([]Chosen, error) {
	if s, ok := m.Set(item.ID); ok {
		return m.ResolveSet(s, picked)
	}
	return m.Resolve(item, picked)
}

// ResolveSet checks the dishes picked for a set meal: each names a slot and
// a dish it allows, not sold out, with the dish's own choices, and each slot
// gets between its Min and Max. They come back in slot order, each with the
// price of its choices. It mirrors menu.Menu.ResolveSet in the POS.
func (m Menu) ResolveSet(s SetMeal, picked []Picked) ([]Chosen, error) {
	for _, p := range picked {
		if !slices.ContainsFunc(s.Slots, func(sl SetSlot) bool { return sl.ID == p.Group }) {
			return nil, fmt.Errorf("%s has no slot %s", s.ID, p.Group)
		}
	}
	var out []Chosen
	for _, slot := range s.Slots {
		count := 0
		for _, p := range picked {
			if p.Group != slot.ID {
				continue
			}
			count++
			dish, ok := m.Find(p.Item)
			switch {
			case !ok || !slices.Contains(slot.Items, p.Item):
				return nil, fmt.Errorf("%s: %s cannot be picked for %s", s.ID, p.Item, slot.ID)
			case dish.SoldOut:
				return nil, fmt.Errorf("%s: %s is sold out", s.ID, p.Item)
			}
			choices, err := m.Resolve(dish, p.Options)
			if err != nil {
				return nil, err
			}
			price := 0
			for _, c := range choices {
				price += c.Price
			}
			out = append(out, Chosen{Group: slot.ID, Item: dish.ID, Name: dish.Name, NameEn: dish.NameEn, Price: price, Options: choices})
		}
		if count < slot.Min || count > slot.Max {
			return nil, fmt.Errorf("%s: pick %d to %d for %s", s.ID, slot.Min, slot.Max, slot.ID)
		}
	}
	return out, nil
}

// Line is one dish, the choices made for it, and how many of it.
type Line struct {
	ItemID  string   `json:"itemId"`
	Options []Picked `json:"options,omitempty"`
	Qty     int      `json:"qty"`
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

	// Takeaway orders are paid when the POS takes them, so they start at
	// StatusPaid (sent to the kitchen) and then:
	//
	// StatusReady: cooked and waiting at the counter.
	StatusReady Status = "ready"
	// StatusCollected: the customer took it.
	StatusCollected Status = "collected"
	// StatusDismissed on a takeaway order means the cashier cancelled it
	// after it was paid, and it is refunded.
)

// Final reports whether a table's QR order can no longer change. For any
// order, use OrderState.Final.
func (s Status) Final() bool { return s != StatusPending }

// Final reports whether the order can no longer change. A takeaway order
// stays open until it is collected, cancelled or rejected.
func (o OrderState) Final() bool {
	if !o.Takeaway {
		return o.Status.Final()
	}
	switch o.Status {
	case StatusCollected, StatusDismissed, StatusRejected, StatusExpired:
		return true
	}
	return false
}

// Reasons the POS gives with StatusRejected.
const (
	ReasonClosed       = "closed"        // QR ordering is turned off
	ReasonUnknownTable = "unknown-table" // the table is not on the floor
	ReasonSoldOut      = "sold-out"      // a dish ran out
	ReasonUnknownItem  = "unknown-item"  // a dish is not on the menu
	ReasonStaleMenu    = "stale-menu"    // priced from an old menu
	ReasonInvalid      = "invalid"       // anything else wrong with it
	// ReasonAmount: a takeaway payment is not for the order's total.
	ReasonAmount = "amount"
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
	// Takeaway is set on takeaway orders, which have no table, and
	// PaymentIntent is their Stripe payment, so a relay that restarted can
	// still charge, release or refund it.
	Takeaway      bool   `json:"takeaway,omitempty"`
	PaymentIntent string `json:"paymentIntent,omitempty"`
}

// OrderLine is a dish on an order, with the name, options and price it was
// ordered at; Price includes the options'. The same dish with other options
// is another line.
type OrderLine struct {
	ItemID  string   `json:"itemId"`
	Name    string   `json:"name"`
	NameEn  string   `json:"nameEn,omitempty"`
	Options []Chosen `json:"options,omitempty"`
	Price   int      `json:"price"`
	Qty     int      `json:"qty"`
}

// Hello is the POS's first message after connecting: everything the relay
// needs, so it holds no state of its own across reconnects. The POS sends it
// again every few minutes on an open connection, and the relay takes it the
// same way, so an update lost on the way is put right.
type Hello struct {
	Kind     string `json:"kind"` // KindHello
	Protocol int    `json:"protocol"`
	Menu     Menu   `json:"menu"`
	// Tables are the table ids QR codes may name.
	Tables []string `json:"tables"`
	// Open is false while QR ordering is turned off at the POS.
	Open bool `json:"open"`
	// Orders are the QR and takeaway orders still open, and those that
	// finished in the last few hours, so a restarted or reconnected relay
	// has their current state even if an update was lost while
	// disconnected.
	Orders []OrderState `json:"orders"`
	// Takeaway is what the takeaway page can order from.
	Takeaway Takeaway `json:"takeaway"`
}

// Takeaway is whether takeaway orders are taken, and the menu at takeaway
// prices. Its Version differs from the table menu's: it also changes when
// the takeaway pricing rules do.
type Takeaway struct {
	Open bool `json:"open"`
	Menu Menu `json:"menu"`
}

// TakeawayMsg replaces the takeaway menu and whether it is open.
type TakeawayMsg struct {
	Kind     string   `json:"kind"` // KindTakeaway
	Takeaway Takeaway `json:"takeaway"`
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

// ImageWantMsg asks the POS for the photos the menu names that the relay
// does not have.
type ImageWantMsg struct {
	Kind  string   `json:"kind"` // KindImageWant
	Names []string `json:"names"`
}

// ImageMsg is one dish photo. Data is base64 in the JSON.
type ImageMsg struct {
	Kind string `json:"kind"` // KindImage
	Name string `json:"name"`
	Data []byte `json:"data"`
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
	// Takeaway is set, and TableID empty, for a takeaway order. Its
	// MenuVersion is the takeaway menu's.
	Takeaway *TakeawayOrder `json:"takeaway,omitempty"`
}

// TakeawayOrder is who a takeaway order is for and how it was paid.
// Amount, in cents, is what Stripe is holding on the card: the POS refuses
// the order if it does not price it the same.
type TakeawayOrder struct {
	Name          string `json:"name"`
	Phone         string `json:"phone"`
	PaymentIntent string `json:"paymentIntent"`
	Amount        int    `json:"amount"`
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
