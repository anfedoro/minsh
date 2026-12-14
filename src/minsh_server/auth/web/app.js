"use strict";

const $ = id => document.getElementById(id);
let link = location.hash.slice(1);
if (link) history.replaceState(null, "", location.pathname + location.search);
let review;
let backup;
let section = new URLSearchParams(location.search).get("section") || "hosts";

function notice(message = "", error = false) {
  $("notice").textContent = message;
  $("notice").hidden = !message;
  $("notice").classList.toggle("error", error);
}

function bind(element, handler) {
  const form = element instanceof HTMLFormElement;
  element.addEventListener(form ? "submit" : "click", async event => {
    event.preventDefault();
    const button = form ? element.querySelector("button:not([type=button])") : element;
    button.disabled = true;
    notice();
    try {
      await handler(element);
    } catch (error) {
      notice(error.name === "NotAllowedError" ? "Passkey request cancelled or timed out." : error.message, true);
    } finally {
      button.disabled = false;
    }
  });
}

async function api(action, data) {
  const response = await fetch("/admin/" + action, data === undefined ? {} : {
    method: "POST", headers: {"Content-Type": "application/json", "X-Minsh": "1"},
    body: JSON.stringify(data)
  });
  const result = await response.json();
  if (response.status === 401) location.reload();
  if (!response.ok) throw new Error(result.detail || "Request failed.");
  return result;
}

async function beginPasskey(purpose, data = {}) {
  if (!window.PublicKeyCredential?.parseCreationOptionsFromJSON) {
    throw new Error("Open this page in a current passkey-capable browser over HTTPS or localhost.");
  }
  return api("begin", {purpose, link, ...data});
}

async function finishPasskey(step) {
  const credential = step.kind === "create"
      ? await navigator.credentials.create({publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(step.options)})
      : await navigator.credentials.get({publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(step.options)});
  return api("finish", {flow: step.flow, link, credential: credential.toJSON()});
}

async function passkey(purpose, data = {}) {
  await finishPasskey(await beginPasskey(purpose, data));
  link = "";
  await load();
}

function clearKey() {
  $("secret").textContent = "";
  $("issued-access").textContent = "";
  $("issued").hidden = true;
  $("create").hidden = false;
}

function clearReview() {
  review = null;
  $("review").hidden = true;
  $("pair").hidden = false;
  $("pair").reset();
}

function clearBackup() {
  backup = null;
  $("backup-name").textContent = "";
  $("confirm-backup").hidden = false;
  $("register-backup").hidden = true;
}

function select(name) {
  section = ["hosts", "keys", "security"].includes(name) ? name : "hosts";
  clearKey();
  clearReview();
  clearBackup();
  for (const tab of document.querySelectorAll("nav button")) {
    const active = tab.dataset.section === section;
    $(tab.dataset.section).hidden = !active;
    if (active) tab.setAttribute("aria-current", "page");
    else tab.removeAttribute("aria-current");
  }
}

function element(tag, text, className) {
  const node = document.createElement(tag);
  node.textContent = text;
  if (className) node.className = className;
  return node;
}

function check(parent, title, checked) {
  const label = element("label", "");
  const input = document.createElement("input");
  input.type = "checkbox";
  input.checked = checked;
  label.append(input, title);
  parent.append(label);
  return input;
}

function inventoryPanel(host) {
  const panel = element("details", "", "inventory");
  const inventory = host.inventory;
  panel.append(element("summary", inventory ? "Resources · " + inventory.os + "/" + inventory.arch : "Resources"));
  if (!inventory || inventory.truncated) {
    panel.append(element("small", inventory ? "Inventory exceeds the display limit." : "No live inventory. Connect a current client and refresh."));
  } else {
    if (!inventory.resources.length) panel.append(element("small", "No resources shared."));
    for (const item of inventory.resources) {
      const row = element("div", "", item.kind);
      const name = item.path.split("/").slice(1).join("/") || item.path;
      row.append(element("code", name + (["filesystem", "mcp"].includes(item.kind) ? "/" : "")));
      let detail = item.description || "";
      if (item.kind === "tool") {
        detail = item.available === undefined ? "Allowed · not checked" : item.available ? "Last seen" : "Missing from last listing";
      } else if (item.kind !== "mcp") {
        detail = [item.mode || "No permissions", detail].filter(Boolean).join(" · ");
      }
      if (detail) row.append(element("small", detail));
      panel.append(row);
    }
    panel.append(element("small", "Local limits apply. Create, write and delete are inactive. Tool status updates after discovery."));
  }
  for (const count of host.services || []) {
    panel.append(element("small", count.service + " · " + count.outcome + " · " + count.calls + " requests in 7 days"));
  }
  return panel;
}

const fileActions = {l: "List", r: "Read", s: "Search", i: "Images", p: "PDF"};

function resourceEditor(parent, host, saved) {
  const grid = element("div", "", "resources");
  const items = host.inventory?.resources || [];
  const paths = new Map();
  function add(path, mode, tool) {
    if (paths.has(path)) return;
    const row = element("div", "", "rule");
    row.append(element("code", path));
    const bits = [];
    const current = saved[path] || "";
    for (const [bit, title] of Object.entries(tool ? {x: "Execute"} : fileActions)) {
      if (!mode.includes(bit) && !current.includes(bit)) continue;
      const input = check(row, title, current.includes(bit));
      bits.push([input, bit]);
    }
    if (!bits.length) row.append(element("small", "No active permissions"));
    if (!tool && path.includes("/")) {
      const inherit = element("button", "Inherit parent", "quiet");
      inherit.type = "button";
      bind(inherit, () => {
        paths.delete(path);
        row.remove();
      });
      row.append(inherit);
    }
    paths.set(path, bits);
    grid.append(row);
  }
  for (const item of items) {
    if (item.kind === "filesystem" || item.kind === "tool") add(item.path, item.mode, item.kind === "tool");
  }
  for (const [path, mode] of Object.entries(saved)) {
    if (!paths.has(path)) add(path, mode, mode === "x");
  }
  if (!host.scoped) grid.append(element("small", "Restricted access requires a connected, compatible client."));
  const mounts = items.filter(item => item.kind === "filesystem");
  if (mounts.length) {
    const field = element("input", "");
    field.placeholder = mounts[0].path + "/subfolder";
    field.setAttribute("aria-label", "Virtual subfolder path");
    const button = element("button", "Add path", "quiet");
    button.type = "button";
    bind(button, () => {
      const path = field.value;
      const mount = mounts.find(m => path.startsWith(m.path + "/"));
      if (!mount || path.split("/").some(part => ["", ".", ".."].includes(part)) || paths.has(path)) {
        throw new Error("Enter a new relative path under a shared folder.");
      }
      add(path, mount.mode, false);
      field.value = "";
    });
    const extra = element("div", "", "extra");
    extra.append(field, button);
    parent.append(extra);
  }
  parent.append(grid);
  return () => {
    const rules = Object.create(null);
    for (const [path, bits] of paths) {
      const mode = bits.filter(([box]) => box.checked).map(([, bit]) => bit).join("");
      if (mode || path.includes("/") && !bits.some(([, bit]) => bit === "x")) rules[path] = mode;
    }
    return rules;
  };
}

function chooseHosts(panel, hosts, key = {hosts: []}) {
  panel.replaceChildren(element("legend", "Host access"));
  const editors = [];
  for (const host of hosts.filter(h => h.status === "ACTIVE")) {
    const granted = key.hosts.includes(host.id);
    const legacy = granted && !Object.hasOwn(key.rules || {}, host.id);
    const group = element("div", "", "grant-host");
    const box = check(group, (host.alias || host.name) + " · " + host.id, granted);
    box.name = "hosts";
    box.value = host.id;
    const body = element("div", "");
    const keep = legacy && check(body, "Keep existing access to all locally permitted resources", true);
    const editor = element("div", "");
    editor.append(element("small", "A more specific path replaces its parent rule. No boxes on a subpath denies it. The client always enforces local restrictions."));
    let read;
    const sync = () => {
      body.hidden = !box.checked;
      editor.hidden = Boolean(keep && keep.checked);
      if (box.checked && !editor.hidden && !read) {
        read = resourceEditor(editor, host, key.rules?.[host.id] || {});
      }
    };
    box.addEventListener("change", sync);
    if (keep) keep.addEventListener("change", sync);
    sync();
    body.append(editor);
    group.append(body);
    panel.append(group);
    editors.push(() => {
      if (!box.checked || keep && keep.checked) return null;
      const rules = read();
      if (!Object.values(rules).some(Boolean)) throw new Error("Choose permissions or uncheck the host.");
      return [host.id, rules];
    });
  }
  if (!editors.length) panel.append("Authorize a host to grant access.");
  return () => Object.fromEntries(editors.map(read => read()).filter(Boolean));
}

let newRules;

function updateCreateLabel() {
  const selected = $("new-grants").querySelectorAll("input[name=hosts]:checked").length;
  $("create-key").textContent = selected ? "Create key" : "Create key without host access";
}

$("new-grants").addEventListener("change", updateCreateLabel);

function grantForm(hosts, key) {
  const form = document.createElement("form");
  const fieldset = document.createElement("fieldset");
  fieldset.className = "grants";
  const readRules = chooseHosts(fieldset, hosts, key);
  if (!fieldset.querySelector("input:checked")) {
    fieldset.querySelector("legend").textContent = "No host access";
    fieldset.classList.add("unassigned");
  }
  const save = document.createElement("button");
  save.textContent = "Save access";
  form.append(fieldset, save);
  bind(form, async () => {
    await api("grant-hosts", {id: key.id, hosts: new FormData(form).getAll("hosts"), rules: readRules()});
    await load();
    notice("Host access updated.");
  });
  return form;
}

function list(id, items, empty, render) {
  const container = $(id);
  container.replaceChildren();
  if (!items.length) {
    const li = document.createElement("li");
    li.textContent = empty;
    container.append(li);
  }
  for (const item of items) {
    const [name, description, action, callback, controls] = render(item);
    const li = document.createElement("li");
    const title = document.createElement("div");
    const info = document.createElement("small");
    title.textContent = name;
    info.textContent = description;
    title.append(info);
    if (controls) title.append(controls);
    li.append(title);
    if (action) {
      const button = document.createElement("button");
      button.className = "danger";
      button.textContent = action;
      bind(button, async () => {
        let detail = "";
        if (id === "host-list") {
          detail = action === "Delete"
            ? " This removes the registration and usage history for " + item.id + ". To reconnect, run minsh login --new-device and approve a new code."
            : " All API keys will lose access to this host. After re-enrollment, assign it to each key again.";
        }
        if (confirm(action + " “" + name + "”?" + detail)) await callback();
      });
      li.append(button);
    }
    container.append(li);
  }
}

async function changeAccess(action, id) {
  await api(action, {id});
  await load();
  notice(action === "delete-host" ? "Host deleted." : "Access revoked.");
}

async function load() {
  const state = await api("state");
  const ready = state.mode === "admin" && !link;
  $("logout").hidden = $("dashboard").hidden = !ready;
  $("gate").hidden = ready;
  if (!ready) {
    const locked = !link && state.mode === "locked";
    $("title").textContent = link ? "Set up owner access" : locked ? "Console locked" : "Welcome back";
    $("description").textContent = link ? "Register a passkey for this MINSH server."
      : locked ? "Use the one-time link from the server console to set up or recover access."
      : "Sign in to manage your hosts and API keys.";
    $("login").hidden = locked;
    $("name").hidden = !link;
    $("signin").textContent = link ? "Create passkey" : "Sign in with passkey";
    return;
  }
  $("endpoint").textContent = state.endpoint;
  list("host-list", state.hosts, "No hosts connected yet.", host => [
    host.alias || host.name, (host.status !== "ACTIVE" ? "Revoked" : host.runtime === "ACTIVE" ? "Online" : "Offline") + " · " + host.id +
      " · Last 7 days: " + (host.usage.success || 0) + " succeeded, " + (host.usage.denied || 0) +
      " denied, " + (host.usage.error || 0) + " failed",
    host.status === "REVOKED" ? "Delete" : host.status === "ACTIVE" && "Revoke",
    () => changeAccess(host.status === "REVOKED" ? "delete-host" : "revoke-host", host.id),
    host.status === "ACTIVE" && inventoryPanel(host)
  ]);
  list("history", state.history || [], "No changes yet.", item => [
    item.action.replaceAll("-", " "), [new Date(item.created).toLocaleString(), item.target, item.host].filter(Boolean).join(" · ")
  ]);
  newRules = chooseHosts($("new-grants"), state.hosts);
  updateCreateLabel();
  list("key-list", state.keys, "No active keys.", key => [
    key.label, "Key ID " + key.id + " · " + (key.used ? "Last used " + new Date(key.used).toLocaleString() : "Never used"),
    "Revoke", () => changeAccess("revoke-key", key.id), grantForm(state.hosts, key)
  ]);
  list("passkey-list", state.passkeys, "", key => [
    key.label, "Added " + new Date(key.created).toLocaleString(),
    state.passkeys.length > 1 && "Remove", () => passkey("remove", {id: key.id})
  ]);
  select(section);
}

bind($("login"), form => passkey(link ? "setup" : "login", {label: form.elements.label.value}));
bind($("logout"), async () => {
  await api("logout", {});
  location.replace("/admin");
});
bind($("backup"), async form => {
  const label = form.elements.label.value;
  form.elements.label.readOnly = true;
  try {
    const step = await finishPasskey(await beginPasskey("add", {label}));
    if (section !== "security") return;
    if (step.kind !== "create" || !step.flow) throw new Error("Please confirm your current passkey again.");
    backup = step;
    $("backup-name").textContent = label;
    $("confirm-backup").hidden = true;
    $("register-backup").hidden = false;
    $("save-backup").focus();
  } catch (error) {
    if (error.name !== "NotAllowedError") throw error;
    notice("Step 1 failed. Verify with a passkey already registered for MINSH.", true);
  } finally {
    form.elements.label.readOnly = false;
  }
});
bind($("cancel-backup"), clearBackup);
bind($("save-backup"), async () => {
  if (!backup) return;
  $("cancel-backup").disabled = true;
  try {
    // Start WebAuthn directly from this click, without another network round trip.
    await finishPasskey(backup);
    $("backup").reset();
    await load();
    notice("Passkey added.");
  } catch (error) {
    if (error.name !== "NotAllowedError") throw error;
    notice("Step 2 failed. Owner verified, but the browser did not create the new passkey. Start again.", true);
  } finally {
    clearBackup();
    $("cancel-backup").disabled = false;
  }
});
for (const tab of document.querySelectorAll("nav button")) {
  bind(tab, () => {
    history.replaceState(null, "", "?section=" + tab.dataset.section);
    select(tab.dataset.section);
  });
}
bind($("refresh"), load);
bind($("pair"), async form => {
  const code = form.elements.code.value;
  review = {...await api("preview", {code}), code};
  $("host-name").textContent = review.name + " · " + code;
  $("host-info").textContent = review.description;
  $("pair").hidden = true;
  $("review").hidden = false;
});
bind($("cancel"), clearReview);
bind($("approve"), async () => {
  await api("approve", {code: review.code, id: review.id});
  clearReview();
  await load();
  notice("Host authorized. Refresh once the client connects.");
});
bind($("create"), async form => {
  const hosts = new FormData(form).getAll("hosts");
  const result = await api("create-key", {label: form.elements.label.value, hosts, rules: newRules()});
  form.reset();
  updateCreateLabel();
  $("issued-access").classList.toggle("unassigned", !hosts.length);
  $("issued-access").textContent = hosts.length
    ? "Access granted to " + hosts.length + (hosts.length === 1 ? " host." : " hosts.")
    : "No host access. After copying the key, choose Done, select a host under Active keys and choose Save access.";
  $("secret").textContent = result.key;
  $("issued").hidden = false;
  form.hidden = true;
});
bind($("done"), async () => {
  clearKey();
  await load();
});
for (const [button, source] of [["copy", "endpoint"], ["copy-key", "secret"]]) {
  bind($(button), async () => {
    await navigator.clipboard.writeText($(source).textContent);
    notice("Copied to clipboard.");
  });
}
window.addEventListener("pagehide", clearKey);
window.addEventListener("pagehide", clearBackup);
window.addEventListener("pageshow", event => { if (event.persisted) location.reload(); });
load().catch(error => notice(error.message, true));
