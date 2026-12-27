---
name: forgego-dev
description: >-
  Architecture, domain invariants, hard-won media/UI pitfalls, and build/test
  procedures for developing and debugging the ForgeGo audiobook pipeline
  (/srv/projects/ForgeGo). Use when editing Go code, SQLite migrations, media
  tagging/conversion, Audible/AI enrichment, HTMX Web UI, or Bubble Tea TUI in
  ForgeGo.
---

# ForgeGo Development Guide

ForgeGo is a single static Go binary (`forge`, `CGO_ENABLED=0`) providing an
audiobook ingestion and Audiobookshelf (ABS) library management daemon
(`serve`), embedded HTMX+SSE Gruvbox Web UI, Bubble Tea TUI (`tui`), and CLI
(`cli`, `run`, `version`) backed by pure-Go SQLite WAL (`modernc.org/sqlite`).

For the full package map, SQLite migration history, and HTTP/HTMX route table,
read [references/architecture.md](./references/architecture.md).

## Core Domain Invariants

Preserve these rules across pipeline, store, API, Web UI, and TUI changes:

1. **Incoming vs. Library separation**
   - **Incoming (`/`)** is the first tab. Scanning (`ScanIncoming`) indexes
     `incoming_dir` into SQLite without modifying audio files. Metadata and
     cover choices are staged in SQLite until the user triggers `Run Ready`.
   - **Library (`/library`)** models an ABS library (~12k+ books, often on NFS)
     structured strictly as one `.m4b` per folder (`Author/Series/Book` or
     `Author/Book`).
   - Never auto-scan the library on startup; library sync (`SyncLibrary`) is
     explicitly on-demand, skips re-probing unchanged files (fast-path checks
     `.forge_id` + size + mtime + stream info + non-blank author/title), and
     marks vanished files `missing`.
   - **Library edits & batch normalization** write immediately to both SQLite
     and disk (using pre-flight writability checks and per-book fault isolation
     for `library_batch_normalize`), warn the user first in the UI, and log
     before/after snapshots in `operations_log`.

2. **`.forge_id` sidecar & identity display**
   - Never rewrite audio files during Library Sync. Persist a hidden
     `.forge_id` file in every library book directory on both import and
     shelving (`internal/identity/sidecar.go`). Lazily stamp the `FORGE_ID`
     audio tag when a file's tags are later written.
   - Always format IDs for display with `identity.ShortID(id)` (`~<last 8 chars>`
     of the UUIDv7 random tail, never the timestamp prefix) with the full UUID
     in hover tooltips. Search strips a leading `~`.

3. **Hard shelving & run gates (`internal/pipeline/gate.go`)**
   - **Never** move/shelve a book if Author (`Artist`) or Title (`Album`) is
     blank or a placeholder (`Unknown`, `Audiobook`, `Untitled`, etc.), even
     when confidence is high or `include_in_run` is toggled.
   - Automatic runs also hold back books with `DuplicateOf != ""` or an
     unresolved `RuntimeWarning`.

4. **Audible lookup & fuzzy runtime variance (`internal/audible/score.go`)**
   - Unattended lookup (`Client.BestUnattendedMatch`) queries by ASIN first; if
     missing or lacking Title/Author, it falls back to Author+Title search
     without letting the stale ASIN override the match.
   - Manual lookup searches by ASIN if provided, otherwise Author+Title.
   - Runtime comparison (`CheckRuntimeVariance`) is clean within ±3 min or ±5%,
     and warns when variance exceeds both 3 min and 10%. On warning, stage the
     Audible metadata in SQLite so the user doesn't retype it, but hold the
     book from auto-run until verified.

5. **Duplicate visibility & resolution**
   - Incoming books matching a shelved library book (by `FORGE_ID`,
     fingerprint, ASIN, or Author+Title) stay visible on Incoming with
     `duplicate_of` set and a clickable `Duplicate` pill opening the
     side-by-side compare/resolve modal (`replace_library`, `discard_incoming`,
     `keep_both`).
   - Library filtering supports `missing ASIN` and `duplicates` (same ASIN or
     same Author+Title, sorted by Author/Title so pairs sit adjacent).

## Critical Pitfalls (Do Not Regress)

- **MP4/M4B tag & cover writes (`internal/media/mp4atoms.go`)**:
  - **NEVER** use `go-mp4tag` to write MP4 tags or covers. It fails on 64-bit
    `co64` boxes and shifts `mdat` without updating QuickTime chapter text
    track `stco` offsets, silently wiping chapter titles.
  - **NEVER** use `ffmpeg -movflags +use_metadata_tags` with `-f ipod`. It
    switches `meta` from iTunes `mdir` to QuickTime `mdta` and silently drops
    embedded `covr` cover art.
  - **ALWAYS** route MP4 tag and cover writes through pure-Go `writeMP4Atoms`
    in `internal/media/mp4atoms.go`, which shifts both `stco` and `co64` across
    every `trak` while preserving chapters, Nero `chpl`, and `covr`. Keep the
    `ffprobe`/`ffmpeg` read & cover-extract fallbacks for `co64` files.
- **Multi-file folder conversions (`internal/media/convert.go`, `internal/pipeline/scan.go`, `internal/pipeline/tracks.go`)**:
  - Sort folder tracks with natural numeric ordering (`naturalLess`), apply any staged `incoming_track_overrides` from SQLite (reconciled against current files on disk before conversion), and preserve embedded per-track `title` tags via `ResolveChapterTitles`.
  - Keep `TestConvertToM4B_PreservesEmbeddedTrackTitlesAfterTagWrite` and `TestConvertToM4B_AppliesTrackOverridesOrderAndChapterTitles` passing whenever touching conversion, chaptering, tagging, or cover embedding.
- **SQLite table-rebuild migrations (`internal/store/migrate.go`)**:
  - Migrations that drop/recreate referenced tables must run with
    `PRAGMA foreign_keys = OFF` toggled outside the transaction and validate
    with `PRAGMA foreign_key_check` afterward.
- **HTMX `HX-Trigger` headers**:
  - Keep JSON values inside `HX-Trigger` headers strictly **ASCII** (use `-`,
    never UTF-8 em-dashes `—`). Browsers decode HTTP response headers as
    ISO-8859-1, producing mojibake.
- **Progress bars & multi-book jobs**:
  - `.progress-fill` on `<span>` must keep `display: block` in `style.css`.
  - `jobs.Runner` monotonically clamps overall job percentage; report per-book
    resetting progress via `jobs.ReportItemProgress` (`Current Book` column)
    and batch progress via `OnBookProgress` (`Job Progress` column).
- **Web UI UX rules**:
  - Preserve active tab, sort column/direction, search/filter, scroll position,
    and selected row when closing or saving modals.
  - Display cover image resolution (`W×H`) beneath covers (blank if missing).
  - Keep `Description / Comment` textareas non-resizable with vertical scroll
    (`resize: none; overflow-y: auto;`).
  - Disable and pulse (`Saving…` / `Querying…`) action buttons during slow
    disk/NFS/network writes.
  - Auto-dismiss toast notices after 10 seconds and display book titles rather
    than IDs.

## Standard Edit, Test & Release Procedure

1. **Bump the build number** on every code change compiled into the binary:
   - Increment `Build` in `internal/version/version.go` (`Release = "0.2"`,
     monotonic integer `Build`). Skip bumps for docs-only edits.
   - Report the exact expected `forge 0.2-b<N>` output to the user.

2. **Validate before reporting completion**:
   ```bash
   go vet ./...
   go test -race -count=1 ./...
   CGO_ENABLED=0 go build -buildvcs=false -trimpath -o /dev/null ./cmd/forge
   ```
   - When running as `agy` against a repo owned by `jrussell:developers`, use
     `-buildvcs=false` for `go build` and `git -c safe.directory=/srv/projects/ForgeGo`
     for read-only `git` commands.
   - Do not claim success from exit status alone; verify relevant unit tests
     cover the changed behavior.

3. **Respect deployment & git boundaries**:
   - The owner rebuilds and installs `/usr/local/bin/forge` (`root:root`) and
     restarts `forge.service` via `./rebuild` (with `-buildvcs=true` and
     `sudo`), and handles `git commit`/`gh` pushes. Do not run `./rebuild`,
     restart the live server, or push to GitHub unless explicitly asked.
