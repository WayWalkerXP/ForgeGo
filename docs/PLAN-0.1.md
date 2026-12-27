Here is the complete, phased implementation plan tailored for Antigravity (`agy`) to build the Go rewrite of `forge` (`waywalkerxp/forge`). It preserves the deterministic safety of your media pipeline while moving fuzzy cleanup to a dual-provider AI layer, replacing the disposition tag with an immutable `FORGE_ID` (UUIDv7), consolidating state into SQLite, and serving both a Bubble Tea TUI and an information-dense HTMX web UI from a single binary.

---

# `forge` (Go Rewrite) — Implementation Plan for `agy`

## 1. Architectural Principles & Decisions

* **Single Binary, Service-First:** Compile `forge` into one cross-platform binary (`cmd/forge`) with subcommands (`serve`, `tui`, `cli`, `run`). The core engine runs as a headless service exposing a local HTTP/JSON API + Server-Sent Events (SSE) stream. Both the Bubble Tea TUI and the embedded HTMX Web UI consume this exact same API/service layer.
* **Crisp AI vs. Deterministic Boundary:**
* *Deterministic (Go):* Filesystem scanning, file settling checks, archive extraction, `ffprobe`/`ffmpeg` orchestration, M4B/MP3/FLAC tag writing, `FORGE_ID` stamping, partial content hashing, collision-safe atomic shelving, and rollback/audit history.
* *AI-Driven (`internal/ai`):* Fuzzy filename/folder parsing, author/narrator/series disambiguation, subtitle/edition cleanup, duplicate matching confidence, and structured metadata patch proposals.


* **Immutable Identity (`FORGE_ID`):** Replace the mutable disposition tag with a permanent **UUIDv7** written directly to the media file (`----:com.apple.iTunes:FORGE_ID` for M4B/MP4, `TXXX:FORGE_ID` for MP3/ID3v2, `FORGE_ID` Vorbis comment for FLAC/OGG). Pair it with a lightweight content fingerprint (SHA-256 of first 1 MB + last 1 MB + duration + byte size) so `forge` retains book history even if tags are stripped or files are re-encoded. All mutable workflow state (`incoming`, `pending_review`, `shelved`, `quarantined`, `trashed`) lives strictly in SQLite.
* **High-Confidence Auto-Apply + Full Reversibility:** Proposals scoring at or above a configurable confidence threshold (default `0.90`) auto-apply during unattended runs. Every mutation (auto or manual) writes a `before_state` / `after_state` JSON snapshot to SQLite so any action can be reverted with one click/keypress.
* **Information-Dense Web UI:** Go `html/template` + HTMX (with `hx-ext="sse"`) + minimal compact CSS embedded via `go:embed`. Target `24px–28px` monospace table rows, sticky headers, keyboard navigation, and split-pane diff views—zero SPA build step, zero wasted whitespace.

---

## 2. Repository Layout

```text
forge/
├── cmd/forge/                # Entrypoint: serve, tui, cli, run
├── internal/
│   ├── config/               # Config file (TOML/YAML), env overrides, secrets
│   ├── store/                # Pure-Go SQLite (modernc.org/sqlite), migrations, queries
│   ├── identity/             # UUIDv7 generation, FORGE_ID tag I/O, partial file hashing
│   ├── media/                # ffprobe/ffmpeg wrappers, M4B/MP3/FLAC tag read/write
│   ├── pipeline/             # scan -> settle -> probe -> archive -> convert -> tag -> shelve
│   ├── ai/                   # Provider interface, OpenAI-compat + Gemini adapters, JSON schema validation
│   ├── audible/              # External metadata lookup & SQLite caching
│   ├── jobs/                 # Bounded worker pool, internal scheduler, SSE pub/sub event bus
│   ├── api/                  # REST/JSON + SSE endpoints + static/template handlers
│   └── tui/                  # Bubble Tea client (tables, diff viewer, job monitor)
├── web/
│   ├── templates/            # Go html/template partials (HTMX fragments)
│   └── static/               # htmx.min.js, compact CSS (embedded via go:embed)
└── docs/                     # Architecture, schema, API contracts

```

---

## 3. SQLite Schema Blueprint (`internal/store`)

Use pure-Go SQLite (`modernc.org/sqlite`) with WAL mode enabled for safe concurrent reads across the worker pool, Web UI, and TUI.

* `books`: `forge_id` (PK, UUIDv7), `fingerprint` (TEXT, indexed), `relative_path`, `disposition` (`incoming`|`pending_review`|`shelved`|`quarantined`|`trashed`), `author`, `title`, `series`, `series_index`, `narrator`, `year`, `duration_sec`, `format`, `audible_asin`, `created_at`, `updated_at`
* `book_artifacts`: `id`, `forge_id` (FK), `artifact_type` (`source_file`|`converted_m4b`|`cover`), `path`, `size_bytes`, `sha256_partial`, `created_at`
* `operations_log`: `id`, `forge_id` (FK), `operation` (`tag_write`|`move`|`convert`|`ai_apply`|`revert`), `source` (`auto`|`manual`|`ai`), `model_name`, `confidence`, `before_json`, `after_json`, `reverted_at`, `created_at`
* `ai_proposals`: `id`, `forge_id` (FK), `status` (`pending`|`auto_applied`|`approved`|`rejected`|`reverted`), `confidence` (REAL), `provider`, `model`, `prompt_version`, `proposed_json`, `diff_summary`, `created_at`, `resolved_at`
* `jobs`: `id`, `forge_id` (FK, nullable), `type` (`scan`|`probe`|`convert`|`ai_clean`|`shelve`), `status` (`queued`|`running`|`done`|`failed`|`cancelled`), `progress_pct`, `error`, `started_at`, `finished_at`
* `duplicate_conflicts`: `id`, `forge_id`, `path_a`, `path_b`, `detected_at`, `resolved_at`

---

## 4. Dual-Provider AI Layer (`internal/ai`)

Implement a single Go interface so local models and paid APIs are interchangeable via config:

```go
type Cleaner interface {
    Propose(ctx context.Context, req CleanRequest) (CleanProposal, error)
}

```

* **Local / OpenAI-Compatible Adapter:** Targets Ollama, llama.cpp, vLLM, or any `/v1/chat/completions` endpoint with `response_format: { type: "json_object" }` or JSON schema enforcement.
* **Paid / Gemini Adapter:** Targets the Gemini API directly with structured output schema enforcement (with optional pluggable Anthropic/OpenAI cloud adapters sharing the same contract).
* **Validation & Fallback:** Every response is unmarshaled and strictly validated against the `CleanProposal` struct (required fields, valid confidence range `0.0–1.0`, sanitized path characters). Invalid outputs retry once with a repair prompt before falling back to `pending_review` instead of crashing the pipeline.

---

## 5. Phased Execution Plan for `agy`

### Phase 1: Foundation, Config & SQLite Store

* Initialize Go module, directory layout, and `cmd/forge` CLI skeleton.
* Build `internal/config` (supporting both local and paid AI provider configs, auto-apply threshold, library/incoming paths, concurrency limits).
* Implement `internal/store` with `modernc.org/sqlite`, WAL mode, embedded SQL migrations, and CRUD helpers for `books`, `operations_log`, `ai_proposals`, and `jobs`.
* **Exit Criteria:** `forge` compiles cleanly; unit tests pass for migrations, WAL concurrency, and config parsing.

### Phase 2: Identity (`FORGE_ID`) & Deterministic Pipeline

* Build `internal/identity`: UUIDv7 generator, partial SHA-256 content fingerprinter, and cross-format `FORGE_ID` tag read/write.
* Build `internal/media`: `ffprobe` metadata extraction, `ffmpeg` M4B conversion wrapper with progress parsing, and safe tag writing.
* Build `internal/pipeline`: `scan` → `settle` (mtime/size stability) → `probe` → `archive` (extract) → `convert` → `tag` → atomic `shelve` with duplicate `FORGE_ID` conflict detection.
* Write every file/tag mutation to `operations_log` with `before_json` / `after_json` snapshots and implement a `RevertOperation(id)` function.
* **Exit Criteria:** End-to-end test ingests a messy sample folder, stamps `FORGE_ID`, converts/shelves it, logs the operation, detects a duplicated `FORGE_ID` copy, and cleanly reverts a move/tag change.

### Phase 3: Job Runner, Event Bus & Dual-Provider AI

* Build `internal/jobs`: bounded worker pool with separate semaphores for CPU-heavy `ffmpeg` jobs vs. I/O/AI calls, internal cron/interval scheduler, and pub/sub event bus.
* Build `internal/audible` metadata lookup with SQLite caching.
* Build `internal/ai` with both the **OpenAI-compatible (local)** and **Gemini (paid)** adapters, structured JSON schema validation, confidence scoring, and prompt versioning.
* Wire auto-apply logic: if `confidence >= cfg.AI.AutoApplyThreshold`, apply via the pipeline, stamp `operations_log` with `source="ai"`, and mark proposal `auto_applied`. Otherwise queue as `pending`.
* **Exit Criteria:** Mocked + live integration tests verify both adapters produce valid proposals, high-confidence items auto-apply and remain revertible, and low-confidence items land in `pending_review`.

### Phase 4: HTTP API & Embedded HTMX Web UI

* Build `internal/api` exposing REST endpoints (`/api/books`, `/api/proposals`, `/api/jobs`, `/api/operations/{id}/revert`) plus `/api/events` (SSE).
* Build `web/templates` + `web/static` embedded via `go:embed`:
* **Dense Library Table:** `24px–28px` rows, monospace columns (`FORGE_ID` short prefix, status badge, author, title, series, format, duration), instant filter/search via HTMX.
* **Review Inbox (Split Pane):** Pending & auto-applied AI proposals on the left, side-by-side field diff + confidence score + Approve / Edit / Reject / Revert buttons on the right with keyboard shortcuts.
* **Live Job Queue & History Log:** Real-time progress bars and operation history streamed via HTMX SSE.


* **Exit Criteria:** Single compiled binary serves the full Web UI with live SSE updates and zero external Node/JS build requirements.

### Phase 5: Bubble Tea TUI, CLI Parity & Packaging

* Build `internal/tui` using Bubble Tea + Lip Gloss + Bubbles, acting strictly as a thin client over the `forge` API/service layer with matching dense tables, proposal diff screen, and job monitor.
* Complete headless `cli` subcommands (`scan`, `review`, `revert`, `status`, `serve`).
* Add `Dockerfile` and `docker-compose.yml` for self-hosted server deployment (mounting incoming/library volumes and SQLite data dir, bundling `ffmpeg`).
* **Exit Criteria:** TUI, Web UI, and CLI stay in sync against a running `forge serve` daemon; cross-platform builds pass for Linux/macOS/Windows.

---

If you want to hand this straight to `agy`, you can save it as `PLAN.md` in your new Go repo root and tell `agy` to execute Phase 1 first with tests before advancing to Phase 2.
