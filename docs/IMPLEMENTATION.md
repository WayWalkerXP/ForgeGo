# forge — Implementation & Deployment Instructions

This guide covers building, configuring, deploying, testing, and operating the Go implementation of `forge`.

---

## 1. Prerequisites

### Native Host Builds
- **Go 1.26+** (`CGO_ENABLED=0` pure-Go build; no C compiler required for `forge` itself).
- **FFmpeg & ffprobe** on `PATH`:
  - `libfdk_aac` is used when compiled into `ffmpeg` (configured via `encoding.preferred_codec`).
  - `forge` automatically falls back to native `aac` (`encoding.fallback_codec`) if `libfdk_aac` is unavailable.
- Optional: `make` for convenience targets in [Makefile](../Makefile).

### Containerized Deployment
- **Docker Engine** with BuildKit enabled and **Docker Compose v2**.
- The included [Dockerfile](../Dockerfile) builds both a static `forge` binary and a `libfdk_aac`-enabled `ffmpeg` + `ffprobe` binary from Debian Bookworm (`non-free`).

---

## 2. Repository & Package Layout

```text
ForgeGo/
├── cmd/forge/                # CLI entrypoint: serve, tui, cli, run, version
├── internal/
│   ├── config/               # YAML/TOML config loader, FORGE_* env overrides, loop-guard validation
│   ├── secrets/              # Cross-platform API key store (OS keyring + AES-256-GCM fallback)
│   ├── store/                # Pure-Go SQLite (modernc.org/sqlite), WAL pools, embedded migrations
│   ├── identity/             # UUIDv7 FORGE_ID generator, partial SHA-256 fingerprint, FORGE_ID tag I/O
│   ├── media/                # ffprobe wrapper, encoding rules, ffmpeg M4B converter, safe tag I/O
│   ├── pipeline/             # Archive extract, scan, settle, convert, tag, atomic shelve, rollback
│   ├── jobs/                 # Multi-semaphore worker pool (ffmpeg/io/ai), scheduler, SSE EventBus
│   ├── audible/              # US/UK/AU/CA Audible catalogue client + SQLite TTL cache
│   ├── ai/                   # Dual-provider cleaner (OpenAI-compat + Gemini), validation, auto-apply
│   ├── api/                  # REST/JSON API, /api/events SSE stream, HTMX handlers, shared Go client
│   └── tui/                  # Gruvbox Bubble Tea TUI thin client over internal/api.Client
├── web/                      # go:embed static assets (vendored HTMX + SSE + Gruvbox CSS) & templates
├── docs/                     # Implementation and usage documentation
├── config.example.yaml       # Annotated configuration template
├── Dockerfile                # Multi-stage build with libfdk_aac ffmpeg
└── docker-compose.yml        # Self-hosted server Compose stack
```

### Key Architectural Guarantees
- **Single Self-Contained Binary:** Pure-Go SQLite (`modernc.org/sqlite`), embedded Go `html/template` views (4-tab workflow navigation, right-aligned live SSE Jobs status pill & Settings gear, and Library lens shell), and vendored `htmx.min.js` + `sse.js` are compiled into one binary with zero Node/JS build steps and zero runtime CDN dependencies.
- **SQLite WAL Concurrency:** File-backed databases open in WAL mode with a single-connection `BEGIN IMMEDIATE` writer pool and a bounded multi-connection `query_only(ON)` reader pool, plus `busy_timeout` and `foreign_keys(ON)`.
- **Immutable Media Identity:** Every tracked book receives a permanent UUIDv7 `FORGE_ID` written into its native container tag (`----:com.apple.iTunes:FORGE_ID` for M4B/MP4, `TXXX:FORGE_ID` for MP3, `FORGE_ID` Vorbis comment for FLAC/OGG) paired with a partial SHA-256 content fingerprint (first 1 MiB + last 1 MiB + duration + byte size). All mutable workflow state lives exclusively in SQLite.

---

## 3. Building from Source

### Local Binary
```bash
make build
# Produces: ./bin/forge
./bin/forge version
```

If running in an environment where repository directory ownership differs from the current user (preventing Git VCS stamping), pass `-buildvcs=false`:
```bash
CGO_ENABLED=0 go build -buildvcs=false -trimpath -o bin/forge ./cmd/forge
```

### Cross-Platform Release Binaries
```bash
make build-all
```
This compiles five static `CGO_ENABLED=0` binaries into `./dist/`:
- `dist/forge-linux-amd64`
- `dist/forge-linux-arm64`
- `dist/forge-darwin-amd64`
- `dist/forge-darwin-arm64`
- `dist/forge-windows-amd64.exe`

---

## 4. Configuration & Directory Setup

### Step 1: Create Configuration File
Copy [config.example.yaml](../config.example.yaml) to `~/.config/forge/config.yaml` (YAML and TOML are both supported), or point `FORGE_CONFIG` / `--config` at a custom path:

```bash
mkdir -p ~/.config/forge
cp config.example.yaml ~/.config/forge/config.yaml
```

Configuration resolution precedence (highest to lowest):
1. CLI flags (`--config`, `--log-level`, `--host`, `--port`, `--server`)
2. Environment variables prefixed with `FORGE_` (nested keys use `_`, e.g. `FORGE_SERVER_PORT=8484`, `FORGE_AI_AUTO_APPLY_THRESHOLD=0.92`), plus standard fallbacks `GEMINI_API_KEY`, `AUDIOBOOKSHELF_URL`, `AUDIOBOOKSHELF_API_KEY`, `AUDIOBOOKSHELF_LIBRARY_ID`, and `FORGE_SERVER_URL`
3. Config file (`~/.config/forge/config.yaml`, `./config.yaml`, or `--config` / `FORGE_CONFIG`)
4. Built-in defaults

### Step 2: Directory Layout & Safety Invariants
`forge` enforces strict directory loop guards at startup so it can never re-ingest its own outputs:
- `paths.output_dir` and `paths.archive_dir` **must not** equal or sit inside `paths.incoming_dir`, and must differ from each other.
- `paths.library_dir` (optional; Audiobookshelf watch root) **must not** overlap with or sit inside `incoming_dir` or `output_dir`, and vice versa.
- `paths.duplicates_dir` (optional; defaults to `<incoming_dir>/duplicates`) requires `library_dir` and **must not** equal or sit inside `library_dir`.
- **`library_dir` is never auto-created.** Create it explicitly before enabling shelving so a typo fails loudly rather than silently filling a parallel directory.

### Step 3: API Key & Secret Storage
API keys saved through the Settings UI or `PUT /api/settings` are never written to SQLite and never echoed back by `GET /api/settings`. `internal/secrets` automatically selects:
1. **OS Credential Store (`keyring`):** Windows Credential Manager, macOS Keychain, or Linux Secret Service (probed with a write/read/delete check at startup).
2. **AES-256-GCM Encrypted File (`encrypted_file`):** Automatic fallback for headless Linux servers and Docker containers:
   - Ciphertext: `<state_dir>/credentials/<name>.enc` (`0600`)
   - Master key: `<parent_of_state_dir>/forge-keys/credentials.key` (`0600`)
   - Keeping the key directory outside `state_dir` ensures backups of `state_dir` never bundle the decryption key alongside the ciphertext.

---

## 5. Deployment Options

### Option A: Docker & Docker Compose (Recommended for Servers)
The [Dockerfile](../Dockerfile) bundles `forge` with a `libfdk_aac`-enabled `ffmpeg` and runs as non-root UID/GID `1000`.

1. Prepare host directories (including an existing library directory):
   ```bash
   mkdir -p ./data/{incoming,output,archive,library,state,forge-keys}
   ```
2. Optional: create a `.env` file beside [docker-compose.yml](../docker-compose.yml) to override volume paths or pass AI settings:
   ```dotenv
   TZ=America/New_York
   FORGE_HOST_INCOMING=/srv/audiobooks/incoming
   FORGE_HOST_OUTPUT=/srv/audiobooks/converted
   FORGE_HOST_ARCHIVE=/srv/audiobooks/originals
   FORGE_HOST_LIBRARY=/srv/audiobooks/library
   FORGE_HOST_STATE=/srv/forge/state
   FORGE_HOST_KEYS=/srv/forge/forge-keys
   ```
3. Build and start:
   ```bash
   docker compose up -d --build
   ```
4. Verify health:
   ```bash
   curl -s http://127.0.0.1:8484/api/health
   ```

> **Note:** The first Docker build compiles FFmpeg 7.1.1 with `libfdk_aac` in an intermediate builder stage and takes a few minutes; subsequent rebuilds reuse Docker layer caching.

### Option B: Native Linux systemd Service
Install the built binary to `/usr/local/bin/forge`, place config at `/etc/forge/config.yaml`, and create `/etc/systemd/system/forge.service`:

```ini
[Unit]
Description=forge Audiobook Pipeline & Web UI
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=forge
Group=forge
ExecStart=/usr/local/bin/forge serve --config /etc/forge/config.yaml --host 0.0.0.0 --port 8484
Restart=on-failure
RestartSec=5s
TimeoutStopSec=15s

[Install]
WantedBy=multi-user.target
```

Enable and start:
```bash
sudo systemctl daemon-reload
sudo systemctl enable --now forge
sudo journalctl -u forge -f
```

#### Shared `incoming_dir` Permissions (`setgid` + Default POSIX ACLs)
When `forge` runs under a dedicated service account (e.g., `forge`) while you transfer multi-file audiobook folders into `incoming_dir` as your own user over SFTP, WinSCP, or `scp`, the service account must have **write permission on every uploaded subfolder itself** — not just on `incoming_dir`. On Linux, both `rename(2)` across directories (updating `..`) and unlinking tracks during cross-filesystem archival into `archive_dir` fail with `permission denied` if an uploaded subfolder lands as `0755` (`rwxr-xr-x`) owned by another user.

Setting `setgid` (`2775`) alone only inherits the shared group; an SSH/SFTP session with a `0022` umask still strips group write (`2755`). Pair `setgid` with **default POSIX ACLs** so both existing and future files/subfolders automatically grant full access to the `forge` service account and shared group (replace `forge` and `developers` with your service user and group):

```bash
sudo chgrp -R developers /path/to/incoming
sudo chmod -R ug+rwX /path/to/incoming
sudo find /path/to/incoming -type d -exec chmod 2775 {} +

# Grant the forge service user & shared group rwx on existing and newly created entries
sudo setfacl -R -m u:forge:rwx -m g:developers:rwx /path/to/incoming
sudo setfacl -R -d -m u:forge:rwx -m g:developers:rwx /path/to/incoming
```

- **Pre-flight Writability Guard:** Before invoking `ffmpeg` conversion or archive extraction, `forge` probes write/move permissions on the incoming source (including every nested folder), `output_dir`, `archive_dir`, and the target ancestor under `library_dir` (`internal/pipeline/preflight.go`). If permissions are missing, the book fails fast in `<1ms` with an actionable error instead of wasting an encode or leaving untagged `.m4b` files stranded in `output_dir` or partial copies in `archive_dir`. If archiving still fails mid-run (for example, disk full), `forge` removes the untagged output file so SQLite and disk remain cleanly in sync.

### Option C: macOS / Windows Workstation
1. Install `ffmpeg` (Homebrew `brew install ffmpeg` on macOS, or `winget install Gyan.FFmpeg` / Scoop on Windows).
2. Run `forge serve --config <path>` locally, or point `forge tui --server http://<server-ip>:8484` and `forge cli --server http://<server-ip>:8484` at a remote Linux/Docker `forge` server.
3. API keys entered in the local Settings UI are stored in macOS Keychain or Windows Credential Manager automatically.

---

## 6. Database Migrations, Backups & Maintenance

- **Automatic Embedded Migrations:** `forge` runs embedded SQL migrations (`internal/store/migrations/*.sql`) inside `BEGIN IMMEDIATE` transactions on startup. Current schema is `v14` (`0001_initial.sql` through `0014_series_tracking.sql`). If a database is newer than the binary, `forge` refuses to downgrade (`ErrSchemaNewer`).
- **Safe Backups:** Because SQLite runs in WAL mode, back up `<state_dir>/forge.sqlite3` using SQLite's online backup API (`sqlite3 forge.sqlite3 ".backup '/backup/forge.sqlite3'"`) or while the service is stopped.
- **Key Separation:** Keep `<parent_of_state_dir>/forge-keys/credentials.key` backed up separately from `state_dir`.

### Incoming Single-File Uploads & Reverse-Proxy Notes
- The Incoming Web UI includes an **Upload** modal backed by `POST /api/incoming/upload`, which streams single-file audiobooks (`.m4b`, `.m4a`, `.mp3`, `.flac`, `.ogg`, `.opus`, `.aac`) directly to disk via `r.MultipartReader()` into a hidden `<incoming_dir>/.upload-<uuid>.part` file, auto-suffixes collisions (`Book (1).m4b`), atomically places the completed file, and runs `incoming_sync`.
- `forge serve` extends per-request HTTP read/write deadlines via `http.ResponseController` as upload chunks arrive so 1–2+ GB transfers do not time out in Go. If running behind a reverse proxy (Nginx, Caddy, Traefik, Cloudflare), ensure request body size limits and proxy timeouts allow large transfers (for example in Nginx: `client_max_body_size 4G;`, `proxy_request_buffering off;`, and generous `proxy_read_timeout` / `proxy_send_timeout`).
- Multi-file incoming folder books expose a **Track & Chapter Editor** (`GET /ui/incoming/{id}/tracks`, `POST /api/incoming/{id}/tracks`) that stages track ordering and chapter titles in SQLite (`incoming_track_overrides`) and applies them non-destructively during FFmpeg M4B conversion.
- **Library Health & Batch Normalization:** The Library **Health** lens (`?lens=health`) reads cover, chapter, and track counts cached in SQLite (backfilled automatically via pure-Go MP4 `moov` inspection on `SyncLibrary` without spawning `ffprobe`) and computes **Path Drift** purely in-memory against `naming.go` rules. Batch Author/Series/Narrator renames execute asynchronously through `library_batch_normalize` jobs (`internal/jobs`) with per-book pre-flight writability checks, pure-Go MP4 tag writes, collision-safe canonical moves, empty-parent pruning strictly below `library_dir`, `operations_log` recording (`normalize` / `normalize_failed`), and per-book fault isolation.
- **Retroactive Duplicate Scanner, Disposition & Rationale Dataset (Stages 4A, 4B & 4C):** The Library **Duplicates** lens (`?lens=duplicates`, distinct from the **Holding → Duplicates** directory view) runs an asynchronous `library_duplicate_scan` job across shelved books in SQLite using Tier 1 deterministic matching (`exact_fingerprint`, `exact_asin`, `exact_author_title`) and Tier 2 blocked fuzzy title/author + runtime-delta matching with Stage 4C guardrails (explicit volume/book/part/trailing-sequel veto, substantive subtitle preservation, ambiguous hub pruning + pairwise cluster compatibility, and Dramatized / Full-Cast vs. Standard edition detection), persists candidate groups with automatic **Recommended Keep** scoring into `duplicate_groups` / `duplicate_group_members`, and skips pairs in `duplicate_ignored_pairs`. Stage 4B adds immediate, pre-flight-checked disposition actions (`MoveDuplicateLoserToHolding` → `Holding → Duplicates` / `duplicates_dir`, never `archive_dir`; confirmed `DeleteDuplicateLoser`; `TransplantDuplicateAndDispose` pulling metadata/cover onto the kept copy + canonical `naming.go` re-pathing; `SwapDuplicateGroupRecommended`; and `Ignore`/`Un-ignore` management) with `duplicate_resolve` audit entries in `operations_log`. Stage 4C adds a rationale dialog (`reason_category`, `reason_note`) and immutable scanner `context_json` snapshot capture on `duplicate_ignored_pairs`, exportable as JSONL or JSON via `GET /api/duplicates/ignored/export`.
- **Series Lens — Offline Gaps & Audible Watchlist Diff (Stages 5 & 6):** The Library **Series** lens (`?lens=series`, completing the 4-lens bar `All Books | Series | Duplicates | Health`) groups shelved books offline from SQLite using normalized series keys (`internal/seriesseq` / `internal/pipeline/series_parse.go` + `internal/store/series.go`). The sequence parser handles standard integers (`1`, `03`, `Book 2`, `Vol. 4`, `#5`, `2 of 5`), omnibus/box-set ranges (`1-3`, `1–3`, `Books 1-3`, `1 to 3`, `1, 2, 3`, `1-3, 4`), fractional novellas & prequels (`0`, `0.5`, `1.5`, `2.5`, excluded from integer gap alerts), duplicate editions, and unnumbered entries, computing missing integer slots across `1..max_int`. Stage 6 (`0014_series_tracking.sql`: `series_watch`, `series_catalog_entries`, `series_ignored_entries`; `internal/audible/series.go`; `internal/pipeline/series_sync.go`) layers polite, cached Audible catalog tracking on top: ASIN-first series ID resolution with name+author fallback and manual `audible_series_id` override/reset, paginated batch hydration (20 ASINs/request) with `MinRequestInterval` pacing (`200ms` default) and SQLite `audible_cache` + `12h` sync TTL, background `series_catalog_sync` jobs (`Check Watched` for `watched = 1` with per-series fault isolation + on-demand `Check Now`), diffing by ASIN / covered sequence slot / omnibus coverage / normalized title (suppressing box sets when all constituent books are owned and seamlessly replacing generic `Missing: Book N` rows with rich Audible entries), `UPCOMING` release detection, and per-entry `Ignore` / `Un-ignore`.
- **Article-Ignoring Title & Series Sorting (`internal/store/sort.go`):** Sorting by **Title** or **Series** across Incoming, Library (`All Books`, `Series` Name A–Z/Z–A, `Health` Audit Issues, and `Health → Normalize Entities → Series`), and Holding ignores a single leading English article (`"A "`, `"An "`, `"The "`, case-insensitive, requiring a trailing space) with shared Go/SQLite parity, deterministic original-value tie-breaking (`"Stand"` before `"The Stand"` in ASC, reversed in DESC), and blank-last precedence before `LIMIT/OFFSET`. Author and Narrator sorts, displayed text, embedded tags, canonical `naming.go` paths, and `series_key` identifiers are never modified.

---

## 7. Running Tests & Verification

```bash
# Static analysis
go vet ./...

# Full unit + integration test suite (offline, mocked HTTP, real local ffmpeg/ffprobe)
go test -count=1 ./...

# Concurrency & race detector verification (WAL stress, multi-semaphore pool, SSE)
go test -race -count=1 ./...
```

### Opt-in Live Local AI Integration Test
To validate model discovery (`ListModels`) and structured JSON proposals (`Propose`) against a live OpenAI-compatible server:

```bash
FORGE_TEST_AI_BASE_URL="http://127.0.0.1:8081/v1" \
FORGE_TEST_AI_MODEL="qwen2.5-14b-instruct" \
FORGE_TEST_AI_API_KEY="<your-api-key>" \
go test -tags=integration -v -run TestLiveLocalOpenAICompatAdapter ./internal/ai
```
