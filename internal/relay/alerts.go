package relay

import (
	"fmt"

	"github.com/snopan/qr/ntfy"
)

// Alerts go to staff's phones (see package ntfy) for what someone must act
// on: money that is not where it should be, and takeaway customers who paid
// but whose order never reached the POS. A POS that is simply off is left
// to the uptime monitor, as it is every night.

func unsettledKey(id string) string { return "unsettled-" + id }

// alertUnsettled says a charge or refund keeps failing; the caller holds
// the lock. Sweep keeps retrying, and the alert repeats at most every
// ntfy.RepeatAfter until it is done.
func (r *Relay) alertUnsettled(o *order, want string, err error) {
	t := o.takeaway
	what := "charged"
	if want == settledReleased {
		what = "released or refunded"
	}
	r.opts.Alerts.Notify(ntfy.Message{
		Key:      unsettledKey(o.submit.ID),
		Title:    "外卖付款未完成 Takeaway payment not settled",
		Body:     fmt.Sprintf("%s (%s): payment %s is still not %s: %v. The relay keeps retrying; check it in the Stripe dashboard.", o.state.Code, t.name, t.intent, what, err),
		Priority: ntfy.Urgent,
		Tags:     []string{"rotating_light", "moneybag"},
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
