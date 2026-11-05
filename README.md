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
- Old finished and failed items are cleaned up automatically.

Built on the [open-alldebrid](https://github.com/pierre-emmanuelJ/open-alldebrid) Go SDK.

**Stack:** Go API + SQLite, Svelte UI embedded in the Go binary (one container), login by Cloudflare Access.

## How login and API security work

Debridge has no password of its own. Put it behind [Cloudflare Access](https://developers.cloudflare.com/cloudflare-one/policies/access/): Cloudflare does the sign-in (SSO, one-time PIN, …) and sends every request with a signed JWT. **Debridge verifies that JWT itself** (signature, issuer, audience, expiry) on every `/api` call, so a request that bypasses Cloudflare is rejected.

State-changing calls also require an `X-Requested-With: debridge` header (CSRF guard). Every response carries a strict Content-Security-Policy (`frame-ancestors 'none'`, own scripts and styles only), `X-Frame-Options: DENY`, `nosniff` and `Referrer-Policy: no-referrer`. Adding, relaunching and deleting items is logged with the user's email.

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
| `DEBRIDGE_EXCLUDE` | | Comma-separated globs of file names never sent to aria2, e.g. `*.nfo,Sample*` |
| `DEBRIDGE_DB_PATH` | `debridge.db` (`/data/debridge.db` in the image) | SQLite file |
| `DEBRIDGE_LISTEN` | `:8080` | Listen address |
| `DEBRIDGE_ALLDEBRID_BASE_URL` | `https://api.alldebrid.com` | For tests or a proxy |

\* required unless `DEBRIDGE_AUTH_MODE=none`.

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

The version lives in `web/package.json`; never push a tag by hand.

1. Run the [Release](.github/workflows/release.yml) workflow (Actions → Release → Run workflow)
   and choose `patch`, `minor` or `major`. It bumps the version in `web/package.json` and
   `web/package-lock.json` (`npm version`) and opens a **Release vX.Y.Z** pull request. The
   commit is signed by GitHub.

   ```bash
   gh workflow run release.yml -f release_type=patch
   ```

2. Merge it once CI passes. CI's `release` job then sees a version without a tag on `main`:
   - it publishes `ghcr.io/baptistecdr/debridge:X.Y.Z` (and `:X.Y`), a private package;
   - it creates the tag `vX.Y.Z` and the GitHub release, with notes generated from the merged
     pull requests and the image reference to deploy, version and digest
     (`ghcr.io/baptistecdr/debridge:X.Y.Z@sha256:…`).

The tag is only created once the image is pushed. A release that failed halfway is retried by the
next push to `main`. The running version is shown at the bottom of the page and in `/api/me`.

The Release workflow needs a `RELEASE_TOKEN` secret: a fine-grained token for this repository
only, with *Contents* and *Pull requests* read and write. A pull request opened with the built-in
token would not run CI, and could not be merged.

To embed a UI build in a local `go build`, copy `web/dist/*` into `api/internal/web/dist/` (the Dockerfile does this for you).

## Known limits

- One shared queue: everyone allowed by your Access policy sees and manages every item.
- Deleting an item does not delete the magnet from your AllDebrid account.
- Redirector/folder links and password-protected links are not supported.
- If the app crashes in the instant between aria2 accepting a file and the database recording it, that one file can be sent twice.
