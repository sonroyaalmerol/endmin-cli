import React, { useMemo, useState } from "react";
import { cardTitle, verbIcon } from "./cards.jsx";
import { clock, elapsedLabel } from "./stream.js";

const Field = ({ label, value, mono }) => {
  if (value === null || value === undefined) return null;
  const text = String(value);
  if (!text.trim()) return null;
  return (
    <>
      <dt>{label}</dt>
      <dd>{mono ? <pre>{text}</pre> : text}</dd>
    </>
  );
};

const detailsOf = (node, parent) => {
  if (!node) return [];
  const fields = [
    { label: "Title", value: cardTitle(node) },
    { label: "Kind", value: node.kind },
    { label: "Verb", value: node.verb },
    { label: "Status", value: node.status },
    { label: "Outcome", value: node.outcome },
  ];
  if (parent) fields.push({ label: "Card", value: cardTitle(parent) });
  fields.push({ label: "Started", value: clock(node.start) });
  fields.push({ label: "Ended", value: clock(node.end) });
  fields.push({ label: "Duration", value: elapsedLabel(node, Date.now()) });
  fields.push({ label: "Summary", value: node.summary });
  if (Array.isArray(node.detail)) {
    for (const field of node.detail) {
      if (!field) continue;
      fields.push({ label: String(field.label || ""), value: field.value, mono: field.mono === true });
    }
  }
  return fields;
};

export const SidePanel = ({ nodes, selectedId, selectedRowId, onSelect }) => {
  const [tab, setTab] = useState("details");
  const byId = new Map(nodes.map((node) => [node.id, node]));
  const selected = selectedId ? byId.get(selectedId) : null;
  const row = selectedRowId ? byId.get(selectedRowId) : null;
  const shown = row || selected;
  const parent = row && row.group ? byId.get(row.group) : null;
  const fields = useMemo(() => detailsOf(shown, parent), [shown, parent]);
  const log = useMemo(() => {
    return nodes
      .filter((node) => !node.group && node.kind !== "run")
      .sort((a, b) => (a.order || 0) - (b.order || 0));
  }, [nodes]);
  return (
    <aside className="flow-side">
      <div className="flow-side-tabs" role="tablist" aria-label="Flow details">
        <button type="button" role="tab" className="flow-side-tab" aria-selected={tab === "details"} onClick={() => setTab("details")}>
          Details
        </button>
        <button type="button" role="tab" className="flow-side-tab" aria-selected={tab === "log"} onClick={() => setTab("log")}>
          Log
        </button>
      </div>
      <div className="flow-side-body">
        {tab === "details" ? (
          shown ? (
            <dl className="flow-side-fields">
              {fields.map((field) => (
                <Field key={field.label + field.value} label={field.label} value={field.value} mono={field.mono} />
              ))}
            </dl>
          ) : (
            <p className="flow-side-empty">Select a card to inspect its details.</p>
          )
        ) : (
          <ol className="flow-log">
            {log.map((node) => (
              <li key={node.id}>
                <button
                  type="button"
                  className={"flow-log-item flow-log-item--" + (node.status || "info")}
                  aria-selected={node.id === selectedId}
                  onClick={() => onSelect(node.id)}
                >
                  <span className="flow-log-time">{clock(node.start)}</span>
                  <span className="material-symbols-outlined flow-verb" aria-hidden="true">{verbIcon(node.verb || node.kind)}</span>
                  <span className="flow-log-title">{cardTitle(node)}</span>
                </button>
              </li>
            ))}
            {log.length === 0 ? <li className="flow-side-empty">No steps yet.</li> : null}
          </ol>
        )}
      </div>
    </aside>
  );
};
