import "@xyflow/react/dist/style.css";
import React from "react";
import { createRoot } from "react-dom/client";
import { FlowApp } from "./App.jsx";

const mounted = new WeakMap();

const init = (root) => {
  if (!root || mounted.has(root)) return;
  mounted.set(root, true);
  const holder = document.createElement("div");
  holder.className = "flow-root";
  root.appendChild(holder);
  createRoot(holder).render(<FlowApp root={root} />);
};

const scan = (scope) => {
  const base = scope && scope.querySelectorAll ? scope : document;
  base.querySelectorAll("[data-flow-run]").forEach(init);
  if (scope && scope.matches && scope.matches("[data-flow-run]")) init(scope);
};

document.addEventListener("htmx:load", (event) => {
  scan((event.detail && event.detail.elt) || document);
});

if (document.readyState === "loading") {
  document.addEventListener("DOMContentLoaded", () => scan(document));
} else {
  scan(document);
}
