<h3 align="center">Debridge</h3>
<p align="center">
    Debridge is a web app that sends magnet links, .torrent files and hoster links to AllDebrid,
    waits until they are ready, and hands the direct download links to aria2.
</p>

<div align="center">

![CI](https://github.com/baptistecdr/debridge/actions/workflows/ci.yml/badge.svg)

</div>

On Verre it runs as a Docker container deployed by Terraform from
[verre-dockers](https://github.com/baptistecdr/verre-dockers), at `debridge.ver.re`, behind
Cloudflare Access. It replaces
[verre-torrent2alldebrid2aria2](https://github.com/baptistecdr/verre-torrent2alldebrid2aria2).

- Already cached at [AllDebrid](https://alldebrid.com)? Straight to [aria2](https://aria2.github.io).
- Not ready yet? Stored in the database and polled until it is.
- Errors are retried with backoff; after a few failures the item stays in the list, parked, until you relaunch it (one by one, or all at once).
- If AllDebrid or aria2 is down (or the API key is wrong), everything pauses instead: no item loses a retry, and the UI shows why.
- Finished an item but lost the download? **Resend** sends its files to aria2 again with fresh links.
- Old finished and failed items are cleaned up automatically.

Built on the [open-alldebrid](https://github.com/pierre-emmanuelJ/open-alldebrid) Go SDK.

**Stack:** Go API + SQLite, Svelte UI embedded in the Go binary (one container), login by Cloudflare Access.

## How login and API security work

Debridge has no password of its own. Put it behind [Cloudflare Access](https://developers.cloudflare.com/cloudflare-one/policies/access/): Cloudflare does the sign-in (SSO, one-time PIN, …) and sends every request with a signed JWT. **Debridge verifies that JWT itself** (signature, issuer, audience, expiry) on every `/api` call, so a request that bypasses Cloudflare is rejected.

State-changing calls also require an `X-Requested-With: debridge` header (CSRF guard). Every response carries a strict Content-Security-Policy (`frame-ancestors 'none'`, own scripts and styles only), `X-Frame-Options: DENY`, `nosniff` and `Referrer-Policy: no-referrer`. Adding, relaunching, resending and deleting items is logged with the user's email.

### Cloudflare setup

1. **Zero Trust → Networks → Tunnels**: create a tunnel, add a public hostname (e.g. `debridge.example.com`) pointing to `http://debridge:8080`. Copy the tunnel token.
2. **Zero Trust → Access → Applications**: add a *Self-hosted* application for that hostname, with a policy allowing you (e.g. your email).
3. From the application, copy the **Application Audience (AUD) tag**. Your **team domain** is `<team>.cloudflareaccess.com`.
4. Create `.env` next to `docker-compose.yml`:

```bash
ALLDEBRID_API_KEY=...
ARIA2_RPC_SECRET=...
CF_TEAM_DOMAIN=myteam.cloudflareaccess.com
CF_AUD=...
CLOUDFLARE_TUNNEL_TOKEN=...
```

```bash
docker compose up -d --build
```

## Configuration

| Variable | Default | Description |
|---|---|---|
| `DEBRIDGE_ALLDEBRID_API_KEY` | **required** | AllDebrid API key |
| `DEBRIDGE_CF_TEAM_DOMAIN` | **required**\* | e.g. `myteam.cloudflareaccess.com` |
| `DEBRIDGE_CF_AUD` | **required**\* | Access application AUD tag |
| `DEBRIDGE_AUTH_MODE` | `cloudflare` | `none` disables auth: **local development only** |
| `DEBRIDGE_ARIA2_URL` | `http://localhost:6800/jsonrpc` | aria2 JSON-RPC endpoint |
| `DEBRIDGE_ARIA2_SECRET` | | aria2 RPC secret |
| `DEBRIDGE_ARIA2_DIR` | | Base download dir, as aria2 sees it. Torrent folder structure is kept under it |
| `DEBRIDGE_POLL_INTERVAL` | `30s` | How often a waiting item is checked |
| `DEBRIDGE_MAX_RETRIES` | `5` | Errors tolerated per stage before an item is parked as failed |
| `DEBRIDGE_WORKERS` | `4` | Items processed in parallel (1–32) |
| `DEBRIDGE_RETRY_BASE_DELAY` | `30s` | First retry delay; doubles each time (max 1h) |
| `DEBRIDGE_RETENTION_DAYS` | `7` | Done/failed items are deleted after this many days |
| `DEBRIDGE_PENDING_TIMEOUT_DAYS` | `3` | An item still pending after this long is marked failed |
| `DEBRIDGE_CLEANUP_INTERVAL` | `1h` | How often the cleaner runs |
| `DEBRIDGE_EXCLUDE` | | Comma-separated globs of torrent file names never sent to aria2, case-insensitive, e.g. `*.nfo,*.txt,Sample*`. Unset, every file is sent |
| `DEBRIDGE_DB_PATH` | `debridge.db` (`/data/debridge.db` in the image) | SQLite file |
| `DEBRIDGE_LISTEN` | `:8080` | Listen address |
| `DEBRIDGE_METRICS_LISTEN` | | Address of the Prometheus metrics endpoint (`/metrics`), e.g. `:9090`. Unset, no metrics are served. See [Metrics](#metrics) |
| `DEBRIDGE_ALLDEBRID_BASE_URL` | `https://api.alldebrid.com` | For tests or a proxy |

\* required unless `DEBRIDGE_AUTH_MODE=none`.

## Health check

`GET /healthz` answers `200` while the database is reachable. The image is distroless (no shell,
no curl), so the binary probes itself: `debridge healthcheck` calls `/healthz` on the address of
`DEBRIDGE_LISTEN` (a wildcard host is reached on the loopback) and exits `0` when it is healthy,
`1` otherwise. It starts nothing and needs no other variable. The image declares it as its Docker
`HEALTHCHECK`; to set it yourself (Compose, Terraform):

```yaml
healthcheck:
  test: ["CMD", "/debridge", "healthcheck"]
```

Any other argument is rejected (exit `2`) rather than starting a second server.

## Metrics

Set `DEBRIDGE_METRICS_LISTEN` (e.g. `:9090`) to serve `GET /metrics` in the Prometheus text format,
for Prometheus or Telegraf's `prometheus` input to scrape. It is a listener of its own,
**unauthenticated**: reach it from the host or the Docker network, never through the public proxy.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `debridge_items` | gauge | `state`, `stage` | Items in the database, by state and stage |
| `debridge_items_due` | gauge | | Pending items due now: a backlog that keeps growing means too few workers |
| `debridge_oldest_pending_seconds` | gauge | | Age of the oldest pending item (0 if none): alert on items stuck at AllDebrid |
| `debridge_outage` | gauge | | 1 while an AllDebrid or aria2 outage pauses the engine |
| `debridge_workers`, `debridge_workers_busy` | gauge | | Worker pool size and busy workers |
| `debridge_store_up` | gauge | | 0 if the database did not answer the scrape |
| `debridge_build_info` | gauge | `version` | Always 1 |
| `debridge_submissions_total` | counter | `result` | Submitted entries: `queued`, `duplicate`, `rejected` |
| `debridge_items_added_total` | counter | `kind` | Items queued: `magnet`, `torrent`, `link` |
| `debridge_items_completed_total` | counter | `kind` | Items whose files were all sent to aria2 |
| `debridge_completed_bytes_total` | counter | | Size (as AllDebrid reports it) of the completed items |
| `debridge_item_duration_seconds` | histogram | `kind` | Queueing (or relaunch) to completion |
| `debridge_files_sent_total` | counter | | Files handed to aria2 |
| `debridge_item_errors_total` | counter | `stage` | Errors that cost an item an attempt |
| `debridge_items_failed_total` | counter | `kind`, `stage` | Items parked as failed (retries exhausted) |
| `debridge_items_expired_total` | counter | | Items failed by the pending timeout |
| `debridge_items_relaunched_total` | counter | | Failed items relaunched |
| `debridge_items_resent_total` | counter | | Done items sent to aria2 again |
| `debridge_items_deleted_total` | counter | `reason` | Deleted by a `user` or by the `retention` cleanup |
| `debridge_outages_total` | counter | | Engine pauses (each backoff step counts) |
| `debridge_calls_total` | counter | `service`, `op`, `result` | Calls to `alldebrid` / `aria2`; `result` is `ok`, `error` (this item) or `unavailable` (the service) |
| `debridge_call_duration_seconds` | histogram | `service`, `op` | Duration of those calls |

Plus the standard `go_*` and `process_*` metrics. Counters start at 0 when the process starts: graph
them as a rate or a non-negative difference, which absorbs restarts.

## Development

```bash
# API, no auth, against the real AllDebrid and a local aria2
cd api
DEBRIDGE_AUTH_MODE=none DEBRIDGE_ALLDEBRID_API_KEY=... go run ./cmd/debridge

# UI with hot reload, proxies /api to :8080
cd web && npm install && npm run dev

# Tests and lint (CI runs the same, plus govulncheck and an image build)
cd api && go test -race ./... && golangci-lint run ./...
```

GitHub Actions are pinned to explicit versions and container images to a version and digest;
[Renovate](renovate.json) keeps them current.

## Releases

Run the [Release](.github/workflows/release.yml) workflow on `main` (Actions → Release → Run
workflow) and choose `patch`, `minor` or `major`:

```bash
gh workflow run release.yml -f release_type=patch
```

It bumps the version in `web/package.json` and `web/package-lock.json` (`npm version`), publishes
`ghcr.io/baptistecdr/debridge:X.Y.Z` (and `:X.Y`, a private package), pushes the
**Release vX.Y.Z** commit and its tag to `main`, and creates the GitHub release. The release notes
give the image reference to deploy, version and digest (`ghcr.io/baptistecdr/debridge:X.Y.Z@sha256:…`).

The running version is shown at the bottom of the page and in `/api/me`.

To embed a UI build in a local `go build`, copy `web/dist/*` into `api/internal/web/dist/` (the Dockerfile does this for you).

## Known limits

- One shared queue: everyone allowed by your Access policy sees and manages every item.
- Deleting an item does not delete the magnet from your AllDebrid account.
- Redirector/folder links and password-protected links are not supported.
- If the app crashes in the instant between aria2 accepting a file and the database recording it, that one file can be sent twice.
