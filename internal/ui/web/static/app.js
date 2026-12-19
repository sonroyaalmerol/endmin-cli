// The browser's side of a screen. Everything on it is HTML the daemon sent,
// in templates that say where they go; this puts them there and sends back
// the action of what the user did. It does by itself only what must not wait
// for the daemon: typing, filtering, moving in a list, folding, the clock.
"use strict";

const $ = (id) => document.getElementById(id);
const own = "~";
const text = $("text"), complete = $("complete"), scroller = $("scroll");

// Each tab has a screen of its own, which survives a reload.
const kept = (name, make) => {
  let value = sessionStorage.getItem(name);
  if (value === null) sessionStorage.setItem(name, (value = make()));
  return value;
};
const random = () => Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, "0")).join("");
let id = kept("screen", random);
// A copy of a tab takes the storage along, but must not share the screen.
navigator.locks?.request("endmin-" + id, { ifAvailable: true }, (lock) => {
  if (lock) return new Promise(() => {});
  sessionStorage.setItem("screen", (id = random()));
  sessionStorage.removeItem("n");
  follow();
});

// What the user did, sent in order and again until it arrived.
let n = Number(sessionStorage.getItem("n") || 0);
const queue = [];
let sending = false;
function send(event, files = []) {
  const form = new FormData();
  for (const [name, value] of Object.entries(event)) form.append(name, value ?? "");
  form.append("n", ++n);
  sessionStorage.setItem("n", n);
  for (const file of files) {
    form.append("file", file.file, file.file.name || file.label);
    form.append("label", file.label);
  }
  queue.push(form);
  drain();
}
async function delivered(body) {
  try {
    const answer = await fetch("/screen/" + id, { method: "POST", body });
    if (answer.status >= 500) return false;
    if (!answer.ok) note(await answer.text());
    return true;
  } catch {
    return false;
  }
}
async function drain() {
  if (sending) return;
  sending = true;
  while (queue.length) {
    let wait = 400;
    while (!(await delivered(queue[0]))) {
      if (wait === 800) note("Your action is queued. Retrying…");
      await new Promise((done) => setTimeout(done, wait));
      wait = Math.min(wait * 2, 5000);
    }
    queue.shift();
  }
  sending = false;
}

let noted;
function note(words) {
  $("note").textContent = words;
  clearTimeout(noted);
  noted = setTimeout(() => ($("note").textContent = ""), 8000);
}

// Following the screen. The browser links again by itself and names the last
// change it has.
let source;
function follow() {
  source?.close();
  const at = new URLSearchParams(location.search);
  const run = sessionStorage.getItem("run");
  if (run) at.set("run", run);
  source = new EventSource("/screen/" + id + "?" + at);
  source.onmessage = (event) => {
    document.body.classList.remove("away");
    const holder = document.createElement("div");
    holder.innerHTML = event.data;
    const bottom = atBottom();
    for (const part of holder.children) put(part);
    if (bottom) toBottom();
    tick();
  };
  source.onerror = () => {
    document.body.classList.add("away");
    if (source.readyState === EventSource.CLOSED) setTimeout(follow, 2000);
  };
}

const atBottom = () => scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight < 60;
const toBottom = () => {
  scroller.scrollTop = scroller.scrollHeight;
  $("newer").hidden = true;
};
scroller.addEventListener("scroll", () => ($("newer").hidden = atBottom()), { passive: true });
$("newer").onclick = toBottom;

// folds is what the user folded or unfolded, by part and by class.
const folds = new Map(), classFolds = new Map();
function fold(root) {
  for (const block of root.querySelectorAll?.("details") ?? []) {
    const open = folds.get(block.id) ?? classFolds.get(block.dataset.class);
    if (open !== undefined) block.open = open;
  }
}
document.addEventListener("click", (event) => {
  const summary = event.target.closest("summary");
  if (summary) folds.set(summary.parentElement.id, !summary.parentElement.open);
});

function put(part) {
  const { op, slot, id: name } = part.dataset, html = part.content;
  if (op !== "effect") fold(html);
  switch (op) {
    case "put":
      if (slot === "dialog") return dialog(html);
      $("slot-" + slot).replaceChildren(html);
      if (slot === "log") $("sending").replaceChildren();
      if (slot === "write") (text.placeholder = document.querySelector(".composer-options")?.dataset.hint ?? ""), suggest();
      break;
    case "add":
      for (const message of html.querySelectorAll(".message"))
        for (const waiting of $("sending").children) if (waiting.textContent === message.textContent) waiting.remove();
      $("slot-" + slot).append(html);
      break;
    case "swap":
    case "drop": {
      const old = document.getElementById(name);
      if (!old) return;
      if (old.nextElementSibling?.classList.contains("peek")) old.nextElementSibling.remove();
      old.replaceWith(html);
      break;
    }
    case "keys":
      $("keys").replaceChildren(html);
      break;
    case "run":
      name ? sessionStorage.setItem("run", name) : sessionStorage.removeItem("run");
      break;
    case "effect":
      effect(part.dataset.do, name, html.textContent);
  }
}

function effect(what, name, words) {
  switch (what) {
    case "open":
      open(words, "_blank", "noopener");
      break;
    case "copy":
      copy(words);
      break;
    case "draft":
      text.value = name === "before" && text.value ? words + "\n\n" + text.value : words;
      $("sending").replaceChildren();
      grow();
      text.focus();
      break;
    case "title":
      document.title = words;
      break;
    case "save": {
      const link = document.createElement("a");
      link.href = URL.createObjectURL(new Blob([words], { type: "text/markdown" }));
      link.download = name.split("/").pop();
      link.click();
      setTimeout(() => URL.revokeObjectURL(link.href), 1000);
      break;
    }
    case "quit":
      note("This session is closed here; what goes on goes on. You can close the tab.");
  }
}

function copy(words) {
  navigator.clipboard?.writeText(words).then(
    () => note("Copied."),
    () => note("The browser did not let endmin copy; press the button again."),
  ) ?? note("Copying needs a secure page (https, or this machine).");
}

// Doing an action, or carrying it out here when it is the browser's own.
function act(what, extra = {}) {
  if (!what.startsWith(own)) return send({ do: what, ...extra });
  const [name, kind] = what.slice(1).split(" ");
  if (name !== "fold") return;
  const blocks = document.querySelectorAll(`details[data-class="${CSS.escape(kind)}"]`);
  const open = !(classFolds.get(kind) ?? blocks[blocks.length - 1]?.open);
  classFolds.set(kind, open);
  for (const block of blocks) folds.delete(block.id), (block.open = open);
}

const visible = (list) => [...list.querySelectorAll("li")].filter((item) => !item.hidden);
const chosen = (list) => list.querySelector('[aria-selected="true"]:not([hidden])');
function choose(list, item) {
  for (const other of list.querySelectorAll('[aria-selected="true"]')) other.removeAttribute("aria-selected");
  item?.setAttribute("aria-selected", "true");
  item?.scrollIntoView({ block: "nearest" });
}
function move(list, by) {
  const items = visible(list);
  if (items.length) choose(list, items[(items.indexOf(chosen(list)) + by + items.length) % items.length]);
}
// found ranks like the daemon does: what begins with the words, then what
// has them, then what has their letters in order.
function found(query, words) {
  if (!query || words.startsWith(query)) return 3;
  if (words.includes(query)) return 2;
  let at = 0;
  for (const letter of words) if (letter === query[at]) at++;
  return at === query.length ? 1 : 0;
}

// Dialogs.
let back;
function dialog(html) {
  const box = $("slot-dialog"), old = box.firstElementChild, next = html.firstElementChild;
  // One that only changed keeps what was typed and chosen.
  if (old && next && old.id === next.id) {
    const was = old.querySelector(".filter, [name=value]"), is = next.querySelector(".filter, [name=value]");
    if (was && is) is.value = was.value;
    const at = chosen(old)?.dataset.id;
    if (at) choose(next, [...next.querySelectorAll("li")].find((item) => item.dataset.id === at));
  } else if (next && !old) back = document.activeElement;
  box.replaceChildren(html);
  document.body.classList.toggle("asking", !!next);
  if (!next) return (back?.isConnected ? back : text).focus();
  filter(next);
  (next.querySelector(".filter, [name=value]") ?? next.querySelector("ul") ?? next).focus?.();
  if (next.matches(".list") && !next.querySelector(".filter")) (next.tabIndex = -1), next.focus();
  if (next.dataset.open && (!old || old.id !== next.id)) open(next.dataset.open, "_blank", "noopener");
}
function filter(list) {
  if (!list.matches(".list")) return;
  const query = (list.querySelector(".filter")?.value ?? "").toLowerCase(), box = list.querySelector("ul");
  list.classList.toggle("searched", !!query);
  const ranked = [...box.children].map((item, at) => [found(query, item.dataset.find), at, item]);
  for (const [rank, , item] of ranked) item.hidden = !rank;
  if (query) box.append(...ranked.sort((a, b) => b[0] - a[0]).map((one) => one[2]));
  if (!chosen(list) || query) choose(list, query ? visible(list)[0] : (chosen(list) ?? visible(list)[0]));
}
const inList = (list) => ({ value: chosen(list)?.dataset.id ?? "", query: list.querySelector(".filter")?.value ?? "" });

document.addEventListener("input", (event) => {
  if (event.target.matches(".filter")) filter(event.target.closest(".list"));
});
document.addEventListener("submit", (event) => {
  event.preventDefault();
  if (event.target.matches(".field")) act(event.target.dataset.do, { value: event.target.elements.value.value });
});
document.addEventListener("click", (event) => {
  const target = event.target.closest("[data-do], [data-copy], li[role=option]");
  if (!target || target.matches("form, .list, .composer-options")) return;
  if (target.dataset.copy) return copy(target.dataset.copy);
  const list = target.closest(".list");
  if (target.matches("li")) {
    if (target.closest("#complete")) return accept(target, true);
    choose(list, target);
    return act(list.dataset.do, inList(list));
  }
  act(target.dataset.do, list ? inList(list) : {});
});

// Keys.
function named(event) {
  const name = { Escape: "esc", Enter: "enter", Tab: "tab", " ": "space", ArrowUp: "up", ArrowDown: "down" }[event.key] ?? event.key.toLowerCase();
  return (event.ctrlKey || event.metaKey ? "ctrl+" : "") + (event.altKey ? "alt+" : "") + (event.shiftKey && (name.length > 1 || event.ctrlKey) ? "shift+" : "") + name;
}
document.addEventListener("keydown", (event) => {
  if (event.isComposing) return;
  const key = named(event), open = $("slot-dialog").firstElementChild, page = $("slot-page").firstElementChild;
  const typing = event.target.matches("input, textarea");
  const button = (root) => [...root.querySelectorAll("button[data-key]")].find((one) => one.dataset.key === key);
  if (open) {
    const pressed = button(open);
    if (pressed && !(typing && key.length === 1)) return event.preventDefault(), pressed.click();
    if (open.matches(".list")) {
      if (key === "up" || key === "down") return event.preventDefault(), move(open, key === "up" ? -1 : 1);
      if (key === "enter" && event.target.tagName !== "BUTTON") return event.preventDefault(), act(open.dataset.do, inList(open));
      const item = "numbered" in open.dataset && /^[1-9]$/.test(key) && visible(open)[key - 1];
      if (item) return event.preventDefault(), item.click();
    }
    return;
  }
  if (page) {
    const pressed = button($("slot-page"));
    if (pressed) event.preventDefault(), pressed.click();
    return;
  }
  if (key === "ctrl+end" || (key === "end" && !typing)) return event.preventDefault(), toBottom();
  if (event.target === text && !complete.hidden) {
    if (key === "up" || key === "down") return event.preventDefault(), move(complete, key === "up" ? -1 : 1);
    if (key === "esc") return event.preventDefault(), (complete.hidden = true);
    if (key === "tab" || key === "enter") return event.preventDefault(), accept(chosen(complete), key === "enter");
  }
  if (event.target === text) {
    if (key === "enter" || key === "alt+enter" || key === "ctrl+enter") return event.preventDefault(), submit(key === "enter" ? "send" : "later");
    if (key === "up" && !text.value.slice(0, text.selectionStart).includes("\n") && recall(-1)) return event.preventDefault();
    if (key === "down" && !text.value.slice(text.selectionEnd).includes("\n") && recall(1)) return event.preventDefault();
  }
  const pressed = button($("keys"));
  // The browser's own keys stay its own, but for those that cancel or fold.
  if (pressed && (!typing || key.includes("+") || key === "esc")) event.preventDefault(), pressed.click();
  else if (!typing && event.key.length === 1 && !event.ctrlKey && !event.metaKey && !getSelection().toString()) text.focus();
});

// The composer.
const history = [];
let place = 0, draft = "", files = [], counted = 0;
function recall(by) {
  const at = place + by;
  if (at < 0 || at > history.length) return false;
  if (place === history.length) draft = text.value;
  text.value = history[(place = at)] ?? draft;
  grow();
  return true;
}
function submit(how) {
  const words = text.value.trim();
  if (!words) return;
  if (!words.startsWith("/")) {
    const waiting = document.createElement("div");
    waiting.className = "message";
    waiting.textContent = words;
    $("sending").append(waiting);
  }
  send({ do: how, value: words }, files.filter((file) => words.includes(file.label)));
  history.push(words);
  place = history.length;
  files = [];
  text.value = "";
  grow();
  toBottom();
}
$("composer").onsubmit = () => submit("send");
function grow() {
  text.style.height = "auto";
  text.style.height = Math.min(text.scrollHeight, innerHeight / 3) + "px";
  files = files.filter((file) => text.value.includes(file.label));
  $("files").textContent = files.map((file) => file.label).join("  ");
  suggest();
}
text.addEventListener("input", grow);

let asked = "";
function suggest() {
  const until = text.value.slice(0, text.selectionStart), word = until.slice(until.search(/\S*$/));
  let items = [];
  if (word.startsWith("/") && word === until) {
    const query = word.slice(1).toLowerCase();
    items = [...document.querySelectorAll(".composer-options li")]
      .map((item) => [found(query, item.dataset.id.slice(1)), item])
      .filter((one) => one[0])
      .sort((a, b) => b[0] - a[0])
      .map((one) => one[1]);
  } else if (word.startsWith("@") && word.length > 1) {
    const query = word.slice(1);
    const box = [...document.querySelectorAll(".composer-files")].find((one) => one.dataset.query === query);
    items = [...(box?.children ?? [])];
    if (asked !== query) send({ do: "suggest", value: (asked = query) });
  }
  if (items.length === 1 && items[0].dataset.id === until) items = [];
  complete.replaceChildren(...items.slice(0, 50).map((item) => item.cloneNode(true)));
  complete.hidden = !items.length;
  choose(complete, complete.firstElementChild);
}
function accept(item, sends) {
  if (!item) return;
  const at = text.selectionStart, start = text.value.slice(0, at).search(/\S*$/), command = text.value[start] === "/";
  text.setRangeText(item.dataset.id, start, at, "end");
  complete.hidden = true;
  if (command && sends) return submit("send");
  grow();
  text.focus();
}

function attach(list) {
  for (const file of list) {
    counted++;
    const label = file.type.startsWith("image/") ? `[Image #${counted}]` : `[File #${counted}: ${file.name.replace(/[[\]]/g, "")}]`;
    files.push({ file, label });
    text.setRangeText(label + " ", text.selectionStart, text.selectionEnd, "end");
  }
  grow();
  text.focus();
}
$("file").onchange = (event) => (attach(event.target.files), (event.target.value = ""));
text.addEventListener("paste", (event) => {
  const pasted = event.clipboardData;
  if (pasted.files.length) return event.preventDefault(), attach(pasted.files);
  const words = pasted.getData("text/plain");
  if (words.length > 4000 || words.split("\n").length > 60) event.preventDefault(), attach([new File([words], "pasted.txt", { type: "text/plain" })]);
});
document.addEventListener("dragover", (event) => event.preventDefault());
document.addEventListener("drop", (event) => (event.preventDefault(), event.dataTransfer.files.length && attach(event.dataTransfer.files)));

// The clock.
function tick() {
  for (const clock of document.querySelectorAll("time[data-since]")) {
    const passed = Math.max(0, Math.floor((Date.now() - clock.dataset.since) / 1000));
    clock.textContent = passed < 60 ? passed + "s" : Math.floor(passed / 60) + "m " + (passed % 60) + "s";
  }
}
setInterval(tick, 1000);
follow();
