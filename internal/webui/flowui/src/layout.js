import dagre from "@dagrejs/dagre";

const CARD_WIDTH = 320;
const CARD_HEIGHT = 96;
const STAGE_HEADER = 46;
const STAGE_PADDING = 16;
const CARD_GAP = 26;
const CARD_RANK = 34;
const STAGE_GAP = 54;
const STAGE_RANK = 64;
const MARGIN = 24;

const sizeOf = (sizes, id, width, height) => {
  const found = sizes.get(id);
  return {
    width: found && found.width ? found.width : width,
    height: found && found.height ? found.height : height,
  };
};

export const layoutGraph = ({ stages, cards, edges, direction, sizes, collapsed }) => {
  const positions = new Map();
  const stageSizes = new Map();
  const stageIDs = new Set(stages.map((stage) => stage.id));
  const visible = cards.filter((card) => !card.parent || !collapsed.has(card.parent));

  for (const stage of stages) {
    const children = visible.filter((card) => card.parent === stage.id);
    if (collapsed.has(stage.id) || children.length === 0) {
      stageSizes.set(stage.id, { width: 300, height: 96 });
      continue;
    }
    const graph = new dagre.graphlib.Graph();
    graph.setGraph({
      rankdir: "TB",
      nodesep: CARD_GAP,
      ranksep: CARD_RANK,
      marginx: STAGE_PADDING,
      marginy: STAGE_PADDING,
    });
    graph.setDefaultEdgeLabel(() => ({}));
    for (const child of children) {
      const size = sizeOf(sizes, child.id, CARD_WIDTH, CARD_HEIGHT);
      graph.setNode(child.id, { width: size.width, height: size.height });
    }
    for (const edge of edges) {
      if (graph.hasNode(edge.source) && graph.hasNode(edge.target)) {
        graph.setEdge(edge.source, edge.target);
      }
    }
    dagre.layout(graph);
    let maxX = 0;
    let maxY = 0;
    for (const child of children) {
      const point = graph.node(child.id);
      if (!point) continue;
      const size = sizeOf(sizes, child.id, CARD_WIDTH, CARD_HEIGHT);
      positions.set(child.id, {
        x: point.x - size.width / 2,
        y: point.y - size.height / 2 + STAGE_HEADER,
      });
      maxX = Math.max(maxX, point.x + size.width / 2);
      maxY = Math.max(maxY, point.y + size.height / 2);
    }
    stageSizes.set(stage.id, {
      width: Math.max(maxX + STAGE_PADDING, 300),
      height: Math.max(maxY + STAGE_PADDING + STAGE_HEADER, 160),
    });
  }

  const graph = new dagre.graphlib.Graph();
  graph.setGraph({
    rankdir: direction === "TB" ? "TB" : "LR",
    nodesep: STAGE_GAP,
    ranksep: STAGE_RANK,
    marginx: MARGIN,
    marginy: MARGIN,
  });
  graph.setDefaultEdgeLabel(() => ({}));
  const topIDs = new Set();
  for (const stage of stages) {
    const size = stageSizes.get(stage.id) || { width: 300, height: 160 };
    graph.setNode(stage.id, { width: size.width, height: size.height });
    topIDs.add(stage.id);
  }
  for (const card of cards) {
    if (card.parent && stageIDs.has(card.parent)) continue;
    const size = sizeOf(sizes, card.id, CARD_WIDTH, CARD_HEIGHT);
    graph.setNode(card.id, { width: size.width, height: size.height });
    topIDs.add(card.id);
  }
  for (const edge of edges) {
    if (graph.hasNode(edge.source) && graph.hasNode(edge.target)) {
      graph.setEdge(edge.source, edge.target);
    }
  }
  dagre.layout(graph);
  for (const id of topIDs) {
    const point = graph.node(id);
    if (!point) continue;
    const size = graph.node(id);
    positions.set(id, { x: point.x - size.width / 2, y: point.y - size.height / 2 });
  }
  return { positions, stageSizes };
};
