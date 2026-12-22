"use strict";

// Only completed text turns survive a reload. Keys, test access and tool
// traces stay in memory and never enter browser storage.
const playground = (() => {
  const pg = name => document.getElementById("pg-" + name);
  const icon = name => ownerConsole.icon(name);
  const make = (tag, text, cls) => element(tag, text, cls);
  let settings, config, key = "", needsKey = false, models = [], lookup = 0, selected = -1;
  let run, controller, view = "chat", challenge, loading = false;
  const calls = () => run?.calls || [];
  const current = () => calls()[selected];
  const base = () => pg("base").value.trim().replace(/\/+$/, "");
  const saved = () => !!settings?.playground?.includes(base());
  let editing = false, revision = 0;
  const model = () => pg("model").value || pg("id").value.trim();
  const profile = () => ({base:base(), apiKey:pg("secret").value});
  const busy = () => !!controller;
  const modelKey = "minsh.playground.model", chatKey = "minsh.playground.chat";
  let turns = [], readAccess;
  const hostNames = () => (settings?.hosts || [])
    .filter(h => config?.access.hosts.includes(h.id))
    .map(h => h.alias || h.name);

  function remember() {
    if (!config) return;
    const {base, model, label, effort, levels} = config;
    const choice = {owner:settings.playgroundOwner, base, model, label, effort, levels, needsKey};
    try {
      localStorage.setItem(modelKey, JSON.stringify(choice));
    } catch { notice("Model settings could not be saved in this browser."); }
    try {
      sessionStorage.removeItem(chatKey);
      if (turns.length) sessionStorage.setItem(chatKey, JSON.stringify({choice, turns}));
    } catch { notice("Chat is in memory only. Reloading will clear it."); }
  }

  function reasoning() {
    const {levels, effort} = config;
    pg("effort").replaceChildren(new Option("Default", ""), ...levels.map(level => new Option(level, level)));
    pg("effort").value = effort;
  }

  function restore() {
    let chat, choice;
    try { chat = JSON.parse(sessionStorage.getItem(chatKey)); } catch {}
    try { choice = chat?.choice || JSON.parse(localStorage.getItem(modelKey)); } catch {}
    if (!choice || choice.owner !== settings.playgroundOwner || !settings.playground.includes(choice.base)) return;
    const {base, model, label, effort, levels} = choice;
    if (typeof model !== "string" || typeof label !== "string" || !Array.isArray(levels) ||
        !levels.every(level => typeof level === "string")) return;
    config = {base, model, label, levels, effort:levels.includes(effort) ? effort : "", access:{hosts:[]}, restored:true};
    needsKey = choice.needsKey === true;
    reasoning();
    if (!Array.isArray(chat?.turns) || !chat.turns.length ||
        !chat.turns.every(t => typeof t?.prompt === "string" && typeof t.answer === "string")) return;
    turns = chat.turns.map(({prompt, answer}) => ({prompt, answer}));
    const turn = turns.at(-1);
    run = {...turn, turn, model, label, status:"Completed", calls:[], tokens:{}, rounds:[]};
    showHistory(turns.slice(0,-1));
  }

  function resetChat() {
    turns = [];
    run = challenge = null;
    selected = -1;
    try { sessionStorage.removeItem(chatKey); } catch {}
    pg("history").replaceChildren();
    pg("input").value = pg("preview").textContent = "";
    pg("review").textContent = pg("action").textContent = "";
  }

  function forgetModel() {
    try {
      if (JSON.parse(localStorage.getItem(modelKey))?.base === config.base) localStorage.removeItem(modelKey);
    } catch {}
    config = null;
    needsKey = false;
    key = "";
    resetChat();
  }

  function select(name, state) {
    pg("controls").hidden = name !== "playground";
    if (name !== "playground") return;
    const initial = !settings;
    settings = state;
    if (initial) restore();
    if (config && !state.playground.includes(config.base)) {
      stop();
      forgetModel();
    }
    summary();
    render();
    if (initial && run) scrollChat();
  }

  function summary() {
    pg("current").textContent = config?.label || "Set up model";
    pg("reasoning").hidden = !config;
    pg("effort").disabled = busy() || !config?.levels.length;
    pg("level").textContent = config?.effort || "Default";
    pg("reasoning").title = config?.levels.length ? "Reasoning · " + pg("level").textContent :
      "Reasoning · Default. This model did not advertise adjustable levels.";
    const selectedHosts = (settings?.hosts || []).filter(h => config?.access.hosts.includes(h.id));
    const names = selectedHosts.map(h => {
      const rules = config.access.rules[h.id];
      const mode = !h.online ? "Offline" : !rules ? "Defaults" :
        Object.values(rules).some(Boolean) ? "Custom" : "No resources";
      return (h.alias || h.name) + " · " + mode;
    });
    pg("access").classList.toggle("empty", !names.length);
    pg("selection").textContent = names.length ? names.join("  /  ") :
      (config?.restored ? "Test access reset · No hosts selected" : "No hosts selected");
    pg("edit-access").disabled = busy();
    pg("scope").textContent = config?.base || "No model selected";
    pg("config").disabled = busy();
  }

  function problem(message = "") {
    pg("problem").textContent = message;
    pg("problem").hidden = !message;
  }

  function hint(message = "") {
    pg("caps").textContent = message;
    pg("caps").hidden = !message;
  }

  function pending(value) {
    loading = value;
    pg("apply").textContent = value ? "Checking…" : "Apply to next run";
    pg("apply").disabled = editing || value || !saved();
    pg("list").disabled = editing || value || !base();
    pg("base").disabled = pg("saved").disabled = pg("remove").disabled = editing;
    pg("add").disabled = editing || !base();
  }

  function showAddresses() {
    const addresses = settings.playground;
    const picker = pg("saved");
    picker.hidden = !addresses.length;
    picker.replaceChildren(new Option("Saved (" + addresses.length + ")", ""), ...addresses.map(url => new Option(url, url)));
    picker.options[0].disabled = true;
    pg("remove").hidden = !saved();
    pg("add").hidden = saved();
    pg("address-info").textContent = saved() ? "Address saved. API keys are never saved." :
      base() ? "You can test before saving. Save the address to use it in a run." :
      "Use an address reachable from the MINSH server.";
    pending(loading);
  }

  function changeAddress() {
    pg("secret").value = "";
    resetModels();
    showAddresses();
  }

  async function editAddress(remove) {
    const url = base();
    if (!url || editing || remove !== saved()) return;
    if (remove && !confirm("Remove " + url + " from saved addresses? Runs using it will stop at the next check.")) return;
    editing = true;
    revision++;
    pending(loading);
    problem();
    try {
      const state = await api(remove ? "playground-remove" : "playground-save", {base:url});
      if (!settings) return;
      settings.playground = state.playground;
      if (config && !settings.playground.includes(config.base)) {
        forgetModel();
        render();
      }
      pg("base").value = remove ? "" : url;
      if (remove) changeAddress();
      else showAddresses();
    } catch (e) {
      problem(e.message);
    } finally {
      editing = false;
      revision++;
      pending(loading);
    }
  }

  function needsProperties(item) {
    if (item) return item.llama && item.levels === undefined;
    // A manually entered cache variant can be absent from the curated list.
    return !!model() && models.length > 0 && models.every(m => m.llama);
  }

  function selectionChanged() {
    lookup++;
    pg("manual").hidden = !!pg("model").value;
    pending(false);
    const item = models.find(m => m.id === model());
    hint(needsProperties(item) && !item?.loaded ? "Apply to load this model and check reasoning levels." : "");
  }

  function resetModels() {
    lookup++;
    pg("connection").hidden = true;
    models = [];
    pg("model").replaceChildren(new Option("Enter a model ID…", ""));
    pg("id").value = "";
    pg("manual").hidden = false;
    pending(false);
    hint();
    problem();
  }

  async function loadModels() {
    const preferred = model() || (config?.base === base() ? config.model : "");
    resetModels();
    const ticket = ++lookup;
    pg("id").value = preferred;
    pending(true);
    hint("Loading models…");
    try {
      const data = await api("playground-models", profile());
      if (ticket !== lookup) return;
      pg("connection").textContent = "Connected · " + data.models.length + (data.models.length === 1 ? " model" : " models");
      pg("connection").hidden = false;
      showModels(data.models, preferred);
    } catch (e) {
      if (ticket !== lookup) return;
      pending(false);
      hint();
      problem(e.message + " You can enter the model ID manually.");
    }
  }

  function showModels(items, preferred) {
    models = items;
    const options = models.map(m => new Option((m.label || m.id) + (m.loaded ? " · loaded" : ""), m.id));
    pg("model").prepend(...options);
    pg("model").value = preferred ? (models.some(m => m.id === preferred) ? preferred : "") :
      (models.find(m => m.loaded) || models[0])?.id || "";
    selectionChanged();
  }

  function access(hosts) {
    readAccess = chooseHosts(pg("hosts"), hosts, {hosts:[], ...config?.access, playground:true});
  }

  function configure(focusAccess = false) {
    const version = ++revision;
    pg("base").value = config?.base || "";
    showAddresses();
    pg("secret").value = key;
    resetModels();
    access(settings.hosts);
    pg("settings").showModal();
    const dialog = pg("settings");
    if (focusAccess && config) {
      pg("access-title").focus();
      pg("access-title").scrollIntoView({block:"start"});
    }
    api("state").then(state => {
      if (state.mode !== "admin") return location.reload();
      if (!dialog.open || version !== revision || editing) return;
      settings.playground = state.playground;
      showAddresses();
      if (!pg("hosts").contains(document.activeElement) &&
          !pg("hosts").querySelector("details[open]") && !dialog.dataset.edited) {
        settings = state;
        access(state.hosts);
      }
    }).catch(() => problem("Refresh the console to check host availability."));
    if (!config) return;
    if (needsKey && !key) {
      pg("id").value = config.model;
      pg("secret").focus();
      problem("Enter your temporary key again, then test the connection to refresh reasoning levels.");
      return;
    }
    pg("id").value = config.model;
    if (config.models) showModels(config.models, config.model);
    else loadModels();
  }

  async function apply() {
    if (loading || editing || !saved()) return;
    if (!model()) return problem("Choose a model or enter its ID.");
    const sameModel = config?.base === base() && config.model === model();
    const item = models.find(m => m.id === model());
    let levels = item?.levels ?? (!item && sameModel ? config.levels : []);
    // Only applying a selection may load a model. No chat or tool calls are needed.
    if (needsProperties(item)) {
      const ticket = ++lookup;
      pending(true);
      hint("Loading model and checking reasoning levels…");
      try {
        const info = await api("playground-props", {...profile(), model:model(), autoload:true});
        if (ticket !== lookup || !pg("settings").open) return;
        if (item) item.loaded = true;
        levels = info.levels ?? levels;
      } catch {
        if (ticket === lookup && pg("settings").open) {
          notice("Could not read model properties. Using Default reasoning. Apply the model again to retry.");
          levels = [];
        }
      } finally {
        if (ticket === lookup) pending(false);
      }
      if (ticket !== lookup || !pg("settings").open || !saved()) return;
    }
    const effort = sameModel && levels.includes(config.effort) ? config.effort : "";
    const label = item?.label || model();
    if (config && config.base !== base()) resetChat();
    config = {base:base(), model:model(), models, label, levels, effort, access:readAccess()};
    reasoning();
    key = pg("secret").value;
    needsKey = !!key;
    remember();
    pg("settings").close();
    render();
    pg("input").focus();
  }

  function tab(name) {
    view = name;
    pg("space").dataset.view = name;
    for (const b of document.querySelectorAll("[data-pg]")) b.setAttribute("aria-pressed", b.dataset.pg === name);
    if (name === "log") fold(false);
    requestAnimationFrame(wires);
  }

  function fold(closed) {
    pg("body").hidden = closed;
    pg("fold").setAttribute("aria-expanded", !closed);
  }

  function choose(i, openLog) {
    selected = i;
    if (openLog) tab("log");
    fold(false);
    pg("detail").scrollTop = 0;
    detail();
  }

  function promptHeight() {
    const handle = pg("resize"), input = pg("input"), chat = pg("chat");
    const key = "playground.promptHeight";
    let preferred = Number(ownerConsole.preference(key)) || 0, drag;

    function layout(height) {
      if (!input.getClientRects().length) return;
      const min = parseFloat(getComputedStyle(input).minHeight);
      const composer = input.closest(".pg-composer");
      const extra = composer.scrollHeight - input.offsetHeight;
      const max = Math.max(min, Math.floor(chat.clientHeight * .7) - extra - 1);
      const size = Math.round(Math.max(min, Math.min(max, height ?? preferred)));
      if (height !== undefined) preferred = size;
      input.style.height = size + "px";
      handle.setAttribute("aria-valuemin", Math.round(min));
      handle.setAttribute("aria-valuemax", Math.round(max));
      handle.setAttribute("aria-valuenow", size);
      handle.setAttribute("aria-valuetext", size + " pixels");
    }

    const save = () => ownerConsole.preference(key, String(preferred));
    handle.onpointerdown = e => {
      if (e.button !== 0 || !e.isPrimary) return;
      handle.setPointerCapture(e.pointerId);
      drag = {id:e.pointerId, y:e.clientY, height:input.offsetHeight};
    };
    handle.onpointermove = e => {
      if (drag?.id === e.pointerId) layout(drag.height + drag.y - e.clientY);
    };
    handle.onlostpointercapture = e => {
      if (drag?.id !== e.pointerId) return;
      drag = null;
      save();
    };
    handle.ondblclick = () => { layout(0); save(); };
    handle.onkeydown = e => {
      if (e.key === "ArrowUp") layout(input.offsetHeight + 20);
      else if (e.key === "ArrowDown") layout(input.offsetHeight - 20);
      else if (e.key === "Home" || e.key === "Enter") layout(0);
      else if (e.key === "End") layout(chat.clientHeight);
      else return;
      e.preventDefault();
      save();
    };
    const observer = new ResizeObserver(() => layout());
    for (const node of [chat, pg("scope"), pg("usage")]) observer.observe(node);
  }

  function divider(axis, firstMin, secondMin) {
    const space = pg("space"), handle = pg(axis);
    const vertical = axis === "width";
    const key = "playground." + axis;
    const saved = Number(ownerConsole.preference(key));
    let ratio = saved > 0 && saved < 1 ? saved : .4;
    let drag, visible;

    // Clamp only the displayed size when the window shrinks. Keep the
    // preferred fraction so expanding the workspace restores it.
    function layout(change) {
      const size = space.getBoundingClientRect()[axis] - handle.getBoundingClientRect()[axis];
      if (!handle.getClientRects().length || size < firstMin + secondMin) return;
      const min = firstMin / size, max = 1 - secondMin / size;
      const clamp = value => Math.max(min, Math.min(max, value));
      if (change) ratio = clamp(change(clamp(ratio), size));
      visible = clamp(ratio);
      space.style.setProperty("--pg-" + axis, visible * size + "px");
      for (const [name,value] of [["min",min],["now",visible],["max",max]]) {
        handle.setAttribute("aria-value" + name, Math.round(value * 100));
      }
    }

    const save = () => ownerConsole.preference(key, String(ratio));
    const position = e => vertical ? e.clientX : e.clientY;
    handle.onpointerdown = e => {
      if (e.button !== 0 || !e.isPrimary) return;
      handle.setPointerCapture(e.pointerId);
      layout();
      drag = {id:e.pointerId, start:position(e), visible};
    };
    handle.onpointermove = e => {
      if (drag?.id !== e.pointerId) return;
      layout((_, size) => drag.visible + (position(e) - drag.start) / size);
    };
    handle.onlostpointercapture = e => {
      if (drag?.id !== e.pointerId) return;
      drag = null;
      save();
    };
    handle.ondblclick = () => { ratio = .4; layout(); save(); };
    handle.onkeydown = e => {
      const keys = vertical ? ["ArrowLeft","ArrowRight"] : ["ArrowUp","ArrowDown"];
      const step = e.shiftKey ? .1 : .02;
      if (keys.includes(e.key)) layout(r => r + (e.key === keys[0] ? -step : step));
      else if (e.key === "Home") layout(() => 0);
      else if (e.key === "End") layout(() => 1);
      else if (e.key === "Enter") { ratio = .4; layout(); }
      else return;
      e.preventDefault();
      save();
    };
    const observer = new ResizeObserver(() => layout());
    observer.observe(space);
    observer.observe(handle);
  }

  function svg(tag, attributes) {
    const node = document.createElementNS("http://www.w3.org/2000/svg", tag);
    for (const [k,v] of Object.entries(attributes)) node.setAttribute(k, v);
    return node;
  }

  function wires() {
    const box = pg("graph").getBoundingClientRect();
    if (!box.width) return;
    const canvas = pg("wires");
    canvas.replaceChildren();
    function draw(from, to, on, blocked = false, failed = false) {
      const a = from.getBoundingClientRect(), b = to.getBoundingClientRect();
      const x = a.right - box.left, y = a.top + a.height/2 - box.top;
      const u = b.left - box.left, v = b.top + b.height/2 - box.top;
      const d = "M" + x + " " + y + " C" + (x+u)/2 + " " + y + " " + (x+u)/2 + " " + v + " " + (u-2) + " " + v;
      const path = svg("path", {d, class:blocked ? "pg-blocked" : on ? "pg-active" : "pg-idle"});
      if (failed) path.classList.add("pg-failed");
      canvas.append(path);
      if (blocked) {
        const mid = path.getPointAtLength(path.getTotalLength()/2);
        canvas.append(svg("path", {d:"M"+mid.x+" "+mid.y+"m-4 -4 8 8m-8 0 8-8",class:"pg-stop"}));
      }
      if (!on) return;
      canvas.append(svg("path", {d:"M"+(u-7)+" "+(v-4)+"l5 4-5 4",class:failed ? "pg-failed" : "pg-active"}));
      if (busy() && pg("trace").checked && selected === calls().length-1 &&
          !matchMedia("(prefers-reduced-motion: reduce)").matches) {
        const dot = svg("circle", {r:3.6});
        dot.append(svg("animateMotion", {path:d, dur:"0.6s", repeatCount:1,
          keyPoints:current()?.returned ? "1;0" : "0;1", keyTimes:"0;1", calcMode:"linear"}));
        canvas.append(dot);
      }
    }
    const c = current();
    draw(pg("source"), pg("server"), !!c);
    for (const node of pg("targets").querySelectorAll("[data-host]")) {
      const active = node.dataset.host === c?.host;
      draw(pg("server"), node, active && c.sent, active && !c.sent && !!c.outcome, active && c.returned && c.outcome !== "success");
    }
  }

  function targets() {
    const area = pg("targets");
    area.replaceChildren();
    const hosts = run?.hosts ?? hostNames();
    // A route is an attempted destination, not evidence of access or delivery.
    const destinations = new Map(hosts.map(name => [name, -1]));
    calls().forEach((call, index) => {
      if (call.host && call.host !== "/") destinations.set(call.host, index);
    });
    if (!destinations.size) area.append(make("small", "No hosts selected"));
    for (const [name, index] of destinations) {
      const node = make("button", "", "pg-node");
      node.dataset.host = name;
      node.append(icon("hosts"), make("strong", name));
      if (!hosts.includes(name)) {
        node.classList.add("pg-unselected");
        node.append(make("small", "Not selected"));
        node.title = "Requested address outside this run’s Test access. No connection was made.";
      }
      node.disabled = index < 0;
      node.onclick = () => choose(index, true);
      area.append(node);
    }
  }

  function duration(c) {
    return c.duration == null ? "…" : Math.round(c.duration) + " ms";
  }

  function phase(c) {
    if (c.stage === "router" && c.outcome === "denied") return "Router denied";
    if (c.returned) {
      if (c.outcome === "denied") return "Client denied";
      return c.outcome === "success" ? "Client replied" : "Client error";
    }
    if (c.sent) return c.outcome ? "No reply" : "Sent to client";
    if (c.host === "/") return "Local";
    if (c.stage === "validation") return "Invalid command";
    if (c.outcome === "offline") return "Host offline";
    if (c.outcome === "denied") return "Router denied";
    return c.outcome ? "Not sent" : "Routing";
  }

  function detail() {
    const c = current();
    for (const node of pg("targets").querySelectorAll("[data-host]")) {
      const active = node.dataset.host === c?.host;
      node.setAttribute("aria-pressed", active);
      node.classList.toggle("pg-blocked", active && !c.sent && !!c.outcome);
      node.classList.toggle("pg-failed", active && c.returned && c.outcome !== "success");
      node.querySelector(".pg-delivery")?.remove();
      if (active && c.sent) node.append(make("small", phase(c), "pg-delivery"));
      if (active) {
        const canvas = pg("graph").parentElement;
        const top = node.getBoundingClientRect().top - canvas.getBoundingClientRect().top;
        if (top < 0 || top + node.offsetHeight > canvas.clientHeight) {
          canvas.scrollTop += top + (node.offsetHeight - canvas.clientHeight)/2;
        }
      }
    }
    for (const button of document.querySelectorAll("#playground [data-call]")) {
      button.setAttribute("aria-pressed", Number(button.dataset.call) === selected);
    }
    pg("position").textContent = c ? "Call " + (selected+1) + " of " + calls().length + " · " + c.time : "";
    pg("detail").hidden = !c;
    pg("via").textContent = challenge ? "Ask" : !c || (c.sent && c.stage !== "router") ? "Router" : phase(c);
    pg("phase").textContent = !c ? "" : phase(c) + (c.outcome && !c.sent && c.host !== "/" ? " · Not sent" : "");
    pg("request").textContent = c?.command || "";
    pg("response").textContent = c?.response ?? (c?.outcome ? "No response" : "Waiting…");
    pg("outcome").textContent = [c?.approval, c?.outcome].filter(Boolean).join(" · ");
    pg("outcome").className = c?.outcome && c.outcome !== "success" ? "pg-error" : "";
    wires();
  }

  function showAnswer(answer, text) {
    answer.replaceChildren();
    // Keep plain text safe, even when a tool returns HTML.
    for (const part of text.split(/(`[^`\n]+`|\*\*[^*\n]+\*\*)/g)) {
      if (part.startsWith("`") && part.endsWith("`") && part.length > 2) answer.append(make("code", part.slice(1,-1)));
      else if (part.startsWith("**") && part.endsWith("**") && part.length > 4) answer.append(make("strong", part.slice(2,-2)));
      else answer.append(part);
    }
  }

  function showHistory(previous) {
    const history = pg("history");
    history.replaceChildren();
    for (const turn of previous) {
      const author = make("strong", "Playground agent", "pg-agent");
      author.prepend(icon("agent"));
      const reply = make("div", "", "pg-reply");
      showAnswer(reply, turn.answer);
      history.append(make("div", turn.prompt, "pg-question"), author, reply);
    }
  }

  function scrollChat() {
    const chat = document.querySelector(".pg-messages");
    chat.scrollTop = chat.scrollHeight;
  }

  function render() {
    pg("new").disabled = busy();
    pg("map-run").hidden = busy() || !run?.id;
    pg("status").textContent = run ? (run.id ? "#" + run.id.slice(0,6) + " · " : "") + run.status : "Ready";
    pg("status").title = run ? [run.id,run.model,run.effort].filter(Boolean).join(" · ") : "";
    pg("replay").replaceChildren(...(busy() ? ["Stop"] : [icon("replay"), "Replay"]));
    pg("replay").title = busy() ? "Stop the current run" : "Run this prompt again with the current settings. This can execute tools again.";
    pg("replay").disabled = !run;
    pg("export").disabled = busy() || !run?.id;
    pg("input").disabled = busy();
    const send = pg("send");
    send.classList.toggle("is-running", busy());
    send.title = busy() ? "Stop" : "Run prompt";
    send.setAttribute("aria-label", send.title);
    pg("question").hidden = !run;
    pg("question").textContent = run?.prompt || "";
    pg("answer").classList.toggle("pg-error", run?.status === "Error");
    if (run?.answer) showAnswer(pg("answer"), run.answer);
    else if (run) pg("answer").textContent = run.error || (busy() ? "Waiting for " + run.label + "…" : run.status);
    else pg("answer").textContent = config ? "Ready. Send a message to start a chat." :
      "Choose a model and set test access before sending a prompt.";
    pg("ask").hidden = !challenge;
    if (challenge) pg("answer").textContent = "";
    if (!busy() && run && calls().length && !calls().at(-1).outcome) {
      const last = calls().at(-1);
      last.outcome = "interrupted";
      last.reason = "Run interrupted";
      last.stage = last.sent ? "transport" : "unknown";
    }
    pg("count").textContent = calls().length;
    const usage = [];
    if (run?.tokens.prompt_tokens != null) usage.push(run.tokens.prompt_tokens.toLocaleString() + " in");
    if (run?.tokens.completion_tokens != null) usage.push(run.tokens.completion_tokens.toLocaleString() + " out");
    if (!usage.length && run?.tokens.total_tokens != null) usage.push(run.tokens.total_tokens.toLocaleString() + " total");
    pg("usage").textContent = [usage.length ? "Tokens · " + usage.join(" / ") : "", run?.seconds != null ? run.seconds+" s" : ""].filter(Boolean).join(" · ");
    pg("steps").replaceChildren();
    pg("rows").replaceChildren();
    if (!calls().length) pg("rows").append(make("small", "Tool calls will appear here."));
    calls().forEach((c,i) => {
      const step = make("button", "", "pg-step"), row = make("button", "", "pg-row");
      const ok = c.outcome === "success", badge = ok ? "✓" : c.outcome ? "!" : "…";
      const title = c.tool || c.action || "minsh";
      const host = c.host === "/" ? "MINSH" : c.host || "—";
      for (const b of [step,row]) {
        b.dataset.call = i;
        b.title = c.command;
        b.onclick = () => choose(i,b === step);
        const mark = make("span", badge, ok ? "pg-ok" : c.outcome ? "pg-error" : "");
        mark.setAttribute("aria-label", c.outcome || "Pending");
        if (b === step) b.append(mark);
        else b.append(make("time", c.time));
        const destination = make("span", host);
        if (b === row) destination.append(make("span", phase(c), "pg-route" +
          (c.outcome && !ok ? " pg-error" : "")));
        b.append(make("code", title), destination);
        if (b === row) b.append(make("span", duration(c)), mark);
      }
      pg("steps").append(step);
      pg("rows").append(row);
    });
    targets();
    detail();
    summary();
    if (busy() && (challenge || pg("trace").checked)) {
      pg("rows").scrollTop = pg("rows").scrollHeight;
      scrollChat();
    }
  }

  function event(data) {
    const {type, ...info} = data;
    const last = calls().at(-1);
    switch (type) {
      case "start": run.id = data.run; run.hosts = data.hosts; run.access = data.access; break;
      case "usage":
        run.rounds.push(data.tokens);
        for (const [name,n] of Object.entries(data.tokens)) run.tokens[name] = (run.tokens[name] || 0) + n;
        return;
      case "call":
        calls().push({command:data.command, timestamp:data.timestamp, time:new Date(data.timestamp).toLocaleTimeString("en-GB")});
        if (pg("trace").checked || selected === -1) selected = calls().length-1;
        break;
      case "route": Object.assign(last, info); break;
      case "sent": last.sent = true; break;
      case "ask":
        challenge = data.challenge;
        run.status = "Approval needed";
        pg("review").textContent = last.command;
        pg("action").textContent = data.message;
        pg("allow").disabled = pg("decline").disabled = false;
        selected = calls().length-1;
        tab("chat");
        if (section !== "playground") notice("Playground needs your approval. Open Playground to review.");
        break;
      case "reply":
        challenge = null;
        Object.assign(last, info);
        run.status = "Running";
        break;
      case "answer": run.answer = data.text; run.seconds = data.seconds; run.status = "Completed"; break;
      case "error": run.error = data.message; run.status = "Error"; break;
    }
    render();
  }

  async function start(prompt, replay = false, confirmed = false) {
    if (busy()) return;
    if (!config || (needsKey && !key)) return configure();
    if (!prompt.trim()) { pg("input").focus(); return; }
    if (!hostNames().length && !confirmed) {
      const dialog = pg("warning");
      pg("continue").onclick = () => { dialog.close(); start(prompt, replay, true); };
      dialog.showModal();
      return;
    }
    const history = replay && run?.turn ? turns.slice(0,-1) : turns;
    showHistory(history);
    const job = controller = new AbortController();
    run = {prompt, model:config.model, label:config.label, effort:config.effort, status:"Running", calls:[], tokens:{}, rounds:[]};
    selected = -1;
    challenge = null;
    pg("input").value = "";
    fold(false);
    render();
    scrollChat();
    try {
      const {base, model, effort} = config;
      const access = confirmed ? {hosts:[]} : config.access;
      const body = JSON.stringify({base, model, effort, access, history, prompt, apiKey:key});
      const temporary = key;
      run.exportPrompt = temporary ? prompt.replaceAll(temporary, "[redacted]") : prompt;
      key = "";
      const response = await fetch("/admin/playground-run", {
        method:"POST", headers:{"Content-Type":"application/json","X-Minsh":"1"}, body, signal:job.signal
      });
      if (response.status === 401) return location.reload();
      if (response.status === 413) throw new Error("Chat too large. Start a new chat or shorten the prompt.");
      if (!response.ok) throw new Error((await response.json()).detail || "Run failed.");
      const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
      let buffer = "";
      while (true) {
        const {done, value} = await reader.read();
        if (job !== controller || job.signal.aborted) return;
        if (done) break;
        buffer += value;
        const lines = buffer.split("\n");
        buffer = lines.pop();
        for (const line of lines) if (line) {
          const message = JSON.parse(line);
          if (temporary) {
            for (const field of ["text","response","command","message"]) {
              if (message[field]) message[field] = message[field].replaceAll(temporary, "[redacted]");
            }
          }
          event(message);
        }
      }
      if (!run.answer && !run.error) throw new Error("Run interrupted. The last operation may have been sent.");
      if (run.status === "Completed") {
        run.turn = {prompt, answer:run.answer};
        turns = [...history, run.turn];
        remember();
      }
    } catch (e) {
      if (job === controller && !job.signal.aborted) {
        run.status = "Error";
        run.error = e instanceof SyntaxError ? "Invalid response from server." : e.message;
      }
    } finally {
      if (job === controller) {
        controller = null;
        challenge = null;
        if (replay && !run.turn) showHistory(turns);
        render();
      }
    }
  }

  function stop() {
    if (!busy()) return;
    if (run.id) api("playground-stop", {run:run.id}).catch(() => {});
    controller.abort();
    controller = null;
    challenge = null;
    run.status = "Stopped";
    run.error = "Run stopped. Already sent operations may still finish.";
    showHistory(turns);
    render();
  }

  async function answer(accepted) {
    if (!challenge) return;
    const token = challenge;
    pg("allow").disabled = pg("decline").disabled = true;
    try {
      await api("playground-confirm", {run:run.id, challenge:token, accepted});
    } catch (e) {
      if (token === challenge) {
        pg("action").textContent = e.message;
        pg("decline").disabled = false;
      }
    }
  }

  // Connection settings never enter the export. Also mask recognizable
  // credentials copied into user text or returned by a tool.
  function scrub(_, value) {
    if (typeof value !== "string") return value;
    return value
      .replace(/-----BEGIN [^\n]*PRIVATE KEY-----[\s\S]*?(?:-----END [^\n]*PRIVATE KEY-----|$)/gi, "[redacted]")
      .replace(/\b(?:minshk_|sk-|gh[pousr]_|github_pat_)[\w-]+|\beyJ[\w-]+\.[\w-]+\.[\w-]+/g, "[redacted]")
      .replace(/\b(?:Bearer|Basic)\s+[^\s"',;]+/gi, "[redacted]")
      .replace(/(https?:\/\/)[^\s/]+@/gi, "$1[redacted]@")
      .replace(/\b(?:set-cookie|cookie|authorization)\s*:[^\r\n]*/gi, "[redacted]")
      .replace(/\b(?:[\w-]*token|[\w-]*secret|pass(?:word|wd)|[\w-]*api[ _-]?key|private[_-]?key|(?:next[_-]?)?cursor|cookie|session[_-]?id|authorization)\b["']?\s*(?:[:=]|\s)\s*(?:"[^"]*"|'[^']*'|[^\s,;&}]+)/gi, "[redacted]");
  }

  function preview() {
    const full = pg("full").checked;
    pg("privacy").textContent = full ? "Includes the original Test access. Review all text for private data before sharing." :
      "Only anonymous run metadata, timing, outcomes and token counts are included.";
    const output = {run:run.id, status:run.status, tokens:run.tokens, rounds:run.rounds, seconds:run.seconds,
      calls:calls().map(c => {
        const {id,action,duration,outcome,sent,returned,approval,stage} = c;
        const entry = {id,action,duration,outcome,sent,returned,approval,stage};
        if (full) {
          const {timestamp,time,command,host,tool,reason,response} = c;
          Object.assign(entry, {timestamp,time,command,host,tool,reason,response});
        }
        return entry;
      })};
    if (full) Object.assign(output, {prompt:run.exportPrompt, model:run.model, effort:run.effort,
      access:run.access, answer:run.answer, error:run.error});
    pg("preview").textContent = JSON.stringify(output, full ? scrub : null, 2);
  }

  function clear() {
    stop();
    for (const dialog of document.querySelectorAll("#playground dialog")) dialog.close();
    config = settings = readAccess = null;
    needsKey = false;
    resetChat();
    key = "";
    resetModels();
    pg("hosts").replaceChildren();
    pg("base").value = "";
    pg("saved").replaceChildren();
    pg("secret").value = "";
    render();
  }

  function init() {
    for (const [name, glyph] of [["source","agent"],["server","tool"],["send","send"],["agent","agent"],["export","download"],["fold","tool"]]) {
      pg(name).prepend(icon(glyph));
    }
    pg("config").append(icon("sliders"));
    pg("new").prepend(icon("newChat"));
    pg("new").onclick = () => {
      if (busy()) return;
      resetChat();
      render();
      pg("input").focus();
    };
    pg("reasoning").prepend(icon("reasoning"));
    pg("effort").onchange = () => {
      if (!config || busy()) return;
      config.effort = pg("effort").value;
      remember();
      summary();
    };
    document.querySelector(".pg-chat h2").prepend(icon("chat"));
    document.querySelector(".pg-map h2").prepend(icon("map"));
    for (const button of document.querySelectorAll("[data-pg]")) button.onclick = () => tab(button.dataset.pg);
    for (const button of document.querySelectorAll("#playground [data-close]")) button.onclick = () => button.closest("dialog").close();
    pg("settings").onclose = () => { lookup++; pg("secret").value = ""; delete pg("settings").dataset.edited; };
    pg("config").onclick = () => configure();
    pg("edit-access").onclick = () => configure(true);
    pg("configure-access").onclick = () => { pg("warning").close(); configure(true); };
    pg("warning").onclose = () => { pg("continue").onclick = null; };
    pg("base").oninput = changeAddress;
    pg("saved").onchange = () => {
      pg("base").value = pg("saved").value;
      changeAddress();
      if (!base()) pg("base").focus();
    };
    pg("add").onclick = () => editAddress(false);
    pg("remove").onclick = () => editAddress(true);
    pg("secret").oninput = () => {
      const typed = model();
      resetModels();
      pg("id").value = typed;
    };
    pg("model").onchange = pg("id").oninput = selectionChanged;
    pg("list").onclick = loadModels;
    pg("hosts").onchange = () => { pg("settings").dataset.edited = "yes"; };
    pg("apply").onclick = apply;
    promptHeight();
    pg("send").onclick = () => busy() ? stop() : start(pg("input").value);
    pg("input").onkeydown = e => {
      if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); pg("send").click(); }
    };
    pg("allow").onclick = () => answer(true);
    pg("decline").onclick = () => answer(false);
    pg("replay").onclick = () => busy() ? stop() : start(run.prompt, true);
    pg("trace").onchange = () => { if (pg("trace").checked && calls().length) choose(calls().length-1); };
    pg("fold").onclick = () => fold(!pg("body").hidden);
    pg("export").onclick = () => { pg("full").checked = false; preview(); pg("download").showModal(); };
    pg("full").onchange = preview;
    pg("download").onclose = () => { pg("preview").textContent = ""; };
    pg("save").onclick = () => {
      const url = URL.createObjectURL(new Blob([pg("preview").textContent], {type:"application/json"}));
      const link = document.createElement("a");
      link.href = url;
      link.download = "minsh-playground-" + run.id + ".json";
      link.click();
      setTimeout(() => URL.revokeObjectURL(url), 2000);
      pg("download").close();
    };
    new ResizeObserver(wires).observe(pg("graph"));
    divider("width", 300, 360);
    divider("height", 180, 220);
    tab(view);
  }
  return {init, select, clear};
})();
