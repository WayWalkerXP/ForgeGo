# ForgeGo Architecture & Reference

## Package Map

| Path | Responsibility |
| :--- | :--- |
| `cmd/forge/` | Cobra CLI entrypoints: `root.go` (`--version`/`-v`), `serve.go`, `tui.go`, `cli.go`, `run.go`, `version.go`. |
| `internal/version/` | `Release`, monotonic `Build`, ldflags/VCS `Commit` & `BuildTime`, `Short()` (`0.2-b<N>`), `Full()`. |
| `internal/config/` | Viper config loading, defaults, env bindings (`FORGE_*`), and path/provider validation. |
| `internal/identity/` | UUIDv7 generation, `ShortID` (`~last8`), `.forge_id` atomic sidecar (`sidecar.go`), audio fingerprints, tag/safeio helpers. |
| `internal/seriesseq/` | Stdlib-only audiobook series sequence parser (`parse.go`): standard integers, omnibus/box-set ranges, `.5` novellas & `0` prequels, title fallback extraction, and offline `1..max_int` internal gap computation. |
| `internal/store/` | Pure-Go SQLite WAL (`modernc.org/sqlite`), embedded SQL migrations (`migrations/0001`–`0014`), books/series/series_tracking/health/duplicates/jobs/proposals/operations/artifacts/prompts/audible_cache/track_overrides repositories. |
| `internal/media/` | `ffprobe` inspection (`probe.go`), transcode/downcode rules (`rules.go`), M4B conversion with chapter preservation & staged track overrides (`convert.go`), cover extraction/download/embedding (`cover.go`), pure-Go M4B structural validation & fast `moov` health probe (`m4b_validate.go`), tag I/O (`tags.go`), and pure-Go ISO-BMFF `stco`/`co64` rewriter (`mp4atoms.go`). |
| `internal/pipeline/` | Incoming scanner (`incoming_sync.go`), streaming atomic upload placement (`upload.go`), folder track reconciliation (`tracks.go`), on-demand bounded-concurrency library sync (`library_sync.go`), DB-only library health & path drift (`health.go`), batch entity normalization (`normalize.go`), series sequence parser facade (`series_parse.go`) & Audible watchlist catalog sync (`series_sync.go`), tiered retroactive duplicate scanner (`duplicates.go`) & disposition/transplant/ignore engine (`duplicates_dispose.go`), hard run/shelving gates (`gate.go`), folder/file discovery (`scan.go`), settle checks (`settle.go`), ABS naming (`naming.go`), shelving & `.forge_id` writes (`shelve.go`), duplicate resolution & batch runner (`pipeline.go`), archive/holding/operations rollback (`archive.go`, `archive_manage.go`, `operations.go`). |
| `internal/audible/` | Regional Audible catalog client (`client.go`, `regions.go`, `series.go`) with polite request pacing, SQLite cache, confidence scoring, fuzzy runtime variance check, ASIN-first unattended fallback (`score.go`), and paginated series ID resolution & catalog hydration. |
| `internal/ai/` | OpenAI-compatible local/cloud & Gemini adapters (`openai.go`, `gemini.go`), prompt policy (`prompt.go`), strict proposal validator (`validate.go` — supports `comment` up to 4000 chars), and `Service` (`service.go`). |
| `internal/jobs/` | Worker pool (`pool.go`) with monotonic job progress + per-item `ReportItemProgress`, SSE `EventBus` (`events.go`), and cron/interval `Scheduler` (`scheduler.go`). |
| `internal/secrets/` | OS keyring (`go-keyring`) with encrypted/local file fallback in `state_dir`. |
| `internal/api/` | `net/http` (Go 1.22+ pattern mux) REST API (`handlers_api.go`), Library Series lens & offline gap handlers (`handlers_series.go`), Library Health & batch normalize handlers (`handlers_health.go`), Library Duplicates lens, scan, disposition, transplant & ignored-pairs handlers (`handlers_duplicates.go`), Holding (`Archive` | `Duplicates`) handlers (`handlers_archive.go`), book modal/Audible/duplicate handlers (`handlers_book_edit.go`), HTMX UI pages & fragments (`handlers_ui.go`), settings/prompts (`handlers_settings.go`), SSE (`sse.go`), and HTTP API client used by TUI/CLI (`client.go`). |
| `internal/tui/` | Bubble Tea client talking to `forge serve` over HTTP + SSE: 4 tabs (`[1] Incoming`, `[2] Library`, `[3] Review`, `[4] Jobs`), `BR/CH` column, `m` toggle ready, `L` sync library. |
| `web/` | `embed.go`, `static/` (`style.css`, `app.js`, `htmx.min.js`, `sse.js`, `favicon.svg`, `favicon-32x32.png`, `apple-touch-icon.png`, `favicon.ico`), `templates/` (`layout.html`, `incoming.html`, `library.html`, `review.html`, `jobs.html`, `settings.html`, and `partials/*.html`). |

## SQLite Schema & Migrations (`internal/store/migrations/`)

Current schema version: **v14**.

1. `0001_initial.sql`: `books`, `book_artifacts`, `operations_log`, `ai_proposals`, `jobs`, `conflicts`.
2. `0002_audible_and_prompts.sql`: `audible_cache`, `prompt_versions`.
3. `0003_incoming_library_workflow.sql`: `missing` disposition, `library_sync` job type, extended metadata (`subtitle`, `genre`, `publisher`, `language`, `comment`), run gating (`include_in_run`, `match_confidence`, `runtime_warning`), fast sync (`tag_stamped`, `file_size`, `file_mtime`), cover staging (`cover_url`, `use_audible_cover`).
4. `0004_audio_stream_info.sql`: `bitrate_kbps`, `channels` on `books`.
5. `0005_duplicate_link.sql`: `duplicate_of` column + index on `books`.
6. `0006_proposal_acknowledged.sql`: `acknowledged_at` column + inbox index on `ai_proposals`.
7. `0007_archive_reviewed.sql`: `archive_reviews` table tracking archived entries marked reviewed for batch deletion.
8. `0008_duplicate_upgrade_options.sql`: `preserve_bitrate`, `shelf_suffix`, and `duplicate_ignored_of` columns on `books` for quality upgrades and strict one-M4B-per-folder disambiguation.
9. `0009_incoming_track_overrides.sql`: `incoming_track_overrides(book_id, rel_path, track_number, chapter_title, updated_at)` with `ON DELETE CASCADE` and `trg_cleanup_track_overrides_on_shelve` trigger.
10. `0010_library_health_and_normalize.sql`: nullable `has_cover`, `chapter_count`, `track_count` columns + entity/health indexes on `books`; expands `jobs.type` (`library_batch_normalize`, `library_duplicate_scan`, `series_catalog_sync`) and `operations_log.operation` (`normalize`, `normalize_failed`) CHECK constraints.
11. `0011_library_duplicates.sql`: `duplicate_groups`, `duplicate_group_members` (with `trg_prune_singleton_duplicate_groups` cleanup trigger on book deletion), and `duplicate_ignored_pairs` (`CHECK (book_id_a < book_id_b)`).
12. `0012_duplicate_disposition_ops.sql`: rebuilds `operations_log` to add `'duplicate_resolve'` to `operation` CHECK constraint.
13. `0013_ignored_pair_rationale.sql`: adds `reason_category`, `reason_note`, and immutable `context_json` columns to `duplicate_ignored_pairs` for Stage 4C rationale capture & JSONL/JSON dataset export.
14. `0014_series_tracking.sql`: adds `series_watch`, `series_catalog_entries`, and `series_ignored_entries` tables for Stage 6 Audible series catalog diff, watchlist, and ignored-entry tracking.

### Book Dispositions (`store.Disposition`)

- `incoming` — staged in `incoming_dir`
- `pending_review` — awaiting manual review
- `shelved` — present in `library_dir`
- `missing` — previously shelved, vanished on last `SyncLibrary`
- `quarantined` — held due to error/conflict
- `trashed` — discarded

### Book Listing & Search (`internal/store/books.go`)

- Search matches: `author`, `title`, `subtitle`, `series`, `narrator`,
  `audible_asin`, `relative_path`, and `forge_id` (stripping a leading `~`),
  either across **All fields** (`SearchField == ""` / `"all"`) or scoped to a
  single allowlisted column via `BookFilter.SearchField` (`field` query param).
- Sorting uses a strict SQL allowlist (`buildBookOrderBy`); never interpolate
  raw query parameters into `ORDER BY`. Title and Series sorting across SQL
  (`internal/store/sort.go`, `books.go`, `health.go`) and Go (`series.go`,
  `pipeline/normalize.go` Series entities, `handlers_archive.go`, `handlers_ui.go`)
  ignores a single leading English article (`"A "`, `"An "`, `"The "`) with
  deterministic original-string tie-breaking and blank-last precedence, without
  altering Author/Narrator sorting, displayed text, canonical paths, or `series_key`.
- `BookFilter` flags: `Disposition` / `Dispositions`, `Search`, `SearchField`,
  `MissingASIN`, `DuplicatesOnly`, `SortBy`, `SortDir`, `Limit`, `Offset`.
- Web UI listings (`Incoming`, `Library`, and `Archive`) paginate at `250` rows
  per page (`page` query param, OOB `#table-pager` + `#book-page` sync).

## HTTP, API & HTMX Surface (`internal/api/server.go`)

- **Web UI pages**:
  - `GET /` (Incoming), `GET /library`, `GET /review`, `GET /jobs`, `GET /holding` (alias `GET /archive`), `GET /settings`, `GET /favicon.ico`
- **REST API**:
  - `GET /api/health`, `GET /api/events` (SSE)
  - `GET /api/books`, `GET /api/books/{id}`, `GET /api/books/{id}/cover`, `GET /api/audio/{id}` (optional `?track=<rel_path>`)
  - `POST /api/incoming/upload`, `GET /api/incoming/{id}/tracks`, `POST /api/incoming/{id}/tracks`
  - `PUT /api/books/{id}/metadata`, `POST /api/books/{id}/ready`
  - `POST /api/books/{id}/audible/search`, `POST /api/books/{id}/duplicate/resolve`
  - `POST /api/books/{id}/clean`, `DELETE /api/books/{id}`
  - `GET /api/proposals`, `GET /api/proposals/{id}`, `POST /api/proposals/{id}/{approve,reject,acknowledge}`, `POST /api/proposals/acknowledge-resolved`
  - `GET /api/jobs`, `POST /api/jobs/{id}/cancel`
  - `POST /api/pipeline/{scan,run}`, `POST /api/library/sync`
  - `GET /api/library/series`, `GET /api/library/series/{key}`, `POST /api/library/series/sync`, `POST /api/library/series/{key}/{watch,check,audible-id,ignore,unignore}`, `DELETE /api/library/series/{key}/ignore`
  - `GET /api/library/health`, `GET /api/library/entities`, `POST /api/library/normalize/preview`, `POST /api/library/normalize`
  - `GET /api/library/duplicates`, `POST /api/library/duplicates/scan`, `POST /api/library/duplicates/groups/{id}/{move-holding,delete,transplant,recommend,ignore}`, `POST /api/library/duplicates/ignored/unignore`, `DELETE /api/library/duplicates/ignored`, `GET /api/duplicates/ignored/export` (alias `/api/library/duplicates/ignored/export`)
  - `GET /api/operations`, `POST /api/operations/{id}/revert`
  - `GET /api/archive`, `GET /api/archive/{id}/cover`, `GET /api/archive/{id}/audio`, `POST /api/archive/{id}/reviewed`, `POST /api/archive/delete-reviewed`, `DELETE /api/archive/{id}` (all accept optional `?lens=archive|duplicates`)
  - `GET/PUT /api/settings`, `POST /api/settings/models`, `GET/POST /api/prompts`
- **HTMX fragments**:
  - `/ui/nav/counts`, `/ui/incoming/table`, `/ui/incoming/{id}/tracks`, `/ui/library/lens`, `/ui/library/series/{list,sync,{key}/books,{key}/watch,{key}/check,{key}/audible-id,{key}/ignore,{key}/unignore}`, `/ui/library/health/{table,entities,normalize/preview,normalize}`, `/ui/library/duplicates/{list,scan,groups/{id}/move-holding,groups/{id}/transplant,groups/{id}/recommend,groups/{id}/ignore-modal,groups/{id}/ignore,ignored/unignore}`, `/ui/books/table`, `/ui/player/{id}` (optional `?track=<rel_path>`)
  - `/ui/books/{id}/{modal,metadata,ready,audible/search,audible/compare,duplicate,duplicate/resolve,clean,delete,delete-confirm,delete-file}`
  - `/ui/proposals/{list,acknowledge-resolved,{id},{id}/approve,{id}/reject,{id}/revert,{id}/acknowledge}`
  - `/ui/jobs/{table,{id}/cancel}`, `/ui/operations/{table,{id}/revert}`
  - `/ui/holding/lens` (alias `/ui/archive/lens`), `/ui/archive/{table,delete-reviewed,{id}/player,{id}/compare,{id}/reviewed,{id}/delete}` (all accept `?lens=archive|duplicates`)
  - `/ui/settings/{save,clear-key,models,prompt}`
  - `/ui/actions/{scan,run,library-sync}`

## Web UI Layout & Table Columns

- **Top Navigation (`web/templates/layout.html`):** 4 primary workflow tabs (`Incoming`, `Library`, `Review`, `Holding`) on the left, with right-aligned utility chrome (`Jobs` live SSE status pill linking to `/jobs` showing calm `Idle` vs pulsing `N active`, compact `Settings` gear icon linking to `/settings`, `Theme`, and SSE indicator). All counters and the Jobs status pill share the single `<body hx-ext="sse" sse-connect="/api/events">` stream via `/ui/nav/counts` OOB swaps.
- **Holding Lens Shell (`web/templates/archive.html`):** Single-row segmented lens switcher inside `#holding-lens-root` (`?lens=archive` **Archive** for `archive_dir` | `?lens=duplicates` **Duplicates** for `duplicates_dir`, HTMX swap via `/ui/holding/lens`) with independent per-lens `Reviewed` toggles, side-by-side compare modals, and direct audio sampling. `#mini-player` lives outside `<main class="workspace">`.
- **Library Lens Shell (`web/templates/library.html`):** Single-row segmented lens switcher inside `#library-lens-root` in final 0.2 order (`?lens=all` **All Books** | `?lens=series` **Series** | `?lens=duplicates` **Duplicates** | `?lens=health` **Health**, HTMX swap via `/ui/library/lens`). The **Series** lens (Stages 5 & 6) groups shelved books from SQLite, detects missing integer slots across `1..max_int` (honoring omnibus ranges and excluding `.5`/`0` novellas/prequels from gap alerts), and layers polite, cached Audible catalog tracking on top: `All Series | Watched | Missing / New Releases | Has Gaps | Complete` chips, **Check Watched** (`series_catalog_sync` background job over `watched = 1` with 12h TTL and per-series fault isolation), novella / omnibus / ignored toggles, inline **Watch / Unwatch** buttons, and lazy-loaded row expansion (`GET /ui/library/series/{key}/books`) with an Audible status strip (linked series ID, **Override ID** / **Reset**, on-demand **Check Now**) and owned books interleaved with `Missing: Book N` slots and unowned Audible entries (`Missing` / `UPCOMING` / `Ignored` badges, outbound Audible link, one-click `Ignore` / `Un-ignore`, inline `book_modal` refresh). The **Duplicates** lens (Stages 4A–4C) runs `library_duplicate_scan` (with explicit volume/part/sequel veto, substantive subtitle preservation, transitive hub protection, and Dramatized / Full-Cast vs. Standard detection), renders side-by-side comparison cards with `All | Exact / ASIN | Fuzzy | Ignored` filtering and automatic **Recommended Keep** scoring, and wires immediate pre-flight-checked disposition actions (`Move to Holding (Duplicates)`, `Pull Metadata/Cover…` transplant modal, confirmed `Delete…`, `Set as Keep`, `Not Duplicates` rationale modal capturing `reason_category`/`reason_note`/`context_json`, `Un-ignore`, and JSONL export). The **Health** lens provides read-only audit filter chips (`Missing Cover`, `Non-M4B / Multi-file`, `Unchaptered M4B`, `Missing Narrator`, `Missing Series`, `Sparse Metadata`, DB-only `Path Drift`) with per-row reason pills plus the **Normalize Entities** (`Authors | Series | Narrators`) batch rename/merge workspace backed by `library_batch_normalize` background jobs. `#mini-player` lives outside `<main class="workspace">` so playback survives lens and table updates.
- Incoming & Library tables include the narrow `Br/Ch` column (`128/2`) between
  `Fmt` and `Duration` (taking width from `Series`).
- Column headers are clickable to sort ascending/descending across the full
  SQLite dataset.
- Jobs table shows separate **Job Progress** (overall batch `%` + `(done/total)`),
  **Current Book** (resets per book + active title), **Started**, **End**,
  **Duration**, **Error**, and **Action** (`Cancel` while queued/running) columns.

## Known Backlog / Deferred Items

1. **Unattended auto-enrich pipeline**: `audible.Client.BestUnattendedMatch` and
   AI cleaning exist, but neither `ScanIncoming` nor `Pipeline.Run` runs
   automatic Audible lookup / AI Clean across incoming books yet.
2. **Default AI prompt update**: Owner is tuning the cleanup prompt live in
   Settings UI (e.g., stripping genre subtitles like `: A LitRPG Adventure`);
   update `DefaultPromptPolicy` in `internal/ai/prompt.go` once finalized.
3. **Legacy media helper cleanup**: Unexported legacy MP4 helpers
   (`writeMP4Tags` / `writeMP4TagsFFmpeg` in `internal/media/tags.go`,
   `embedCoverFFmpeg` in `internal/media/cover.go`) are unused after migrating
   to `internal/media/mp4atoms.go` and can be pruned when convenient.
