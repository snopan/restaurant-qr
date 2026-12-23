# QR ordering relay

Customers scan a table's QR code, order on their phone, and pay at the
counter. The relay passes orders between their phones and the POS
(`../pos`) without the POS ever being reachable from the internet:

```
phone ──HTTPS──▶ proxy ──▶ relay (public listener)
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
`protocol.Version` on any change the other side cannot read.

The customer page is [`web/`](web/): plain HTML, CSS and JavaScript, no build
step, built into the relay binary. Set `"web": "web"` in `relay.json` to
serve it from the folder while working on it.

The page shows either English or Chinese (a toggle in the header,
remembered on the phone; it starts from the phone's language). A dish with
no `nameEn` shows its Chinese name in English too. It keeps the orders
placed from the phone for 12 hours, per table, and shows them under the
receipt icon: what was ordered, the totals, and whether each was paid.

Dish photos: set `image` on a menu item (see `protocol.Item`) and the page
shows it on the menu, in the dish sheet and in the cart; dishes without one
show as text rows. The page's Content-Security-Policy only loads images from
the relay, so put the photos in `web/images/` and add `images` to the
`//go:embed` line in [`web/embed.go`](web/embed.go).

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

### Security

- `pos.listen` must be the **tailnet address**, never `:7443`.
- Add a **Tailscale ACL** that lets the POS reach the relay's port, and lets
  nothing on the relay box reach the POS. The POS's own API has no login, so
  this is what keeps a compromised relay away from it.
- Put a TLS proxy (e.g. Caddy) in front of `public.listen`, and set
  `clientIPHeader` only if that proxy is the only way in.
# restaurant-qr
