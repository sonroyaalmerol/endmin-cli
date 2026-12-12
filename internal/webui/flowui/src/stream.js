const isObject = (value) => !!value && typeof value === "object";

export const clock = (value) => {
  if (!value) return "";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleTimeString([], { hour12: false });
};

export const formatDuration = (ms) => {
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

export const elapsedLabel = (node, now) => {
  if (!node || !node.start) return "";
  const started = Date.parse(node.start);
  if (!Number.isFinite(started)) return "";
  let ended = now;
  if (node.end) {
    const parsed = Date.parse(node.end);
    if (Number.isFinite(parsed)) ended = parsed;
  }
  if (!(ended > started)) return "";
  return formatDuration(ended - started);
};

export const createFlowStore = (root) => {
  const state = {
    nodes: new Map(),
    edges: new Map(),
    seq: 0,
    activity: "",
    ended: false,
    failed: false,
    truncated: 0,
    live: root.dataset.flowLive === "true",
  };
  const listeners = new Set();
  let source = null;
  let frame = 0;
  let disposed = false;

  const notify = () => {
    if (frame || disposed) return;
    frame = window.requestAnimationFrame(() => {
      frame = 0;
      for (const listener of listeners) listener();
    });
  };

  const merge = (delta) => {
    if (!isObject(delta)) return;
    if (typeof delta.seq === "number" && delta.seq > state.seq) state.seq = delta.seq;
    if (typeof delta.truncated === "number" && delta.truncated > 0) state.truncated = delta.truncated;
    if (typeof delta.activity === "string") state.activity = delta.activity;
    if (typeof delta.ended === "boolean" && delta.ended) state.ended = true;
    if (typeof delta.failed === "boolean") state.failed = delta.failed;
    if (Array.isArray(delta.nodes)) {
      for (const node of delta.nodes) {
        if (!node || !node.id) continue;
        state.nodes.set(node.id, Object.assign({}, state.nodes.get(node.id) || {}, node));
      }
    }
    if (Array.isArray(delta.edges)) {
      for (const edge of delta.edges) {
        if (!edge || !edge.id) continue;
        state.edges.set(edge.id, Object.assign({}, state.edges.get(edge.id) || {}, edge));
      }
    }
  };

  const close = () => {
    if (source) {
      source.close();
      source = null;
    }
  };

  const finish = () => {
    state.ended = true;
    state.live = false;
    close();
    notify();
  };

  const open = () => {
    if (disposed || source || state.ended || !state.live) return;
    const base = root.dataset.flowStream;
    if (!base) return;
    const es = new EventSource(base + "?seq=" + state.seq);
    source = es;
    es.addEventListener("flow", (event) => {
      let delta = null;
      try {
        delta = JSON.parse(event.data);
      } catch (err) {
        return;
      }
      merge(delta);
      notify();
      if (delta && delta.ended) finish();
    });
    es.addEventListener("end", () => finish());
  };

  const start = () => {
    if (disposed) return;
    const snapshot = root.dataset.flowSnapshot;
    const request = snapshot
      ? fetch(snapshot, { headers: { Accept: "application/json" }, credentials: "same-origin" })
          .then((response) => (response.ok ? response.json() : null))
          .catch(() => null)
      : Promise.resolve(null);
    request.then((delta) => {
      if (disposed) return;
      if (delta) merge(delta);
      notify();
      if (state.live && !state.ended) open();
    });
  };

  const stop = () => {
    disposed = true;
    close();
    if (frame) window.cancelAnimationFrame(frame);
    frame = 0;
    listeners.clear();
  };

  return {
    state,
    start,
    stop,
    subscribe(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
  };
};
