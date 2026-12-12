(() => {
  "use strict";
  const stream = () => document.getElementById("stream");
  const scrollStream = () => {
    const el = stream();
    if (!el || el.dataset.pinned === "false") return;
    el.scrollTop = el.scrollHeight;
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
  };
  document.addEventListener("keydown", (event) => {
    if (event.key !== "Enter" || !(event.metaKey || event.ctrlKey)) return;
    const form = event.target.closest("form");
    if (!form) return;
    event.preventDefault();
    if (form.requestSubmit) form.requestSubmit();
    else form.submit();
  });
  document.addEventListener("click", (event) => {
    const tab = event.target.closest("[data-tab]");
    if (tab) selectTab(tab);
  });
  document.addEventListener("htmx:sseMessage", scrollStream);
  document.addEventListener("htmx:afterSwap", scrollStream);
  document.addEventListener("htmx:oobAfterSwap", scrollStream);
  document.addEventListener("DOMContentLoaded", () => {
    scrollStream();
    const el = stream();
    if (!el) return;
    el.dataset.pinned = "true";
    el.dataset.ready = "true";
    el.addEventListener("scroll", () => {
      el.dataset.pinned = el.scrollHeight - el.scrollTop - el.clientHeight < 120 ? "true" : "false";
    });
  });
})();
