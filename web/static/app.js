(function () {
  const root = document.documentElement;
  const savedTheme = localStorage.getItem("forge-theme") || "dark";
  root.setAttribute("data-theme", savedTheme);

  let rememberedForgeId = null;

  window.forgeToggleTheme = function () {
    const next = root.getAttribute("data-theme") === "dark" ? "light" : "dark";
    root.setAttribute("data-theme", next);
    localStorage.setItem("forge-theme", next);
  };

  window.forgeRememberSelection = function (forgeId) {
    rememberedForgeId = forgeId;
    applyRowSelection(forgeId, false);
  };

  window.forgeCloseModal = function () {
    const modalRoot = document.getElementById("modal-root");
    if (modalRoot) {
      modalRoot.innerHTML = "";
    }
    if (rememberedForgeId) {
      applyRowSelection(rememberedForgeId, false);
    }
  };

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

  document.body.addEventListener("htmx:afterSwap", function (e) {
    if (!rememberedForgeId) return;
    const target = e.detail && e.detail.target;
    if (target && (target.id === "incoming-table-body" || target.id === "books-table-body")) {
      applyRowSelection(rememberedForgeId, true);
    }
  });

  // Allow clicking any dense table row to select it.
  document.addEventListener("click", function (e) {
    const row = e.target.closest && e.target.closest("table.dense tbody tr[data-row]");
    if (row) {
      const id = row.getAttribute("data-row");
      if (id) {
        rememberedForgeId = id;
        applyRowSelection(id, false);
      }
    }
  });

  function isTyping(el) {
    if (!el) return false;
    const tag = el.tagName;
    return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || el.isContentEditable;
  }

  document.addEventListener("keydown", function (e) {
    if (e.key === "Escape") {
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

    // Do not hijack navigation keys while a modal is open.
    const modalRoot = document.getElementById("modal-root");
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
        inboxItems[idx].click();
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

    // Review inbox action shortcuts: a (approve), r (reject), u (revert).
    if (e.key === "a") {
      const btn = document.getElementById("btn-approve-proposal");
      if (btn) { e.preventDefault(); btn.click(); }
    } else if (e.key === "r") {
      const btn = document.getElementById("btn-reject-proposal");
      if (btn) { e.preventDefault(); btn.click(); }
    } else if (e.key === "u") {
      const btn = document.getElementById("btn-revert-proposal");
      if (btn) { e.preventDefault(); btn.click(); }
    }
  });
})();
