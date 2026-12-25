# Deploy the relay on Coolify

Every push to `main` runs the tests in GitHub Actions and, if they pass,
tells Coolify to rebuild and restart the relay
([`.github/workflows/deploy.yml`](../.github/workflows/deploy.yml)). Coolify
builds the root [`Dockerfile`](../Dockerfile), which runs the relay with
[`relay.docker.json`](relay.docker.json).

```
phone ──HTTPS──▶ GitHub Pages (firsttaste.com.au: the page, qr-frontend)
phone ──HTTPS──▶ Cloudflare ──tunnel──▶ Coolify proxy ──▶ relay :8090 (api.firsttaste.com.au)
POS ──Tailscale──▶ <host tailnet IP>:7443 ──────────────▶ relay :7443
```

| Port | What | Who reaches it |
|---|---|---|
| `8090` | customers' API | phones, through the Cloudflare Tunnel |
| `7443` | POS WebSocket, `/healthz` | the POS, over Tailscale only |

The relay keeps nothing on disk, so it needs no volumes. A redeploy drops
the POS connection for a few seconds, and the orders in flight on the relay
with it; the POS reconnects by itself.

The tunnel is the one Coolify's other apps already use: one tunnel carries
any number of hostnames, from any domain in the same Cloudflare account, and
Coolify's proxy sends each to its app.

## 1. Company domain in Cloudflare

1. Cloudflare dashboard → **Add a domain** → the company domain, Free plan,
   in the same account as the tunnel. Change the nameservers at the
   registrar to the two Cloudflare gives, and wait for the domain to show
   **Active**.
2. The domain → **SSL/TLS → Edge Certificates**: turn on **Always Use
   HTTPS**.
3. Leave **Rocket Loader** off (Speed → Optimization): it rewrites the page's
   scripts, which the page's Content-Security-Policy then blocks.

## 2. Hostname on the tunnel

**Zero Trust → Networks → Tunnels** → the tunnel Coolify uses → **Public
Hostname** → **Add a public hostname**:

- Hostname `api.firsttaste.com.au` (subdomain `api`). The root,
  `firsttaste.com.au`, is the page on GitHub Pages: see `qr-frontend`'s
  README.
- Service: the same as the existing hostnames use, e.g. `http://localhost:80`
  (cloudflared on the host) or `http://coolify-proxy:80` (cloudflared in a
  container on Coolify's network)

Cloudflare makes the DNS record itself.

## 3. The application in Coolify

**Projects** → a new project, e.g. `restaurant` → **New Resource** →
**Private Repository (with GitHub App)** → `snopan/restaurant-qr`, branch
`main`.

- **Build pack**: `Dockerfile`, location `/Dockerfile`
- **Domains**: `http://api.firsttaste.com.au`. Use `http`: Cloudflare
  serves HTTPS, and Coolify must not try to get a certificate itself.
- **Ports Exposes**: `8090`
- **Port Mappings**: `<host tailnet IP>:7443:7443`, e.g. `100.64.0.20:7443:7443`.
  Give the IP: a bare `7443:7443` publishes the POS port on every interface
  of the host.
- **Health check**: path `/healthz`, port `7443`
- **Advanced** → turn **Auto Deploy off**. GitHub Actions deploys instead,
  and only after the tests pass.
- **Environment Variables**, not build variables:

  ```
  QR_POS_SECRET=<contents of pos.secret>
  QR_TABLE_KEY=<contents of table.key>
  # Takeaway, optional: see "Stripe" in ../README.md
  STRIPE_SECRET_KEY=sk_live_…
  STRIPE_PUBLISHABLE_KEY=pk_live_…
  STRIPE_WEBHOOK_SECRET=whsec_…
  # Alerts to staff's phones, optional: see "Alerts" in ../README.md
  NTFY_URL=https://ntfy.sh/<topic>
  ```

  Reuse the Mac's `pos.secret` and `table.key`, so the POS keeps its secret
  and the table tokens stay the same. A new `QR_TABLE_KEY` voids every
  printed code.

Deploy once by hand and check
`https://api.firsttaste.com.au/order/api/table?t=x` answers
`{"error":"bad-token",…}`. The page is at `https://firsttaste.com.au/order/`
once `qr-frontend` is on GitHub Pages.

## 4. Deploys from GitHub

1. Coolify → the app → **Webhooks**: copy the **Deploy Webhook** URL.
2. Coolify → **Keys & Tokens** → **API tokens**: make a token with `deploy`
   permission.
3. GitHub → `restaurant-qr` → **Settings** → **Environments** → new
   environment `production`, with these secrets (the same as
   crag-map-backend's):

   | Secret | Value |
   |---|---|
   | `COOLIFY_DEPLOY_WEBHOOK` | the Deploy Webhook URL |
   | `COOLIFY_TOKEN` | the API token |
   | `TS_OAUTH_CLIENT_ID` / `TS_OAUTH_SECRET` | Tailscale OAuth client that can make `tag:ci` nodes |

4. Push to `main` and check the **Actions** run ends with a deploy.

If the webhook URL is reachable from the internet, the Tailscale step in the
workflow can go.

## 5. Tailscale

In the tailnet policy file: let the POS reach `<coolify host>:7443`, let
`tag:ci` reach Coolify's dashboard port, and let nothing on the Coolify host
reach the POS.

## 6. Switch over

1. Print the codes for the new domain (the tokens stay the same, only the
   URL changes):

   ```sh
   go run ./cmd/qrcodes -key table.key -url https://firsttaste.com.au/order \
     -out qrcodes -floor ../pos/deploy/pos.json
   ```

2. In `../pos/deploy/pos.json`, then `make config`:

   ```json
   "qr": { "relay": "ws://<coolify host tailnet IP>:7443/pos", ... }
   ```

3. Coolify's **Logs** tab for the app should show `pos: connected`.
4. Stop the relay on the Mac: `make uninstall`.

## Check it

On the Coolify host:

```sh
ss -ltnp | grep 7443        # only the tailnet IP, not 0.0.0.0
curl http://<tailnet IP>:7443/healthz
```

From a phone on mobile data: scan a code, order, and pay at the counter.
From outside the tailnet, port 7443 should be closed.

`clientIPHeader` is `CF-Connecting-IP`, the customer's address as Cloudflare
saw it: the per-IP order limit counts by it. Behind the tunnel the last
`X-Forwarded-For` entry is the tunnel's own address, so that header would
count every customer as one.
