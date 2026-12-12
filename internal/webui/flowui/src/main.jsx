import "@xyflow/react/dist/style.css";
import React from "react";
import { createRoot } from "react-dom/client";
import { FlowApp } from "./App.jsx";

const mounted = new Map();

const init = (root) => {
  if (!root || mounted.has(root)) return;
  const holder = document.createElement("div");
  holder.className = "flow-root";
  root.appendChild(holder);
  const reactRoot = createRoot(holder);
  mounted.set(root, reactRoot);
  reactRoot.render(<FlowApp root={root} />);
};

const dispose = (root) => {
  const reactRoot = mounted.get(root);
  if (!reactRoot) return;
  mounted.delete(root);
  reactRoot.unmount();
};

const disposeWithin = (target) => {
  if (!target) return;
  for (const root of Array.from(mounted.keys())) {
    if (target === root || (target.contains && target.contains(root)) || (root.contains && root.contains(target))) {
      dispose(root);
    }
  }
};

const scan = (scope) => {
  const base = scope && scope.querySelectorAll ? scope : document;
  base.querySelectorAll("[data-flow-run]").forEach(init);
  if (scope && scope.matches && scope.matches("[data-flow-run]")) init(scope);
};

document.addEventListener("htmx:load", (event) => {
  scan((event.detail && event.detail.elt) || document);
});

document.addEventListener("htmx:beforeCleanupElement", (event) => {
  const detail = event.detail || {};
  disposeWithin(detail.elt || event.target);
});

window.addEventListener("pagehide", () => {
  for (const root of Array.from(mounted.keys())) dispose(root);
});

if (document.readyState === "loading") {
  document.addEventListener("DOMContentLoaded", () => scan(document));
} else {
  scan(document);
}
