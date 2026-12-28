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
// the lock. Sweep keeps retrying every half minute, and the alert repeats at
// most every ntfy.RepeatAfter until it is done, which includes staff doing
// it themselves in Stripe's dashboard. Tapping it opens the payment there.
//
// Neither needs anyone at once. A hold cannot be declined when it is
// captured, only lapse after about 7 days, so a charge waits at Default and
// says to act only if it is still failing the next day. A refund is the
// customer's money, so it is High, but it too sorts itself out once Stripe
// answers.
func (r *Relay) alertUnsettled(o *order, want string, err error) {
	t := o.takeaway
	msg := ntfy.Message{
		Key:   unsettledKey(o.submit.ID),
		Title: "外卖暂未扣款 Takeaway card not charged yet",
		Body: fmt.Sprintf("%s\nThe customer's payment is held on their card, but Stripe has not charged it yet (%s). "+
			"The relay keeps retrying, so no action is needed now.\n"+
			"If this alert is still repeating tomorrow, tap to open the payment in Stripe and press Capture.",
			describe(o), stripe.Reason(err)),
		Priority: ntfy.Default,
		Tags:     []string{"hourglass", "moneybag"},
		Click:    r.opts.Stripe.DashboardURL(t.intent),
	}
	if want == settledReleased {
		msg.Title = "外卖暂未退款 Takeaway refund not done yet"
		msg.Body = fmt.Sprintf("%s\nThis order was cancelled but Stripe has not given the customer's money back yet (%s). "+
			"The relay keeps retrying, so this usually sorts itself out.\n"+
			"If this alert is still repeating in a few hours, tap to open the payment in Stripe: "+
			"if it says Uncaptured press Cancel, if Succeeded press Refund.",
			describe(o), stripe.Reason(err))
		msg.Priority = ntfy.High
		msg.Tags = []string{"hourglass", "moneybag"}
	}
	r.opts.Alerts.Notify(msg)
}

// alertMissing says, once, that Stripe has no such payment, so the relay
// has given up on it; the caller holds the lock.
func (r *Relay) alertMissing(o *order, intent string) {
	r.opts.Alerts.Notify(ntfy.Message{
		Key:   "missing-" + intent,
		Title: "外卖付款在Stripe找不到 Takeaway payment not in Stripe",
		Body: fmt.Sprintf("%s\nStripe has no payment %s in this account, so the relay cannot charge or refund it and has stopped trying.\n"+
			"To fix: if this was a test order, nothing to do. If a real customer paid, find their payment in the Stripe dashboard "+
			"(search the amount) and capture it if they got the food, or cancel or refund it if not.",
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
		Key:   "unreachable-" + o.submit.ID,
		Title: "外卖单没送到收银 Takeaway order did not reach the POS",
		Body: fmt.Sprintf("%s, %s paid but the POS did not answer, so the payment was released and the order not made.\n"+
			"To fix: call them to say it did not go through, and take the order by phone if they still want it. "+
			"Check the POS is on and online, or more QR orders will fail the same way.", t.name, t.phone),
		Priority: ntfy.High,
		Tags:     []string{"warning"},
	})
}
