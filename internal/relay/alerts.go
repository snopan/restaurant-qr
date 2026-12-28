package relay

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/snopan/qr/internal/stripe"
	"github.com/snopan/qr/ntfy"
)

// Alerts go to staff's phones (see package ntfy) for what someone must act
// on: money that is not where it should be, and takeaway customers who paid
// but whose order never reached the POS. A POS that is simply off is left
// to the uptime monitor, as it is every night.

func unsettledKey(id string) string { return "unsettled-" + id }

// describe names a takeaway order for staff as far as the relay knows it:
// its code, the customer, the amount and where the order is up to. A relay
// that restarted learns the order from the POS, without name or phone.
func describe(o *order) string {
	t := o.takeaway
	parts := []string{"Order " + cmp.Or(o.state.Code, o.submit.ID)}
	for _, s := range []string{t.name, t.phone} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	if total := cmp.Or(o.state.Total, o.total); total > 0 {
		parts = append(parts, money(total))
	}
	if o.state.Status != "" {
		parts = append(parts, string(o.state.Status))
	}
	return strings.Join(parts, " · ")
}

// alertUnsettled says a charge or refund keeps failing; the caller holds
// the lock. Sweep keeps retrying, and the alert repeats at most every
// ntfy.RepeatAfter until it is done. Tapping it opens the payment in
// Stripe's dashboard.
func (r *Relay) alertUnsettled(o *order, want string, err error) {
	t := o.takeaway
	what := "charge the card"
	if want == settledReleased {
		what = "release or refund the payment"
	}
	r.opts.Alerts.Notify(ntfy.Message{
		Key:   unsettledKey(o.submit.ID),
		Title: "外卖付款未完成 Takeaway payment not settled",
		Body: fmt.Sprintf("%s\nCould not %s: %s\nThe relay keeps retrying. Tap to open payment %s in Stripe.",
			describe(o), what, stripe.Reason(err), t.intent),
		Priority: ntfy.Urgent,
		Tags:     []string{"rotating_light", "moneybag"},
		Click:    r.opts.Stripe.DashboardURL(t.intent),
	})
}

// alertMissing says, once, that Stripe has no such payment, so the relay
// has given up on it; the caller holds the lock.
func (r *Relay) alertMissing(o *order, intent string) {
	r.opts.Alerts.Notify(ntfy.Message{
		Key:   "missing-" + intent,
		Title: "外卖付款在Stripe找不到 Takeaway payment not in Stripe",
		Body: fmt.Sprintf("%s\nStripe has no payment %s in this account, so it cannot be charged or refunded and the relay has stopped trying. "+
			"Usually this is a test order, or one paid while the relay had other Stripe keys. If a real customer paid, look for their payment in the Stripe dashboard.",
			describe(o), intent),
		Priority: ntfy.Default,
		Tags:     []string{"warning", "moneybag"},
	})
}

// alertUnreachable says a paid takeaway order was given up on because the
// POS never answered; the caller holds the lock. The hold is released and
// the page tells the customer, but they may still turn up for it.
func (r *Relay) alertUnreachable(o *order) {
	t := o.takeaway
	r.opts.Alerts.Notify(ntfy.Message{
		Key:      "unreachable-" + o.submit.ID,
		Title:    "外卖单没送到收银 Takeaway order did not reach the POS",
		Body:     fmt.Sprintf("%s, %s paid but the POS did not answer, so the payment was released and the order not made. They may call or come in.", t.name, t.phone),
		Priority: ntfy.High,
		Tags:     []string{"warning"},
	})
}
