# forge — Usage Guide

`forge` ingests, normalizes, converts, tags, and shelves audiobooks with an immutable `FORGE_ID`, full operation history/rollback, optional dual-provider AI metadata cleanup, and three synchronized interfaces — **Web UI**, **Bubble Tea TUI**, and **Headless CLI** — all backed by one single binary.

---

## 1. Quick Start

1. **Start the daemon (HTTP/JSON API, SSE stream, and embedded Gruvbox Web UI):**
   ```bash
   forge serve --config ~/.config/forge/config.yaml
   ```
   By default it listens on `http://127.0.0.1:8484` (override with `--host 0.0.0.0 --port 8484` for LAN access).

2. **Open the Web UI:** visit `http://127.0.0.1:8484` in your browser.

3. **Connect the Bubble Tea TUI** (from the same host or another machine on your LAN):
   ```bash
   forge tui --server http://127.0.0.1:8484
   ```

4. **Check status or run headless CLI commands:**
   ```bash
   forge cli status
   forge cli scan
   ```

---

## 2. How the Deterministic Pipeline Works

Drop new audiobooks (single `.m4b`/`.m4a`/`.mp3`/`.flac`/`.ogg`/`.opus`/`.aac` files, multi-track folders, or `.zip`/`.tar`/`.tar.gz`/`.tgz` archives) into `paths.incoming_dir`, or upload single-file books directly from the **Incoming** Web UI **Upload** button.

### Uploading & Transferring Books into `incoming_dir`
- **Single-File Books (Web UI Upload):** Click **Upload** in the Incoming toolbar to drag-and-drop one or more single-file audiobooks (`.m4b`, `.m4a`, `.mp3`, `.flac`, `.ogg`, `.opus`, `.aac`). Files stream sequentially via `POST /api/incoming/upload` directly to disk as the `forge` service user, auto-suffix filename collisions (`Book (1).m4b`), and index automatically on completion.
- **Multi-File Folder Books via WinSCP (Recommended Settings):**
  1. Use the **`SFTP`** file protocol (rather than legacy `SCP`) in your WinSCP site/session settings so preserving timestamps does not force legacy `scp -p` permission overwrites.
  2. Open **Options → Preferences → Transfer → Default → Edit…** (or **Transfer Settings** in the upload dialog):
     - **With `setgid` + default POSIX ACLs configured on `incoming_dir` (recommended — see [IMPLEMENTATION.md](IMPLEMENTATION.md)):** **Uncheck `Set permissions`**. Leaving it off lets Linux apply the directory's default ACL (`u:forge:rwx, g:developers:rwx`) automatically without WinSCP sending a `chmod` that masks out group write (`r-x`).
     - **Without POSIX ACLs (explicit WinSCP permissions):** **Check `Set permissions`**, enter octal **`0664`** (`rw-rw-r--`), and **check `Add X to directories`** so uploaded files land as `0664` and folders land as `0775` (`rwxrwxr-x`, group-writable when `incoming_dir` uses `setgid` `2775`).
- **Multi-File Folder Books via CLI (`scp` / `rsync`):**
  - Avoid `scp -p`, which preserves local `0755` modes and overrides Linux default ACL masks.
  - Use plain `scp -r` (without `-p`), or `rsync -rt --chmod=Dug=rwx,Fug=rw <local-folder> user@host:/path/to/incoming/`.
- **Pre-Flight Permission Guard:** When you click **Run Ready**, `forge` verifies write/move permissions on the incoming folder and destination directories *before* starting `ffmpeg`. If a transferred folder lacks write permission for the `forge` service account, the job fails immediately without encoding or modifying your staged metadata/chapter edits — fix ownership/permissions (`chown`/`chmod`) and click **Run Ready** again.

When a pipeline run executes (`forge run`, Web UI **Run Pipeline**, or TUI `R`), `forge` performs these steps deterministically:

1. **Safe Archive Extraction:** Extracts supported archives into collision-safe folders inside `incoming_dir` (rejecting Zip-Slip traversals, symlinks, and oversized entries) and moves the processed archive into `archive_dir`.
2. **Scan:** Discovers single-file books and multi-track folders while ignoring hidden dotfiles, `duplicates/`, and in-progress files (`*.tmp.*`, `*.part.*`, `*.partial.*`, `*.forge-tmp.*`).
3. **Settle Guard:** Samples file size and mtime, waits `safety.settle_seconds`, re-samples to ensure files are not actively changing, and checks `safety.min_age_seconds` to catch stalled transfers. (Bypass with `--skip-settle` on attended runs.)
4. **Probe (`ffprobe`):** Reads duration, bitrate, channels, codec, chapters, and embedded artwork streams.
5. **Identity (`FORGE_ID` + Fingerprint):**
   - Reads an existing `FORGE_ID` tag if present.
   - If tags were stripped, attempts to match an existing book by partial SHA-256 content fingerprint (first 1 MiB + last 1 MiB + duration + byte size).
   - Otherwise mints a new UUIDv7 `FORGE_ID`.
6. **Duplicate `FORGE_ID` Conflict Check:** If the same `FORGE_ID` already exists at another live path (for example, already shelved in `library_dir`), `forge` refuses to overwrite it, sets the incoming copy aside in `duplicates_dir`, and records a `duplicate_conflicts` entry in SQLite.
7. **Convert (`ffmpeg`):**
   - Multi-track folders and non-M4B formats convert to chaptered `.m4b` in `output_dir` (preserving embedded cover art and chapters), using `libfdk_aac` with automatic fallback to `aac`.
   - Standard narration downcodes stereo to mono capped at `encoding.max_bitrate_kbps` (default `64k`). Full-cast / dramatised productions (e.g., GraphicAudio) preserve stereo.
   - `remux` converts into `.m4b` at the source bitrate and channel count (stream-copying when already AAC).
   - Original source files are moved to `archive_dir` — never deleted.
8. **Safe Tag Write:** Stamps `FORGE_ID` and metadata onto the output via copy → write → verify → atomic rename (`safety.safe_tag_writes: true`), logging `before_json` / `after_json` to `operations_log`.
9. **Atomic Shelve (Strict One-M4B-Per-Folder Gate):** When `paths.library_dir` is configured, moves the `.m4b` atomically (hard link + unlink, or verified exclusive copy across filesystems) into the templated library path and logs the move to `operations_log`. ForgeGo **never** appends `(2)` inside an occupied `library_dir` book folder: if the target folder already contains an audiobook on disk (even an unsynced one) or matches a shelved Library book, the incoming copy is held as `Duplicate` so you can compare, sample, upgrade, or disambiguate it first.

### Naming Templates
Configured under `naming:` in `config.yaml`:

```yaml
naming:
  shelf_template: "<author>/<series>/<series_part> - <album>"
  filename_template: "<album> (<year>) [<asin>]"
```

Available placeholders: `<author>`, `<album>`, `<title>`, `<subtitle>`, `<series>`, `<series_part>` (zero-padded to 2 digits), `<narrator>`, `<asin>`, `<year>`, `<publisher>`, `<language>`, `<genre>`.

- Bracketed runs whose tags are empty are dropped whole (`(<year>)` → nothing, not `()`).
- Orphaned punctuation adjacent to empty tags is trimmed (`<series_part> - <album>` → `<album>` for standalone books).
- Empty directory segments in `shelf_template` are omitted (no empty series folder for standalone books).
- Illegal Windows/SMB characters in tag values (such as `:` in `Space: 1969`) are normalized to `_`.

---

## 3. Web UI Guide (Gruvbox HTMX)

The Web UI is served at `http://<host>:<port>/` with a **Gruvbox Dark** default and a **Theme** button in the top bar for Gruvbox Light. Live updates stream automatically over `/api/events` (SSE).

### Top Bar Controls
- **Primary Workflow Tabs:** `Incoming`, `Library`, `Review` (pending proposal badge), and `Holding` (combined `archive_dir` + `duplicates_dir` item count, all updated live via SSE).
- **Right-Aligned Actions & Utilities:** `Scan Incoming`, `Run Ready`, live **Jobs** status pill (calm `Idle` vs pulsing `N active`, linking to `/jobs`), **Settings** gear icon (linking to `/settings`), `Theme` (Gruvbox Dark/Light toggle), and SSE connection indicator.

### Views & Keyboard Shortcuts
1. **Incoming (`/`) & Library (`/library`):**
   - **Library Lens Bar:** Single-row segmented lens switcher inside the Library toolbar (**All Books** `?lens=all` | **Series** `?lens=series` | **Duplicates** `?lens=duplicates` | **Health** `?lens=health`) while keeping `#mini-player` outside swapped regions so playback continues uninterrupted.
   - **Library Series Lens (`?lens=series` — Offline Gaps & Audible Watchlist Diff):**
     - Groups active shelved books with a non-empty `Series` tag from SQLite, parsing standard integers (`1`, `03`, `Book 2`, `Vol. 4`, `#5`, `2 of 5`), omnibus/box-set ranges (`1-3`, `1–3`, `Books 1-3`, `1 to 3`, `1, 2, 3`, `1-3, 4` covering every slot in the range with zero false gaps), `.5` novellas and `0` prequels (excluded from integer gap alerts), duplicate editions, and unnumbered entries.
     - Filter chips with live counts (**All Series**, **Watched**, **Missing / New Releases**, **Has Gaps**, **Complete**), search by series name or contributing author, sort (**Name A–Z**, **Name Z–A**, **Most Gaps**, **Owned Count** — ignoring leading `"A"`, `"An"`, `"The"` articles), **Check Watched** button (runs a polite background `series_catalog_sync` job over watched series only, honoring a 12h freshness TTL and isolating per-series errors), and visibility toggles (**Show .5 / 0 novellas & prequels**, **Show box sets / omnibuses**, **Show ignored**).
     - Each series row has an inline **Watch / Unwatch** toggle plus local gap and Audible status badges (`N missing on Audible`, `N upcoming`, `⚠ Sync error`).
     - Clicking any series row lazy-loads its Audible status strip (linked Audible Series ASIN, last-checked timestamp, **Override ID** / **Reset**, and on-demand **Check Now** even for unwatched series) followed by owned books interleaved in sequence order with local **`Missing: Book N`** slots and rich unowned Audible catalog entries (**`Missing`** or **`UPCOMING`** badge, narrator, runtime, release date, outbound **`Audible ↗`** link, and one-click **`Ignore`** / **`Un-ignore`**). Owned omnibuses automatically cover their individual Audible books, Audible box sets are suppressed when all constituent books are owned, and editing a book via **`Edit`** refreshes the expanded series inline while keeping **`#mini-player`** uninterrupted.
   - **Library Duplicates Lens (`?lens=duplicates` — Retroactive Scanner & Disposition):**
     - Distinct from the **Holding → Duplicates** view (which manages files set aside in `duplicates_dir`), the Library **Duplicates** lens scans active shelved books in `library_dir` via a background `library_duplicate_scan` job (**Run Scan** button).
     - Filters groups by **All**, **Exact / ASIN** (Tier 1: identical fingerprint, matching ASIN, or exact normalized Author + Title), **Fuzzy** (Tier 2: stripped subtitle/edition/series-prefix matching weighted by runtime delta, flagging large runtime deltas for abridged/alternate-narrator/omnibus review), and **Ignored (N)** (pairs marked **Not Duplicates**, with one-click **Un-ignore**).
     - Displays side-by-side comparison cards with automatic **★ Recommended Keep** scoring (`M4B > MP3/multi-file > chaptered > higher bitrate > cover/metadata`), runtime delta %, **▶ Sample** audio playback, **Inspect…** (`book_modal`), and immediate inline HTMX disposition controls (with pre-flight writability checks, empty-parent pruning below `library_dir`, and `operations_log` audit entries):
       - **Move to Holding (Duplicates):** Primary safe action — moves the losing copy to **Holding → Duplicates** (`duplicates_dir`, never `archive_dir`) with collision-safe naming, links it to the kept winner for Holding comparison, removes the disposed SQLite row, and reconciles 2- or 3+ copy groups (revertible from `/jobs`).
       - **Pull Metadata/Cover… (Transplant):** Opens a side-by-side comparison modal to pull metadata (fill blanks or overwrite) and/or cover art from the other copy onto the kept audio, rewrites embedded tags/cover, moves the kept copy to its canonical `naming.go` path, and disposes of the other copy (default: Holding → Duplicates, or confirmed permanent delete).
       - **Delete…:** Opens the permanent delete confirmation modal before deleting the losing file/folder from disk and SQLite.
       - **Set as Keep:** Swaps which copy in the group is treated as the kept winner.
       - **Not Duplicates** / **All Not Duplicates** / per-member **Not Duplicate:** Opens a compact rationale dialog with 7 one-click preset chips (`Different Book in Series`, `Dramatized / Full Cast vs. Standard`, `Different Narrator`, `Abridged vs. Unabridged`, `Omnibus vs. Single`, `Spin-off / Different Edition`, `Other`) and an optional free-text note (`Enter` to save, `Esc` to cancel, blank quick-dismiss allowed). Saves canonical pairs (`book_id_a < book_id_b`) plus an immutable `context_json` scanner snapshot to `duplicate_ignored_pairs`, displays saved rationales in **Ignored (N)** alongside **Un-ignore** and **Export JSONL**, and excludes ignored pairs from all future scans. Groups mixing dramatized/full-cast editions (`GraphicAudio`, `Full Cast`, `Soundbooth Theater`, `Radio Drama`) with standard narration display a clear **DRAMATIZED / FULL CAST VS STANDARD** warning badge.
   - **Library Health Lens (`?lens=health`):**
     - **Audit Issues (Read-Only):** Compact filter chips with live counts for **Missing Cover**, **Non-M4B / Multi-file**, **Unchaptered M4B**, **Missing Narrator**, **Missing Series**, **Sparse Metadata** (missing ASIN, year, author, title, or series `#`), and DB-driven **Path Drift** (comparing stored SQLite paths against `naming.go` rules with zero library disk walks). Each row shows compact reason pills (`no cover`, `0 ch`, `no narrator`, `no series`, `no asin`, `no year`, `drift`, etc.) while reusing the dense book table, pagination, edit modal, and sampling player. (Run **Sync Library** once after upgrading to backfill cover/chapter flags for pre-existing rows.)
     - **Normalize Entities (Batch Rename / Merge):** Switch between **Authors**, **Series**, and **Narrators**, filter or show near-duplicate variant clusters (normalizing case, punctuation, whitespace, apostrophes, `&`, and initial spacing such as `"J.R.R. Tolkien"` vs `"J. R. R. Tolkien"`), multi-select source names, enter the canonical target name, and review the exact affected-book & move preview before running. Executes as a background `library_batch_normalize` job (streaming live progress to the header **Jobs** pill) with per-book pre-flight writability checks, embedded tag writes, collision-safe canonical moves, empty-parent pruning strictly below `library_dir`, `operations_log` audit entries (with one-click **Revert**), and per-book fault isolation.
   - Information-dense `26px` monospace table (`FORGE_ID` prefix, status badge, author, title, series, format, duration, ASIN, and per-book **▶** sampling player, **Edit**, **Audible**, and **AI** actions).
   - **Audiobook Sampling Player (`▶`):** Streams audio over HTTP Range requests (`GET /api/audio/{id}`) with `-15s` / `+15s` skip and `1x` / `1.5x` / `2x` speed controls. Opens in a floating Document Picture-in-Picture window when supported, or falls back to a persistent bottom-right mini-player that stays active across table updates and metadata edits.
   - **Single-File Upload Modal (`Upload` on Incoming):** Drag-and-drop or browse for one or more single-file audiobooks (`.m4b`, `.m4a`, `.mp3`, `.flac`, `.ogg`, `.opus`, `.aac`). Files stream sequentially with per-file progress bars, reject folder drops and unsupported extensions inline, auto-suffix filename collisions instead of overwriting, and refresh the Incoming table automatically.
   - **Folder Book Track & Chapter Editor (Incoming):** Multi-file incoming folder books display a clickable Title with a subtle **`N tracks`** badge (highlighted when overrides are staged). Clicking opens a dense modal (`Filename` | `Track #` | `Chapter Title` | `Duration` | `Play`) with per-track **`▶`** preview into the mini-player and one-click helpers (**Auto-number 1..N**, **Fill titles from filenames**, **Number as Chapter 1..N**, **Reset to detected**). Overrides are staged non-destructively in SQLite, reconciled against disk before conversion, and applied when FFmpeg builds the final `.m4b` chapters.
   - **Duplicate Comparison, Quality Upgrades & Folder Disambiguation:** Clicking an orange **Duplicate** pill on Incoming opens a side-by-side comparison modal showing codec, bitrate/channels, chapter count, duration delta, file size, target shelf folder, and **`▶ Sample`** buttons for both the Library and Incoming copies:
     - **Replace Library Copy (Upgrade):** Moves the retired Library `.m4b` safely to `archive_dir` (manageable in the Archive tab) and queues the Incoming copy for clean shelving at the canonical path. Includes checkboxes to **Copy curated metadata & cover from Library copy** and **Keep source bitrate & channels** (`preserve_bitrate`, skipping the default `64k` downcode).
     - **Keep Both (Separate Folder):** Appends a folder disambiguator suffix (e.g. `(Ray Porter)`, `(GraphicAudio)`, `[ASIN]`) to the leaf ABS book directory (with one-click chips or inline **Edit Metadata…**) and validates that the resulting folder is unoccupied so each book keeps strictly one `.m4b` and `.forge_id` per folder.
     - **Keep Library (Move Incoming to Duplicates):** Sets the incoming copy aside in `duplicates_dir`.
   - Instant field-scoped filter/search via HTMX without page reloads: choose **All fields** (default) or target a single column (`Author`, `Title`, `Subtitle`, `Series`, `Narrator`, `ASIN`, `Path / File`, `FORGE_ID`) via the search dropdown on Incoming and Library.
   - **Pagination (`250` per page):** Incoming, Library, and Archive paginate at `250` rows per page with First/Prev/Next/Last buttons and a direct page jump box in the toolbar while preserving your current page across modal edits and SSE refreshes.
   - **Keyboard Shortcuts (`Keys` / `?`):** Click the **Keys** button in the toolbar (or press `?`) to open the shortcuts popup (`/` search, `[`/`]` page, `j`/`k` select, `Esc` close).
2. **Review Inbox (`/review`):**
   - Split-pane view: unacknowledged pending and auto-applied proposals on the left with confidence color coding (green `>= 90%`, yellow `70–89%`, red `< 70%`), per-item **`✕`** dismiss buttons, and a **`Clear Resolved`** toolbar button to clear all resolved (`auto_applied`, `approved`, `rejected`, `reverted`) items in one click without deleting audit history.
   - Right pane shows reasoning, prompt version, side-by-side **Current vs. Editable Proposed** field diffs, and action buttons (including **Acknowledge & Clear** for resolved items).
   - Shortcuts: `j` / `k` next/previous proposal, `a` Approve & Apply (including any inline edits you typed), `r` Reject, `u` Revert an applied proposal, `d` Acknowledge & Clear.
3. **Jobs & History (`/jobs`):**
   - **Live Job Queue:** Real-time SSE progress bars (`queued`/`running`/`done`/`failed`/`cancelled`), per-book progress, `Started` / `End` / live `Duration`, error details, and **Cancel** buttons.
   - **Operations History:** Audit trail of every `tag_write`, `move`, `convert`, `ai_apply`, `normalize`, `normalize_failed`, `duplicate_resolve`, and `revert` operation with one-click **Revert** on revertible mutations (permanent deletes are recorded for audit without a Revert button).
4. **Holding (`/holding`, alias `/archive`):**
   - Segmented two-lens workspace (**Archive** `?lens=archive` for `paths.archive_dir` | **Duplicates** `?lens=duplicates` for `paths.duplicates_dir` / `<incoming_dir>/duplicates`) keeping `#mini-player` outside swapped regions so playback continues across lens switches.
   - Lists converted originals / retired library copies (`Archive`) or set-aside incoming duplicates (`Duplicates`) alongside their matched shelved Library book.
   - Confirms on-disk existence of the shelved copy (**✓ Shelved** / **Missing on Disk** / **Not Shelved**) and verifies `.m4b` container integrity via pure-Go ISO-BMFF structural checks (**✓ Valid M4B** / **✕ Invalid M4B**).
   - Provides a leftmost **Reviewed** (`○`/`✓`) toggle persisted per lens in SQLite with a scoped **Delete Reviewed** toolbar button for batch cleanup, per-row **▶** playback (shelved `.m4b` or direct holding audio sample), side-by-side **Compare** modal (live tags, cover art resolution, codec/bitrate/channels, chapters, duration, file size, and **▶ Play Shelved** / **▶ Sample** buttons for both copies), and per-row **Delete** to remove only the copy in `archive_dir` or `duplicates_dir` once verified.
5. **Settings (`/settings`):**
   - Enable/disable AI cleanup, choose active and fallback providers (`local` OpenAI-compatible and/or `gemini`), and tune `auto_apply_threshold`.
   - Enter endpoint URL + API key, then click **Fetch Models** to query the live `/v1/models` or Gemini `/v1beta/models` endpoint and choose a model from the populated dropdown.
   - Shows which cross-platform secret backend (`keyring` or `encrypted_file`) holds your API keys, with a **Clear** button to remove saved keys.
   - Edit the **Metadata Cleanup Prompt Policy** directly; saving creates a new immutable revision in SQLite (`metadata_cleanup:v1`, `v2`, …) without affecting the enforced JSON response schema.

---

## 4. Bubble Tea TUI Guide

Launch the Gruvbox terminal client against a running `forge serve` daemon:

```bash
forge tui --server http://127.0.0.1:8484
```

You can also export `FORGE_SERVER_URL=http://<host>:8484` to avoid passing `--server` each time.

### TUI Keybindings
| Key | Scope | Action |
| --- | --- | --- |
| `1` / `2` / `3` | Global | Switch between Library, Review Inbox, and Jobs & History |
| `Tab` / `Shift+Tab` | Global | Cycle tabs |
| `r` | Global | Force refresh from daemon |
| `s` | Global | Enqueue a scan job |
| `R` | Global | Enqueue a full pipeline run |
| `q` / `Ctrl+C` | Global | Quit TUI |
| `/` | Library | Live search filter (`Enter` or `Esc` to exit search) |
| `j` / `k` or `↑` / `↓` | All tabs | Move selection cursor |
| `c` | Library | Queue AI cleanup for selected book |
| `a` | Review Inbox | Approve & apply selected pending proposal |
| `x` | Review Inbox | Reject selected pending proposal |
| `u` | Review / History | Revert applied AI operation or selected history operation |
| `Space` / `h` / `l` | Jobs & History | Toggle focus between Job Queue and Operations History |
| `x` | Jobs Queue | Cancel selected queued/running job |

Any change performed in the Web UI or CLI pushes an SSE event that updates the TUI automatically.

---

## 5. Headless CLI Reference

### Global Flags
- `--config <path>`: Explicit YAML or TOML config file.
- `--log-level <debug|info|warn|error>`: Override log verbosity.
- `--server <url>`: Target `forge serve` base URL (overrides `FORGE_SERVER_URL` and `server.host`/`server.port`).

### Subcommands
```bash
# Start HTTP/SSE daemon and embedded Web UI
forge serve [--host 0.0.0.0] [--port 8484]

# Launch Bubble Tea TUI client
forge tui [--server http://127.0.0.1:8484]

# Run a one-shot deterministic pipeline pass locally
forge run [--skip-settle] [--no-shelve]

# Print embedded version, commit, and build timestamp
forge version
```

### `forge cli` Subcommands
All `forge cli` commands talk to a running `forge serve` daemon when reachable, or fall back cleanly to local SQLite when `--local` is passed (or when no daemon is running and `--server` was not forced). Pass `--json` on any `forge cli` command for machine-readable JSON output.

```bash
# Show database/daemon health and book/proposal/job counts
forge cli status [--local] [--json]

# Trigger scan on daemon (or scan incoming_dir locally with --local)
forge cli scan [--local] [--json]

# List, approve, or reject AI proposals
forge cli review [--status pending|auto_applied|approved|rejected|reverted|""] [--json]
forge cli review --approve <proposal-id>
forge cli review --reject <proposal-id>

# Revert a recorded operation by ID
forge cli revert <operation-id> [--local] [--json]
```

---

## 6. AI Cleanup & Audible Metadata Lookup

### Dual-Provider AI Behavior
- **Local / OpenAI-Compatible (`local`):** Targets `/v1/chat/completions` (Ollama, llama.cpp, vLLM, Open WebUI) with `response_format: { "type": "json_object" }`.
- **Gemini (`gemini`):** Targets Gemini `generateContent` with native `responseSchema` enforcement (`x-goog-api-key` header).
- **Validation & Repair Retry:** Every proposal is strictly validated (confidence in `0.0–1.0`, matching `forge_id`, non-blank author/title/album, valid year/ASIN, no control chars or path traversal). Invalid output triggers a repair retry (and optional fallback provider) before gracefully routing the book to `pending_review`.
- **Auto-Apply Threshold:** Proposals with `confidence >= ai.auto_apply_threshold` (default `0.90`) auto-apply via `pipeline.ApplyTagPatch`, stamp `operations_log` with `source="ai"` and `operation="ai_apply"`, and remain one-click revertible. Lower-confidence proposals land in `pending_review` without modifying files.

### Audible Marketplace Rules
- Supported English marketplaces: **`us`** (default), **`uk`**, **`au`**, and **`ca`**.
- Results are cached in SQLite (`audible_cache`) for `audible.cache_ttl` (default 30 days) with automatic `429`/`Retry-After` backoff.
- If a file carries an `AUDIBLE_LOCALE` tag outside those four countries (for example `germany`), `forge` refuses to silently query a foreign storefront and surfaces a warning asking whether to retry against the US marketplace (`allow_us_fallback=true`).

---

## 7. Reversibility & Rollback

Every mutation writes `before_json` and `after_json` snapshots to `operations_log`:
- **`tag_write` / `ai_apply`:** Restores every previous tag value on disk via safe copy-verify-rename and syncs SQLite book metadata.
- **`move` (shelve):** Atomically moves the file back to its pre-shelve path, cleans up empty library directories, and restores previous SQLite `relative_path` and `disposition`.
- **`convert`:** Restores the archived original from `archive_dir` back to `incoming_dir` and removes the converted output.
- **`normalize`:** Restores the book's previous embedded tags and moves the file back to its pre-normalization path (pruning any empty canonical folders left behind).
- **`duplicate_resolve`:** Restores losers moved to **Holding → Duplicates** back to their original library path & SQLite record, and for metadata/cover transplants also restores the winner's previous tags and disk path (permanent deletions are logged for audit and cannot be reverted).

Reverting stamps `reverted_at` on the original record (preventing double-revert) and appends a new `operation="revert"` audit entry.

---

## 8. REST & SSE API Reference

All JSON endpoints live under `http://<host>:<port>/api`:

| Method & Path | Purpose |
| --- | --- |
| `GET /api/health` | Service health, SQLite journal mode, schema version, secret backend |
| `GET /api/books` | List books (`?q=`, `?field=`, `?disposition=`, `?limit=`, `?offset=`) |
| `GET /api/books/{id}` | Single book with artifacts, operations, and proposals |
| `GET /api/audio/{id}` | Stream book audio with HTTP Range support (optional `?track=<rel_path>` for folder books) |
| `POST /api/incoming/upload` | Stream single-file audiobook upload(s) atomically into `incoming_dir` and trigger `incoming_sync` |
| `GET /api/incoming/{id}/tracks` | Reconcile and list tracks and staged chapter overrides for an incoming folder book |
| `POST /api/incoming/{id}/tracks` | Save or reset staged track order and chapter title overrides for an incoming folder book |
| `POST /api/books/{id}/clean` | Enqueue an AI cleanup job (`?allow_us_fallback=true` optional) |
| `GET /api/proposals` | List AI proposals (`?status=`, `?forge_id=`, `?limit=`, `?offset=`) |
| `GET /api/proposals/{id}` | Single AI proposal |
| `POST /api/proposals/{id}/approve` | Approve & apply proposal (optional JSON `{"changes":{...}}` edits) |
| `POST /api/proposals/{id}/reject` | Reject proposal without modifying files |
| `GET /api/jobs` | List jobs (`?status=`, `?type=`, `?forge_id=`, `?limit=`) |
| `POST /api/jobs/{id}/cancel` | Cancel an active/queued job |
| `POST /api/pipeline/scan` | Enqueue an incoming directory scan job |
| `POST /api/pipeline/run` | Enqueue a full pipeline run (`?skip_settle=true` optional) |
| `GET /api/library/health` | Live read-only Health lens issue counts (optional `?issue=` to list matching shelved books) |
| `GET /api/library/entities` | List distinct shelved Authors, Series, or Narrators with near-duplicate grouping (`?kind=`, `?q=`, `?duplicates=true`) |
| `POST /api/library/normalize/preview` | Preview affected shelved books and canonical path moves for a batch entity rename/merge |
| `POST /api/library/normalize` | Enqueue a background `library_batch_normalize` job |
| `GET /api/library/series` | List grouped shelved series summaries with local gap and Audible diff counts (`?status=all\|watched\|missing\|has_gaps\|complete`, `?q=`, `?sort=name\|gaps\|owned`, `?novellas=1\|0`, `?omnibuses=1\|0`, `?ignored=1\|0`, `?limit=`, `?offset=`) |
| `GET /api/library/series/{key}` | Return one series summary with naturally ordered owned books interleaved with synthetic missing slots and unowned Audible entries (`?novellas=1\|0`, `?omnibuses=1\|0`, `?ignored=1\|0`) |
| `POST /api/library/series/sync` | Enqueue a background `series_catalog_sync` job for all watched series (or a specific `{"series_key":"...", "force":true}`) |
| `POST /api/library/series/{key}/watch` | Toggle or set Audible Watchlist status (`{"watched":true\|false}`) for a series |
| `POST /api/library/series/{key}/check` | Force an immediate background `series_catalog_sync` ("Check Now") for one series |
| `POST /api/library/series/{key}/audible-id` | Set or reset (`""`) the manual Audible Series ASIN override and region for a series |
| `POST /api/library/series/{key}/ignore` | Ignore an unowned Audible catalog entry (`{"entry_key":"B0...", "title":"...", "reason":"..."}`) |
| `POST /api/library/series/{key}/unignore` / `DELETE /api/library/series/{key}/ignore` | Restore an ignored Audible catalog entry to the series diff |
| `GET /api/library/duplicates` | List retroactive duplicate candidate groups or ignored pairs (`?tier=all\|exact\|fuzzy\|ignored`, `?q=`, `?limit=`, `?offset=`) |
| `POST /api/library/duplicates/scan` | Enqueue a background `library_duplicate_scan` job across shelved library books |
| `POST /api/library/duplicates/groups/{id}/move-holding` | Move losing duplicate copy safely to Holding → Duplicates (`duplicates_dir`) and reconcile group |
| `POST /api/library/duplicates/groups/{id}/delete` | Permanently delete losing duplicate copy (`confirm: true` required) and reconcile group |
| `POST /api/library/duplicates/groups/{id}/transplant` | Pull metadata and/or cover art from loser onto winner, re-path winner canonically, and dispose loser |
| `POST /api/library/duplicates/groups/{id}/recommend` | Swap the recommended Keep winner for a duplicate group |
| `POST /api/library/duplicates/groups/{id}/ignore` | Mark a group, member, or explicit pair as Not Duplicates with optional `reason_category`/`reason_note` and immutable `context_json` snapshot |
| `POST /api/library/duplicates/ignored/unignore` / `DELETE /api/library/duplicates/ignored` | Remove an ignored pair from `duplicate_ignored_pairs` so future scans detect it again |
| `GET /api/duplicates/ignored/export` | Export all ignored duplicate pairs, rationales, and decision snapshots as JSONL (default) or JSON (`?format=json`, optional `?download=1`) |
| `GET /api/operations` | List operations (`?forge_id=`, `?limit=`) |
| `POST /api/operations/{id}/revert` | Revert a recorded operation |
| `GET /api/settings` | Redacted AI/Audible settings and secret-configured flags |
| `PUT /api/settings` | Save AI settings and securely store provided API keys |
| `POST /api/settings/models` | Query live available models for `local` or `gemini` |
| `GET /api/prompts` / `POST /api/prompts` | Read active prompt/history or mint a new prompt revision |
| `GET /api/events` | Server-Sent Events (`text/event-stream`) live event stream |
