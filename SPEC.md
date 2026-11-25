# Debridge: Specification

Describes the system as implemented. Behaviours marked **(tested)** are covered by automated tests in `api/`.

## 1. Purpose

Debridge sends magnet links, `.torrent` files and hoster URLs to AllDebrid and, once AllDebrid has the files, queues the direct download links in aria2. A web UI shows the state of everything submitted.

## 2. Components

| Component | Tech | Role |
|---|---|---|
| API + engine | Go, one binary | HTTP API, auth, background engine, cleaner |
| Store | SQLite | Items and per-file send records |
| Web UI | Svelte, embedded in the binary | Submit, list, retry, resend, delete |
| AllDebrid | `open-alldebrid` Go SDK | Magnet upload/status/files, link unlock |
| aria2 | JSON-RPC (`aria2.addUri`, `tellActive`, `tellWaiting`, `tellStopped`, `removeDownloadResult`) | Downloads |
| Cloudflare Access | In front of the host | Login |

## 3. Authentication and security

- **Login** is Cloudflare Access. Debridge has no user database or password.
- Every `/api/*` request must carry a valid `Cf-Access-Jwt-Assertion` JWT. Debridge verifies it against the team's JWKS (`https://<team>/cdn-cgi/access/certs`): RS256 only, issuer `https://<team>`, audience = the Access app's AUD tag, expiry required. Otherwise 401. **(tested: wrong key, audience, issuer, expired, no expiry, garbage, missing header)**
- The identity shown in the UI is the token's `email` (service tokens: `sub`).
- State-changing requests (anything but GET/HEAD/OPTIONS) require `X-Requested-With: debridge`, else 403. **(tested)**
- `/healthz` and the static UI are served without app-level auth (they expose nothing).
- Every response sets `Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'`, plus `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `Cross-Origin-Opener-Policy: same-origin`. API responses are `Cache-Control: no-store`. **(tested)**
- Adding, relaunching (one or all), resending and deleting items is logged with the user's identity.
- HTTP timeouts: 10 s for headers, 5 min to read a request, 1 min to write a response, 2 min idle; headers ≤ 64 KB.
- `DEBRIDGE_AUTH_MODE=none` disables auth for local development and logs a warning. The default mode refuses to start without `DEBRIDGE_CF_TEAM_DOMAIN` and `DEBRIDGE_CF_AUD`.
- Torrent file contents are never returned by the API. **(tested)**

## 4. Data model

**Item** (`items`)

| Field | Notes |
|---|---|
| `id` | Autoincrement |
| `kind` | `magnet`, `torrent`, `link` |
| `source` | Magnet URI, URL, or torrent file name |
| `name` | Best-known display name; updated from AllDebrid |
| `key` | Duplicate key: `btih:<hash>`, `link:<url>`, `torrent:<sha256>` |
| `torrent` | Torrent bytes until AllDebrid has accepted them, then dropped |
| `magnetId`, `delayedId` | AllDebrid identifiers (internal) |
| `state` | `pending`, `done`, `failed` |
| `stage` | `submit`, `wait`, `dispatch` |
| `attempts`, `lastError` | Retry bookkeeping |
| `adStatus`, `adStatusCode`, `progress`, `size` | Cached AllDebrid progress, so the UI never waits on AllDebrid |
| `filesTotal`, `filesSent` | Files to send / already sent to aria2 |
| `nextAttemptAt`, `createdAt`, `updatedAt`, `finishedAt` | Unix seconds |
| `pendingSince` | When the item last became pending (created or relaunched); the pending timeout counts from here (internal) |

`sent_files(item_id, file, gid)` records each AllDebrid file link already handed to aria2, with the GID aria2 gave the download (empty for files sent before version 4 of the schema). `file_delays(item_id, file, delayed_id)` records files AllDebrid is still preparing. Both are deleted with the item.

Writes from the engine only apply while the item is still `pending`, so a worker never overwrites a deletion or a change made by the cleaner. **(tested)**

At most one item per `key` is `pending`; a partial unique index enforces it. **(tested)**

The schema is versioned with `PRAGMA user_version`; migrations run at startup, and older databases upgrade in place. Upgrading a database that already holds several pending items with one key keeps the oldest pending and fails the others ("already queued as another item"). **(tested)**

## 5. Submission

`POST /api/items` accepts `multipart/form-data` (field `links`: text; field `files`: uploads) or JSON `{"links": "..."}`. Limits, enforced while reading: 64 MB per request, 1 MB of links text, 500 entries (400 beyond). **(tested)**

- **Text** is split on whitespace. A token is a magnet (must contain a valid BitTorrent info hash: 40 hex or 32 base32) or an `http(s)` URL. Anything else is rejected with a reason.
- **Files**: `.torrent` (≤ 5 MB, must look like bencode) becomes a torrent item. Any other file must be UTF-8 text (≤ 1 MB) and is parsed like pasted text, so a `.magnet`/`.txt` file may list many entries. Binary files are rejected. **(tested)**
- Each entry gets a result: `queued`, `duplicate` (same key already pending; returns the existing id) or `rejected` (with a reason). The request succeeds (200) as long as it was well-formed; an empty submission is 400. **(tested)**
- Newly queued items wake the engine immediately.

## 6. Engine

Every 5 s (and right after a submission or relaunch) the engine hands due items to a pool of `DEBRIDGE_WORKERS` workers; an item is never processed by two workers at once, and items left over while all workers are busy wait for the next tick. No step blocks a worker for long, so a large or slow item does not hold up the others. **(tested)** Each step is persisted before the next, so progress (e.g. the AllDebrid magnet id) survives a crash. On shutdown, workers finish their current step before the database closes.

### 6.1 Stages

1. **submit**
   - *magnet / torrent*: upload to AllDebrid. If AllDebrid reports `ready` (already cached) → **dispatch** immediately. Otherwise → **wait**.
   - *link*: unlock via AllDebrid. A direct link is sent to aria2 at once (item done). A delayed link → **wait**.
2. **wait** (polled every `POLL_INTERVAL`, not on the same tick as submit)
   - *magnet / torrent*: status codes 0–3 keep waiting and update the cached progress; 4 → **dispatch**; ≥ 5 is an error (6.2). One magnet listing per tick serves every waiting item **(tested)**, using AllDebrid's live mode so only changed magnets are transferred after the first call.
   - *link*: delayed-link status 1 keeps waiting; 2 sends the link to aria2 (done); 3 is an error.
3. **dispatch** (magnet / torrent): fetch the file tree, drop files whose name matches a `DEBRIDGE_EXCLUDE` glob (case-insensitive, none by default; invalid patterns stop startup), then for each file not yet recorded in `sent_files`: unlock it, call aria2, record it. A file AllDebrid returns as *delayed* is recorded in `file_delays` and polled on later attempts (every `POLL_INTERVAL`, without costing an attempt) instead of being waited for; a delayed link that fails is forgotten and unlocked afresh on the retry. When all files are sent the item is done. A retry after a partial failure sends only the remaining files. **(tested)**

Files go to `DOWNLOAD_DIR/<name>/<subfolders>/`, keeping the torrent's folder structure. A single-file torrent goes straight to `DOWNLOAD_DIR`, and a torrent whose tree is already one top-level folder is not wrapped in a second `<name>` folder (found against the real AllDebrid: it produced `Sintel/Sintel`). Path components are sanitized. **(tested)**

### 6.2 Errors and retries

Errors are classified. **(tested)**

- **Outages** affect every item: aria2 unreachable or answering garbage, a wrong aria2 secret, AllDebrid unreachable or timing out, any non-200 HTTP answer from AllDebrid (including 429/503 rate limits), and account-wide AllDebrid codes (`AUTH_*`, `MAINTENANCE`, `MUST_BE_PREMIUM`, `MAGNET_MUST_BE_PREMIUM`, `FREE_TRIAL_LIMIT_REACHED`, `NO_SERVER`, `MAGNET_TOO_MANY_ACTIVE`). An outage pauses the whole engine for 30 s, doubling while it lasts (cap 10 min; at least 1 min for a rate limit). It does **not** count as an attempt: the item keeps its retries, shows the error, and resumes when the pause ends. The first successful step after the pause ends the outage. `GET /api/status` reports it. **(tested)**
- **Item errors** are everything else (e.g. `LINK_DOWN`, an invalid magnet, AllDebrid status ≥ 5, aria2 rejecting a download). They increment `attempts` and schedule a retry after `RETRY_BASE_DELAY × 2^(attempts-1)` (cap 1 h). **(tested)**
- Reaching `MAX_RETRIES` marks the item `failed` and stops retrying; it stays in the list until the user relaunches or deletes it, or the cleaner removes it. **(tested)**
- Completing a stage resets `attempts`, so each stage has its own budget.
- When a magnet is in an AllDebrid error state, Debridge asks AllDebrid to restart it (except on the final attempt). **(tested)**
- Relaunch (`POST /api/items/{id}/retry`, failed items only; or `POST /api/items/retry-failed` for all of them) sets `pending`, `attempts = 0`, due now, restarts the pending timeout, and keeps the current stage. An item whose key is already pending again (it was resubmitted) is not relaunched, since both would send every file to aria2; of several failed items with one key, retry-failed relaunches only the newest. **(tested)**
- Resend (`POST /api/items/{id}/resend`, done items only) sends the item's files to aria2 again with fresh links: it sets `pending`, `attempts = 0`, due now, restarts the pending timeout, and forgets `sent_files` and `file_delays`. Magnets and hoster links restart at **submit** (uploaded or unlocked again); a torrent item restarts at **wait** on its existing magnet, since its `.torrent` file was dropped, and fails if AllDebrid no longer has it. Like a relaunch, it is refused while the key is pending as another item. **(tested)**

### 6.3 aria2 download status

While the item list has been requested in the last 30 s, every 5 s the engine reads aria2's downloads (`tellActive`, and `tellWaiting` and `tellStopped` up to 1000 each) into an in-memory snapshot, so listing items never waits on aria2; nobody looking means no polling. For each item with recorded GIDs, the list sums up its files: `state` is `error` if any file failed or was removed in aria2, else `downloading` if any is active, else `queued`, `paused`, `complete` (every file aria2 still knows is complete) or `unknown` (aria2 knows none of them, e.g. after a restart or once its results were purged). While aria2 cannot be reached the status is left out. **(tested)**

### 6.4 Rate-limited downloads

aria2 abandons a download at once when AllDebrid answers HTTP 429, and never retries it. Every `POLL_INTERVAL`, Debridge lists aria2's stopped downloads (`aria2.tellStopped`, up to 1000) and adds each single-file download that failed with `status=429` again: same link, `dir` and `out`. It waits 30 s after first seeing the failure, doubling for each further requeue of that file (cap 10 min), and gives up after 10 requeues, leaving the download failed in aria2. The failed download is then removed from aria2's results (`aria2.removeDownloadResult`) so it is requeued only once; if aria2 refuses, Debridge remembers it instead. This state is kept in memory: a restart starts the count again. It applies to every download in aria2, including ones Debridge did not send. **(tested)**

### 6.5 Cleaner

Runs at startup and every `CLEANUP_INTERVAL`:
- Items `pending` for longer than `PENDING_TIMEOUT_DAYS` since they were created or last relaunched become `failed` ("timed out waiting for AllDebrid"). **(tested, including the relaunch case)**
- Items `done` or `failed` whose end time is older than `RETENTION_DAYS` are deleted. **(tested)**

## 7. HTTP API

JSON errors are `{"error": "..."}`.

| Method | Path | Behaviour |
|---|---|---|
| GET | `/healthz` | 200 if the database responds, else 503 |
| GET | `/api/me` | `{email, maxRetries, retentionDays, pollSeconds}` |
| GET | `/api/status` | `{}` when healthy, or `{outage, pausedUntil}` during an outage |
| GET | `/api/items` | All items, newest first. Items sent to aria2 carry `aria2: {state, files, active, queued, paused, complete, failed, missing, totalBytes, completedBytes, speed, error}` (6.3) |
| POST | `/api/items` | Section 5 |
| POST | `/api/items/retry-failed` | Relaunches every failed item whose key is not pending: `{relaunched: n}` |
| POST | `/api/items/{id}/retry` | 204; 404 unknown; 409 if not failed or if its key is already pending |
| POST | `/api/items/{id}/resend` | 204; 404 unknown; 409 if not done or if its key is already pending |
| DELETE | `/api/items/{id}` | 204; 404 unknown. Does not touch the AllDebrid account |

## 8. Web UI

- **Add downloads**: textarea for links; drop zone / file picker for `.torrent`, `.magnet`, `.txt`, `.list` files (multiple); per-entry feedback for rejected and duplicate entries.
- **List**: filter tabs (All / In progress / Done / Failed with counts), refreshed every 3 s. Each row shows kind, name, state badge, size, files sent/total, a progress bar while AllDebrid works; once sent, the badge follows aria2 (Downloading, Queued in aria2, Paused in aria2, Downloaded, Download failed) with a progress bar, speed, files downloaded and aria2's error; the last error with attempt count and next retry time, **Retry** (failed items only), **Resend** (done items only) and **Delete** buttons.
- **Retry all failed (n)** appears next to the filters when items have failed.
- During an outage a banner shows the cause and when processing resumes; affected rows say they are paused and no retry was used.
- If the Cloudflare session expires, API calls fail and a banner offers a reload.
- Follows the system light/dark preference.

## 9. Configuration

See the table in `README.md`. Required: `DEBRIDGE_ALLDEBRID_API_KEY`, and in the default auth mode `DEBRIDGE_CF_TEAM_DOMAIN` and `DEBRIDGE_CF_AUD`.

## 10. Known limits

- One shared queue for everyone the Access policy allows.
- Deleting an item or the cleaner does not delete the magnet from the AllDebrid account.
- Redirector/folder links and password-protected links are unsupported.
- A crash between aria2 accepting a file and the database recording it can send that single file twice.
- Verified against the live AllDebrid API for: auth, magnet listing, uploading a cached magnet, file tree, unlocking and the aria2 hand-off (aria2 itself was a recorder). Not exercised live: uncached magnets that must be polled, `.torrent` upload, hoster links and delayed links (covered only by fakes shaped after the SDK's types).
