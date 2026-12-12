import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  Background,
  BaseEdge,
  Controls,
  EdgeLabelRenderer,
  MarkerType,
  MiniMap,
  Panel,
  ReactFlow,
  ReactFlowProvider,
  getSmoothStepPath,
  useReactFlow,
} from "@xyflow/react";
import { createFlowStore, formatDuration } from "./stream.js";
import { layoutGraph } from "./layout.js";
import { cardTitle, nodeTypes, verbIcon } from "./cards.jsx";
import { SidePanel } from "./detail.jsx";

const FILTERS = [
  { key: "decisions", label: "Decisions" },
  { key: "actions", label: "Actions" },
  { key: "permissions", label: "Permissions" },
  { key: "checks", label: "Checks/Verdicts" },
  { key: "messages", label: "Messages" },
  { key: "errors", label: "Errors/Notices" },
];

const STATUS_COLORS = {
  running: "#FFE100",
  ok: "#2EC47A",
  failed: "#FF5C5C",
  waiting: "#F5A623",
  rejected: "#C58CFF",
  info: "#76777C",
};

const filterGroupOf = (node) => {
  if (!node) return "";
  if (node.group) {
    if (node.kind === "permission") return "permissions";
    return "actions";
  }
  switch (node.kind) {
    case "step":
      return "decisions";
    case "message":
    case "ui":
      return "messages";
    case "check":
    case "verdict":
    case "output":
      return "checks";
    case "error":
    case "policy":
    case "fallback":
    case "notice":
      return "errors";
    default:
      return "decisions";
  }
};

const FlowEdge = ({ id, sourceX, sourceY, targetX, targetY, sourcePosition, targetPosition, data, markerEnd, style }) => {
  const [path, labelX, labelY] = getSmoothStepPath({
    sourceX,
    sourceY,
    targetX,
    targetY,
    sourcePosition,
    targetPosition,
  });
  const label = data && data.label;
  const loop = data && data.loop;
  return (
    <>
      <BaseEdge id={id} path={path} markerEnd={markerEnd} style={style} className={"flow-edge" + (loop ? " flow-edge--loop" : "")} />
      {label ? (
        <EdgeLabelRenderer>
          <div className="flow-edge-label" style={{ transform: `translate(-50%, -50%) translate(${labelX}px, ${labelY}px)` }}>
            {label}
          </div>
        </EdgeLabelRenderer>
      ) : null}
    </>
  );
};

const edgeTypes = { flowEdge: FlowEdge };

const buildGraph = (state) => {
  const nodes = Array.from(state.nodes.values());
  const byId = new Map();
  for (const node of nodes) byId.set(node.id, node);
  const sortOrder = (a, b) => (a.order || 0) - (b.order || 0);
  const stages = nodes.filter((node) => !node.group && node.kind === "stage").sort(sortOrder);
  const stageIDs = new Set(stages.map((stage) => stage.id));
  const cards = nodes.filter((node) => !node.group && node.kind !== "run" && node.kind !== "stage").sort(sortOrder);
  const rows = new Map();
  for (const node of nodes) {
    if (!node.group) continue;
    if (!rows.has(node.group)) rows.set(node.group, []);
    rows.get(node.group).push(node);
  }
  for (const [id, list] of rows) {
    list.sort(sortOrder);
    const wrapped = [];
    let tool = null;
    for (const node of list) {
      const item = Object.assign({}, node, { children: [] });
      if (node.kind === "permission" && tool) {
        tool.children.push(item);
        continue;
      }
      wrapped.push(item);
      tool = node.kind === "tool" ? item : null;
    }
    rows.set(id, wrapped);
  }
  const counts = new Map();
  for (const stage of stages) {
    let steps = 0;
    let actions = 0;
    let failures = 0;
    for (const card of cards) {
      if (card.parent !== stage.id) continue;
      if (card.kind === "step") steps += 1;
      if (card.status === "failed") failures += 1;
      for (const row of rows.get(card.id) || []) actions += 1 + row.children.length;
    }
    counts.set(stage.id, { steps, actions, failures });
  }
  const edges = Array.from(state.edges.values());
  return { nodes, byId, stages, cards, rows, counts, edges, stageIDs };
};

const FlowView = ({ root }) => {
  const storeRef = useRef(null);
  if (!storeRef.current) storeRef.current = createFlowStore(root);
  const store = storeRef.current;
  const state = store.state;
  const [tick, setTick] = useState(0);
  const [now, setNow] = useState(() => Date.now());
  const [dark, setDark] = useState(() => document.documentElement.classList.contains("dark"));
  const [direction, setDirection] = useState("LR");
  const [follow, setFollow] = useState(false);
  const [collapseFinished, setCollapseFinished] = useState(false);
  const [manualCollapsed, setManualCollapsed] = useState(() => new Set());
  const [expandedStages, setExpandedStages] = useState(() => new Set());
  const [search, setSearch] = useState("");
  const [filters, setFilters] = useState(() => ({ decisions: true, actions: true, permissions: true, checks: true, messages: true, errors: true }));
  const [selectedId, setSelectedId] = useState("");
  const [selectedRowId, setSelectedRowId] = useState("");
  const [layout, setLayout] = useState(() => ({ positions: new Map(), stageSizes: new Map() }));
  const [sizeTick, setSizeTick] = useState(0);
  const sizesRef = useRef(new Map());
  const didFit = useRef(false);
  const failureRef = useRef(0);
  const { fitView, setCenter } = useReactFlow();

  useEffect(() => {
    const off = store.subscribe(() => setTick((value) => value + 1));
    store.start();
    return () => {
      off();
      store.stop();
    };
  }, [store]);

  useEffect(() => {
    if (state.ended) return undefined;
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [state.ended]);

  useEffect(() => {
    const observer = new MutationObserver(() => setDark(document.documentElement.classList.contains("dark")));
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ["class"] });
    return () => observer.disconnect();
  }, []);

  useEffect(() => {
    if (!state.ended) return;
    const element = document.getElementById("flow-duration");
    if (!element) return;
    const started = Date.parse(element.dataset.started || "");
    if (!Number.isFinite(started)) return;
    let ended = Date.parse(element.dataset.ended || "");
    if (!Number.isFinite(ended)) {
      ended = Date.now();
      element.dataset.ended = new Date(ended).toISOString();
    }
    element.textContent = formatDuration(ended - started);
  }, [state.ended]);

  const graph = useMemo(() => buildGraph(state), [state, tick]);

  const collapsedStages = useMemo(() => {
    const set = new Set(manualCollapsed);
    if (collapseFinished) {
      for (const stage of graph.stages) {
        if (stage.status === "ok" && !expandedStages.has(stage.id)) set.add(stage.id);
      }
    }
    return set;
  }, [manualCollapsed, collapseFinished, expandedStages, graph]);

  const matches = useCallback(
    (node) => {
      const needle = search.trim().toLowerCase();
      if (!needle) return true;
      return [node.title, node.label, node.summary, node.outcome, node.kind, node.verb].some((value) => value && String(value).toLowerCase().includes(needle));
    },
    [search],
  );

  const isDim = useCallback(
    (node) => {
      if (!matches(node)) return true;
      const group = filterGroupOf(node);
      if (group && filters[group] === false) return true;
      return false;
    },
    [matches, filters],
  );

  const selectRow = useCallback((id) => {
    const node = storeRef.current.state.nodes.get(id);
    setSelectedId(node && node.group ? node.group : id);
    setSelectedRowId(id);
  }, []);

  const toggleStage = useCallback(
    (id) => {
      const isCollapsed = collapsedStages.has(id);
      setManualCollapsed((previous) => {
        const next = new Set(previous);
        if (isCollapsed) next.delete(id);
        else next.add(id);
        return next;
      });
      setExpandedStages((previous) => {
        const next = new Set(previous);
        if (isCollapsed) next.add(id);
        else next.delete(id);
        return next;
      });
    },
    [collapsedStages],
  );

  const rfNodes = useMemo(() => {
    const result = [];
    for (const stage of graph.stages) {
      const size = layout.stageSizes.get(stage.id) || { width: 300, height: 160 };
      const collapsed = collapsedStages.has(stage.id);
      const measured = collapsed ? { width: size.width, height: size.height } : sizesRef.current.get(stage.id);
      result.push({
        id: stage.id,
        type: "stage",
        position: layout.positions.get(stage.id) || { x: 0, y: 0 },
        draggable: false,
        selectable: true,
        selected: stage.id === selectedId,
        measured: measured ? { width: measured.width, height: measured.height } : undefined,
        style: { width: size.width, height: size.height },
        data: {
          node: stage,
          counts: graph.counts.get(stage.id) || { steps: 0, actions: 0, failures: 0 },
          collapsed,
          onToggle: toggleStage,
          now,
        },
      });
    }
    for (const card of graph.cards) {
      if (card.parent && graph.stageIDs.has(card.parent) && collapsedStages.has(card.parent)) continue;
      const rows = (graph.rows.get(card.id) || []).map((row) =>
        Object.assign({}, row, {
          dim: isDim(row),
          children: (row.children || []).map((child) => Object.assign({}, child, { dim: isDim(child) })),
        }),
      );
      const measured = sizesRef.current.get(card.id);
      const item = {
        id: card.id,
        type: card.kind === "step" ? "step" : "milestone",
        position: layout.positions.get(card.id) || { x: 0, y: 0 },
        draggable: false,
        selectable: true,
        selected: card.id === selectedId,
        measured: measured ? { width: measured.width, height: measured.height } : undefined,
        style: { width: 320 },
        data: {
          node: card,
          rows,
          dim: isDim(card),
          selectedRow: selectedRowId,
          onSelectRow: selectRow,
          now,
        },
      };
      if (card.parent && graph.stageIDs.has(card.parent)) {
        item.parentId = card.parent;
        item.extent = "parent";
      }
      result.push(item);
    }
    return result;
  }, [graph, layout, collapsedStages, selectedId, selectedRowId, now, isDim, toggleStage, selectRow, sizeTick]);

  const rfEdges = useMemo(() => {
    const ids = new Set(rfNodes.map((node) => node.id));
    const handle = direction === "TB" ? { source: "b", target: "t" } : { source: "r", target: "l" };
    const result = [];
    for (const edge of graph.edges) {
      if (!ids.has(edge.source) || !ids.has(edge.target)) continue;
      if (edge.kind !== "handoff" && edge.kind !== "loop" && edge.kind !== "next") continue;
      const target = graph.byId.get(edge.target);
      const label = edge.kind === "handoff" || edge.kind === "loop" ? [target ? cardTitle(target) : "", edge.label].filter(Boolean).join(" · ") : "";
      result.push({
        id: edge.id,
        source: edge.source,
        target: edge.target,
        type: "flowEdge",
        sourceHandle: handle.source,
        targetHandle: handle.target,
        data: { label: label ? "→ " + label : "", loop: edge.kind === "loop", kind: edge.kind },
        markerEnd: { type: MarkerType.ArrowClosed, width: 14, height: 14 },
        style: edge.kind === "loop" ? { stroke: STATUS_COLORS.rejected } : undefined,
      });
    }
    return result;
  }, [graph, rfNodes, direction]);

  const layoutKey = useMemo(() => {
    const ids = [];
    for (const stage of graph.stages) ids.push(stage.id);
    for (const card of graph.cards) {
      if (card.parent && graph.stageIDs.has(card.parent) && collapsedStages.has(card.parent)) continue;
      ids.push(card.id);
    }
    return direction + "|" + Array.from(collapsedStages).sort().join(",") + "|" + ids.join(",");
  }, [graph, collapsedStages, direction]);

  const sizeKey = useMemo(() => {
    return Array.from(sizesRef.current.entries())
      .map(([id, size]) => id + ":" + Math.round(size.width) + "x" + Math.round(size.height))
      .sort()
      .join(",");
  }, [sizeTick]);

  const layoutInputs = useRef(null);
  layoutInputs.current = { graph, direction, collapsed: collapsedStages };

  useEffect(() => {
    const timer = window.setTimeout(() => {
      const input = layoutInputs.current;
      if (!input) return;
      setLayout(
        layoutGraph({
          stages: input.graph.stages,
          cards: input.graph.cards,
          edges: input.graph.edges,
          direction: input.direction,
          sizes: sizesRef.current,
          collapsed: input.collapsed,
        }),
      );
    }, 150);
    return () => window.clearTimeout(timer);
  }, [layoutKey, sizeKey]);

  useEffect(() => {
    if (didFit.current || rfNodes.length === 0 || layout.positions.size === 0) return undefined;
    didFit.current = true;
    const timer = window.setTimeout(() => fitView({ padding: 0.2, duration: 300 }), 80);
    return () => window.clearTimeout(timer);
  }, [rfNodes.length, layout, fitView]);

  const onNodesChange = useCallback((changes) => {
    let dirty = false;
    for (const change of changes) {
      if (change.type !== "dimensions" || !change.dimensions) continue;
      const previous = sizesRef.current.get(change.id);
      if (previous && previous.width === change.dimensions.width && previous.height === change.dimensions.height) continue;
      sizesRef.current.set(change.id, { width: change.dimensions.width, height: change.dimensions.height });
      dirty = true;
    }
    if (dirty) setSizeTick((value) => value + 1);
  }, []);

  const centerNode = useCallback(
    (id) => {
      const node = rfNodes.find((item) => item.id === id);
      if (!node) return;
      const parent = node.parentId ? layout.positions.get(node.parentId) : null;
      const offsetX = parent ? parent.x : 0;
      const offsetY = parent ? parent.y : 0;
      const size = sizesRef.current.get(id) || { width: 320, height: 96 };
      setCenter(offsetX + node.position.x + size.width / 2, offsetY + node.position.y + size.height / 2, { zoom: 0.9, duration: 300 });
    },
    [rfNodes, layout, setCenter],
  );

  const selectAndCenter = useCallback(
    (id) => {
      const node = storeRef.current.state.nodes.get(id);
      const cardID = node && node.group ? node.group : id;
      setSelectedId(cardID);
      setSelectedRowId(node && node.group ? id : "");
      centerNode(cardID);
    },
    [centerNode],
  );

  const newest = useMemo(() => {
    const running = graph.cards.filter((card) => card.status === "running" && (!card.parent || !collapsedStages.has(card.parent)));
    return running.length ? running[running.length - 1].id : "";
  }, [graph, collapsedStages]);

  useEffect(() => {
    if (!follow || !newest) return;
    centerNode(newest);
  }, [follow, newest, centerNode]);

  const nextFailure = useCallback(() => {
    const failures = graph.cards.filter((card) => card.status === "failed");
    if (!failures.length) return;
    failureRef.current = (failureRef.current + 1) % failures.length;
    selectAndCenter(failures[failureRef.current].id);
  }, [graph, selectAndCenter]);

  const onNodeClick = useCallback((event, node) => {
    setSelectedId(node.id);
    setSelectedRowId("");
  }, []);

  return (
    <div className="flow-shell">
      <div className="flow-canvas-wrap">
        <ReactFlow
          nodes={rfNodes}
          edges={rfEdges}
          nodeTypes={nodeTypes}
          edgeTypes={edgeTypes}
          onNodesChange={onNodesChange}
          onNodeClick={onNodeClick}
          onPaneClick={() => {
            setSelectedId("");
            setSelectedRowId("");
          }}
          nodesDraggable={false}
          nodesConnectable={false}
          elementsSelectable
          onlyRenderVisibleElements
          minZoom={0.15}
          maxZoom={1.6}
          colorMode={dark ? "dark" : "light"}
          defaultViewport={{ x: 24, y: 24, zoom: 0.8 }}
        >
          <Background gap={24} size={1} />
          <Controls showInteractive={false} />
          <MiniMap pannable zoomable nodeColor={(node) => STATUS_COLORS[node.data && node.data.node ? node.data.node.status : ""] || STATUS_COLORS.info} />
          <Panel position="top-left" className="flow-toolbar">
            <button type="button" className="flow-chip" onClick={() => fitView({ padding: 0.2, duration: 300 })}>
              Fit
            </button>
            <button type="button" className={"flow-chip" + (follow ? " is-active" : "")} aria-pressed={follow} onClick={() => setFollow(!follow)}>
              Follow
            </button>
            <button type="button" className="flow-chip" aria-pressed={direction === "LR"} onClick={() => setDirection(direction === "LR" ? "TB" : "LR")}>
              Direction {direction}
            </button>
            <button type="button" className={"flow-chip" + (collapseFinished ? " is-active" : "")} aria-pressed={collapseFinished} onClick={() => setCollapseFinished(!collapseFinished)}>
              Collapse finished
            </button>
            <button type="button" className="flow-chip" onClick={nextFailure}>
              Next failure
            </button>
            <input type="search" className="flow-search" placeholder="Search cards" aria-label="Search flow" value={search} onChange={(event) => setSearch(event.target.value)} />
            <div className="flow-filters" role="group" aria-label="Flow filters">
              {FILTERS.map((filter) => (
                <button
                  key={filter.key}
                  type="button"
                  className={"flow-chip flow-chip--filter" + (filters[filter.key] ? " is-active" : "")}
                  aria-pressed={filters[filter.key]}
                  onClick={() => setFilters(Object.assign({}, filters, { [filter.key]: !filters[filter.key] }))}
                >
                  {filter.label}
                </button>
              ))}
            </div>
          </Panel>
          <Panel position="bottom-center" className="flow-activity-panel">
            {state.activity && !state.ended ? (
              <div className="flow-activity" aria-live="polite">
                {state.activity}
              </div>
            ) : null}
            {state.truncated > 0 ? <div className="flow-activity flow-activity--warn">{state.truncated} events dropped</div> : null}
          </Panel>
        </ReactFlow>
      </div>
      <SidePanel nodes={graph.nodes} selectedId={selectedId} selectedRowId={selectedRowId} onSelect={selectAndCenter} />
    </div>
  );
};

export const FlowApp = ({ root }) => (
  <ReactFlowProvider>
    <FlowView root={root} />
  </ReactFlowProvider>
);
