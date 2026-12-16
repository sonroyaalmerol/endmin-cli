(() => {
  "use strict";
  const storage = {
    overview: "endfield-overview",
    side: "endfield-side-panel",
    tab: "endfield-side-tab",
    filters: "endfield-filters",
  };
  const scrollEl = () => document.getElementById("conversation-scroll");
  const streamEl = () => document.getElementById("stream");
  const jumpEl = () => document.getElementById("jump-latest");
  const sideEl = () => document.getElementById("side-panel");

  const pinned = () => {
    const el = scrollEl();
    return !el || el.dataset.pinned !== "false";
  };
  const updateJump = () => {
    const jump = jumpEl();
    if (!jump) return;
    jump.hidden = pinned();
    jump.classList.toggle("flex", !jump.hidden);
  };
  const scrollToBottom = (smooth) => {
    const el = scrollEl();
    if (!el) return;
    el.dataset.pinned = "true";
    if (smooth && el.scrollTo) el.scrollTo({ top: el.scrollHeight, behavior: "smooth" });
    else el.scrollTop = el.scrollHeight;
    updateJump();
  };
  const follow = () => {
    if (pinned()) scrollToBottom(false);
    else updateJump();
  };

  const selectTab = (button) => {
    const group = button.closest("[data-tabs]");
    if (!group) return;
    group.querySelectorAll("[data-tab]").forEach((tab) => {
      tab.setAttribute("aria-selected", tab === button ? "true" : "false");
    });
    document.querySelectorAll(`[data-tab-panel="${group.dataset.tabs}"]`).forEach((panel) => {
      panel.hidden = panel.dataset.tab !== button.dataset.tab;
    });
    if (group.dataset.tabs === "side") {
      localStorage.setItem(storage.tab, button.dataset.tab || "");
    }
  };

  const readBool = (key, fallback) => {
    const value = localStorage.getItem(key);
    if (value === null) return fallback;
    return value === "true";
  };

  let overlayOpen = false;
  const wideQuery = window.matchMedia("(min-width: 80rem)");
  const isWide = () => wideQuery.matches;
  const dockedOverviewOpen = () => readBool(storage.overview, true);
  const syncOverviewButtons = (open) => {
    document.querySelectorAll("[data-ui-overview-toggle]").forEach((button) => {
      button.setAttribute("aria-pressed", open ? "true" : "false");
      button.classList.toggle("ef-accent-on", open);
    });
  };
  const setOverview = (open, persist) => {
    document.querySelectorAll('[data-panel="overview"]').forEach((panel) => {
      delete panel.dataset.overlay;
      panel.dataset.open = open ? "true" : "false";
    });
    syncOverviewButtons(open);
    if (persist) localStorage.setItem(storage.overview, open ? "true" : "false");
  };
  const setOverlay = (open) => {
    overlayOpen = open;
    document.querySelectorAll('[data-panel="overview"]').forEach((panel) => {
      if (open) panel.dataset.overlay = "true";
      else delete panel.dataset.overlay;
      panel.dataset.open = open ? "true" : "false";
    });
    syncOverviewButtons(open);
  };
  const restoreOverview = () => {
    if (isWide()) setOverview(dockedOverviewOpen(), false);
    else if (overlayOpen) setOverlay(true);
  };
  const toggleOverview = () => {
    if (isWide()) setOverview(!dockedOverviewOpen(), true);
    else setOverlay(!overlayOpen);
  };
  const initialiseOverview = () => {
    overlayOpen = false;
    if (isWide()) setOverview(dockedOverviewOpen(), false);
    else setOverlay(false);
  };
  wideQuery.addEventListener("change", initialiseOverview);

  const setSide = (open, persist) => {
    const panel = sideEl();
    if (!panel) return;
    panel.dataset.open = open ? "true" : "false";
    const shell = document.getElementById("workspace-shell");
    if (shell) shell.dataset.sideOpen = open ? "true" : "false";
    document.querySelectorAll("[data-ui-sidepanel-toggle]").forEach((button) => {
      button.setAttribute("aria-expanded", open ? "true" : "false");
      button.classList.toggle("ef-accent-on", open);
    });
    if (persist) localStorage.setItem(storage.side, open ? "true" : "false");
  };

  const workspaceSidebar = () => document.getElementById("sidebar");
  const setWorkspaceSidebar = (open) => {
    const sidebar = workspaceSidebar();
    if (!sidebar) return;
    sidebar.dataset.mobileOpen = open ? "true" : "false";
    const backdrop = document.querySelector("[data-sidebar-backdrop]");
    if (backdrop) backdrop.hidden = !open;
    document.querySelectorAll("[data-workspace-menu]").forEach((button) => {
      button.setAttribute("aria-expanded", open ? "true" : "false");
    });
  };

  const filters = () => {
    try {
      return JSON.parse(localStorage.getItem(storage.filters) || "{}") || {};
    } catch {
      return {};
    }
  };
  const applyFilters = () => {
    const stream = streamEl();
    const state = filters();
    ["thinking", "tools", "events"].forEach((name) => {
      const on = state[name] !== false;
      if (stream) stream.classList.toggle(`hide-${name}`, !on);
      document.querySelectorAll(`[data-stream-filter="${name}"]`).forEach((button) => {
        button.setAttribute("aria-pressed", on ? "true" : "false");
        button.classList.toggle("is-active", on);
      });
    });
  };
  const toggleFilter = (name) => {
    const state = filters();
    state[name] = state[name] === false;
    localStorage.setItem(storage.filters, JSON.stringify(state));
    applyFilters();
  };

  const openKeys = new Set();
  const touchedKeys = new Set();
  const bindDetails = (root) => {
    const scope = root && root.querySelectorAll ? root : document;
    scope.querySelectorAll("details[data-persist]").forEach((el) => {
      if (el.dataset.bound === "1") return;
      el.dataset.bound = "1";
      el.addEventListener("toggle", () => {
        if (el.dataset.programmatic === "1") {
          delete el.dataset.programmatic;
          return;
        }
        if (el.dataset.userToggle !== "1") return;
        delete el.dataset.userToggle;
        touchedKeys.add(el.dataset.persist);
        if (el.open) openKeys.add(el.dataset.persist);
        else openKeys.delete(el.dataset.persist);
      });
      const summary = el.querySelector("summary");
      if (!summary) return;
      const markUserToggle = () => {
        el.dataset.userToggle = "1";
        window.setTimeout(() => {
          if (el.dataset.userToggle === "1") delete el.dataset.userToggle;
        }, 500);
      };
      summary.addEventListener("click", markUserToggle);
      summary.addEventListener("keydown", (event) => {
        if (event.key === "Enter" || event.key === " " || event.key === "Spacebar") markUserToggle();
      });
    });
  };
  const applyDetails = (root) => {
    const scope = root && root.querySelectorAll ? root : document;
    scope.querySelectorAll("details[data-persist]").forEach((el) => {
      const key = el.dataset.persist;
      if (!touchedKeys.has(key)) return;
      const want = openKeys.has(key);
      if (el.open === want) return;
      el.dataset.programmatic = "1";
      el.open = want;
    });
  };
  const refreshDetails = (root) => {
    bindDetails(root);
    applyDetails(root);
  };

  const grow = (el) => {
    el.style.height = "auto";
    el.style.height = `${Math.min(el.scrollHeight, 256)}px`;
  };

  const formatDuration = (ms) => {
    if (!(ms > 0)) return "—";
    if (ms < 1000) return `${Math.floor(ms)}ms`;
    if (ms < 60000) return `${Math.floor(ms / 1000)}s`;
    if (ms < 3600000) {
      const minutes = Math.floor(ms / 60000);
      const seconds = Math.floor((ms % 60000) / 1000);
      return `${minutes}m ${seconds}s`;
    }
    const hours = Math.floor(ms / 3600000);
    const minutes = Math.floor((ms % 3600000) / 60000);
    return `${hours}h ${minutes}m`;
  };
  const tickDurations = () => {
    const now = Date.now();
    document.querySelectorAll("[data-started]").forEach((el) => {
      const started = Date.parse(el.dataset.started);
      if (!Number.isFinite(started)) return;
      let ended = now;
      if (el.dataset.ended) {
        const parsed = Date.parse(el.dataset.ended);
        if (Number.isFinite(parsed)) ended = parsed;
      }
      el.textContent = formatDuration(ended - started);
    });
  };

  const dirDialog = () => document.getElementById("dir-browser");
  const dirBrowserBody = () => document.getElementById("dir-browser-body");
  const dirTarget = () => {
    const dialog = dirDialog();
    return (dialog && dialog.dataset.target) || "cwd";
  };
  const cwdInput = () => document.querySelector("[data-cwd-input]");
  const addDirsInput = () => document.querySelector("[data-add-dirs-input]");
  const dirsPanel = () => document.querySelector("[data-dirs-panel]");
  const setDirsPanel = (open) => {
    const panel = dirsPanel();
    if (!panel) return;
    panel.hidden = !open;
    document.querySelectorAll("[data-dirs-toggle]").forEach((button) => {
      button.setAttribute("aria-expanded", open ? "true" : "false");
    });
  };
  let dirFocusAfterSwap = "path";

  const openDirBrowser = (target) => {
    const dialog = dirDialog();
    if (!dialog) return;
    const wanted = target === "add_dirs" ? "add_dirs" : "cwd";
    dialog.dataset.target = wanted;
    const input = cwdInput();
    const path = (input && input.value.trim()) || dialog.dataset.path || "";
    dirFocusAfterSwap = "path";
    const body = dirBrowserBody();
    if (body) {
      body.innerHTML =
        '<div class="flex min-h-64 w-full items-center justify-center p-gutter-xl font-mono text-label-sm uppercase text-light-on-surface-variant dark:text-dark-on-surface-variant">Loading…</div>';
    }
    if (window.htmx && typeof htmx.ajax === "function") {
      const query = `path=${encodeURIComponent(path)}&target=${encodeURIComponent(wanted)}`;
      htmx.ajax("GET", `/fs/dirs?${query}`, { target: "#dir-browser-body", swap: "innerHTML" });
    }
    if (!dialog.open && typeof dialog.showModal === "function") dialog.showModal();
  };

  const closeDirBrowser = () => {
    const dialog = dirDialog();
    if (dialog && dialog.open) dialog.close();
  };

  const selectDir = (value) => {
    if (!value) return;
    const target = dirTarget();
    if (target === "add_dirs") {
      const field = addDirsInput();
      if (field) {
        const lines = field.value
          .split(/\r?\n/)
          .map((line) => line.trim())
          .filter(Boolean);
        if (!lines.includes(value)) lines.push(value);
        field.value = lines.join("\n");
        field.dispatchEvent(new Event("input", { bubbles: true }));
      }
      const panel = dirsPanel();
      if (panel) setDirsPanel(true);
    } else {
      const input = cwdInput();
      if (input) {
        input.value = value;
        input.dispatchEvent(new Event("input", { bubbles: true }));
      }
      document.querySelectorAll("[data-cwd-label]").forEach((label) => {
        label.textContent = value;
        label.title = value;
        const chip = label.closest("[data-dir-browse]");
        if (chip) chip.title = value;
      });
    }
    closeDirBrowser();
  };

  const focusDirBrowser = () => {
    const body = dirBrowserBody();
    if (!body) return;
    const want = dirFocusAfterSwap === "name" ? "[data-dir-name-input]" : "[data-dir-path-input]";
    dirFocusAfterSwap = "path";
    const field = body.querySelector(want) || body.querySelector("[data-dir-entry]");
    if (field) field.focus();
  };

  const setControlValue = (el, value) => {
    if (!el || document.activeElement === el) return;
    const next = value || "";
    if (el.tagName === "SELECT") {
      if (!Array.from(el.options).some((option) => option.value === next)) return;
    }
    if (el.value !== next) el.value = next;
  };
  const syncComposer = () => {
    const header = document.getElementById("conversation-header");
    const composer = document.getElementById("composer");
    if (!header || !composer) return;
    const live = header.dataset.runLive === "true";
    const closable = header.dataset.runClosable === "true";
    composer.querySelectorAll("[data-composer-input], [data-composer-mode]").forEach((el) => {
      el.disabled = !live;
    });
    const send = composer.querySelector("button[type='submit']");
    if (send) send.disabled = !live;
    const close = composer.querySelector("[data-composer-close]");
    if (close) close.hidden = !closable;
    setControlValue(composer.querySelector("[name='model']"), header.dataset.runModel);
    setControlValue(composer.querySelector("[name='effort']"), header.dataset.runEffort);
  };

  let lastRestoredSeq = 0;
  const restoreQueueText = (value) => {
    if (!value) return;
    const input = document.querySelector("[data-composer-input]");
    if (!input) return;
    const existing = input.value;
    input.value = existing ? `${value}\n\n${existing}` : value;
    grow(input);
    input.focus();
    input.dispatchEvent(new Event("input", { bubbles: true }));
  };
  const restoreQueue = (queue) => {
    if (!queue) return;
    const texts = [];
    (Array.isArray(queue.steering) ? queue.steering : []).forEach((text) => {
      if (text) texts.push(text);
    });
    (Array.isArray(queue.followUp) ? queue.followUp : []).forEach((text) => {
      if (text) texts.push(text);
    });
    restoreQueueText(texts.join("\n\n"));
  };
  const restoreQueueJSON = (raw) => {
    if (!raw) return;
    let queue;
    try {
      queue = JSON.parse(raw);
    } catch {
      return;
    }
    restoreQueue(queue);
  };

  document.addEventListener("htmx:afterRequest", (event) => {
    const detail = event.detail;
    if (!detail || !detail.successful) return;
    const elt = detail.elt;
    if (!elt || !elt.closest) return;
    if (elt.closest("[data-queue-restore]")) {
      restoreQueueJSON(detail.xhr && detail.xhr.responseText);
      return;
    }
    if (elt.closest("[hx-post$='/abort']")) {
      restoreQueueJSON(detail.xhr && detail.xhr.getResponseHeader("X-Queue-Restored"));
    }
  });

  document.addEventListener("click", (event) => {
    const dirsToggle = event.target.closest("[data-dirs-toggle]");
    if (dirsToggle) {
      const panel = dirsPanel();
      setDirsPanel(!panel || panel.hidden);
      return;
    }
    const browse = event.target.closest("[data-dir-browse]");
    if (browse) {
      openDirBrowser(browse.dataset.dirBrowse);
      return;
    }
    const select = event.target.closest("[data-dir-select]");
    if (select) {
      selectDir(select.dataset.dirSelect);
      return;
    }
    const tab = event.target.closest("[data-tab]");
    if (tab) selectTab(tab);
    if (event.target.closest("[data-ui-overview-toggle]")) {
      toggleOverview();
      return;
    }
    if (overlayOpen && !event.target.closest("#overview")) {
      setOverlay(false);
    }
    if (event.target.closest("[data-ui-sidepanel-toggle]")) {
      const panel = sideEl();
      setSide(!panel || panel.dataset.open !== "true", true);
      return;
    }
    if (event.target.closest("[data-ui-sidepanel-close]")) {
      setSide(false, true);
      return;
    }
    if (event.target.closest("[data-workspace-menu]")) {
      const sidebar = workspaceSidebar();
      setWorkspaceSidebar(!sidebar || sidebar.dataset.mobileOpen !== "true");
      return;
    }
    if (event.target.closest("[data-sidebar-backdrop]")) {
      setWorkspaceSidebar(false);
      return;
    }
    if (event.target.closest("#sidebar a")) {
      setWorkspaceSidebar(false);
    }
    const historyRow = event.target.closest("[data-history-row]");
    if (historyRow) {
      document.querySelectorAll("[data-history-row]").forEach((row) => {
        row.setAttribute("aria-selected", row === historyRow ? "true" : "false");
      });
    }
    const filter = event.target.closest("[data-stream-filter]");
    if (filter) {
      toggleFilter(filter.dataset.streamFilter);
      return;
    }
    if (event.target.closest("#jump-latest")) {
      scrollToBottom(true);
      return;
    }
    const opener = event.target.closest("[data-open-panel]");
    if (opener) {
      if (overlayOpen) setOverlay(false);
      setSide(true, true);
      const name = opener.dataset.openPanel;
      const button = document.querySelector(`#side-panel [data-tab="${name}"]`);
      if (button) selectTab(button);
    }
  });

  document.addEventListener("keydown", (event) => {
    if (event.target.closest && event.target.closest("#dir-browser")) return;
    if (event.key === "Escape" && overlayOpen) {
      setOverlay(false);
      return;
    }
    if (event.key === "Escape") {
      setWorkspaceSidebar(false);
    }
    const composer = event.target.closest ? event.target.closest("[data-composer-input]") : null;
    if (composer) {
      const mod = event.metaKey || event.ctrlKey;
      const enter = event.key === "Enter";
      if (enter && !event.isComposing && event.keyCode !== 229) {
        const plain = !event.shiftKey && !mod && !event.altKey;
        const combo = mod && !event.shiftKey && !event.altKey;
        if (plain || combo) {
          event.preventDefault();
          const form = composer.closest("form");
          if (form && form.requestSubmit) form.requestSubmit();
        }
      }
      return;
    }
    const mod = event.metaKey || event.ctrlKey;
    if (!mod) return;
    const key = (event.key || "").toLowerCase();
    if (event.shiftKey && key === "b") {
      event.preventDefault();
      const panel = sideEl();
      setSide(!panel || panel.dataset.open !== "true", true);
      return;
    }
    if (event.altKey && key === "o") {
      event.preventDefault();
      toggleOverview();
      return;
    }
    if (key === "enter") {
      const form = event.target.closest ? event.target.closest("form") : null;
      if (!form) return;
      event.preventDefault();
      if (form.requestSubmit) form.requestSubmit();
      else form.submit();
    }
  });

  document.addEventListener("input", (event) => {
    if (event.target.matches && event.target.matches("[data-composer-input]")) grow(event.target);
  });

  // Images and files for the next message: pasted, dropped or picked. Images are scaled down here
  // so that the upload stays small, and sent as data: URLs in "image" fields.
  const maxImageSide = 1568;
  const imageTypes = ["image/png", "image/jpeg", "image/gif", "image/webp"];
  const scaleImage = async (file) => {
    const bitmap = await createImageBitmap(file);
    const scale = Math.min(1, maxImageSide / Math.max(bitmap.width, bitmap.height));
    const canvas = document.createElement("canvas");
    canvas.width = Math.max(1, Math.round(bitmap.width * scale));
    canvas.height = Math.max(1, Math.round(bitmap.height * scale));
    canvas.getContext("2d").drawImage(bitmap, 0, 0, canvas.width, canvas.height);
    bitmap.close();
    return file.type === "image/jpeg" ? canvas.toDataURL("image/jpeg", 0.85) : canvas.toDataURL("image/png");
  };
  // addChip shows something that goes with the message, with the hidden
  // fields that send it and a button that takes it out again.
  const addChip = (box, shown, fields, onRemove) => {
    const chip = document.createElement("div");
    chip.style.position = "relative";
    const remove = document.createElement("button");
    remove.type = "button";
    remove.textContent = "×";
    remove.setAttribute("aria-label", "Remove the attachment");
    remove.className = "composer-chip";
    if (shown.tagName === "IMG") {
      remove.style.position = "absolute";
      remove.style.top = "0";
      remove.style.right = "0";
    } else {
      chip.className = "composer-chip min-w-0";
    }
    remove.addEventListener("click", () => {
      chip.remove();
      box.hidden = !box.children.length;
      if (onRemove) onRemove();
    });
    chip.append(shown, remove);
    for (const [name, value] of Object.entries(fields)) {
      const field = document.createElement("input");
      field.type = "hidden";
      field.name = name;
      field.value = value;
      chip.append(field);
    }
    box.append(chip);
    box.hidden = false;
  };
  const addImage = async (box, file) => {
    const url = await scaleImage(file);
    const img = document.createElement("img");
    img.src = url;
    img.alt = file.name || "pasted image";
    img.style.height = "4rem";
    img.style.borderRadius = "4px";
    addChip(box, img, { image: url });
  };
  // Other files and long pastes go as references: a marker stands for each
  // in the text, the agent gets a temporary copy to read from.
  const maxFileBytes = 5 * 1024 * 1024;
  const longPaste = (text) => text.length > 4000 || text.split("\n").length > 60;
  let fileSeq = 0;
  const toBase64 = (blob) =>
    new Promise((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => resolve(String(reader.result).split(",")[1] || "");
      reader.onerror = () => reject(reader.error);
      reader.readAsDataURL(blob);
    });
  const addFile = async (form, box, blob, name, markerOf, about) => {
    const label = document.createElement("span");
    label.className = "max-w-[20rem] truncate";
    if (blob.size > maxFileBytes) {
      label.textContent = `${name} is larger than 5 MB and was not attached`;
      addChip(box, label, {});
      return;
    }
    fileSeq += 1;
    const marker = markerOf(fileSeq);
    const input = form.querySelector("[data-composer-input]");
    const data = await toBase64(blob);
    label.textContent = about;
    label.title = about;
    input.setRangeText(marker, input.selectionStart, input.selectionEnd, "end");
    addChip(box, label, { file_label: marker, file_name: name, file_data: data }, () => {
      input.value = input.value.replace(marker, "");
      grow(input);
    });
    grow(input);
  };
  const addFiles = async (form, files) => {
    const box = form && form.querySelector("[data-composer-images]");
    if (!box) return;
    for (const file of files) {
      try {
        if (imageTypes.includes(file.type)) {
          await addImage(box, file);
        } else {
          const name = file.name.replace(/[\[\]\n]/g, " ");
          await addFile(form, box, file, name, (n) => `[File #${n}: ${name}]`, `${name} · ${Math.max(1, Math.round(file.size / 1024))} KB`);
        }
      } catch (err) {
        continue;
      }
    }
  };
  document.addEventListener("paste", (event) => {
    const input = event.target.closest && event.target.closest("[data-composer-input]");
    if (!input || !event.clipboardData) return;
    const form = input.closest("form");
    const files = [...event.clipboardData.files];
    const text = event.clipboardData.getData("text/plain");
    if (files.length) {
      event.preventDefault();
      addFiles(form, files);
    } else if (longPaste(text)) {
      event.preventDefault();
      const lines = text.replace(/\n+$/, "").split("\n").length;
      const size = lines > 1 ? `${lines} lines` : `${text.length} characters`;
      const start = text.trim().slice(0, 40).replace(/\s+/g, " ");
      addFile(form, form.querySelector("[data-composer-images]"), new Blob([text]), "pasted.txt", (n) => `[Pasted text #${n}: ${size}]`, `Pasted text · ${size} · “${start}…”`);
    }
  });
  document.addEventListener("dragover", (event) => {
    if (event.target.closest && event.target.closest(".composer-box")) event.preventDefault();
  });
  document.addEventListener("drop", (event) => {
    const form = event.target.closest && event.target.closest(".composer-box");
    if (!form || !event.dataTransfer || !event.dataTransfer.files.length) return;
    event.preventDefault();
    addFiles(form, event.dataTransfer.files);
  });
  document.addEventListener("change", (event) => {
    if (!event.target.matches || !event.target.matches("[data-image-input]")) return;
    addFiles(event.target.closest("form"), event.target.files);
    event.target.value = "";
  });


  document.addEventListener("htmx:beforeRequest", (event) => {
    const elt = event.detail && event.detail.elt;
    if (elt && elt.closest && elt.closest("[data-dir-mkdir]")) dirFocusAfterSwap = "name";
  });
  document.addEventListener("htmx:sseMessage", follow);
  document.addEventListener("htmx:afterSwap", (event) => {
    refreshDetails(event.target);
    syncComposer();
    tickDurations();
    const body = dirBrowserBody();
    if (body && event.target === body) focusDirBrowser();
    follow();
  });
  document.addEventListener("htmx:oobAfterSwap", (event) => {
    refreshDetails(event.target);
    restoreOverview();
    setSide(readBool(storage.side, false), false);
    applyFilters();
    syncComposer();
    const signal =
      event.target && event.target.matches && event.target.matches("#queue-restored-signal")
        ? event.target
        : event.target && event.target.querySelector && event.target.querySelector("#queue-restored-signal");
    if (signal) {
      const seq = Number(signal.dataset.seq || "0");
      if (seq !== lastRestoredSeq) {
        lastRestoredSeq = seq;
        restoreQueueText(signal.dataset.text || "");
      }
    }
    tickDurations();
    follow();
  });

  const initialise = () => {
    const stream = streamEl();
    if (stream) stream.dataset.ready = "true";
    const scroll = scrollEl();
    if (scroll) {
      scroll.dataset.pinned = "true";
      scroll.addEventListener("scroll", () => {
        scroll.dataset.pinned =
          scroll.scrollHeight - scroll.scrollTop - scroll.clientHeight < 120 ? "true" : "false";
        updateJump();
      });
    }
    initialiseOverview();
    const panel = sideEl();
    if (panel) setSide(readBool(storage.side, false), false);
    const tab = localStorage.getItem(storage.tab);
    if (tab) {
      const button = document.querySelector(`#side-panel [data-tab="${tab}"]`);
      if (button) selectTab(button);
    }
    applyFilters();
    refreshDetails(document);
    document.querySelectorAll("[data-composer-input]").forEach(grow);
    syncComposer();
    tickDurations();
    setInterval(tickDurations, 1000);
    scrollToBottom(false);
  };

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", initialise);
  } else {
    initialise();
  }
})();
