# ForgeGo 0.2 Plan — Incoming Polish & Library Management

## Vision & Core Guardrails

ForgeGo 0.2 completes the `Incoming` ingest workflow and introduces library-wide management tools (health auditing, entity normalization, duplicate resolution, and series gap/release tracking) without turning the compact HTMX interface into tab-heavy bloat.

### Architectural Guardrails
1. **Navigation Budget (No Tab Creep):**
   - Primary top navigation shrinks from 6 tabs to 4 workflow tabs: **`Incoming`**, **`Library`**, **`Review`**, **`Holding`** (with `Archive` and `Duplicates` lenses inside `Holding`).
   - System utilities move to right-aligned header chrome: **`Jobs`** becomes a live SSE status pill (idle vs. active worker count) and **`Settings`** becomes a compact gear icon. Existing `/jobs` and `/settings` pages remain intact.
   - All library management features live as segmented **lenses** inside `Library`: **`All Books` | `Series` | `Duplicates` | `Health`**.
2. **State & Mutation Semantics:**
   - **`Incoming` stays non-destructive until conversion/remux:** All metadata, track ordering, and chapter title edits are staged in SQLite and applied cleanly during `convert.go` / remux.
   - **`Library` actions execute immediately once triggered:** Batch renames/merges and duplicate dispositions run through `internal/jobs`, update embedded tags, move files to their canonical path (`internal/pipeline/naming.go`), prune empty parent directories, update SQLite, and log before/after records in `operations`.
3. **Web-First / TUI Freeze:**
   - `internal/tui` and `cmd/forge/tui.go` are **frozen** for 0.2 (no new views or parity work). Re-evaluate removing the TUI after 0.2 stabilizes.
   - Headless CLI commands (`cmd/forge/cli.go`, `serve.go`, `run.go`) remain supported.
4. **Staged Delivery & Test Gates:**
   - Implement and test one stage at a time against the live catalog before advancing.
   - Duplicate detection is split into a **read-only scanner (`4a`)** and **disposition actions (`4b`)** so matching thresholds are tuned before any destructive UI controls exist.
5. **Reuse Existing Plumbing:**
   - Build directly on `internal/jobs`, `internal/media`, `internal/pipeline/{naming,archive_manage,delete,shelve_collision}.go`, `internal/audible`, `internal/store/audible_cache.go`, and existing partials (`book_modal`, `duplicate_modal`, `delete_confirm_modal`, `player`).

---

## Migration Sequence Overview

Migrations continue sequentially from `0008_duplicate_upgrade_options.sql` (all 0.2 stages complete as of `0.2-b41`):
- **`0009_incoming_track_overrides.sql`** (Stage 1B) — Staged track numbers and chapter titles for incoming folder books.
- **`0010_library_health_and_normalize.sql`** (Stage 3) — Health flags/indexes on `books` and expanded 0.2 `jobs` / `operations_log` types.
- **`0011_library_duplicates.sql`** (Stage 4A) — Duplicate candidate groups, members, scoring metadata, and ignored pairs.
- **`0012_duplicate_disposition_ops.sql`** (Stage 4B) — Adds `duplicate_resolve` to `operations_log.operation` CHECK constraint.
- **`0013_ignored_pair_rationale.sql`** (Stage 4C) — Adds `reason_category`, `reason_note`, and immutable `context_json` to `duplicate_ignored_pairs`.
- **`0014_series_tracking.sql`** (Stage 6) — Watched series state (`series_watch`), cached Audible catalog entries (`series_catalog_entries`), and ignored unowned entries (`series_ignored_entries`).

---

## Stage 1 — Incoming Upgrades (Upload + Folder Book Track Editor)

Round out the `Incoming` workflow before shifting focus to library-wide management.

### Stage 1A: Single-File Book Upload into `incoming/`
- **Scope:** Single-file audio uploads only (`.m4b`, `.m4a`, `.mp3`, `.flac`, `.ogg`, `.opus`, `.aac`). Directory uploads are intentionally excluded. Multiple single-file books may be dropped at once and uploaded sequentially.
- **Backend (`internal/api/`, `internal/pipeline/`):**
  - Add `POST /api/incoming/upload` using Go's `r.MultipartReader()` to stream directly to disk (do **not** use `ParseMultipartForm` in memory).
  - Write to a hidden temp file on the same filesystem (`<incoming>/.upload-<uuid>.part`), sanitize filename against path traversal, auto-suffix collisions (`Book (1).m4b`) rather than overwriting, atomically `os.Rename` into `incoming/`, and trigger `incoming_sync`.
  - Ensure `internal/pipeline/scan.go` and `settle.go` strictly ignore hidden `.upload-*.part` files so partially uploaded files are never indexed.
  - Adjust per-request deadlines via `http.ResponseController` (or server write/read timeout config in `internal/api/server.go`) so multi-GB audiobook transfers never time out mid-stream.
- **UI (`web/templates/incoming.html`, `web/static/app.js`):**
  - Compact **Upload** button in the `Incoming` toolbar opening a drag-and-drop modal with per-file progress bars, status indicators, and inline error reporting.
  - Refresh incoming rows via HTMX upon batch completion.

### Stage 1B: Folder Book Track & Chapter Editor
- **Scope:** Multi-file incoming folder books only (single-file M4B chapter-timestamp editing is out of scope for 0.2).
- **Schema (`0009_incoming_track_overrides.sql`):**
  - `incoming_track_overrides(book_id, rel_path, track_number, chapter_title, updated_at)` with primary key `(book_id, rel_path)` and foreign-key/cascade cleanup when a book is deleted or shelved.
- **Backend (`internal/store/`, `internal/api/`, `internal/media/convert.go`):**
  - Add track listing + override read/write handlers (`GET /ui/incoming/{id}/tracks`, `POST /api/incoming/{id}/tracks`).
  - Reconcile saved overrides against current files on disk whenever the modal opens and right before conversion runs (drop overrides for removed files; fall back to natural filename sort + probed tags for new files).
  - Add safe per-track audio streaming support for the existing mini-player (validating `rel_path` strictly within the book's folder).
  - Update `internal/media/convert.go` to read staged track overrides from SQLite when ordering inputs and generating FFmpeg chapter metadata (`ffmetadata`) for the output M4B.
- **UI (`web/templates/partials/incoming_rows.html`, `partials/tracks_modal.html`):**
  - Make the Title text clickable on multi-file folder rows with a subtle visual cue (compact `N tracks` badge).
  - Dense modal table: `Filename` (read-only) | `Track #` | `Chapter Title` | `Duration` | `Play` (hooks into existing `#mini-player`).
  - One-click header helpers: **Auto-number 1..N** (natural filename sort), **Fill titles from filenames** (stripping leading track numbers/extensions), **Number as Chapter 1..N**, and **Reset to detected**.

### Stage 1 Test Gate
- Unit tests for atomic temp-file upload, collision suffixing, hidden `.part` scan exclusion, override reconciliation, and `convert.go` chapter generation.
- Manual verification: upload a 1+ GB M4B over the network without timeouts or premature scan pickup; edit track numbers/titles on a messy multi-file folder book, preview tracks in the mini-player, convert to M4B, and confirm final chapter titles and order match.

---

## Stage 2 — Navigation & Library Shell (UI-Only Refactor)

Establish the 0.2 UI architecture with zero backend behavior changes.

- **Header Chrome (`web/templates/layout.html`, `web/static/style.css`, `internal/api/sse.go`):**
  - Trim primary nav to: `Incoming`, `Library`, `Review`, `Archive`.
  - Add right-aligned `Jobs` live SSE status pill (shows idle state or active count, links to `/jobs`) and `Settings` gear icon (links to `/settings`).
- **Library Lens Bar (`web/templates/library.html`, `internal/api/handlers_ui.go`):**
  - Introduce a tight, single-row segmented lens switcher inside the `Library` workspace starting with `All Books` (subsequent lenses appear only as their stages land).
  - Keep `#mini-player` outside swapped HTMX regions so playback survives lens and page transitions.

### Stage 2 Test Gate
- Existing API and UI handler test suite passes unchanged.
- Manual verification across desktop viewport widths: zero regressions in HTMX swaps, search/pagination, `book_modal`, `delete_confirm_modal`, SSE updates, and continuous mini-player playback.

---

## Stage 3 — Library Health & Batch Normalization

Surface metadata/file hygiene issues and normalize inconsistent Author, Series, and Narrator names before running duplicate or series analysis.

### Stage 3A: `Health` Lens (Read-Only Filters)
- **Backend (`internal/store/books.go`, `internal/api/handlers_ui.go`):**
  - Add indexed/fast SQL filter queries and counts for existing `books` metadata:
    - **Missing Cover**
    - **Non-M4B / Multi-file Audio**
    - **Unchaptered M4B**
    - **Missing Narrator**
    - **Missing Series / Sparse Metadata**
    - **Path Drift** (current disk path differs from `naming.go` canonical path)
- **UI (`web/templates/library.html`, `partials/library_health.html`):**
  - Activate the `Health` lens inside `Library` with compact filter chips showing live counts, reusing the standard dense book table, `book_modal`, and mini-player.

### Stage 3B: Batch Author, Series & Narrator Rename / Merge
- **Backend (`internal/pipeline/`, `internal/jobs/`, `internal/store/operations.go`):**
  - Add distinct entity listing query (Author, Series, Narrator) with book counts and near-duplicate grouping hints (case, punctuation, and initial-spacing normalization such as `J.R.R.` vs `J. R. R.`).
  - Add background job (`library_batch_normalize`) that takes one or more source names and a target canonical name, then processes each affected book immediately:
    1. Rewrite embedded tags (`internal/media/tags.go`).
    2. Compute canonical destination path (`internal/pipeline/naming.go`).
    3. Move files/folder safely on disk and prune empty parent directories.
    4. Update SQLite `books` row.
    5. Log before/after fields and paths in `operations.go`.
- **UI:**
  - Compact **Normalize Entities** view/panel inside the `Health` lens with entity-type toggle (`Authors | Series | Narrators`), search filter, multi-select merge into a target name, and affected-book count preview before triggering.

### Stage 3 Test Gate
- Integration tests covering tag writes, folder moves, empty parent pruning, collision handling, and `operations` logging.
- Manual verification: merge several messy Author/Series/Narrator variants in the live library; verify disk paths, embedded tags, SQLite state, and Audiobookshelf readability stay cleanly in sync.

---

## Stage 4 — Retroactive Duplicate Detection & Disposition

Split into two sub-stages to tune matching accuracy before enabling file removal.

### Stage 4A: Read-Only Scanner & `Duplicates` Lens
- **Schema (`0011_library_duplicates.sql`):**
  - `duplicate_groups(id, match_tier, match_reason, confidence, recommended_book_id, recommend_reason, status, created_at, updated_at)`
  - `duplicate_group_members(group_id, book_id, duration_delta_pct, keep_score)`
  - `duplicate_ignored_pairs(book_id_a, book_id_b, created_at)` (enforcing `book_id_a < book_id_b`)
- **Backend (`internal/pipeline/duplicates.go`, `internal/jobs/`):**
  - Background job (`library_duplicate_scan`) running tiered detection across shelved books:
    - **Tier 1 (Deterministic):** Matching ASIN, identical audio fingerprint (`internal/identity/fingerprint.go`), or exact normalized `Author + Title`.
    - **Tier 2 (Fuzzy + Duration):** Normalized/fuzzy title matching (stripping subtitles, series prefixes, punctuation, edition suffixes) weighted by runtime delta (`<= 2%` delta = high-confidence same recording; large delta = surfaced lower/flagged as likely abridged, alternate narrator, or omnibus).
  - Exclude pairs recorded in `duplicate_ignored_pairs`.
  - Compute automatic **Recommended Keep** score: M4B over MP3/multi-file > chaptered over unchaptered > higher bitrate > cover/metadata completeness.
- **UI (`partials/library_duplicates.html`):**
  - Activate the `Duplicates` lens inside `Library` with a **Run Scan** button, tier filter chips (`All`, `Exact/ASIN`, `Fuzzy`), and compact comparison cards showing format, codec/bitrate, chapters, duration + delta %, file size, disk path, recommended badge, and mini-player buttons for each copy.
  - **No Archive or Delete actions wired in 4A.**

### Stage 4B: Disposition Actions & Ignored Pairs Management
- **Schema (`0012_duplicate_disposition_ops.sql`):**
  - Expands `operations_log.operation` CHECK constraint to include `'duplicate_resolve'`.
- **Backend (`internal/api/`, `internal/pipeline/duplicates_dispose.go`, `internal/pipeline/operations.go`):**
  - Immediate library duplicate disposition endpoints with pre-flight writability checks, collision safety, empty-parent pruning strictly below `library_dir`, group reconciliation for 2+ and 3+ copy groups, and full before/after `operations_log` recording (`duplicate_resolve`, revertible for Holding moves and transplants):
    - **Keep Winner / Move Loser to Holding → Duplicates (`duplicates_dir`)** (primary action — routes loser into Holding → Duplicates, never `archive_dir`, and links a `duplicate_conflicts` row to the kept winner).
    - **Keep Winner / Delete Loser** (explicit confirmation via `delete_confirm_modal` + `DeleteBookPermanently`).
    - **Keep Winner's Audio + Pull Loser's Metadata/Cover (Transplant)** (pulls metadata and/or cover onto winner, rewrites embedded tags/cover via pure-Go MP4 atoms, disposes loser first so canonical folder collisions with the loser clear cleanly, moves winner to its canonical `naming.go` path, and updates SQLite).
    - **Mark as Not Duplicates (Ignore Pair) & Un-ignore** (writes canonical pairs `book_id_a < book_id_b` into `duplicate_ignored_pairs`, immediately dismisses/reconciles active groups, skips ignored pairs on future scans, and allows reversing via `Un-ignore`).
- **UI (`partials/library_duplicates.html`, `partials/library_duplicate_transplant_modal.html`, `partials/delete_confirm_modal.html`):**
  - Wired inline HTMX disposition buttons (`Move to Holding (Duplicates)`, `Pull Metadata/Cover…`, `Delete…`, `Set as Keep`, `Not Duplicates` / per-member `Not Duplicate`) and an `Ignored (N)` filter chip with `Un-ignore`, keeping `#mini-player` outside swapped regions.

### Stage 4C: Fuzzy Matcher Guardrails + "Not Duplicates" Rationale Dialog & Dataset Capture
- **Schema (`0013_ignored_pair_rationale.sql`):**
  - Extends `duplicate_ignored_pairs` with `reason_category`, `reason_note`, and immutable `context_json`.
- **Backend (`internal/pipeline/duplicates.go`, `internal/pipeline/duplicates_dispose.go`, `internal/api/handlers_duplicates.go`):**
  - Explicit volume/book/part/trailing-sequel number veto across `series_index`, `title`, and `subtitle` (e.g., `Vol. 1` vs `Vol. 2`, `Part 1` vs `Part 2`, `Title 2` vs `Title 3`).
  - Safer subtitle handling: preserves substantive subtitles when both books carry distinct subtitles (preventing light novel sub-series / spin-off collapses), falling back to colon-prefix only for unsubtitled/generic-noise standalone copies.
  - Transitive hub protection: prunes ambiguous unnumbered/unsubtitled hub edges and enforces full pairwise cluster compatibility during group formation.
  - Dramatized / Full-Cast edition detection (`dramatized`, `GraphicAudio`, `full cast`, `Soundbooth Theater`, `radio drama`) surfacing a `DRAMATIZED / FULL CAST VS STANDARD` warning badge on mixed groups.
  - Immutable `context_json` decision snapshot capture when marking pairs/groups as Not Duplicates, plus `GET /api/duplicates/ignored/export` (`?format=jsonl` default or `?format=json`).
- **UI (`partials/library_duplicate_ignore_modal.html`, `partials/library_duplicates.html`):**
  - Compact rationale modal with 7 one-click preset chips, optional free-text note (`Enter` to save / `Esc` to cancel / blank quick-dismiss allowed), rationale display in `Ignored (N)`, and `Export JSONL` download.

### Stage 4 Test Gate
- **4A Gate:** Unit tests for tiered matching, duration delta weighting, recommendation scoring, and ignore-pair exclusion. Run scan across the full live catalog and tune fuzzy thresholds until false positives are minimal.
- **4B Gate:** Integration + manual verification of Archive, Delete, Metadata Transplant, and Keep Both on known duplicates; re-run `library_sync` and duplicate scan to confirm resolved and ignored pairs stay cleanly resolved.

---

## Stage 5 — Series Lens, Layer 1 (Offline Grouping & Internal Gaps)

Build series-first browsing and instant internal gap detection using only local SQLite data.

- **Backend (`internal/pipeline/series_parse.go`, `internal/store/series.go`, `internal/api/handlers_ui.go`):**
  - Parse series sequence strings cleanly:
    - Standard integers (`1`, `2`, `3`) establish expected integer slots `1..max`.
    - Omnibus/box-set ranges (`1-3`, `1–3`, `Books 1-3`) satisfy all covered integer slots (`1`, `2`, `3`).
    - Novellas (`.5`, `1.5`) and prequels (`0`, `0.5`) are parsed and ordered cleanly without creating false integer gap alerts.
  - Compute per-series summary: normalized series key, display name, primary author(s), owned count, highest integer owned, and list of missing integer slots.
- **UI (`partials/library_series.html`):**
  - Activate the `Series` lens inside `Library`.
  - Compact table/expandable list showing Series Name, Author, Owned Count, and Status Badge (`Complete (1–6)`, `7 owned · 1 gap`).
  - Filter chips: `All Series`, `Has Gaps`, `Complete`, plus an optional toggle to include `.5` novellas / `0` prequels in the view.
  - Expanding a series displays owned books in sequence order interleaved with explicit missing-slot rows (`Missing: Book 3`) and one-click `book_modal` editing to fix mis-tagged books inline.

### Stage 5 Test Gate
- Table-driven unit tests covering messy real-world sequence formats (`0`, `0.5`, `1.5`, `1-3`, `Book 2`, `2 of 5`, empty/malformed numbers).
- Manual verification across your largest/messiest series to confirm zero false gaps on omnibuses and clean inline metadata fixes.

---

## Stage 6 — Series Lens, Layer 2 (Audible Catalog Diff & Watchlist) — Complete (`0.2-b41`)

Detect unowned sequels and newly released entries beyond what you already own.

- **Schema (`0014_series_tracking.sql`):**
  - `series_watch(series_key PRIMARY KEY, series_name, author_hint, audible_series_id, audible_region, watched, last_checked_at, last_error, updated_at)`
  - `series_catalog_entries(series_key, asin, title, subtitle, sequence_raw, sequence_num, is_novella, is_prequel, is_omnibus, release_date, narrator, runtime_minutes, fetched_at)`
  - `series_ignored_entries(series_key, entry_key, title_snapshot, reason, created_at)`
- **Backend (`internal/audible/series.go`, `internal/store/series_tracking.go`, `internal/store/series.go`, `internal/pipeline/series_sync.go`, `internal/api/handlers_series.go`):**
  - Resolves canonical Audible series IDs via manual override → ASIN-first product series/relationships metadata → `series_name + author_hint` fallback search, and fetches paginated catalog entries (20-ASIN hydration batches) with polite request rate limiting (`MinRequestInterval`, default `200ms`) and SQLite `audible_cache` + `series_watch` freshness TTL (`12h`).
  - Background job (`series_catalog_sync`) checks **`Watched`** series only (`Check Watched`) with per-series fault isolation (`last_error` recorded without halting remaining series), plus on-demand per-series **`Check Now`** (works on any series and forces live refresh).
  - Diffs catalog entries against owned books (matching by exact ASIN, covered integer sequence slot including owned omnibuses, or normalized title), suppresses Audible box sets when all constituent books are owned, merges seamlessly with Stage 5 local `Missing: Book N` slots without duplication, flags future releases as `UPCOMING`, and respects novella/prequel, box-set/omnibus, and `series_ignored_entries` toggles.
- **UI (`partials/library_series.html`, `partials/library_series_books.html`):**
  - Adds per-series **Watch / Unwatch** toggle, **Check Watched** toolbar button, **Watched** and **Missing / New Releases** filter chips, **Show box sets / omnibuses** and **Show ignored** toggles, expanded Audible status strip (last checked, **Check Now**, inline **Override ID** / **Reset**, error badge), and interleaved unowned Audible entries with `Missing` / `UPCOMING` / `Ignored` badges, outbound Audible link, and one-click **Ignore** / **Un-ignore** while keeping `#mini-player` outside swapped regions.

### Stage 6 Test Gate
- Unit tests with mocked Audible responses covering catalog diffing, ASIN vs. title/sequence matching, omnibus suppression, and ignored-entry filtering.
- Manual verification: mark 5–10 series as `Watched`, run sync, inspect caching/rate-limiting behavior and matching accuracy before scaling up to more series.

---

## Deferred / Post-0.2 Backlog
- Evaluate removing `internal/tui` and `cmd/forge/tui.go` once 0.2 proves the web UI covers all workflows.
- Optional `.zip` upload support as an escape hatch for rare multi-file incoming uploads.
- Single-file M4B chapter-timestamp editing.
- Optional Audiobookshelf webhook/API library rescan trigger after immediate Library moves or dispositions.
