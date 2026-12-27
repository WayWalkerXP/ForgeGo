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

  window.openPlayer = async function (bookId) {
    if (!bookId) return;
    const playerUrl = "/ui/player/" + encodeURIComponent(bookId);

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
    if (deleteRoot) {
      deleteRoot.innerHTML = "";
    }
    const triggerBtn = document.getElementById("btn-open-delete-confirm");
    if (triggerBtn) {
      triggerBtn.focus();
    }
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
    } else if (id === "incoming-status" || id === "book-disposition" || id === "archive-status") {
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
    if (target && target.id === "delete-modal-root") {
      const cancelBtn = target.querySelector("#btn-cancel-delete");
      if (cancelBtn) {
        cancelBtn.focus();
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
