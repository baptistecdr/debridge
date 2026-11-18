<h3 align="center">Debridge</h3>
<p align="center">
    Sends magnet links, .torrent files and hoster links to <a href="https://alldebrid.com">AllDebrid</a>,
    waits until they are ready, and hands the direct links to <a href="https://aria2.github.io">aria2</a>.
    <br>
    <a href="https://github.com/baptistecdr/debridge/issues/new">Report bug</a>
    ·
    <a href="https://github.com/baptistecdr/debridge/issues/new">Request feature</a>
</p>

<div align="center">

![CI](https://github.com/baptistecdr/debridge/actions/workflows/ci.yml/badge.svg)

</div>

## Features

* Cached items go straight to aria2; others are polled until AllDebrid has them.
* Errors are retried with backoff, then the item is parked until you relaunch it.
* An AllDebrid or aria2 outage pauses everything without costing retries; the UI shows why.
* Torrent folder structure is kept; unwanted files (`*.nfo`, samples, ...) can be excluded.
* **Resend** a finished item to aria2 with fresh links.
* Old items are cleaned up automatically.
* Prometheus metrics.

One container: Go API, SQLite and the embedded Svelte UI. Authentication is delegated to
[Cloudflare Access](https://developers.cloudflare.com/cloudflare-one/policies/access/), or disabled.

## Quick start

### With Cloudflare (recommended)

[docker-compose.yml](docker-compose.yml) runs Debridge, aria2 and a Cloudflare tunnel; no port is published.

1. In Cloudflare **Zero Trust → Networks → Tunnels**, create a tunnel with a public hostname pointing to
   `http://debridge:8080` and copy its token.
2. In **Zero Trust → Access → Applications**, add a *Self-hosted* application for that hostname and copy
   its **AUD tag**.
3. Create `.env` next to `docker-compose.yml`:
   ```shell
   ALLDEBRID_API_KEY=...
   ARIA2_RPC_SECRET=...
   CF_TEAM_DOMAIN=myteam.cloudflareaccess.com
   CF_AUD=...
   CLOUDFLARE_TUNNEL_TOKEN=...
   ```
4. Start:
   ```shell
   docker compose up -d --build
   ```

### Without Cloudflare

With `DEBRIDGE_AUTH_MODE=none`, Debridge has **no authentication**: anyone who reaches it can use your
AllDebrid account. Publish it on `127.0.0.1` only, or put it behind your own authenticating reverse proxy.

1. Next to `docker-compose.yml`, create `compose.local.yml`:
   ```yaml
   services:
     debridge:
       build: .
       restart: unless-stopped
       ports:
         - 127.0.0.1:8080:8080
       environment:
         DEBRIDGE_AUTH_MODE: none
         DEBRIDGE_ALLDEBRID_API_KEY: ${ALLDEBRID_API_KEY:?set ALLDEBRID_API_KEY in .env}
         DEBRIDGE_ARIA2_URL: http://aria2:6800/jsonrpc
         DEBRIDGE_ARIA2_SECRET: ${ARIA2_RPC_SECRET:?set ARIA2_RPC_SECRET in .env}
         DEBRIDGE_ARIA2_DIR: /downloads
       volumes:
         - debridge-data:/data
       depends_on:
         - aria2

     aria2:
       image: p3terx/aria2-pro:202209060423
       restart: unless-stopped
       environment:
         RPC_SECRET: ${ARIA2_RPC_SECRET:?set ARIA2_RPC_SECRET in .env}
       volumes:
         - ./downloads:/downloads

   volumes:
     debridge-data:
   ```
2. Create `.env` with `ALLDEBRID_API_KEY=...` and `ARIA2_RPC_SECRET=...`.
3. Start, then open http://localhost:8080:
   ```shell
   docker compose -f compose.local.yml up -d --build
   ```

## Configuration

| Variable | Default | Description |
|---|---|---|
| `DEBRIDGE_ALLDEBRID_API_KEY` | **required** | AllDebrid API key |
| `DEBRIDGE_CF_TEAM_DOMAIN` | **required**\* | e.g. `myteam.cloudflareaccess.com` |
| `DEBRIDGE_CF_AUD` | **required**\* | Access application AUD tag |
| `DEBRIDGE_AUTH_MODE` | `cloudflare` | `none` disables auth (see [Without Cloudflare](#without-cloudflare)) |
| `DEBRIDGE_ARIA2_URL` | `http://localhost:6800/jsonrpc` | aria2 JSON-RPC endpoint |
| `DEBRIDGE_ARIA2_SECRET` | | aria2 RPC secret |
| `DEBRIDGE_ARIA2_DIR` | | Base download dir, as aria2 sees it |
| `DEBRIDGE_EXCLUDE` | | Comma-separated, case-insensitive file name globs never sent to aria2, e.g. `*.nfo,Sample*` |
| `DEBRIDGE_POLL_INTERVAL` | `30s` | How often a waiting item is checked |
| `DEBRIDGE_MAX_RETRIES` | `5` | Errors per stage before an item is parked as failed |
| `DEBRIDGE_RETRY_BASE_DELAY` | `30s` | First retry delay, doubled each time (max 1h) |
| `DEBRIDGE_WORKERS` | `4` | Items processed in parallel (1–32) |
| `DEBRIDGE_PENDING_TIMEOUT_DAYS` | `3` | Pending items older than this are marked failed |
| `DEBRIDGE_RETENTION_DAYS` | `7` | Done and failed items are deleted after this |
| `DEBRIDGE_CLEANUP_INTERVAL` | `1h` | How often the cleaner runs |
| `DEBRIDGE_DB_PATH` | `debridge.db` (`/data/debridge.db` in the image) | SQLite file |
| `DEBRIDGE_LISTEN` | `:8080` | Listen address |
| `DEBRIDGE_METRICS_LISTEN` | | Metrics address, e.g. `:9090`; unset disables metrics |
| `DEBRIDGE_ALLDEBRID_BASE_URL` | `https://api.alldebrid.com` | For tests or a proxy |

\* unless `DEBRIDGE_AUTH_MODE=none`.

## Security

* The Cloudflare Access JWT is verified on every `/api` call, so requests bypassing Cloudflare are rejected.
* State-changing calls require `X-Requested-With: debridge` (CSRF guard).
* Strict CSP, `X-Frame-Options: DENY`, `nosniff`, `Referrer-Policy: no-referrer`.
* User actions are logged with the user's email.
* Debridge runs as a non-root user.

## Health check

`GET /healthz` answers `200` while the database is reachable. The image's Docker `HEALTHCHECK` runs
`/debridge healthcheck`, which probes it and exits `0` when healthy, `1` otherwise.

## Metrics

With `DEBRIDGE_METRICS_LISTEN` set, `GET /metrics` serves Prometheus metrics on a separate,
**unauthenticated** listener: keep it off the tunnel. Every series is exported from startup, at 0 if
nothing happened yet. Main ones:

* `debridge_items{state,stage}`, `debridge_items_due`, `debridge_oldest_pending_seconds`
* `debridge_outage`, `debridge_workers`, `debridge_workers_busy`, `debridge_store_up`
* `debridge_submissions_total{result}`, `debridge_items_added_total{kind}`, `debridge_items_completed_total{kind}`
* `debridge_items_failed_total{kind,stage}`, `debridge_item_errors_total{stage}`, `debridge_items_deleted_total{reason}`
* `debridge_calls_total{service,op,result}`, `debridge_call_duration_seconds{service,op}`, `debridge_item_duration_seconds{kind}`

See [metrics.go](api/internal/metrics/metrics.go) for the full list.

## Development

```shell
cd api && DEBRIDGE_AUTH_MODE=none DEBRIDGE_ALLDEBRID_API_KEY=... go run ./cmd/debridge
```
```shell
cd web && npm install && npm run dev
```
```shell
cd api && go test -race ./... && golangci-lint run ./...
```

## Known limits

* One shared queue for everyone allowed by the Access policy.
* Deleting an item does not remove it from AllDebrid.
* Redirector/folder and password-protected links are not supported.
* A crash right after aria2 accepts a file can send that file twice.

## Thanks to

- https://github.com/pierre-emmanuelJ/open-alldebrid
