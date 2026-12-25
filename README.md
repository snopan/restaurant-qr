# QR ordering relay

Customers scan a table's QR code, order on their phone, and pay at the
counter. The relay passes orders between their phones and the POS
(`../pos`) without the POS ever being reachable from the internet:

```
phone ──HTTPS──▶ GitHub Pages (the page, qr-frontend)
phone ──HTTPS──▶ proxy ──▶ relay (public listener: the API)
                           relay (tailnet listener) ◀──WebSocket── POS (dials out)
```

- The **POS dials out** to the relay over Tailscale and sends its menu,
  tables and pending QR orders. The relay keeps nothing on disk.
- An order is only placed once the **POS answers** it. It then sits on the
  table as *pending* until it is paid at the counter. Nothing goes to the
  kitchen before that.
- While the POS is not connected, or QR ordering is turned off, the page
  says ordering is unavailable.

The message types are in [`protocol`](protocol/protocol.go), which the POS
imports (its `go.mod` points at this folder with `replace ../qr`). Bump
`protocol.Version` on any change the other side cannot read, and keep
`protocol.MinVersion` at the version the POS still speaks until it is
updated: the relay deploys on every push but the POS is installed by hand,
so the relay must read both for a while (see the comment on `Version`).

The customer pages are not in this repo: they are in `qr-frontend`, plain
HTML, CSS and JavaScript served by GitHub Pages at
`https://firsttaste.com.au/order/` (tables) and `/takeaway/` (takeaway, see
[Takeaway](#takeaway)).
It calls this relay's API at `https://api.firsttaste.com.au/order/api/…`
cross-origin, so `public.allowOrigins` in `relay.json` must list the page's
origin, or browsers refuse the answers.

## Customer API

| | |
|---|---|
| `GET /order/api/table?t=TOKEN` | the table, `available`, and the menu when it is |
| `POST /order/api/orders` | `{"token", "id": "<uuid>", "lines": [{"itemId", "qty"}]}`; the same id sent twice is one order |
| `GET /order/api/orders/{id}?wait=25` | the order's state, waiting up to 25 s for it to change |

Order status: `sending` (the POS has not answered), `pending` (go to the
counter and show `code`), `paid`, `dismissed`, `expired`, or `rejected`
with a `reason`. Once the POS answers, `lines` and `total` are the POS's, so
changes the cashier makes at the counter show on the customer's phone.
Errors are `{"error": code, "message"}`.

## Takeaway

Takeaway orders come from `https://firsttaste.com.au/takeaway/` (also in
`qr-frontend`). They need no table: the customer gives a name and phone
number and pays on the phone with Apple Pay, Google Pay or a card, through
Stripe. The relay creates the payment with manual capture, so paying only
**holds** the money:

1. `POST /order/api/takeaway/orders` prices the order from the POS's
   takeaway menu and creates a Stripe PaymentIntent. The page pays it.
2. Stripe calls the webhook once the money is held. The relay sends the
   order to the POS, which checks it (open, prices unchanged, the amount
   right), prints it in the kitchen and answers `paid` with a code (T1, T2…).
3. Then the relay **captures** the payment. If the POS refuses it, or is
   not connected for longer than `sendTimeout`, the relay **cancels** it and
   the hold is let go. If the cashier cancels a paid order, it is
   **refunded**.

The relay still keeps nothing on disk: an order lost in a restart is
rebuilt from its PaymentIntent's metadata when Stripe calls again (it
answers 503 while the POS is away, so Stripe retries), or from the POS's
hello. A payment nobody finishes is cancelled after `limits.payWait`
(default 30 minutes).

| | |
|---|---|
| `GET /order/api/takeaway` | `available` (or `reason`: `offline`, `closed`, `no-payments`), the takeaway menu and Stripe's publishable key |
| `POST /order/api/takeaway/orders` | `{"id": "<uuid>", "lines": [...], "name", "phone"}`; answers the order with `status: "awaiting-payment"` and the `clientSecret` to pay with |
| `GET /order/api/orders/{id}?wait=25&status=S` | as for table orders. `status` is the one the page last saw: if the order has moved on since, it answers at once |
| `POST /order/stripe/webhook` | Stripe only, signed |

Takeaway status: `awaiting-payment`, `sending` (held, the POS has not
answered), `paid` (cooking), `ready`, `collected`, `dismissed` (cancelled
and refunded), or `rejected` with a `reason` (the hold was let go).

### Stripe

1. In the Stripe dashboard, get the **secret key**, the **publishable key**,
   and add a webhook endpoint
   `https://api.firsttaste.com.au/order/stripe/webhook` for the events
   `payment_intent.amount_capturable_updated` and `payment_intent.canceled`.
   Its **signing secret** is the third key. A restricted key (`rk_…`) with
   write access to PaymentIntents and Refunds works in place of the secret
   key.
2. Give the relay the keys, never in `relay.json` and never in git:
   - On Coolify, as environment variables `STRIPE_SECRET_KEY`,
     `STRIPE_PUBLISHABLE_KEY` and `STRIPE_WEBHOOK_SECRET`.
   - On the Mac (launchd passes no environment), in a file next to
     `relay.json` that only you can read, named in `relay.json` as
     `"stripeFile": "stripe.env"`:

     ```sh
     touch stripe.env && chmod 600 stripe.env   # then add the three lines:
     # STRIPE_SECRET_KEY=sk_live_…
     # STRIPE_PUBLISHABLE_KEY=pk_live_…
     # STRIPE_WEBHOOK_SECRET=whsec_…
     ```

   The log says `takeaway: Stripe payments on` at start. Test keys
   (`sk_test_…`, `pk_test_…`) work the same way with Stripe's test cards.
3. **Settings → Payment methods**: turn on cards, Apple Pay and Google Pay.
   For Apple Pay, add the domain `firsttaste.com.au` under **Payment method
   domains**; Apple Pay buttons only show on a registered domain.
4. On the POS, takeaway starts off: the cashier turns it on from the
   **外卖 Takeaway** screen.

## Set up

```sh
openssl rand -hex 32 > pos.secret   # the POS needs the same secret
openssl rand -hex 32 > table.key    # signs the table QR codes
cp relay.example.json relay.json    # set pos.listen to this box's tailnet IP
go run ./cmd/relay -config relay.json
```

To keep it running on this Mac, `make install` once: launchd starts it at
login and restarts it if it stops. After that, `make restart` rebuilds and
restarts it, and `make status` / `make logs` show how it is doing. See the
[`Makefile`](Makefile) for the rest.

To run it on Coolify instead, with a deploy on every push to `main`, see
[`deploy/coolify.md`](deploy/coolify.md). There the secrets come from the
`QR_POS_SECRET` and `QR_TABLE_KEY` environment variables, which also work
here in place of the files.

Print the table codes (re-run after rotating `table.key`, which voids every
printed code):

```sh
go run ./cmd/qrcodes -key table.key -url https://firsttaste.com.au/order \
  -out qrcodes -floor ../pos/deploy/pos.json
```

Open `qrcodes/sheet.html` to print.

Then on the POS side (`../pos`):

1. Copy `pos.secret` to `../pos/deploy/qr.secret` and run `make qr-secret`.
2. Add to `deploy/pos.json` and run `make config`:

   ```json
   "qr": { "relay": "ws://<relay tailnet IP>:7443/pos", "secretFile": "qr.secret", "expiry": "45m" }
   ```

The cashier's table screen then shows "扫码点餐中 QR on", with a button to
pause QR ordering.

### Monitoring

Two public endpoints are for an uptime monitor such as
[UptimeRobot](https://uptimerobot.com) (free, checks every 5 minutes, alerts
by email or its app):

| | |
|---|---|
| `GET /order/api/health` | `200` while customers can order and every takeaway payment is settled; `503` if the POS has been away for over 90 s, or a charge or refund is still not done after retrying (`UNSETTLED` in the log). The body says which: `{"pos": "offline", "posAwayFor": "12m0s", "unsettled": 0}` |
| `GET /order/api/health/relay` | `200` whenever the relay is up |

In UptimeRobot add two **HTTP(s)** monitors:

1. `https://api.firsttaste.com.au/order/api/health/relay`, around the clock:
   the relay or its proxy is down.
2. `https://api.firsttaste.com.au/order/api/health`, which also fails while
   the POS PC is off. Pause it outside opening hours (a maintenance window),
   or it alerts every night.

### Alerts

For what someone must act on now, the relay (and the POS) push an alert to
staff's phones through [ntfy](https://ntfy.sh), free and with no account:

- a takeaway charge or refund that is still not done after retrying, and
- a paid takeaway order given up on because the POS never answered.

The same alert repeats at most every 30 minutes.

1. Make up a topic name nobody will guess, as it is the only secret:
   `echo first-taste-$(openssl rand -hex 6)`.
2. On each phone, install the **ntfy** app and subscribe to that topic. To
   hear alerts on silent, allow the app's urgent notifications through Do
   Not Disturb.
3. Give the relay `NTFY_URL=https://ntfy.sh/<topic>` (and `NTFY_TOKEN=tk_…`
   for a protected topic), never in git: on Coolify as environment
   variables; on the Mac in a file next to `relay.json`, named there as
   `"alertsFile": "ntfy.env"` (`chmod 600` it, like `stripe.env`).

The log says `alerts: on` at start. To test: `curl -d hi https://ntfy.sh/<topic>`.

In the Stripe dashboard, **Developers → Webhooks → the endpoint**, make sure
failure emails go to someone who reads them: Stripe emails when the webhook
keeps failing.

### Security

- `pos.listen` must be the **tailnet address**, never `:7443`.
- Add a **Tailscale ACL** that lets the POS reach the relay's port, and lets
  nothing on the relay box reach the POS. The POS's own API has no login, so
  this is what keeps a compromised relay away from it.
- Put a TLS proxy (e.g. Caddy) in front of `public.listen`, and set
  `clientIPHeader` only if that proxy is the only way in.
# restaurant-qr
