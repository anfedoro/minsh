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
    const button = form ? element.querySelector("button") : element;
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

function chooseHosts(panel, hosts, granted = []) {
  const title = document.createElement("legend");
  title.textContent = "Host access";
  panel.replaceChildren(title);
  for (const host of hosts.filter(h => h.status === "ACTIVE")) {
    const row = document.createElement("label");
    const box = document.createElement("input");
    box.type = "checkbox";
    box.name = "hosts";
    box.value = host.id;
    box.checked = granted.includes(host.id);
    row.append(box, (host.alias || host.name) + " · " + host.id);
    panel.append(row);
  }
  if (!panel.querySelector("input")) panel.append("Authorize a host to grant access.");
}

function updateCreateLabel() {
  const selected = $("new-grants").querySelectorAll("input:checked").length;
  $("create-key").textContent = selected ? "Create key" : "Create key without host access";
}

$("new-grants").addEventListener("change", updateCreateLabel);

function grantForm(hosts, key) {
  const form = document.createElement("form");
  const fieldset = document.createElement("fieldset");
  fieldset.className = "grants";
  chooseHosts(fieldset, hosts, key.hosts);
  if (!fieldset.querySelector("input:checked")) {
    fieldset.querySelector("legend").textContent = "No host access";
    fieldset.classList.add("unassigned");
  }
  const save = document.createElement("button");
  save.textContent = "Save access";
  form.append(fieldset, save);
  bind(form, async () => {
    await api("grant-hosts", {id: key.id, hosts: new FormData(form).getAll("hosts")});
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
    () => changeAccess(host.status === "REVOKED" ? "delete-host" : "revoke-host", host.id)
  ]);
  chooseHosts($("new-grants"), state.hosts);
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
  const result = await api("create-key", {label: form.elements.label.value, hosts});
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
