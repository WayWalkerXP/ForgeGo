(function () {
  const root = document.documentElement;
  const savedTheme = localStorage.getItem("forge-theme") || "dark";
  root.setAttribute("data-theme", savedTheme);

  // Track all EventSource instances created by HTMX sse.js so we can close them
  // immediately on navigation / unload and never exhaust HTTP/1.1's 6-connection limit.
  const activeEventSources = [];
  if (window.htmx && typeof window.htmx.createEventSource === "function") {
    const origCreateEventSource = window.htmx.createEventSource;
    window.htmx.createEventSource = function (url) {
      const es = origCreateEventSource(url);
      activeEventSources.push(es);
      return es;
    };
  }

  function closeAllSSE() {
    while (activeEventSources.length > 0) {
      const es = activeEventSources.pop();
      try {
        es.close();
      } catch (_err) {}
    }
    const mp = document.getElementById("mini-player");
    if (mp) {
      const audio = mp.querySelector("audio");
      if (audio) {
        try {
          audio.pause();
          audio.removeAttribute("src");
          audio.load();
        } catch (_err) {}
      }
    }
  }

  window.addEventListener("pagehide", closeAllSSE);
  window.addEventListener("beforeunload", closeAllSSE);
  window.addEventListener("pageshow", function (e) {
    if (e.persisted) {
      window.location.reload();
    }
  });

  // Close SSE synchronously on unmodified same-origin link clicks BEFORE the
  // browser opens the navigation request so HTTP/1.1 sockets free immediately.
  document.addEventListener("click", function (e) {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) {
      return;
    }
    const link = e.target.closest && e.target.closest("a[href]");
    if (!link || link.target || link.hasAttribute("download")) {
      return;
    }
    // HTMX-driven links (e.g. Library lens switches) swap in-place without
    // unloading the page, so keep SSE and #mini-player playback active.
    if (link.hasAttribute("hx-get") || link.hasAttribute("hx-post")) {
      return;
    }
    const href = link.getAttribute("href") || "";
    if (!href || href.startsWith("#") || href.startsWith("javascript:")) {
      return;
    }
    if (link.origin === window.location.origin) {
      closeAllSSE();
    }
  });

  let rememberedForgeId = null;
  let modalBusy = false;
  let lastClickedSubmitter = null;
  let pendingPageScrollTop = false;

  window.forgeToggleTheme = function () {
    const next = root.getAttribute("data-theme") === "dark" ? "light" : "dark";
    root.setAttribute("data-theme", next);
    localStorage.setItem("forge-theme", next);
  };

  window.forgeRememberSelection = function (forgeId) {
    rememberedForgeId = forgeId;
    applyRowSelection(forgeId, false);
  };

  async function loadPlayerFromUrl(playerUrl) {
    if ("documentPictureInPicture" in window) {
      try {
        let pipWin = window.documentPictureInPicture.window;
        if (!pipWin || pipWin.closed) {
          pipWin = await window.documentPictureInPicture.requestWindow({
            width: 380,
            height: 170,
          });
        }
        const resp = await fetch(playerUrl);
        if (!resp.ok) {
          throw new Error("Failed to load player (" + resp.status + ")");
        }
        const html = await resp.text();
        pipWin.document.title = "Forge Player";
        if (!pipWin.document.head.querySelector('link[rel="icon"]')) {
          const icon = pipWin.document.createElement("link");
          icon.rel = "icon";
          icon.type = "image/svg+xml";
          icon.href = "/static/favicon.svg";
          pipWin.document.head.appendChild(icon);
        }
        pipWin.document.body.style.margin = "0";
        pipWin.document.body.style.background = "#1d2021";
        pipWin.document.body.innerHTML = html;
        const fallback = document.getElementById("mini-player");
        if (fallback && fallback.innerHTML.trim() !== "") {
          const prevAudio = fallback.querySelector("audio");
          if (prevAudio) {
            prevAudio.pause();
            prevAudio.removeAttribute("src");
            prevAudio.load();
          }
          fallback.innerHTML = "";
        }
        return;
      } catch (_err) {
        // Fall back to in-tab mini-player when PiP is unavailable, non-HTTPS, or denied.
      }
    }

    if (window.htmx && typeof window.htmx.ajax === "function") {
      window.htmx.ajax("GET", playerUrl, {
        target: "#mini-player",
        swap: "innerHTML",
      });
    } else {
      const resp = await fetch(playerUrl);
      if (resp.ok) {
        const mp = document.getElementById("mini-player");
        if (mp) mp.innerHTML = await resp.text();
      }
    }
  }

  window.openPlayer = async function (bookId, relTrackPath) {
    if (!bookId) return;
    let playerUrl = "/ui/player/" + encodeURIComponent(bookId);
    if (relTrackPath) {
      playerUrl += "?track=" + encodeURIComponent(relTrackPath);
    }
    return loadPlayerFromUrl(playerUrl);
  };

  window.openHoldingPlayer = async function (entryId, lens) {
    if (!entryId) return;
    const bucket = lens === "duplicates" ? "duplicates" : "archive";
    const playerUrl = "/ui/archive/" + encodeURIComponent(entryId) + "/player?lens=" + encodeURIComponent(bucket);
    return loadPlayerFromUrl(playerUrl);
  };

  window.forgeCloseModal = function () {
    if (modalBusy) return;
    const modalRoot = document.getElementById("modal-root");
    if (modalRoot) {
      modalRoot.innerHTML = "";
    }
    if (rememberedForgeId) {
      applyRowSelection(rememberedForgeId, false);
    }
  };

  // --- Stage 1A: Single-File Book Upload Modal (sequential streaming XHR) ---
  const ALLOWED_UPLOAD_EXTS = new Set([".m4b", ".m4a", ".mp3", ".flac", ".ogg", ".opus", ".aac"]);
  let uploadQueueState = null;

  function formatUploadBytes(n) {
    if (!Number.isFinite(n) || n <= 0) return "0 B";
    const kb = 1024;
    const mb = kb * 1024;
    const gb = mb * 1024;
    if (n >= gb) return (n / gb).toFixed(2) + " GB";
    if (n >= mb) return (n / mb).toFixed(1) + " MB";
    if (n >= kb) return Math.round(n / kb) + " KB";
    return n + " B";
  }

  function fileExtLower(name) {
    const idx = name.lastIndexOf(".");
    if (idx < 0) return "";
    return name.slice(idx).toLowerCase();
  }

  function refreshIncomingTableAfterUpload() {
    const tbody = document.getElementById("incoming-table-body");
    if (tbody && window.htmx && typeof window.htmx.ajax === "function") {
      const params = new URLSearchParams();
      const ids = [
        ["field", "book-search-field"],
        ["q", "book-search"],
        ["status", "incoming-status"],
        ["sort", "book-sort"],
        ["dir", "book-dir"],
        ["page", "book-page"],
      ];
      ids.forEach(function (pair) {
        const el = document.getElementById(pair[1]);
        if (el && el.value) {
          params.set(pair[0], el.value);
        }
      });
      const qs = params.toString();
      window.htmx.ajax("GET", "/ui/incoming/table" + (qs ? "?" + qs : ""), {
        target: "#incoming-table-body",
        swap: "innerHTML",
      });
      window.htmx.ajax("GET", "/ui/nav/counts", { swap: "none" });
    }
  }

  function renderUploadQueue() {
    const state = uploadQueueState;
    if (!state) return;
    const listEl = document.getElementById("upload-queue-list");
    const summaryEl = document.getElementById("upload-summary-text");
    const cancelBtn = document.getElementById("btn-cancel-uploads");
    const closeBtn = document.getElementById("btn-close-upload-modal");
    const headerClose = document.getElementById("btn-close-upload-x");
    if (!listEl) return;

    if (state.items.length === 0) {
      listEl.innerHTML = '<div class="muted" style="padding:12px;text-align:center;">No files queued yet.</div>';
    } else {
      listEl.innerHTML = "";
      state.items.forEach(function (item) {
        const row = document.createElement("div");
        row.className = "upload-item upload-item-" + item.status;

        const top = document.createElement("div");
        top.className = "upload-item-top";

        const nameSpan = document.createElement("span");
        nameSpan.className = "upload-item-name";
        nameSpan.title = item.name;
        nameSpan.textContent = item.finalName && item.finalName !== item.name
          ? item.name + " -> " + item.finalName
          : item.name;

        const metaSpan = document.createElement("span");
        metaSpan.className = "upload-item-meta";
        const sizeLabel = item.size > 0 ? formatUploadBytes(item.size) + " · " : "";
        metaSpan.textContent = sizeLabel + item.statusText;

        top.appendChild(nameSpan);
        top.appendChild(metaSpan);
        row.appendChild(top);

        const barRow = document.createElement("div");
        barRow.className = "upload-item-bar";
        const track = document.createElement("span");
        track.className = "progress-track upload-progress-track";
        const fill = document.createElement("span");
        fill.className = "progress-fill" +
          (item.status === "done" ? " is-done" : "") +
          (item.status === "error" || item.status === "cancelled" ? " is-failed" : "");
        fill.style.width = Math.max(0, Math.min(100, item.pct)) + "%";
        track.appendChild(fill);
        barRow.appendChild(track);

        const pctSpan = document.createElement("span");
        pctSpan.className = "upload-item-pct";
        pctSpan.textContent = Math.round(item.pct) + "%";
        barRow.appendChild(pctSpan);
        row.appendChild(barRow);

        if (item.error) {
          const errDiv = document.createElement("div");
          errDiv.className = "upload-item-err";
          errDiv.textContent = item.error;
          row.appendChild(errDiv);
        }
        listEl.appendChild(row);
      });
    }

    const doneCount = state.items.filter(function (x) { return x.status === "done"; }).length;
    const errCount = state.items.filter(function (x) { return x.status === "error"; }).length;
    const pendingCount = state.items.filter(function (x) { return x.status === "queued" || x.status === "uploading"; }).length;
    if (summaryEl) {
      if (state.running) {
        summaryEl.textContent = "Uploading sequentially… " + doneCount + " done, " + pendingCount + " remaining";
      } else if (state.items.length > 0) {
        summaryEl.textContent = doneCount + " uploaded" + (errCount > 0 ? ", " + errCount + " failed" : "");
      } else {
        summaryEl.textContent = "Single audio files only (.m4b, .m4a, .mp3, .flac, .ogg, .opus, .aac)";
      }
    }
    if (cancelBtn) {
      cancelBtn.style.display = state.running ? "" : "none";
    }
    if (closeBtn) {
      closeBtn.disabled = state.running;
    }
    if (headerClose) {
      headerClose.disabled = state.running;
    }
  }

  function processNextUpload() {
    const state = uploadQueueState;
    if (!state) return;

    const nextItem = state.items.find(function (x) { return x.status === "queued"; });
    if (!nextItem) {
      state.running = false;
      state.activeXhr = null;
      modalBusy = false;
      renderUploadQueue();
      if (state.succeededInBatch > 0) {
        const count = state.succeededInBatch;
        state.succeededInBatch = 0;
        refreshIncomingTableAfterUpload();
        const toast = document.getElementById("toast-area");
        if (toast) {
          const notice = document.createElement("div");
          notice.className = "notice notice-ok";
          notice.textContent = count === 1
            ? "Uploaded 1 audiobook into incoming and synced"
            : "Uploaded " + count + " audiobooks into incoming and synced";
          toast.innerHTML = "";
          toast.appendChild(notice);
        }
      }
      return;
    }

    state.running = true;
    modalBusy = true;
    nextItem.status = "uploading";
    nextItem.statusText = "Uploading…";
    nextItem.pct = 0;
    renderUploadQueue();

    const xhr = new XMLHttpRequest();
    state.activeXhr = xhr;
    xhr.open("POST", "/api/incoming/upload", true);

    xhr.upload.onprogress = function (evt) {
      if (!evt.lengthComputable || evt.total <= 0) return;
      const pct = Math.min(99, (evt.loaded / evt.total) * 100);
      nextItem.pct = pct;
      nextItem.statusText = pct >= 99 ? "Finalizing & indexing…" : "Uploading " + Math.round(pct) + "%";
      renderUploadQueue();
    };

    xhr.onload = function () {
      state.activeXhr = null;
      let parsed = null;
      try {
        parsed = JSON.parse(xhr.responseText || "{}");
      } catch (_e) {}

      if (xhr.status >= 200 && xhr.status < 300) {
        nextItem.status = "done";
        nextItem.pct = 100;
        if (parsed && parsed.file && parsed.file.final_name) {
          nextItem.finalName = parsed.file.final_name;
          nextItem.statusText = parsed.file.collision_renamed ? "Uploaded (renamed)" : "Uploaded";
        } else {
          nextItem.statusText = "Uploaded";
        }
        state.succeededInBatch += 1;
      } else {
        nextItem.status = "error";
        nextItem.statusText = "Failed";
        nextItem.error = (parsed && parsed.error) ? parsed.error : ("Upload failed (HTTP " + xhr.status + ")");
      }
      renderUploadQueue();
      processNextUpload();
    };

    xhr.onerror = function () {
      state.activeXhr = null;
      nextItem.status = "error";
      nextItem.statusText = "Failed";
      nextItem.error = "Network error during transfer";
      renderUploadQueue();
      processNextUpload();
    };

    xhr.onabort = function () {
      state.activeXhr = null;
      nextItem.status = "cancelled";
      nextItem.statusText = "Cancelled";
      nextItem.error = "Cancelled by user";
      renderUploadQueue();
      processNextUpload();
    };

    const formData = new FormData();
    formData.append("file", nextItem.file, nextItem.name);
    xhr.send(formData);
  }

  function enqueueUploadFiles(files, rejectedFolders) {
    if (!uploadQueueState) return;
    if (rejectedFolders && rejectedFolders.length > 0) {
      rejectedFolders.forEach(function (dirName) {
        uploadQueueState.items.push({
          name: dirName + "/",
          size: 0,
          status: "error",
          statusText: "Rejected",
          pct: 0,
          error: "Folder uploads are not supported — drop single audio files only.",
        });
      });
    }

    Array.from(files || []).forEach(function (file) {
      const ext = fileExtLower(file.name);
      if (!ALLOWED_UPLOAD_EXTS.has(ext)) {
        uploadQueueState.items.push({
          name: file.name,
          size: file.size || 0,
          status: "error",
          statusText: "Rejected",
          pct: 0,
          error: "Unsupported file type (" + (ext || "no extension") + "). Allowed: .m4b, .m4a, .mp3, .flac, .ogg, .opus, .aac",
        });
        return;
      }
      if (file.size === 0) {
        uploadQueueState.items.push({
          name: file.name,
          size: 0,
          status: "error",
          statusText: "Rejected",
          pct: 0,
          error: "File is empty (0 bytes).",
        });
        return;
      }
      uploadQueueState.items.push({
        file: file,
        name: file.name,
        size: file.size,
        status: "queued",
        statusText: "Queued",
        pct: 0,
        error: "",
      });
    });

    renderUploadQueue();
    if (!uploadQueueState.running) {
      processNextUpload();
    }
  }

  window.forgeCancelActiveUploads = function () {
    const state = uploadQueueState;
    if (!state) return;
    state.items.forEach(function (item) {
      if (item.status === "queued") {
        item.status = "cancelled";
        item.statusText = "Cancelled";
      }
    });
    if (state.activeXhr) {
      state.activeXhr.abort();
    } else {
      state.running = false;
      modalBusy = false;
      renderUploadQueue();
    }
  };

  window.forgeOpenUploadModal = function () {
    if (modalBusy) return;
    const modalRoot = document.getElementById("modal-root");
    if (!modalRoot) return;

    uploadQueueState = {
      items: [],
      running: false,
      activeXhr: null,
      succeededInBatch: 0,
    };

    modalRoot.innerHTML =
      '<div class="modal-backdrop" onclick="if (event.target === this) forgeCloseModal()">' +
        '<div id="upload-modal-dialog" class="modal-dialog modal-dialog-upload" role="dialog" aria-modal="true" aria-labelledby="upload-modal-title">' +
          '<div class="modal-header">' +
            '<div>' +
              '<h2 id="upload-modal-title" class="modal-title">Upload Audiobooks to Incoming</h2>' +
              '<div class="muted" style="font-size:11px;">Single-file audiobooks only (.m4b, .m4a, .mp3, .flac, .ogg, .opus, .aac) · Sequential streaming upload · No folder uploads</div>' +
            '</div>' +
            '<div class="modal-header-actions">' +
              '<button id="btn-close-upload-x" type="button" class="btn btn-xs" onclick="forgeCloseModal()" title="Close (Esc)">✕</button>' +
            '</div>' +
          '</div>' +
          '<div class="modal-body">' +
            '<div id="upload-dropzone" class="upload-dropzone" tabindex="0">' +
              '<div class="upload-dropzone-title">Drop single-file audiobooks here</div>' +
              '<div class="muted" style="font-size:11px;margin:4px 0 8px;">Multiple single-file books can be dropped together and upload one at a time. Collisions auto-suffix instead of overwriting.</div>' +
              '<button type="button" id="btn-pick-upload-files" class="btn btn-primary">Choose Audio Files…</button>' +
              '<input id="upload-file-input" type="file" multiple accept=".m4b,.m4a,.mp3,.flac,.ogg,.opus,.aac" style="display:none;">' +
            '</div>' +
            '<div id="upload-queue-list" class="upload-list"></div>' +
            '<div class="modal-footer">' +
              '<span id="upload-summary-text" class="muted" style="font-size:11px;"></span>' +
              '<div style="display:flex;gap:8px;">' +
                '<button id="btn-cancel-uploads" type="button" class="btn btn-danger" style="display:none;" onclick="forgeCancelActiveUploads()">Cancel Upload</button>' +
                '<button id="btn-close-upload-modal" type="button" class="btn" onclick="forgeCloseModal()">Close</button>' +
              '</div>' +
            '</div>' +
          '</div>' +
        '</div>' +
      '</div>';

    const dropzone = document.getElementById("upload-dropzone");
    const fileInput = document.getElementById("upload-file-input");
    const pickBtn = document.getElementById("btn-pick-upload-files");

    if (pickBtn && fileInput) {
      pickBtn.addEventListener("click", function () {
        fileInput.click();
      });
      fileInput.addEventListener("change", function () {
        if (fileInput.files && fileInput.files.length > 0) {
          enqueueUploadFiles(fileInput.files, []);
          fileInput.value = "";
        }
      });
    }

    if (dropzone) {
      ["dragenter", "dragover"].forEach(function (evName) {
        dropzone.addEventListener(evName, function (e) {
          e.preventDefault();
          e.stopPropagation();
          dropzone.classList.add("is-dragover");
        });
      });
      ["dragleave", "drop"].forEach(function (evName) {
        dropzone.addEventListener(evName, function (e) {
          e.preventDefault();
          e.stopPropagation();
          dropzone.classList.remove("is-dragover");
        });
      });
      dropzone.addEventListener("drop", function (e) {
        const dt = e.dataTransfer;
        if (!dt) return;
        const acceptedFiles = [];
        const rejectedDirs = [];
        if (dt.items && dt.items.length > 0) {
          Array.from(dt.items).forEach(function (it) {
            if (it.kind !== "file") return;
            const entry = typeof it.webkitGetAsEntry === "function" ? it.webkitGetAsEntry() : null;
            if (entry && entry.isDirectory) {
              rejectedDirs.push(entry.name || "Folder");
              return;
            }
            const f = it.getAsFile();
            if (f) acceptedFiles.push(f);
          });
        } else if (dt.files && dt.files.length > 0) {
          Array.from(dt.files).forEach(function (f) { acceptedFiles.push(f); });
        }
        enqueueUploadFiles(acceptedFiles, rejectedDirs);
      });
    }

    renderUploadQueue();
  };

  // --- Stage 1B: Folder Book Track & Chapter Editor Helpers ---
  function getTrackEditorRows(btnOrEl) {
    const scope = (btnOrEl && btnOrEl.closest && btnOrEl.closest(".modal-dialog")) || document;
    const tbody = scope.querySelector("#tracks-edit-tbody");
    if (!tbody) return { tbody: null, rows: [] };
    return { tbody: tbody, rows: Array.from(tbody.querySelectorAll("tr.track-edit-row")) };
  }

  function setTracksResetFlag(val) {
    const flag = document.getElementById("tracks-reset-overrides");
    if (flag) flag.value = val ? "true" : "false";
    const errBox = document.getElementById("tracks-modal-error");
    if (errBox) errBox.innerHTML = "";
  }

  window.forgeTracksMarkEdited = function () {
    setTracksResetFlag(false);
  };

  window.forgeTracksAutoNumber = function (btn) {
    const info = getTrackEditorRows(btn);
    if (!info.tbody) return;
    info.rows.sort(function (a, b) {
      return parseInt(a.dataset.naturalIndex || "0", 10) - parseInt(b.dataset.naturalIndex || "0", 10);
    });
    info.rows.forEach(function (row, idx) {
      info.tbody.appendChild(row);
      const numInput = row.querySelector('input[name="track_number"]');
      if (numInput) numInput.value = String(idx + 1);
    });
    setTracksResetFlag(false);
  };

  window.forgeTracksFillFromFilenames = function (btn) {
    const info = getTrackEditorRows(btn);
    if (!info.tbody) return;
    info.rows.forEach(function (row, idx) {
      const titleInput = row.querySelector('input[name="chapter_title"]');
      if (titleInput) {
        const cleaned = (row.dataset.filenameTitle || "").trim();
        titleInput.value = cleaned || ("Chapter " + (idx + 1));
      }
    });
    setTracksResetFlag(false);
  };

  window.forgeTracksNumberChapters = function (btn) {
    const info = getTrackEditorRows(btn);
    if (!info.tbody) return;
    info.rows.sort(function (a, b) {
      const na = parseInt((a.querySelector('input[name="track_number"]') || {}).value || "0", 10) || 0;
      const nb = parseInt((b.querySelector('input[name="track_number"]') || {}).value || "0", 10) || 0;
      if (na !== nb) return na - nb;
      return parseInt(a.dataset.naturalIndex || "0", 10) - parseInt(b.dataset.naturalIndex || "0", 10);
    });
    info.rows.forEach(function (row, idx) {
      info.tbody.appendChild(row);
      const numInput = row.querySelector('input[name="track_number"]');
      if (numInput) numInput.value = String(idx + 1);
      const titleInput = row.querySelector('input[name="chapter_title"]');
      if (titleInput) titleInput.value = "Chapter " + (idx + 1);
    });
    setTracksResetFlag(false);
  };

  window.forgeTracksResetDetected = function (btn) {
    const info = getTrackEditorRows(btn);
    if (!info.tbody) return;
    info.rows.sort(function (a, b) {
      return parseInt(a.dataset.naturalIndex || "0", 10) - parseInt(b.dataset.naturalIndex || "0", 10);
    });
    info.rows.forEach(function (row, idx) {
      info.tbody.appendChild(row);
      const numInput = row.querySelector('input[name="track_number"]');
      if (numInput) numInput.value = String(idx + 1);
      const titleInput = row.querySelector('input[name="chapter_title"]');
      if (titleInput) titleInput.value = row.dataset.detectedTitle || ("Chapter " + (idx + 1));
    });
    setTracksResetFlag(true);
  };

  // --- Stage 3B: Normalize Entities Helpers ---
  let normalizePreviewTimer = null;
  window.forgeNormalizeTriggerPreview = function () {
    if (normalizePreviewTimer) {
      clearTimeout(normalizePreviewTimer);
    }
    normalizePreviewTimer = setTimeout(function () {
      document.body.dispatchEvent(new CustomEvent("forgeNormalizePreviewChanged"));
    }, 120);
  };

  window.forgeNormalizeUseTarget = function (name) {
    const targetInput = document.getElementById("normalize-target");
    if (targetInput) {
      targetInput.value = name || "";
      targetInput.focus();
      window.forgeNormalizeTriggerPreview();
    }
  };

  window.forgeNormalizeSelectGroup = function (simKey, suggestedTarget) {
    const tbody = document.getElementById("normalize-entity-tbody");
    if (!tbody || !simKey) return;
    tbody.querySelectorAll("tr[data-sim-key]").forEach(function (row) {
      if (row.dataset.simKey === simKey) {
        const cb = row.querySelector(".norm-source-check");
        if (cb) cb.checked = true;
      }
    });
    const targetInput = document.getElementById("normalize-target");
    if (targetInput && suggestedTarget) {
      targetInput.value = suggestedTarget;
    }
    window.forgeNormalizeTriggerPreview();
  };

  window.forgeNormalizeToggleVisible = function (masterCb) {
    const tbody = document.getElementById("normalize-entity-tbody");
    if (!tbody || !masterCb) return;
    tbody.querySelectorAll(".norm-source-check").forEach(function (cb) {
      cb.checked = masterCb.checked;
    });
    window.forgeNormalizeTriggerPreview();
  };

  // --- Stage 4C: "Not Duplicates" Rationale Preset Chip Selection ---
  window.forgeSelectIgnoreReason = function (btn, key) {
    if (!btn) return;
    const modal = btn.closest(".modal-dialog") || document;
    const hidden = modal.querySelector("#ignore-reason-category");
    const noteInput = modal.querySelector("#ignore-reason-note");
    const wasActive = btn.classList.contains("active");

    modal.querySelectorAll(".reason-chip").forEach(function (chip) {
      chip.classList.remove("active");
    });

    if (wasActive) {
      if (hidden) hidden.value = "";
    } else {
      btn.classList.add("active");
      if (hidden) hidden.value = key || "";
    }
    if (noteInput) {
      noteInput.focus();
    }
  };

  // --- Stage 5: Series Lens Lazy Expansion & Open-Row Persistence ---
  function syncOpenSeriesInput() {
    const input = document.getElementById("series-open-keys");
    if (!input) return;
    const keys = [];
    document.querySelectorAll(".series-card.is-open").forEach(function (card) {
      const urlKey = card.getAttribute("data-series-url-key");
      if (urlKey) keys.push(urlKey);
    });
    input.value = keys.join("|");
  }

  window.forgeToggleSeriesRow = function (rowEl) {
    if (!rowEl) return;
    const card = rowEl.closest(".series-card");
    if (!card) return;
    const body = card.querySelector(".series-expand-body");
    const caret = rowEl.querySelector(".series-caret");
    if (!body) return;

    const isOpen = card.classList.contains("is-open");
    if (isOpen) {
      card.classList.remove("is-open");
      body.style.display = "none";
      rowEl.setAttribute("aria-expanded", "false");
      if (caret) caret.textContent = "▸";
      syncOpenSeriesInput();
      return;
    }

    card.classList.add("is-open");
    body.style.display = "block";
    rowEl.setAttribute("aria-expanded", "true");
    if (caret) caret.textContent = "▾";
    syncOpenSeriesInput();

    const urlKey = card.getAttribute("data-series-url-key") || "";
    if (!urlKey) return;
    const novCb = document.getElementById("series-novellas");
    const omnCb = document.getElementById("series-omnibuses");
    const ignCb = document.getElementById("series-ignored");
    const qs = new URLSearchParams();
    qs.set("novellas", novCb && novCb.checked ? "1" : "0");
    qs.set("omnibuses", omnCb && omnCb.checked ? "1" : "0");
    qs.set("ignored", ignCb && ignCb.checked ? "1" : "0");
    const endpoint = "/ui/library/series/" + encodeURIComponent(urlKey) + "/books?" + qs.toString();

    body.innerHTML = '<div class="series-hidden-note">Loading books…</div>';
    if (window.htmx && typeof window.htmx.ajax === "function") {
      window.htmx.ajax("GET", endpoint, {
        target: body,
        swap: "innerHTML",
      });
    } else {
      fetch(endpoint)
        .then(function (r) { return r.text(); })
        .then(function (html) { body.innerHTML = html; })
        .catch(function () { body.innerHTML = '<div class="series-hidden-note">Failed loading series books.</div>'; });
    }
  };

  window.forgeOpenKeysModal = function () {
    if (modalBusy) return;
    const modalRoot = document.getElementById("modal-root");
    if (!modalRoot) return;
    modalRoot.innerHTML =
      '<div class="modal-backdrop" onclick="if (event.target === this) forgeCloseModal()">' +
        '<div id="keys-modal-dialog" class="modal-dialog modal-dialog-sm" role="dialog" aria-modal="true" aria-labelledby="keys-modal-title">' +
          '<div class="modal-header">' +
            '<h2 id="keys-modal-title" class="modal-title">Keyboard Shortcuts</h2>' +
            '<div class="modal-header-actions">' +
              '<button type="button" class="btn btn-xs" onclick="forgeCloseModal()" title="Close (Esc)">✕</button>' +
            '</div>' +
          '</div>' +
          '<div class="modal-body">' +
            '<div class="keys-section-title">Listings (Incoming, Library, Archive)</div>' +
            '<table class="keys-table">' +
              '<tr><td class="keys-col-key"><span class="kbd">/</span></td><td>Focus search box</td></tr>' +
              '<tr><td class="keys-col-key"><span class="kbd">j</span> / <span class="kbd">k</span></td><td>Select next / previous row</td></tr>' +
              '<tr><td class="keys-col-key"><span class="kbd">[</span> / <span class="kbd">]</span></td><td>Previous / next page (250 per page)</td></tr>' +
              '<tr><td class="keys-col-key"><span class="kbd">Enter</span></td><td>Jump directly to page (in page number box)</td></tr>' +
            '</table>' +
            '<div class="keys-section-title">Review Inbox</div>' +
            '<table class="keys-table">' +
              '<tr><td class="keys-col-key"><span class="kbd">j</span> / <span class="kbd">k</span></td><td>Next / previous proposal</td></tr>' +
              '<tr><td class="keys-col-key"><span class="kbd">a</span></td><td>Approve &amp; apply selected proposal</td></tr>' +
              '<tr><td class="keys-col-key"><span class="kbd">r</span></td><td>Reject selected proposal</td></tr>' +
              '<tr><td class="keys-col-key"><span class="kbd">u</span></td><td>Revert applied proposal</td></tr>' +
              '<tr><td class="keys-col-key"><span class="kbd">d</span></td><td>Acknowledge &amp; clear resolved item</td></tr>' +
            '</table>' +
            '<div class="keys-section-title">General</div>' +
            '<table class="keys-table">' +
              '<tr><td class="keys-col-key"><span class="kbd">?</span></td><td>Show / hide keyboard shortcuts</td></tr>' +
              '<tr><td class="keys-col-key"><span class="kbd">Esc</span></td><td>Close open modal or confirmation dialog</td></tr>' +
            '</table>' +
            '<div class="modal-footer">' +
              '<span class="muted" style="font-size:11px;">Shortcuts are ignored while typing in an input.</span>' +
              '<button id="btn-close-keys-modal" type="button" class="btn" onclick="forgeCloseModal()">Close</button>' +
            '</div>' +
          '</div>' +
        '</div>' +
      '</div>';
    const closeBtn = document.getElementById("btn-close-keys-modal");
    if (closeBtn) closeBtn.focus();
  };

  window.forgeCloseDeleteConfirm = function () {
    if (modalBusy) return;
    const deleteRoot = document.getElementById("delete-modal-root");
    if (deleteRoot && deleteRoot.innerHTML.trim() !== "") {
      deleteRoot.innerHTML = "";
      const triggerBtn = document.getElementById("btn-open-delete-confirm");
      if (triggerBtn) {
        triggerBtn.focus();
      }
      return;
    }
    window.forgeCloseModal();
  };

  function syncSortHeaders() {
    const sortInput = document.getElementById("book-sort");
    const dirInput = document.getElementById("book-dir");
    if (!sortInput || !dirInput) return;
    const activeCol = sortInput.value || "";
    const activeDir = dirInput.value === "desc" ? "desc" : "asc";
    document.querySelectorAll("th.sortable").forEach((th) => {
      const col = th.getAttribute("data-sort");
      const ind = th.querySelector(".sort-ind");
      if (col && col === activeCol) {
        th.classList.add("is-sorted");
        if (ind) ind.textContent = activeDir === "desc" ? " ▼" : " ▲";
      } else {
        th.classList.remove("is-sorted");
        if (ind) ind.textContent = "";
      }
    });
  }

  function resetBookPage() {
    const pageInput = document.getElementById("book-page");
    if (pageInput) {
      pageInput.value = "1";
    }
  }

  function syncSearchPlaceholder() {
    const fieldSelect = document.getElementById("book-search-field");
    const searchInput = document.getElementById("book-search");
    if (!fieldSelect || !searchInput) return;
    const val = fieldSelect.value || "";
    if (!val) {
      searchInput.placeholder = "Filter all fields… (/)";
      return;
    }
    const opt = fieldSelect.options[fieldSelect.selectedIndex];
    const label = opt ? opt.textContent.trim() : val;
    searchInput.placeholder = "Filter by " + label + "… (/)";
  }

  window.forgeGoToPage = function (targetPage) {
    const pageInput = document.getElementById("book-page");
    if (!pageInput) return;
    let p = parseInt(targetPage, 10);
    if (!Number.isFinite(p) || p < 1) {
      p = 1;
    }
    pageInput.value = String(p);
    pendingPageScrollTop = true;
    document.body.dispatchEvent(new CustomEvent("forgePageChanged"));
  };

  // Capture-phase listeners reset pagination to page 1 BEFORE HTMX reads form values.
  document.addEventListener("input", function (e) {
    if (e.target && e.target.id === "book-search") {
      resetBookPage();
    }
  }, true);

  document.addEventListener("change", function (e) {
    if (!e.target) return;
    const id = e.target.id;
    if (id === "book-search-field") {
      syncSearchPlaceholder();
      resetBookPage();
    } else if (id === "incoming-status" || id === "book-disposition" || id === "archive-status" || id === "series-sort") {
      resetBookPage();
    }
  }, true);

  window.forgeToggleSort = function (th) {
    const sortInput = document.getElementById("book-sort");
    const dirInput = document.getElementById("book-dir");
    if (!sortInput || !dirInput || !th) return;
    const col = th.getAttribute("data-sort") || "";
    if (!col) return;

    if (sortInput.value === col) {
      dirInput.value = dirInput.value === "desc" ? "asc" : "desc";
    } else {
      sortInput.value = col;
      dirInput.value = "asc";
    }
    resetBookPage();
    pendingPageScrollTop = true;
    syncSortHeaders();
    document.body.dispatchEvent(new CustomEvent("forgeSortChanged"));
  };

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", function () {
      syncSortHeaders();
      syncSearchPlaceholder();
      initToastAutoDismiss();
    });
  } else {
    syncSortHeaders();
    syncSearchPlaceholder();
    initToastAutoDismiss();
  }

  function initToastAutoDismiss() {
    const toastArea = document.getElementById("toast-area");
    if (!toastArea) return;

    let fadeTimer = null;
    let clearTimer = null;

    function clearTimers() {
      if (fadeTimer) { clearTimeout(fadeTimer); fadeTimer = null; }
      if (clearTimer) { clearTimeout(clearTimer); clearTimer = null; }
    }

    function scheduleDismiss() {
      clearTimers();
      if (toastArea.children.length === 0) return;
      toastArea.classList.remove("toast-fade");
      fadeTimer = setTimeout(function () {
        toastArea.classList.add("toast-fade");
        clearTimer = setTimeout(function () {
          toastArea.innerHTML = "";
          toastArea.classList.remove("toast-fade");
        }, 350);
      }, 10000);
    }

    toastArea.addEventListener("click", function () {
      clearTimers();
      toastArea.innerHTML = "";
      toastArea.classList.remove("toast-fade");
    });

    const obs = new MutationObserver(scheduleDismiss);
    obs.observe(toastArea, { childList: true, subtree: true });
    scheduleDismiss();
  }

  function applyRowSelection(forgeId, scrollIntoView) {
    if (!forgeId) return;
    const rows = Array.from(document.querySelectorAll("table.dense tbody tr[data-row]"));
    rows.forEach((el) => {
      if (el.getAttribute("data-row") === forgeId) {
        el.classList.add("selected");
        if (scrollIntoView) {
          el.scrollIntoView({ block: "nearest" });
        }
      } else {
        el.classList.remove("selected");
      }
    });
  }

  // Re-apply selection after HTMX refreshes table rows (e.g. after modal save or SSE update).
  document.body.addEventListener("forgeBookSaved", function (e) {
    if (e.detail && e.detail.forgeId) {
      rememberedForgeId = e.detail.forgeId;
    }
  });

  document.body.addEventListener("forgeBookDeleted", function (e) {
    if (e.detail && e.detail.forgeId && rememberedForgeId === e.detail.forgeId) {
      rememberedForgeId = null;
    }
  });

  document.body.addEventListener("forgeLibraryCount", function (e) {
    const el = document.getElementById("library-count-summary");
    if (el && e.detail && typeof e.detail.text === "string") {
      el.textContent = e.detail.text;
    }
  });

  document.body.addEventListener("forgeArchiveCount", function (e) {
    const el = document.getElementById("archive-count-summary");
    if (el && e.detail && typeof e.detail.text === "string") {
      el.textContent = e.detail.text;
    }
  });

  document.body.addEventListener("htmx:afterSwap", function (e) {
    const target = e.detail && e.detail.target;
    if (target && target.id === "modal-root") {
      const noteInput = target.querySelector("#ignore-reason-note");
      if (noteInput) {
        noteInput.focus();
      }
      return;
    }
    if (target && target.id === "delete-modal-root") {
      const cancelBtn = target.querySelector("#btn-cancel-delete");
      if (cancelBtn) {
        cancelBtn.focus();
      }
      return;
    }
    if (target && target.id === "library-lens-root") {
      syncSortHeaders();
      syncSearchPlaceholder();
      if (rememberedForgeId) {
        applyRowSelection(rememberedForgeId, false);
      }
      return;
    }
    if (target && (target.id === "incoming-table-body" || target.id === "books-table-body" || target.id === "archive-table-body")) {
      if (pendingPageScrollTop) {
        pendingPageScrollTop = false;
        const wrap = target.closest(".table-wrap");
        if (wrap) wrap.scrollTop = 0;
      }
      if (rememberedForgeId && (target.id === "incoming-table-body" || target.id === "books-table-body")) {
        applyRowSelection(rememberedForgeId, true);
      }
    }
  });

  // Track which submit button triggered an HTMX form so multi-button forms highlight the right one.
  document.addEventListener("click", function (e) {
    const submitBtn = e.target.closest && e.target.closest('button[type="submit"], button:not([type])');
    if (submitBtn && submitBtn.form) {
      lastClickedSubmitter = submitBtn;
    }

    const row = e.target.closest && e.target.closest("table.dense tbody tr[data-row]");
    if (row) {
      const id = row.getAttribute("data-row");
      if (id) {
        rememberedForgeId = id;
        applyRowSelection(id, false);
      }
    }
  });

  function setFormBusy(form, busy) {
    if (!form) return;
    const isSaveForm = form.getAttribute("data-save-form") === "true";
    const isLibrary = form.getAttribute("data-is-library") === "true";
    const dialog = form.closest(".modal-dialog");

    if (isSaveForm) {
      modalBusy = busy;
    }

    const scope = (isSaveForm && dialog) ? dialog : form;
    const buttons = scope.querySelectorAll("button");

    if (busy) {
      let activeBtn = (lastClickedSubmitter && form.contains(lastClickedSubmitter))
        ? lastClickedSubmitter
        : form.querySelector('button[data-busy-label], button[type="submit"]');

      buttons.forEach((btn) => {
        btn.dataset.prevDisabled = btn.disabled ? "1" : "0";
        btn.disabled = true;
      });
      if (activeBtn && activeBtn.dataset.busyLabel) {
        activeBtn.dataset.origLabel = activeBtn.textContent;
        activeBtn.textContent = activeBtn.dataset.busyLabel;
        activeBtn.classList.add("btn-busy");
      }
      if (isSaveForm) {
        const hint = form.querySelector(".modal-saving-hint");
        if (hint) {
          const customHint = form.getAttribute("data-busy-hint");
          hint.textContent = customHint
            ? customHint
            : (isLibrary
                ? "Writing tags to file — large files over network storage may take a minute…"
                : "Saving changes…");
        }
      }
    } else {
      buttons.forEach((btn) => {
        if (btn.dataset.origLabel !== undefined) {
          btn.textContent = btn.dataset.origLabel;
          delete btn.dataset.origLabel;
        }
        btn.classList.remove("btn-busy");
        if (btn.dataset.prevDisabled !== undefined) {
          btn.disabled = btn.dataset.prevDisabled === "1";
          delete btn.dataset.prevDisabled;
        } else {
          btn.disabled = false;
        }
      });
      const hint = form.querySelector(".modal-saving-hint");
      if (hint) hint.textContent = "";
    }
  }

  document.body.addEventListener("htmx:beforeRequest", function (e) {
    const elt = e.detail && e.detail.elt;
    if (!elt) return;
    const form = elt.tagName === "FORM" ? elt : (elt.closest && elt.closest("form"));
    if (form && form.querySelector("button[data-busy-label]")) {
      setFormBusy(form, true);
    }
  });

  function clearFormBusy(e) {
    const elt = e.detail && e.detail.elt;
    const form = elt && (elt.tagName === "FORM" ? elt : (elt.closest && elt.closest("form")));
    if (form && form.querySelector("button[data-busy-label]")) {
      setFormBusy(form, false);
    } else {
      modalBusy = false;
    }
    lastClickedSubmitter = null;
  }

  document.body.addEventListener("htmx:afterRequest", clearFormBusy);
  document.body.addEventListener("htmx:sendError", clearFormBusy);
  document.body.addEventListener("htmx:responseError", clearFormBusy);

  function isTyping(el) {
    if (!el) return false;
    const tag = el.tagName;
    return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || el.isContentEditable;
  }

  document.addEventListener("keydown", function (e) {
    if (e.key === "Escape") {
      const deleteRoot = document.getElementById("delete-modal-root");
      if (deleteRoot && deleteRoot.innerHTML.trim() !== "") {
        e.preventDefault();
        window.forgeCloseDeleteConfirm();
        return;
      }
      const modalRoot = document.getElementById("modal-root");
      if (modalRoot && modalRoot.innerHTML.trim() !== "") {
        e.preventDefault();
        window.forgeCloseModal();
        return;
      }
    }

    if (isTyping(e.target) || e.metaKey || e.ctrlKey || e.altKey) {
      return;
    }

    const modalRoot = document.getElementById("modal-root");

    // "?" toggles the Keyboard Shortcuts modal when no other modal is open.
    if (e.key === "?") {
      if (document.getElementById("keys-modal-dialog")) {
        e.preventDefault();
        window.forgeCloseModal();
        return;
      }
      if (!modalRoot || modalRoot.innerHTML.trim() === "") {
        e.preventDefault();
        window.forgeOpenKeysModal();
        return;
      }
    }

    // Do not hijack navigation keys while a modal is open.
    if (modalRoot && modalRoot.innerHTML.trim() !== "") {
      return;
    }

    // "/" focuses search box if present.
    if (e.key === "/") {
      const search = document.getElementById("book-search");
      if (search) {
        e.preventDefault();
        search.focus();
        search.select();
      }
      return;
    }

    // "[" / "]" navigate previous/next table page when available.
    if (e.key === "[" || e.key === "]") {
      const btnId = e.key === "[" ? "btn-page-prev" : "btn-page-next";
      const btn = document.getElementById(btnId);
      if (btn && !btn.disabled) {
        e.preventDefault();
        btn.click();
      }
      return;
    }

    // j / k navigation across dense table rows or review inbox items.
    if (e.key === "j" || e.key === "k") {
      const inboxItems = Array.from(document.querySelectorAll(".inbox-item"));
      if (inboxItems.length > 0) {
        e.preventDefault();
        let idx = inboxItems.findIndex((el) => el.classList.contains("active"));
        idx = e.key === "j" ? Math.min(inboxItems.length - 1, idx + 1) : Math.max(0, idx - 1);
        if (idx < 0) idx = 0;
        inboxItems.forEach((el) => el.classList.remove("active"));
        inboxItems[idx].classList.add("active");
        const target = inboxItems[idx].querySelector(".inbox-item-main") || inboxItems[idx];
        target.click();
        inboxItems[idx].scrollIntoView({ block: "nearest" });
        return;
      }

      const rows = Array.from(document.querySelectorAll("table.dense tbody tr[data-row]"));
      if (rows.length > 0) {
        e.preventDefault();
        let idx = rows.findIndex((el) => el.classList.contains("selected"));
        idx = e.key === "j" ? Math.min(rows.length - 1, idx + 1) : Math.max(0, idx - 1);
        if (idx < 0) idx = 0;
        rows.forEach((el) => el.classList.remove("selected"));
        rows[idx].classList.add("selected");
        rememberedForgeId = rows[idx].getAttribute("data-row");
        rows[idx].scrollIntoView({ block: "nearest" });
      }
      return;
    }

    // Review inbox action shortcuts: a (approve), r (reject), u (revert), d (acknowledge).
    if (e.key === "a") {
      const btn = document.getElementById("btn-approve-proposal");
      if (btn) { e.preventDefault(); btn.click(); }
    } else if (e.key === "r") {
      const btn = document.getElementById("btn-reject-proposal");
      if (btn) { e.preventDefault(); btn.click(); }
    } else if (e.key === "u") {
      const btn = document.getElementById("btn-revert-proposal");
      if (btn) { e.preventDefault(); btn.click(); }
    } else if (e.key === "d") {
      const btn = document.getElementById("btn-acknowledge-proposal");
      if (btn) { e.preventDefault(); btn.click(); }
    }
  });
})();
