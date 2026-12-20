"use strict";

const $ = id => document.getElementById(id);
let link = location.hash.slice(1);
if (link) history.replaceState(null, "", location.pathname + location.search);
let review;
let backup;
let section = new URLSearchParams(location.search).get("section") || "overview";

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
  section = ["overview", "map", "events", "hosts", "keys", "security", "guide"].includes(name) ? name : "overview";
  closeTip();
  clearKey();
  clearReview();
  clearBackup();
  for (const tab of document.querySelectorAll("nav button")) {
    const active = tab.dataset.section === section;
    $(tab.dataset.section).hidden = !active;
    if (active) {
      tab.setAttribute("aria-current", "page");
      tab.closest("details").open = true;
      $("page-title").textContent = tab.textContent;
    }
    else tab.removeAttribute("aria-current");
  }
  ownerConsole.selected(section);
}

function element(tag, text, className) {
  const node = document.createElement(tag);
  node.textContent = text;
  if (className) node.className = className;
  return node;
}

let tipNumber = 0;
let activeTip;

function closeTip() {
  if (activeTip) activeTip.hidden = true;
  activeTip = null;
}

function hint(title, message) {
  const wrap = element("span", "", "hint");
  const button = element("button", "", "info");
  button.append($("info-icon").content.cloneNode(true));
  const tip = element("span", message, "tip");
  tip.hidden = true;
  tip.id = "tip-" + ++tipNumber;
  tip.setAttribute("role", "tooltip");
  button.type = "button";
  button.setAttribute("aria-label", "About " + title);
  button.setAttribute("aria-describedby", tip.id);
  wrap.append(button, tip);
  const show = () => {
    closeTip();
    activeTip = tip;
    tip.hidden = false;
    const rect = button.getBoundingClientRect();
    const left = Math.min(rect.left, innerWidth - tip.offsetWidth - 12);
    tip.style.left = Math.max(12, left) + "px";
    tip.style.top = (rect.bottom + tip.offsetHeight + 10 < innerHeight
      ? rect.bottom + 5 : Math.max(8, rect.top - tip.offsetHeight - 5)) + "px";
  };
  wrap.addEventListener("pointerenter", event => {
    if (event.pointerType === "mouse") show();
  });
  wrap.addEventListener("pointerleave", event => {
    if (event.pointerType === "mouse" && activeTip === tip) closeTip();
  });
  button.addEventListener("focus", () => {
    if (button.matches(":focus-visible")) show();
  });
  button.addEventListener("blur", () => { if (activeTip === tip) closeTip(); });
  button.addEventListener("click", event => {
    if (event.pointerType === "touch" && activeTip === tip) closeTip();
    else show();
  });
  return wrap;
}

document.addEventListener("pointerdown", event => {
  if (!event.target.closest(".hint")) closeTip();
});
document.addEventListener("keydown", event => { if (event.key === "Escape") closeTip(); });
window.addEventListener("resize", closeTip);
window.addEventListener("scroll", closeTip);

for (const [id, message] of Object.entries({
  "endpoint-label": "Paste this URL into your chat’s Streamable HTTP settings. Use a separate API key as its bearer token.",
  "pair-label": "Use the code from minsh login. Review the host name before authorizing it. Assign the new host under API & Permissions.",
  "hosts-label": "Offline hosts keep their assignments. Revoke disconnects a host and removes access for all keys. Delete removes its registration and usage history.",
  "keys-label": "Open a key to edit each host. Save access applies changes. Changing a host’s permissions starts a new job history for that key. Revoking a key disables it everywhere.",
  "backup-label": "First confirm with an existing passkey. Then register the new device or security key in the second prompt.",
  "methods-label": "Passkeys sign you into the owner console. Removing one prevents future sign-ins with it. Keep a second passkey for recovery."
})) {
  const label = $(id);
  label.append(hint(label.textContent, message));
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

function catalogLabel(resource, count) {
  if (resource.discovery !== "auto") return count;
  if (resource.catalog === "pending") return "Discovering tools… Refresh to check.";
  if (resource.catalog === "failed") return "Discovery failed · retrying automatically";
  return "Auto discovery · " + count;
}

function resourceGroup(resource, children, groupName) {
  const service = resource.kind === "mcp";
  const group = element(children.length ? "details" : "div", "", "mount");
  const heading = element(children.length ? "summary" : "div", "", "mount-heading");
  const label = element("span", "");
  label.append(element("code", resource.path + "/"));
  if (resource.description) label.append(element("small", resource.description));
  const unit = service ? "tool" : "rule";
  const count = children.length + " " + unit + (children.length === 1 ? "" : "s");
  const mode = resource.mode || "No permissions";
  heading.append(label, element("span", service ? catalogLabel(resource, count) : mode + (children.length ? " · " + count : ""), "mount-meta"));
  group.append(heading);
  if (!children.length) return group;

  group.name = groupName;
  group.addEventListener("toggle", () => {
    if (!group.open || group.querySelector(".mount-items")) return;
    const list = element("div", "", "mount-items");
    list.tabIndex = 0;
    list.setAttribute("role", "region");
    list.setAttribute("aria-label", resource.path + (service ? " tools" : " rules"));
    for (const child of children) {
      const row = element("div", "");
      let detail = child.mode || "No permissions";
      if (service) {
        const status = child.available === undefined ? "Not checked" : child.available ? "Last seen" : "Missing from last listing";
        detail = child.discovery === "auto"
          ? "Custom access required · Local limit " + modeLabel(child.local_mode)
          : "Local " + modeLabel(child.local_mode) + " · " + status;
      }
      row.append(element("code", child.path.slice(resource.path.length + 1)), element("small", detail));
      if (child.description) row.append(element("small", child.description, "tool-description"));
      list.append(row);
    }
    group.append(list);
  });
  return group;
}

function manualUpdate(platform) {
  const panel = element("details", "", "manual-update");
  panel.append(element("summary", "Manual update"),
    element("small", "On this host, run minsh --version first. If it already shows the expected version, restart the client and refresh Hosts."),
    element("small", "If signature or checksum verification failed, stop and verify the release independently before using the installer."),
    element("small", "For a standard installation, wait for jobs to finish, back up your profile and stop the client (minsh service stop or Ctrl+C). Use the same account and install directory."));
  const url = "https://raw.githubusercontent.com/anfedoro/minsh/main/install";
  if (platform !== "windows") {
    panel.append(element("small", "Linux / macOS"), element("code",
      'script=$(curl -fsSL ' + url + ') && sh -c "$script" install --update'));
  }
  if (!platform || platform === "windows") {
    panel.append(element("small", "Windows PowerShell"), element("code",
      "& ([scriptblock]::Create((Invoke-RestMethod " + url + "))) --update"));
  }
  panel.append(element("small", "Check minsh --version and minsh config validate. For a Linux service, repeat minsh service install. Start with minsh service start or minsh run, then refresh Hosts."));
  const guide = element("a", "Custom profiles, offline installation and rollback ↗");
  guide.href = "https://github.com/anfedoro/minsh/blob/main/docs/guide.md#update-or-remove-a-packaged-client";
  guide.target = "_blank";
  guide.rel = "noopener noreferrer";
  panel.append(guide);
  return panel;
}

const updateErrors = {
  busy: "Host busy. Wait for calls and background jobs to finish.",
  disabled: "Remote updates are disabled on this host.",
  network: "The host could not retrieve the release information from GitHub.",
  channel: "The published client version could not be read.",
  signature: "Release verification failed. Check the trusted release before proceeding.",
  changed: "The release changed. Check for updates again.",
  platform: "No compatible client was verified for this platform.",
  backup: "A backup for this version exists. Review it before retrying.",
  download: "The download failed. Check connectivity and free space on the host.",
  checksum: "The download did not match the signed checksum. Installation stopped.",
  config: "The new client could not validate the current profile.",
  install: "This installation could not be replaced. Check its location and permissions.",
  invalid: "Unexpected response from this client.",
  timeout: "The operation timed out. Refresh Hosts to verify the installed version.",
  disconnected: "Connection lost. Refresh Hosts to check the installed version."
};

function hostControls(host) {
  const group = document.createDocumentFragment();
  const bar = element("div", "", "client-update");
  const label = element("span", "");
  const check = element("button", "Check for updates", "quiet");
  const apply = element("button", "");
  const note = element("small", "");
  note.setAttribute("role", "status");
  const manual = manualUpdate(host.inventory?.os);
  bar.append(label, check, apply);
  group.append(bar, note, manual, inventoryPanel(host));
  let client = host.client || {status: host.online ? "legacy" : "offline"};
  let expected = ["installing", "restarting"].includes(client.status) ? client.target : "";
  let deadline = Date.now() + 240000;
  let reconnectUntil = 0;

  function fail(message) {
    note.textContent = message;
    note.classList.add("update-error");
    manual.open = true;
    apply.hidden = true;
    check.hidden = !host.online || client.status === "legacy";
    check.disabled = false;
  }

  function show() {
    const {status, version, target} = client;
    const pending = ["checking", "installing", "restarting"].includes(status);
    label.textContent = version ? "Client " + version : "Client version unknown";
    check.hidden = ["offline", "legacy"].includes(status);
    check.disabled = pending;
    apply.hidden = status !== "available";
    apply.textContent = "Update to " + target;
    note.classList.remove("update-error");
    if (updateErrors[status]) return fail(updateErrors[status]);
    note.textContent = ({
      offline: "Reconnect the host and refresh to check for updates.",
      legacy: "Install a client with remote update support once to enable checks here.",
      checking: "Checking the signed client release…",
      installing: "Downloading and verifying " + target + " on the host…",
      restarting: "Waiting for the host to reconnect with " + target + "…",
      current: version === target ? "Up to date." : "This client is newer than the public release (" + target + ").",
      development: "Development build. Review the public release (" + target + ") manually.",
      updated: "Updated and reconnected."
    })[status] || "";
    if (pending) setTimeout(poll, 1500);
  }

  async function poll() {
    if (!bar.isConnected) return;
    try {
      const result = await api("client-status", {id: host.id});
      if (expected && result.version === expected && result.status === "idle") {
        client = {...result, status: "updated"};
        expected = "";
      } else if (expected && ["offline", "restarting"].includes(result.status)) {
        reconnectUntil ||= Date.now() + 45000;
        if (Date.now() >= reconnectUntil) return fail("The host has not confirmed the new version. Refresh Hosts before retrying.");
        client = {...client, status: "restarting", target: expected};
      } else if (result.status === "idle" || result.status === "offline") {
        return fail(updateErrors.disconnected);
      } else {
        client = result;
      }
      if (Date.now() >= deadline && ["checking", "installing"].includes(client.status)) return fail(updateErrors.timeout);
      show();
    } catch (error) {
      fail(error.message);
    }
  }

  async function request(target) {
    expected = target;
    deadline = Date.now() + 240000;
    reconnectUntil = 0;
    manual.open = false;
    apply.hidden = true;
    check.disabled = true;
    try {
      client = await api(target ? "update-client" : "check-client", {id: host.id, version: target});
      show();
    } catch (error) {
      fail(error.message);
    }
  }
  check.onclick = () => request("");
  apply.onclick = () => {
    if (confirm("Update " + (host.alias || host.name) + " from " + client.version + " to " + client.target +
        "? The client will keep a backup and briefly disconnect. Wait for jobs to finish first.")) request(client.target);
  };
  show();
  return group;
}

function inventoryPanel(host) {
  const panel = element("details", "", "inventory");
  const inventory = host.inventory;
  panel.append(element("summary", inventory ? "Resources · " + inventory.os + "/" + inventory.arch : "Resources"));
  if (!inventory || inventory.truncated) {
    panel.append(element("small", inventory ? "Inventory exceeds the display limit." :
      host.online ? "Online, but no resource list was reported. Update the MINSH client and refresh." :
      "Connect this host and refresh to see its resources."));
  } else {
    if (!inventory.resources.length) panel.append(element("small", "No resources shared."));
    const mounts = new Map();
    for (const item of inventory.resources) {
      if (item.kind === "filesystem" || item.kind === "mcp") {
        mounts.set(item.path, {resource: item, children: []});
      } else {
        mounts.get(item.path.split("/", 1)[0]).children.push(item);
      }
    }
    for (const {resource, children} of mounts.values()) {
      panel.append(resourceGroup(resource, children, "mounts-" + host.id));
    }
    const note = element("small", "Local permissions");
    note.append(hint("local permissions", "l lists entries, r reads text, s searches, i opens images and p opens PDFs. Create (c), write (w) and delete (d) are inactive. Tool status reflects the last discovery on this host."));
    panel.append(note);
  }
  if (host.services?.length) {
    const usage = element("details", "", "service-usage");
    usage.append(element("summary", "Service activity · last 7 days"));
    for (const count of host.services) {
      usage.append(element("small", count.service + " · " + count.outcome + " · " + count.calls + " requests"));
    }
    panel.append(usage);
  }
  panel.addEventListener("toggle", () => {
    if (!panel.open) panel.querySelectorAll("details[open]").forEach(child => { child.open = false; });
  });
  return panel;
}

const fileActions = {l: "List", r: "Read", s: "Search", i: "Images", p: "PDF"};
const actionHelp = {
  l: "Show file and folder names. Listing alone does not grant access to file contents.",
  r: "Read text files. Images and PDF documents have separate permissions.",
  s: "Find text inside files. Also select Read, and select List for folder searches.",
  i: "Open supported image files, including PNG and JPEG.",
  p: "Read PDF text and metadata or render pages as images."
};

function modeLabel(mode) {
  return ({allow: "Allow", ask: "Ask", deny: "Deny"})[mode] || "Unknown";
}

function toolEditor(row, path, local, saved, auto) {
  const prefix = auto ? "auto-" : "";
  const select = element("select", "");
  select.setAttribute("aria-label", "Key permission for " + path);
  for (const mode of ["deny", "ask", "allow"]) {
    const option = element("option", modeLabel(mode));
    option.value = mode;
    select.append(option);
  }
  select.value = saved === prefix + "x" ? "allow" : saved === prefix + "ask" ? "ask" : "deny";
  const label = element("label", "Key ");
  label.append(select);
  const effective = element("small", "");
  function update() {
    const modes = [local, select.value];
    const result = !local ? null : modes.includes("deny") ? "deny" : modes.includes("ask") ? "ask" : "allow";
    effective.textContent = "Effective " + modeLabel(result);
  }
  select.addEventListener("change", update);
  update();
  row.append(element("small", (auto ? "Local limit " : "Local ") + modeLabel(local)), label, effective,
    hint("Tool permissions", "The stricter rule wins. Deny hides the tool. Ask requires confirmation for each call. Allow permits calls only if the host allows them too."));
  return () => select.value === "allow" ? prefix + "x" : select.value === "ask" ? prefix + "ask" : null;
}

// Only an existing Full grant starts from the host's current permissions.
// An empty saved Custom grant deliberately denies everything.
function customDefaults(host) {
  const rules = Object.create(null);
  for (const item of host.inventory.resources) {
    if (item.kind === "filesystem") {
      rules[item.path] = item.mode;
    } else if (item.kind === "tool" && host.tool_modes && item.discovery !== "auto") {
      if (item.local_mode === "allow") rules[item.path] = "x";
      if (item.local_mode === "ask") rules[item.path] = "ask";
    }
  }
  return rules;
}

function resourceEditor(parent, host, saved) {
  const grid = element("div", "", "resources");
  const items = host.inventory?.resources || [];
  const paths = new Map();
  function add(path, mode, tool, local, item, container = grid) {
    if (paths.has(path)) return;
    const row = element("div", "", "rule");
    row.append(element("code", path));
    const current = Object.hasOwn(saved, path) ? saved[path] : "";
    if (tool) {
      const auto = item ? item.discovery === "auto" : current.startsWith("auto-");
      if (auto && item) {
        row.firstChild.textContent = path.split("/").pop();
        row.firstChild.title = path;
      }
      if (item?.description) row.append(element("small", item.description, "tool-description"));
      if (!item) row.append(element("small", "Saved rule · tool missing from current inventory"));
      if (current && auto !== current.startsWith("auto-")) {
        row.append(element("small", "Discovery mode changed. Review access before saving."));
      }
      paths.set(path, toolEditor(row, path, host.tool_modes ? local : null, current, auto));
      container.append(row);
      return row;
    }
    const bits = [];
    for (const [bit, title] of Object.entries(fileActions)) {
      if (!mode.includes(bit) && !current.includes(bit)) continue;
      const option = element("span", "", "option");
      const input = check(option, title, current.includes(bit));
      option.append(hint(title, actionHelp[bit]));
      row.append(option);
      bits.push([input, bit]);
    }
    if (!bits.length) row.append(element("small", "No active permissions"));
    if (path.includes("/")) {
      const inherit = element("button", "Inherit parent", "quiet");
      inherit.type = "button";
      bind(inherit, () => {
        paths.delete(path);
        row.remove();
      });
      row.append(inherit, hint("Inherit parent", "Remove this path’s override. After saving, the closest parent rule applies, which may restore access."));
    }
    paths.set(path, () => {
      const value = bits.filter(([box]) => box.checked).map(([, bit]) => bit).join("");
      return value || (path.includes("/") ? "" : null);
    });
    grid.append(row);
  }
  for (const item of items) {
    if (item.kind === "filesystem") add(item.path, item.mode, false);
    if (item.kind === "tool" && item.discovery !== "auto") add(item.path, item.mode, true, item.local_mode, item);
    if (item.kind !== "mcp" || item.discovery !== "auto") continue;
    const tools = items.filter(t => t.kind === "tool" && t.path.startsWith(item.path + "/bin/"));
    const group = element("details", "", "discovered");
    const count = tools.length + (tools.length === 1 ? " tool" : " tools");
    group.append(element("summary", item.path + " · " + catalogLabel(item, count)));
    if (tools.length) {
      group.append(element("small", "New tools start at Deny. Descriptions come from the provider. Review each permission before saving."));
    }
    const list = element("div", "", "discovered-tools");
    const rows = tools.map(t => ({
      row: add(t.path, t.mode, true, t.local_mode, t, list),
      text: (t.path + " " + (t.description || "")).toLowerCase()
    }));
    if (tools.length > 6) {
      const search = element("input", "");
      search.type = "search";
      search.placeholder = "Filter tools by name or description";
      search.setAttribute("aria-label", "Filter tools in " + item.path);
      const empty = element("small", "No matching tools.");
      empty.hidden = true;
      search.addEventListener("input", () => {
        const query = search.value.trim().toLowerCase();
        for (const {row, text} of rows) row.hidden = !text.includes(query);
        empty.hidden = rows.some(({row}) => !row.hidden);
      });
      // Enter in a filter must never submit the access form.
      search.addEventListener("keydown", event => {
        if (event.key === "Enter") event.preventDefault();
      });
      group.append(search, empty);
    }
    group.append(list);
    grid.append(group);
  }
  for (const [path, mode] of Object.entries(saved)) {
    if (!paths.has(path)) add(path, mode, ["x", "ask", "auto-x", "auto-ask"].includes(mode));
  }
  if (!host.scoped) grid.append(element("small", "Restricted access requires a connected, compatible client."));
  else if (!host.tool_modes) grid.append(element("small", "Update the host client before using Ask. An Ask rule blocks this key’s entire host assignment on older clients."));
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
    extra.append(field, button, hint("Add path", "Enter a virtual path such as home/projects. The new rule replaces its parent permissions. Leave all options unchecked to block this path."));
    parent.append(extra);
  }
  parent.append(grid);
  return () => {
    const rules = Object.create(null);
    for (const [path, read] of paths) {
      const mode = read();
      if (mode !== null) rules[path] = mode;
    }
    return rules;
  };
}

function chooseHosts(panel, hosts, key = {hosts: []}) {
  const title = element("legend", "Host access");
  title.append(hint("Host access", "Select hosts this key can use. Unchecking a host removes this key’s access when you save. Other keys stay unchanged."));
  panel.replaceChildren(title);
  const editors = [];
  for (const host of hosts.filter(h => h.status === "ACTIVE")) {
    const granted = key.hosts.includes(host.id);
    const wasFull = granted && !Object.hasOwn(key.rules || {}, host.id);
    const group = element("div", "", "grant-host");
    const name = host.alias || host.name;
    const box = check(group, name, granted);
    box.name = "hosts";
    box.value = host.id;
    box.parentElement.append(element("small", host.online ? "Online" : "Offline"));
    const body = element("div", "");
    const modes = element("div", "", "modes");
    modes.setAttribute("role", "radiogroup");
    modes.setAttribute("aria-label", name + " access");
    function mode(title, checked, help) {
      const option = element("span", "", "option");
      const input = check(option, title, checked);
      input.type = "radio";
      input.defaultChecked = checked;
      input.name = "mode-" + host.id;
      option.append(hint(title, help));
      modes.append(option);
      return input;
    }
    const full = mode("Full access", wasFull, "Use locally granted resources, including future additions. Auto-discovered tools require Custom access. Saving Full access replaces custom rules.");
    const custom = mode("Custom access", !wasFull, "Choose folders, operations and tools for this key. Only selected permissions apply after you save. The host can restrict them further.");
    custom.disabled = wasFull && (!host.scoped || !host.inventory || host.inventory.truncated);
    const editor = element("div", "");
    const note = element("small", "");
    const forms = element("div", "", "form-trust");
    const warning = element("small", "");
    const trust = check(forms, "Trust this app to confirm Ask calls", key.trusted_hosts?.includes(host.id) || false);
    trust.parentElement.append(hint("Trust this app", "The app using this key must show a confirmation form to a person. An app can answer automatically. Enable only for a trusted integration, and never share its key."));
    let read;
    const sync = () => {
      body.hidden = !box.checked;
      editor.hidden = full.checked;
      if (custom.disabled) {
        note.textContent = "Custom access needs a complete resource list. Connect or update the host and refresh.";
      } else if (full.checked) {
        note.textContent = wasFull
          ? "Choose Custom access to edit permissions for this key."
          : "Saving replaces custom rules for this key. Local limits still apply to current and future resources.";
      } else {
        note.textContent = wasFull
          ? "Starting from current host permissions. Tools with unknown permissions default to Deny. Review before saving."
          : "New tools default to Deny. Changes apply when you save.";
      }
      if (host.inventory?.resources.some(item => item.discovery === "auto")) {
        note.textContent += full.checked ? " Full access excludes auto-discovered tools." : " Choose permissions under each auto-discovered service.";
      }
      warning.textContent = !trust.checked ? "Ask calls are blocked for this key on this host."
        : !host.elicitation ? "Ask requires a connected host with confirmation support."
        : "Ask requires a one-time confirmation in the chat. The app must support MCP forms.";
      if (box.checked && !editor.hidden && !read) {
        const initial = wasFull ? customDefaults(host) : key.rules?.[host.id] || {};
        read = resourceEditor(editor, host, initial);
      }
    };
    box.addEventListener("change", sync);
    trust.addEventListener("change", sync);
    modes.addEventListener("change", sync);
    sync();
    body.append(modes, note, forms, warning, editor);
    group.append(body);
    panel.append(group);
    editors.push(access => {
      if (!box.checked) return;
      access.hosts.push(host.id);
      if (trust.checked) access.trusted_hosts.push(host.id);
      if (full.checked) {
        // Preserve unchanged grants without overriding newer restrictions from another tab.
        if (!wasFull) access.full_access.push(host.id);
        return;
      }
      access.rules[host.id] = read();
    });
  }
  if (!editors.length) panel.append("Authorize a host to grant access.");
  return () => {
    const access = {hosts: [], rules: Object.create(null), full_access: [], trusted_hosts: []};
    for (const edit of editors) edit(access);
    return access;
  };
}

let newAccess;

function updateCreateLabel() {
  const selected = $("new-grants").querySelectorAll("input[name=hosts]:checked").length;
  $("create-key").textContent = selected ? "Create key" : "Create key without host access";
}

$("new-grants").addEventListener("change", updateCreateLabel);

function grantForm(hosts, key) {
  const form = document.createElement("form");
  const fieldset = document.createElement("fieldset");
  fieldset.className = "grants";
  const access = chooseHosts(fieldset, hosts, key);
  const save = document.createElement("button");
  save.textContent = "Save access";
  const revoke = element("button", "Revoke key", "danger");
  revoke.type = "button";
  bind(revoke, async () => {
    if (confirm("Revoke “" + key.label + "”? All integrations using this key will lose access.")) {
      await changeAccess("revoke-key", key.id);
    }
  });
  form.append(fieldset, save, revoke);
  bind(form, async () => {
    await api("grant-hosts", {id: key.id, ...access()});
    await load(key.id);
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

function keyList(keys, hosts, expanded) {
  const list = $("key-list");
  list.replaceChildren();
  if (!keys.length) list.append(element("li", "No active keys."));
  for (const key of keys) {
    const row = element("li", "");
    const panel = element("details", "");
    panel.name = "api-keys";
    const summary = element("summary", "");
    const count = key.hosts.length;
    summary.append(
      element("span", key.label),
      element("span", count + (count === 1 ? " host" : " hosts"), "count"),
      element("small", key.used ? "Last used " + new Date(key.used).toLocaleString() : "Never used")
    );
    panel.append(summary);
    panel.addEventListener("toggle", () => {
      if (panel.open && !panel.querySelector("form")) {
        panel.append(element("small", "Key ID " + key.id), grantForm(hosts, key));
      }
    });
    row.append(panel);
    list.append(row);
    panel.open = key.id === expanded;
  }
}

async function load(expanded) {
  const state = await api("state");
  const ready = state.mode === "admin" && !link;
  $("logout").hidden = $("dashboard").hidden = !ready;
  $("gate").hidden = ready;
  ownerConsole.update(ready ? state : null);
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
    host.alias || host.name, (host.status !== "ACTIVE" ? "Revoked" : host.online ? "Online" : "Offline") + " · " + host.id +
      " · Last 7 days: " + (host.usage.success || 0) + " succeeded, " + (host.usage.denied || 0) +
      " denied, " + (host.usage.error || 0) + " failed",
    host.status === "REVOKED" ? "Delete" : host.status === "ACTIVE" && "Revoke",
    () => changeAccess(host.status === "REVOKED" ? "delete-host" : "revoke-host", host.id),
    host.status === "ACTIVE" && hostControls(host)
  ]);
  list("history", state.history || [], "No changes yet.", item => [
    item.action.replaceAll("-", " "), [new Date(item.created).toLocaleString(), item.target, item.host].filter(Boolean).join(" · ")
  ]);
  const resetGrants = () => {
    newAccess = chooseHosts($("new-grants"), state.hosts);
  };
  $("create").onreset = resetGrants;
  resetGrants();
  updateCreateLabel();
  keyList(state.keys, state.hosts, expanded);
  list("passkey-list", state.passkeys, "", key => [
    key.label, "Added " + new Date(key.created).toLocaleString(),
    state.passkeys.length > 1 && "Remove", () => passkey("remove", {id: key.id})
  ]);
  select(section);
}

ownerConsole.init();
bind($("login"), form => passkey(link ? "setup" : "login", {label: form.elements.label.value}));
bind($("logout"), async () => {
  await api("logout", {});
  activity.clear();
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
async function navigate(name, expanded) {
  history.replaceState(null, "", "?section=" + name);
  select(name);
  window.scrollTo(0, 0);
  if (expanded || ownerConsole.needsRefresh(name)) await load(expanded);
}
for (const tab of document.querySelectorAll("nav button")) {
  bind(tab, () => navigate(tab.dataset.section));
}
bind($("refresh"), () => load());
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
  const access = newAccess();
  const hosts = access.hosts;
  const result = await api("create-key", {label: form.elements.label.value, ...access});
  form.reset();
  updateCreateLabel();
  $("issued-access").classList.toggle("unassigned", !hosts.length);
  $("issued-access").textContent = hosts.length
    ? "Access granted to " + hosts.length + (hosts.length === 1 ? " host." : " hosts.")
    : "No host access. After copying the key, choose Done, select a host under Active keys and choose Save access.";
  $("secret").textContent = result.key;
  $("issued").hidden = false;
  form.hidden = true;
  $("copy-key").focus();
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
