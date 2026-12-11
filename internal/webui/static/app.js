(() => {
  "use strict";
  const stream = () => document.getElementById("stream");
  const arm = (root) => {
    const scope = root && root.querySelectorAll ? root : document;
    scope.querySelectorAll(".toast:not([data-armed])").forEach((toast) => {
      toast.dataset.armed = "true";
      window.setTimeout(() => toast.remove(), Number(toast.dataset.ttl || 6000));
    });
  };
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
  document.addEventListener("htmx:responseError", (event) => {
    const xhr = event.detail && event.detail.xhr;
    const toasts = document.getElementById("toasts");
    if (!xhr || !toasts || !xhr.responseText) return;
    toasts.insertAdjacentHTML("beforeend", xhr.responseText);
    arm(document);
  });
  document.addEventListener("htmx:sseMessage", scrollStream);
  document.addEventListener("htmx:afterSwap", (event) => {
    scrollStream();
    arm(event.target);
  });
  document.addEventListener("DOMContentLoaded", () => {
    scrollStream();
    arm(document);
    const el = stream();
    if (!el) return;
    el.addEventListener("scroll", () => {
      el.dataset.pinned = el.scrollHeight - el.scrollTop - el.clientHeight < 120 ? "true" : "false";
    });
  });
})();
