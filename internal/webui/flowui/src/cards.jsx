import React, { useState } from "react";
import { Handle, Position } from "@xyflow/react";
import { elapsedLabel } from "./stream.js";

const ICONS = {
  read: "visibility",
  list: "folder_open",
  search: "search",
  run: "terminal",
  edit: "edit",
  write: "note_add",
  delete: "delete",
  fetch: "language",
  web: "search",
  workflow: "flag",
  mcp: "tools_wrench",
  tool: "build",
  think: "psychology",
  say: "description",
  ask: "groups",
  permission: "gavel",
  check: "checklist",
  verdict: "gavel",
  stage: "flag",
  output: "upload_file",
  error: "error",
  notice: "info",
  plan: "checklist",
  end: "task_alt",
  info: "info",
  default: "circle",
};

export const verbIcon = (verb) => ICONS[verb] || ICONS.default;

export const cardTitle = (node) => {
  if (!node) return "";
  const title = String(node.title || "").trim();
  if (title) return title;
  const label = String(node.label || "").trim();
  if (label) return label;
  return String(node.kind || "card");
};

const Sides = () => (
  <>
    <Handle type="target" position={Position.Left} id="l" className="flow-handle" />
    <Handle type="source" position={Position.Right} id="r" className="flow-handle" />
    <Handle type="target" position={Position.Top} id="t" className="flow-handle" />
    <Handle type="source" position={Position.Bottom} id="b" className="flow-handle" />
  </>
);

const StatusDot = ({ status }) => <span className={"flow-dot flow-dot--" + (status || "info")} aria-hidden="true" />;

const OutcomeChip = ({ outcome, status }) => {
  if (!outcome) return null;
  return <span className={"flow-chip flow-chip--" + (status || "info")}>{outcome}</span>;
};

const groupRows = (rows) => {
  const groups = [];
  for (const row of rows) {
    const previous = groups[groups.length - 1];
    if (previous && previous.title === cardTitle(row) && previous.verb === row.verb && previous.children.length === 0 && row.children.length === 0) {
      previous.count += 1;
      previous.ids.push(row.id);
      continue;
    }
    groups.push({ key: row.id, title: cardTitle(row), verb: row.verb, count: 1, ids: [row.id], children: row.children || [], row });
  }
  return groups;
};

const PermissionRow = ({ row, dim, selected }) => (
  <div className={"flow-row flow-row--nested" + (dim ? " is-dim" : "") + (selected ? " is-selected" : "")}>
    <span className="flow-row-arrow" aria-hidden="true">↳</span>
    <span className="material-symbols-outlined flow-verb" aria-hidden="true">{verbIcon(row.verb)}</span>
    <span className="flow-row-title">{cardTitle(row)}</span>
    <OutcomeChip outcome={row.outcome} status={row.status} />
  </div>
);

const RowButton = ({ row, dim, selected, onSelect }) => (
  <button
    type="button"
    className={"flow-row flow-row--" + (row.status || "info") + (dim ? " is-dim" : "") + (selected ? " is-selected" : "")}
    onClick={(event) => {
      event.stopPropagation();
      onSelect(row.id);
    }}
  >
    <span className="material-symbols-outlined flow-verb" aria-hidden="true">{verbIcon(row.verb)}</span>
    <span className="flow-row-title">{cardTitle(row)}</span>
    <OutcomeChip outcome={row.outcome} status={row.status} />
  </button>
);

export const StepCard = ({ data, selected }) => {
  const node = data.node;
  const groups = groupRows(data.rows || []);
  const [open, setOpen] = useState(false);
  const [thought, setThought] = useState(false);
  const [expanded, setExpanded] = useState({});
  const visible = open ? groups : groups.slice(0, 4);
  const hidden = groups.length - visible.length;
  const summary = String(node.summary || "").trim();
  return (
    <div className={"flow-card flow-card--" + (node.status || "info") + (selected ? " is-selected" : "") + (data.dim ? " is-dim" : "")}>
      <Sides />
      <div className="flow-card-head">
        <span className="material-symbols-outlined flow-verb" aria-hidden="true">{verbIcon(node.verb || "think")}</span>
        <span className="flow-card-title">{cardTitle(node)}</span>
        <StatusDot status={node.status} />
      </div>
      <div className="flow-card-meta">
        <OutcomeChip outcome={node.outcome} status={node.status} />
        <span className="flow-card-clock">{elapsedLabel(node, data.now)}</span>
      </div>
      {summary ? (
        <div className="flow-thought">
          <button
            type="button"
            className="flow-thought-toggle"
            aria-expanded={thought}
            onClick={(event) => {
              event.stopPropagation();
              setThought(!thought);
            }}
          >
            {thought ? "Hide reasoning" : "Show reasoning"}
          </button>
          {thought ? <p className="flow-thought-text">{summary}</p> : null}
        </div>
      ) : null}
      {visible.length ? (
        <div className="flow-rows">
          {visible.map((group) => (
            <div key={group.key} className="flow-row-group">
              {group.count > 1 ? (
                <button
                  type="button"
                  className={"flow-row flow-row--" + (group.row.status || "info") + (group.row.dim ? " is-dim" : "") + (group.row.id === data.selectedRow ? " is-selected" : "")}
                  onClick={(event) => {
                    event.stopPropagation();
                    setExpanded(Object.assign({}, expanded, { [group.key]: !expanded[group.key] }));
                    data.onSelectRow(group.ids[0]);
                  }}
                >
                  <span className="material-symbols-outlined flow-verb" aria-hidden="true">{verbIcon(group.verb)}</span>
                  <span className="flow-row-title">{group.title}</span>
                  <span className="flow-row-count">×{group.count}</span>
                  <OutcomeChip outcome={group.row.outcome} status={group.row.status} />
                </button>
              ) : (
                <RowButton row={group.row} dim={group.row.dim} selected={group.row.id === data.selectedRow} onSelect={data.onSelectRow} />
              )}
              {expanded[group.key] && group.count > 1
                ? group.ids.map((rowID) => (
                    <button
                      key={rowID}
                      type="button"
                      className="flow-row flow-row--sub"
                      onClick={(event) => {
                        event.stopPropagation();
                        data.onSelectRow(rowID);
                      }}
                    >
                      <span className="flow-row-title">{rowID}</span>
                    </button>
                  ))
                : null}
              {group.children.map((child) => (
                <PermissionRow key={child.id} row={child} dim={child.dim} selected={child.id === data.selectedRow} />
              ))}
            </div>
          ))}
        </div>
      ) : null}
      {hidden > 0 ? (
        <button
          type="button"
          className="flow-more"
          onClick={(event) => {
            event.stopPropagation();
            setOpen(true);
          }}
        >
          Show {hidden} more
        </button>
      ) : null}
      {open && groups.length > 4 ? (
        <button
          type="button"
          className="flow-more"
          onClick={(event) => {
            event.stopPropagation();
            setOpen(false);
          }}
        >
          Show less
        </button>
      ) : null}
    </div>
  );
};

export const MilestoneCard = ({ data, selected }) => {
  const node = data.node;
  const summary = String(node.summary || "").trim();
  const [open, setOpen] = useState(false);
  return (
    <div className={"flow-card flow-card--" + (node.status || "info") + " flow-card--" + (node.verb || "notice") + (selected ? " is-selected" : "") + (data.dim ? " is-dim" : "")}>
      <Sides />
      <div className="flow-card-head">
        <span className="material-symbols-outlined flow-verb" aria-hidden="true">{verbIcon(node.verb || node.kind)}</span>
        <span className="flow-card-title">{cardTitle(node)}</span>
        <StatusDot status={node.status} />
      </div>
      <div className="flow-card-meta">
        <OutcomeChip outcome={node.outcome} status={node.status} />
        <span className="flow-card-clock">{elapsedLabel(node, data.now)}</span>
      </div>
      {summary ? (
        <button
          type="button"
          className="flow-more"
          onClick={(event) => {
            event.stopPropagation();
            setOpen(!open);
          }}
        >
          {open ? "Hide detail" : "Show detail"}
        </button>
      ) : null}
      {open && summary ? <p className="flow-thought-text">{summary}</p> : null}
    </div>
  );
};

export const StageNode = ({ data, selected }) => {
  const node = data.node;
  const counts = data.counts || { steps: 0, actions: 0, failures: 0 };
  return (
    <div className={"flow-stage flow-stage--" + (node.status || "info") + (selected ? " is-selected" : "") + (data.collapsed ? " is-collapsed" : "")}>
      <Sides />
      <div className="flow-stage-head">
        <span className="material-symbols-outlined flow-verb" aria-hidden="true">{verbIcon("stage")}</span>
        <span className="flow-stage-title">{cardTitle(node)}</span>
        <OutcomeChip outcome={node.outcome} status={node.status} />
        <span className="flow-card-clock">{elapsedLabel(node, data.now)}</span>
        <button
          type="button"
          className="flow-stage-toggle"
          aria-pressed={data.collapsed ? "true" : "false"}
          title={data.collapsed ? "Expand stage" : "Collapse stage"}
          onClick={(event) => {
            event.stopPropagation();
            data.onToggle(node.id);
          }}
        >
          {data.collapsed ? "Expand" : "Collapse"}
        </button>
      </div>
      {data.collapsed ? (
        <div className="flow-stage-summary">
          <span>{counts.steps} step{counts.steps === 1 ? "" : "s"}</span>
          <span>{counts.actions} action{counts.actions === 1 ? "" : "s"}</span>
          {counts.failures > 0 ? <span className="flow-stage-failures">{counts.failures} failed</span> : null}
        </div>
      ) : null}
    </div>
  );
};

export const nodeTypes = {
  stage: StageNode,
  step: StepCard,
  milestone: MilestoneCard,
};
