(() => {
  "use strict";

  const CHIP_KINDS = ["thought", "tool", "permission", "check", "verdict", "error", "turn"];
  const PULSE_MS = 700;
  const LAYOUT_DEBOUNCE_MS = 250;
  const roots = new Map();

  const str = (value) => (value === null || value === undefined ? "" : String(value));

  const debounce = (fn, wait) => {
    let timer = 0;
    return (...args) => {
      window.clearTimeout(timer);
      timer = window.setTimeout(() => fn(...args), wait);
    };
  };

  const clock = (value) => {
    if (!value) return "";
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return "";
    return date.toLocaleTimeString([], { hour12: false });
  };

  const readColors = (root) => {
    const probe = (name, fallback) => {
      const el =
        root.querySelector(".flow-swatch-" + name) ||
        document.querySelector(".flow-swatch-" + name);
      if (!el) return fallback;
      const value = window.getComputedStyle(el).backgroundColor;
      if (!value || value === "transparent" || value === "rgba(0, 0, 0, 0)") return fallback;
      return value;
    };
    const frame = root.querySelector(".flow-canvas-frame");
    const frameStyle = frame ? window.getComputedStyle(frame) : null;
    const surface =
      frameStyle && frameStyle.backgroundColor && frameStyle.backgroundColor !== "rgba(0, 0, 0, 0)"
        ? frameStyle.backgroundColor
        : "#14161a";
    const textEl = root.querySelector("#flow-timeline") || root;
    const textStyle = window.getComputedStyle(textEl);
    return {
      running: probe("running", "#ffe100"),
      ok: probe("ok", "#3ddc84"),
      failed: probe("failed", "#ff5c5c"),
      waiting: probe("waiting", "#ffb020"),
      rejected: probe("rejected", "#c58cff"),
      stage: probe("stage", "#2a2d33"),
      edge: probe("edge", "#76777c"),
      text: textStyle.color || "#e2e2e8",
      surface,
      font: textStyle.fontFamily || "sans-serif",
    };
  };

  const buildStyle = (colors) => [
    {
      selector: "node",
      style: {
        label: "data(label)",
        color: colors.text,
        "font-family": colors.font,
        "font-size": 10,
        "text-valign": "bottom",
        "text-halign": "center",
        "text-margin-y": 6,
        "text-wrap": "ellipsis",
        "text-max-width": 80,
        "text-background-color": colors.surface,
        "text-background-opacity": 0.75,
        "text-background-padding": 2,
        "min-zoomed-font-size": 5,
        width: 18,
        height: 18,
        "background-color": colors.stage,
        "border-width": 1,
        "border-color": colors.edge,
        "overlay-opacity": 0,
      },
    },
    {
      selector: ":parent",
      style: {
        "background-color": colors.stage,
        "background-opacity": 0.12,
        "border-color": colors.edge,
        "border-width": 1,
        "border-opacity": 0.6,
        "text-valign": "top",
        "text-halign": "center",
        "text-margin-y": -4,
        "font-size": 10,
        "text-transform": "uppercase",
        padding: 16,
      },
    },
    {
      selector: 'node[kind = "run"]',
      style: {
        shape: "round-rectangle",
        width: 46,
        height: 30,
        "background-color": colors.running,
        "border-color": colors.running,
        "font-size": 11,
      },
    },
    {
      selector: 'node[kind = "thought"]',
      style: { shape: "ellipse", width: 14, height: 14 },
    },
    {
      selector: 'node[kind = "message"]',
      style: { shape: "round-rectangle", width: 22, height: 18 },
    },
    {
      selector: 'node[kind = "tool"]',
      style: { shape: "barrel", width: 20, height: 20 },
    },
    {
      selector: 'node[kind = "permission"]',
      style: { shape: "diamond", width: 22, height: 22 },
    },
    {
      selector: 'node[kind = "ui"]',
      style: { shape: "diamond", width: 20, height: 20 },
    },
    {
      selector: 'node[kind = "check"]',
      style: { shape: "hexagon", width: 22, height: 22 },
    },
    {
      selector: 'node[kind = "verdict"]',
      style: { shape: "pentagon", width: 22, height: 22 },
    },
    {
      selector: 'node[kind = "turn"]',
      style: { shape: "bottom-round-rectangle", width: 26, height: 18 },
    },
    {
      selector: 'node[kind = "plan"]',
      style: { shape: "tag", width: 24, height: 18 },
    },
    {
      selector: 'node[kind = "output"]',
      style: { shape: "round-triangle", width: 22, height: 22 },
    },
    {
      selector: 'node[kind = "evidence"]',
      style: { shape: "round-diamond", width: 20, height: 20 },
    },
    {
      selector: 'node[kind = "policy"]',
      style: { shape: "concave-hexagon", width: 22, height: 22 },
    },
    {
      selector: 'node[kind = "fallback"]',
      style: { shape: "rhomboid", width: 24, height: 18 },
    },
    {
      selector: 'node[kind = "error"]',
      style: { shape: "octagon", width: 24, height: 24 },
    },
    {
      selector: 'node[kind = "notice"]',
      style: { shape: "ellipse", width: 14, height: 14 },
    },
    {
      selector: 'node[kind = "end"]',
      style: { shape: "round-rectangle", width: 26, height: 20 },
    },
    {
      selector: 'node[status = "running"]',
      style: { "border-color": colors.running, "border-width": 2 },
    },
    {
      selector: 'node[status = "ok"]',
      style: { "border-color": colors.ok, "border-width": 2 },
    },
    {
      selector: 'node[status = "failed"]',
      style: { "border-color": colors.failed, "border-width": 2 },
    },
    {
      selector: 'node[status = "waiting"]',
      style: { "border-color": colors.waiting, "border-width": 2 },
    },
    {
      selector: 'node[status = "rejected"]',
      style: { "border-color": colors.rejected, "border-width": 2 },
    },
    {
      selector: 'node[status = "info"]',
      style: { "border-color": colors.edge, "border-width": 2 },
    },
    { selector: "node.dim", style: { opacity: 0.15 } },
    {
      selector: "node.hl",
      style: { "border-color": colors.running, "border-width": 4, "z-index": 999 },
    },
    {
      selector: "node.pulse",
      style: { "border-color": colors.running, "border-width": 5, "border-opacity": 0.5 },
    },
    {
      selector: "edge",
      style: {
        width: 1.2,
        "line-color": colors.edge,
        "target-arrow-color": colors.edge,
        "target-arrow-shape": "triangle",
        "arrow-scale": 0.7,
        "curve-style": "bezier",
        "overlay-opacity": 0,
      },
    },
    {
      selector: 'edge[kind = "handoff"]',
      style: {
        width: 2.4,
        "line-color": colors.running,
        "target-arrow-color": colors.running,
        label: "data(label)",
        "font-family": colors.font,
        "font-size": 9,
        color: colors.text,
        "text-background-color": colors.surface,
        "text-background-opacity": 0.85,
        "text-background-padding": 2,
        "text-rotation": "autorotate",
      },
    },
    {
      selector: 'edge[kind = "decides"]',
      style: {
        width: 1.6,
        "line-style": "dashed",
        "line-color": colors.waiting,
        "target-arrow-color": colors.waiting,
      },
    },
  ];

  const nodeData = (node) => ({
    label: str(node.label) || str(node.kind) || str(node.id),
    kind: str(node.kind),
    status: str(node.status),
  });

  const depthOf = (id, nodes) => {
    let depth = 0;
    let current = nodes.get(id);
    const seen = new Set();
    while (current && current.parent && !seen.has(current.id)) {
      seen.add(current.id);
      depth += 1;
      current = nodes.get(current.parent);
    }
    return depth;
  };

  const upsertNode = (state, node) => {
    const cy = state.cy;
    if (!cy) return "skipped";
    const element = cy.getElementById(node.id);
    if (element.length > 0) {
      element.data(nodeData(node));
      const parent = str(node.parent);
      if (parent !== str(element.data("parent"))) {
        if (parent && cy.getElementById(parent).length > 0) element.move({ parent });
        else element.move({ parent: null });
      }
      return "updated";
    }
    const parent = str(node.parent);
    if (parent && cy.getElementById(parent).length === 0) return "skipped";
    const data = Object.assign({ id: node.id }, nodeData(node));
    if (parent) data.parent = parent;
    cy.add({ group: "nodes", data });
    return "added";
  };

  const flushNodes = (state) => {
    if (!state.cy || state.pendingNodes.size === 0) return;
    const ids = Array.from(state.pendingNodes.keys()).sort(
      (a, b) => depthOf(a, state.nodes) - depthOf(b, state.nodes),
    );
    for (const id of ids) {
      const node = state.pendingNodes.get(id);
      if (upsertNode(state, node) !== "skipped") state.pendingNodes.delete(id);
    }
  };

  const flushEdges = (state) => {
    const cy = state.cy;
    if (!cy || state.pendingEdges.size === 0) return;
    for (const [id, edge] of state.pendingEdges) {
      const existing = cy.getElementById(id);
      if (existing.length > 0) {
        existing.data({ label: str(edge.label), kind: str(edge.kind) });
        state.pendingEdges.delete(id);
        continue;
      }
      if (cy.getElementById(edge.source).length === 0) continue;
      if (cy.getElementById(edge.target).length === 0) continue;
      cy.add({
        group: "edges",
        data: {
          id,
          source: edge.source,
          target: edge.target,
          kind: str(edge.kind),
          label: str(edge.label),
        },
      });
      state.pendingEdges.delete(id);
    }
  };

  const applyDelta = (state, delta) => {
    const result = { added: 0, newest: "" };
    if (!delta) return result;
    if (typeof delta.seq === "number" && delta.seq > state.seq) state.seq = delta.seq;
    if (typeof delta.truncated === "number" && delta.truncated > 0) state.truncated = delta.truncated;
    const nodes = Array.isArray(delta.nodes) ? delta.nodes : [];
    const edges = Array.isArray(delta.edges) ? delta.edges : [];
    for (const node of nodes) {
      if (!node || !node.id) continue;
      const previous = state.nodes.get(node.id) || {};
      state.nodes.set(node.id, Object.assign({}, previous, node));
    }
    const ordered = nodes
      .filter((node) => node && node.id)
      .sort((a, b) => depthOf(a.id, state.nodes) - depthOf(b.id, state.nodes));
    let newestOrder = -1;
    for (const node of ordered) {
      const outcome = upsertNode(state, node);
      if (outcome === "skipped") {
        state.pendingNodes.set(node.id, node);
        continue;
      }
      if (outcome === "added") {
        result.added += 1;
        const order = typeof node.order === "number" ? node.order : 0;
        if (order > newestOrder) {
          newestOrder = order;
          result.newest = node.id;
        }
      }
    }
    if (result.newest) state.newest = result.newest;
    flushNodes(state);
    for (const edge of edges) {
      if (!edge || !edge.id) continue;
      state.pendingEdges.set(edge.id, edge);
    }
    flushEdges(state);
    return result;
  };

  const runLayout = (state, animate, forceFit) => {
    const cy = state.cy;
    if (!cy) return;
    cy.resize();
    const eles = cy.elements().not('edge[kind = "decides"]');
    const options =
      state.layoutName === "dagre"
        ? {
            name: "dagre",
            rankDir: state.direction,
            nodeSep: 20,
            rankSep: 30,
            edgeSep: 10,
            padding: 24,
            fit: false,
            animate: animate !== false,
            animationDuration: 300,
          }
        : {
            name: "breadthfirst",
            directed: true,
            padding: 24,
            spacingFactor: 1.1,
            fit: false,
            animate: animate !== false,
            animationDuration: 300,
          };
    options.eles = eles;
    const layout = cy.layout(options);
    layout.one("layoutstop", () => {
      if (state.disposed) return;
      if (forceFit || !state.didInitialFit || state.follow) {
        state.didInitialFit = true;
        fitGraph(state, state.newest);
      }
    });
    layout.run();
  };

  const fitGraph = (state, newest) => {
    const cy = state.cy;
    if (!cy) return;
    cy.resize();
    const count = cy.nodes().length;
    cy.fit(undefined, 30);
    if (count >= 24 && cy.zoom() < 0.5) {
      const target = newest ? cy.getElementById(newest) : cy.nodes().last();
      cy.zoom(0.8);
      if (target && target.length > 0) cy.center(target);
      else cy.center();
      return;
    }
    if (cy.zoom() > 1.2) {
      cy.zoom(1.2);
      cy.center();
    }
  };

  const applyFilters = (state) => {
    if (!state.cy) return;
    state.cy.nodes().forEach((node) => {
      const kind = node.data("kind");
      const hidden = CHIP_KINDS.indexOf(kind) >= 0 && state.filters[kind] === false;
      node.toggleClass("dim", hidden);
    });
  };

  const renderTimeline = (state) => {
    const list = state.root.querySelector("#flow-timeline");
    if (!list) return;
    const empty = state.root.querySelector("#flow-timeline-empty");
    const nodes = Array.from(state.nodes.values()).sort(
      (a, b) => (a.order || 0) - (b.order || 0),
    );
    list.textContent = "";
    if (empty) empty.hidden = nodes.length > 0;
    for (const node of nodes) {
      const item = document.createElement("li");
      item.dataset.flowNode = node.id;
      if (state.selected === node.id) item.setAttribute("aria-selected", "true");
      const button = document.createElement("button");
      button.type = "button";
      const time = document.createElement("span");
      time.className = "flow-timeline-time";
      time.textContent = clock(node.start);
      const kind = document.createElement("span");
      kind.className = "flow-timeline-kind";
      kind.textContent = str(node.kind);
      const label = document.createElement("span");
      label.className = "flow-timeline-label";
      label.textContent = str(node.label) || str(node.id);
      button.append(time, kind, label);
      button.addEventListener("click", () => selectNode(state, node.id));
      item.appendChild(button);
      list.appendChild(item);
    }
  };

  const addDetailRow = (list, label, value, mono) => {
    const term = document.createElement("dt");
    term.textContent = label;
    const detail = document.createElement("dd");
    const content = str(value);
    if (mono) {
      const pre = document.createElement("pre");
      pre.textContent = content;
      detail.appendChild(pre);
    } else {
      detail.textContent = content;
    }
    list.append(term, detail);
  };

  const renderDetails = (state, id) => {
    const list = state.root.querySelector("#flow-details");
    const empty = state.root.querySelector("#flow-details-empty");
    if (!list) return;
    list.textContent = "";
    const node = id ? state.nodes.get(id) : null;
    if (!node) {
      if (empty) empty.hidden = false;
      return;
    }
    if (empty) empty.hidden = true;
    addDetailRow(list, "Kind", node.kind, false);
    addDetailRow(list, "Status", node.status, false);
    addDetailRow(list, "ID", node.id, true);
    addDetailRow(list, "Started", clock(node.start), false);
    addDetailRow(list, "Ended", clock(node.end), false);
    addDetailRow(list, "Summary", node.summary, false);
    if (Array.isArray(node.detail)) {
      for (const field of node.detail) {
        if (!field) continue;
        addDetailRow(list, str(field.label), field.value, field.mono === true);
      }
    }
  };

  const updateSelection = (state) => {
    state.root.querySelectorAll("#flow-timeline li").forEach((item) => {
      if (item.dataset.flowNode === state.selected) item.setAttribute("aria-selected", "true");
      else item.removeAttribute("aria-selected");
    });
  };

  const showDetailsTab = (state) => {
    const tab = state.root.querySelector('[data-tabs="flow"] [data-tab="details"]');
    if (tab && tab.getAttribute("aria-selected") !== "true") tab.click();
  };

  const selectNode = (state, id) => {
    state.selected = id || "";
    if (state.cy) {
      state.cy.elements().removeClass("hl");
      if (state.selected) {
        const node = state.cy.getElementById(state.selected);
        if (node.length > 0) {
          node.addClass("hl");
          state.cy.animate({ center: { eles: node } }, { duration: 200 });
        }
      }
    }
    updateSelection(state);
    renderDetails(state, state.selected);
    if (state.selected) showDetailsTab(state);
  };

  const followNode = (state, id) => {
    if (!state.follow || !state.cy || !id) return;
    const node = state.cy.getElementById(id);
    if (node.length > 0) state.cy.animate({ center: { eles: node } }, { duration: 250 });
  };

  const syncEmpty = (state) => {
    const empty = state.root.querySelector("#flow-empty");
    if (!empty) return;
    const missing = !state.cy;
    empty.hidden = !missing && state.nodes.size > 0;
    if (missing) {
      empty.textContent =
        "Graph library unavailable. The timeline and details panels still list flow steps.";
    }
  };

  const closeStream = (state) => {
    if (state.es) {
      state.es.close();
      state.es = null;
    }
  };

  const startStream = (state) => {
    if (state.es) return;
    if (state.root.dataset.flowLive !== "true") return;
    const base = str(state.root.dataset.flowStream);
    if (!base) return;
    const source = new EventSource(base + "?seq=" + state.seq);
    state.es = source;
    source.addEventListener("flow", (event) => {
      let delta = null;
      try {
        delta = JSON.parse(event.data);
      } catch (err) {
        return;
      }
      const result = applyDelta(state, delta);
      renderTimeline(state);
      syncEmpty(state);
      if (state.selected) renderDetails(state, state.selected);
      if (result.added > 0) {
        state.scheduleLayout();
        followNode(state, result.newest);
      }
    });
    source.addEventListener("end", () => {
      closeStream(state);
      state.root.dataset.flowLive = "false";
    });
  };

  const loadSnapshot = (state) => {
    const url = str(state.root.dataset.flowSnapshot);
    if (!url) return;
    fetch(url, { headers: { Accept: "application/json" }, credentials: "same-origin" })
      .then((response) => (response.ok ? response.json() : null))
      .then((delta) => {
        if (!delta || state.disposed) return;
        applyDelta(state, delta);
        renderTimeline(state);
        syncEmpty(state);
        applyFilters(state);
        runLayout(state, false);
        startStream(state);
      })
      .catch(() => {
        if (state.disposed) return;
        syncEmpty(state);
      });
  };

  const dispose = (state) => {
    if (state.disposed) return;
    state.disposed = true;
    closeStream(state);
    if (state.observer) state.observer.disconnect();
    if (state.pulseTimer) window.clearInterval(state.pulseTimer);
    if (state.onResize) window.removeEventListener("resize", state.onResize);
    state.pendingNodes.clear();
    state.pendingEdges.clear();
    if (state.cy) {
      state.cy.destroy();
      state.cy = null;
    }
    roots.delete(state.root);
  };

  const guardCytoscapeStylesheet = () => {
    const id = "__________cytoscape_stylesheet";
    if (document.getElementById(id)) return;
    const marker = document.createElement("span");
    marker.id = id;
    marker.hidden = true;
    document.body.appendChild(marker);
  };

  const init = (root) => {
    if (!root || root.dataset.flowReady === "1") return;
    root.dataset.flowReady = "1";
    const state = {
      root,
      cy: null,
      es: null,
      seq: 0,
      truncated: 0,
      direction: "TB",
      follow: false,
      filters: {},
      nodes: new Map(),
      pendingNodes: new Map(),
      pendingEdges: new Map(),
      selected: "",
      newest: "",
      didInitialFit: false,
      layoutName: "breadthfirst",
      pulseTimer: 0,
      observer: null,
      onResize: null,
      scheduleLayout: null,
      disposed: false,
    };
    for (const kind of CHIP_KINDS) state.filters[kind] = true;
    roots.set(root, state);
    state.scheduleLayout = debounce(() => runLayout(state, true), LAYOUT_DEBOUNCE_MS);

    const container = root.querySelector("#flow-canvas");
    if (container && window.cytoscape) {
      try {
        if (window.cytoscapeDagre) {
          window.cytoscape.use(window.cytoscapeDagre);
          state.layoutName = "dagre";
        }
      } catch (err) {
        state.layoutName = "breadthfirst";
      }
      guardCytoscapeStylesheet();
      state.cy = window.cytoscape({
        container,
        elements: [],
        style: buildStyle(readColors(root)),
        layout: { name: "preset" },
        boxSelectionEnabled: false,
        minZoom: 0.1,
        maxZoom: 3,
      });
      state.cy.on("tap", "node", (event) => selectNode(state, event.target.id()));
      state.cy.on("tap", (event) => {
        if (event.target === state.cy) selectNode(state, "");
      });
      state.observer = new MutationObserver(() => {
        if (state.cy) state.cy.style(buildStyle(readColors(root)));
      });
      state.observer.observe(document.documentElement, {
        attributes: true,
        attributeFilter: ["class"],
      });
      state.pulseTimer = window.setInterval(() => {
        if (!state.cy) return;
        state.cy.nodes('[status = "running"]').forEach((node) => node.toggleClass("pulse"));
      }, PULSE_MS);
      state.onResize = debounce(() => {
        if (state.cy) state.cy.resize();
      }, 150);
      window.addEventListener("resize", state.onResize);
    }

    const dirButton = root.querySelector('[data-flow-action="direction"]');
    if (dirButton) {
      dirButton.textContent = "Direction " + state.direction;
      dirButton.setAttribute("aria-pressed", state.direction === "TB" ? "true" : "false");
    }

    root.addEventListener("click", (event) => {
      const target = event.target;
      if (!target || !target.closest) return;
      const action = target.closest("[data-flow-action]");
      if (action && root.contains(action)) {
        const name = action.dataset.flowAction;
        if (name === "fit") {
          fitGraph(state, state.newest);
          return;
        }
        if (name === "layout") {
          runLayout(state, true, true);
          return;
        }
        if (name === "direction") {
          state.direction = state.direction === "LR" ? "TB" : "LR";
          action.textContent = "Direction " + state.direction;
          action.setAttribute("aria-pressed", state.direction === "TB" ? "true" : "false");
          runLayout(state, true, true);
          return;
        }
        if (name === "follow") {
          state.follow = !state.follow;
          action.setAttribute("aria-pressed", state.follow ? "true" : "false");
          action.classList.toggle("is-active", state.follow);
        }
        return;
      }
      const chip = target.closest("[data-flow-filter]");
      if (chip && root.contains(chip)) {
        const kind = chip.dataset.flowFilter;
        const on = chip.getAttribute("aria-pressed") !== "true";
        chip.setAttribute("aria-pressed", on ? "true" : "false");
        chip.classList.toggle("is-active", on);
        state.filters[kind] = on;
        applyFilters(state);
      }
    });

    window.addEventListener("pagehide", () => dispose(state));
    syncEmpty(state);
    loadSnapshot(state);
  };

  const scan = (scope) => {
    const node = scope && scope.querySelectorAll ? scope : document;
    node.querySelectorAll("[data-flow-run]").forEach(init);
    if (scope && scope.matches && scope.matches("[data-flow-run]")) init(scope);
  };

  document.addEventListener("htmx:load", (event) => {
    scan((event.detail && event.detail.elt) || document);
  });

  document.addEventListener("htmx:beforeCleanupElement", (event) => {
    const target = event.target;
    if (!target) return;
    for (const [root, state] of roots) {
      if (target === root || (target.contains && target.contains(root))) dispose(state);
    }
  });

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", () => scan(document));
  } else {
    scan(document);
  }
})();
