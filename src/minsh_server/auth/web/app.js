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

function select(name, request) {
  section = ["overview", "map", "events", "hosts", "keys", "security", "playground", "guide"].includes(name) ? name : "overview";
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
  ownerConsole.selected(section, request);
}

function element(tag, text, className) {
  const node = document.createElement(tag);
  node.textContent = text;
  if (className) node.className = className;
  return node;
}

let tipNumber = 0;
let activeTip;
let tipAnchor;

function closeTip() {
  if (activeTip) activeTip.hidden = true;
  activeTip = null;
  tipAnchor = null;
}

function hint(title, message, icon = "info-icon") {
  const wrap = element("span", "", "hint");
  const button = element("button", "", "info");
  button.append($(icon).content.cloneNode(true));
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
    tipAnchor = rect;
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

function hostLock(tool) {
  const reason = tool.host_restriction === "allow_tools"
    ? "The service offers this tool, but the host’s allow_tools list excludes it."
    : tool.host_restriction === "tool_modes"
      ? "The host explicitly sets this tool to Deny in tool_modes."
      : "The host’s local policy blocks this tool.";
  const label = element("small", "Locked by host", "host-lock");
  label.append(hint("host restriction for " + tool.path,
    reason + " Only the host administrator can change this in the client’s config.toml. Key permissions cannot override it.",
    "lock-icon"));
  return label;
}

document.addEventListener("pointerdown", event => {
  if (!event.target.closest(".hint")) closeTip();
});
document.addEventListener("keydown", event => { if (event.key === "Escape") closeTip(); });
window.addEventListener("resize", closeTip);
// A delayed scroll event from bringing a button into view can arrive after
// the tap. Close only if the anchor actually moved, including inside lists.
window.addEventListener("scroll", () => {
  if (!activeTip) return;
  const rect = activeTip.previousElementSibling.getBoundingClientRect();
  if (rect.top !== tipAnchor.top || rect.left !== tipAnchor.left) closeTip();
}, true);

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

function defaultChanges(host, service, key) {
  const saved = key.rules?.[host.id] || {};
  const pin = key.trusted_mcp?.[host.id]?.[service.path];
  const auto = service.discovery === "auto";
  if (auto && (service.catalog !== "ready" || (pin && pin !== service.provider_id))) {
    return "\n\nDefaults cannot be previewed until the service is verified.";
  }
  const prefix = service.path + "/bin/";
  const changes = [];
  for (const tool of host.inventory.resources) {
    if (tool.kind !== "tool" || !tool.path.startsWith(prefix)) continue;
    const rule = saved[tool.path];
    const next = auto ? (pin ? suggestedMode(tool) : "deny") : tool.local_mode;
    const before = auto && rule === "auto-" + tool.risk ? next :
      rule === (auto ? "auto-x" : "x") ? "allow" : rule === (auto ? "auto-ask" : "ask") ? "ask" : "deny";
    const limit = mode => tool.local_mode === "deny" || mode === "deny" ? "deny" :
      tool.local_mode === "ask" || mode === "ask" ? "ask" : "allow";
    if (limit(before) !== limit(next)) {
      changes.push(tool.path.slice(prefix.length) + " · " + modeLabel(limit(before)) + " → " + modeLabel(limit(next)));
    }
  }
  if (!changes.length) return "";
  const more = changes.length > 8 ? "\n… and " + (changes.length - 8) + " more" : "";
  return "\n\nExpected changes based on the current catalog. The refreshed list may differ.\n" +
    changes.slice(0, 8).join("\n") + more;
}

function serviceButton(host, item, key) {
  const name = host.alias || host.name;
  const label = key ? "Restore defaults" : "Rediscover";
  const text = key && !item.discovery ? label + " for " + item.path : label;
  const button = element("button", text, "quiet service-action");
  button.type = "button";
  button.setAttribute("aria-label", label + " for " + item.path + " on " + name);
  bind(button, async () => {
    const form = button.closest("form");
    if (form?.dataset.edited) {
      throw new Error("Save or discard your pending access changes first.");
    }
    const target = item.path + " on " + name;
    const warn = key ? "Restore defaults for " + target + " for “" + key.label +
      "”? This will rediscover the service and replace its custom tool permissions for this key only. " +
      "A permissions change starts a new job history for this key on this host. " +
      (item.discovery === "auto" && !key.trusted_mcp?.[host.id]?.[item.path]
        ? "This service is not trusted. All of its tools will be denied."
        : "Some tools may gain or lose access. Folder permissions will stay unchanged.")
      : "Refresh the tools for " + target + " using the current session? " +
        "Saved permissions will stay unchanged. New tools can inherit trusted defaults.";
    const preview = key ? defaultChanges(host, item, key) : "";
    if (!confirm(warn + " New requests to this service from all keys will wait during the check." + preview)) return;
    const fieldset = button.closest("fieldset");
    if (fieldset) fieldset.disabled = true;
    button.textContent = "Checking service…";
    try {
      const operation = Array.from(crypto.getRandomValues(new Uint8Array(16)),
        b => b.toString(16).padStart(2, "0")).join("");
      const request = {id: host.id, service: item.path, operation};
      if (key) request.key = key.id;
      await api(key ? "restore-service" : "rediscover", request);
      if (button.isConnected && section === (key ? "keys" : "hosts")) await load(key?.id);
      notice(target + (key ? " · Defaults restored for “" + key.label + "”." : " · Catalog refreshed."));
    } finally {
      if (fieldset) fieldset.disabled = false;
      button.textContent = text;
    }
  });
  return button;
}

function resourceGroup(resource, children, groupName, host) {
  const service = resource.kind === "mcp";
  const refresh = host && resource.rediscover;
  const group = element(children.length || refresh ? "details" : "div", "", "mount");
  const heading = element(children.length || refresh ? "summary" : "div", "", "mount-heading");
  const label = element("span", "");
  label.append(element("code", resource.path + "/"));
  if (host) label.prepend(ownerConsole.icon(service ? "service" : "folder"));
  if (resource.description) label.append(element("small", resource.description));
  const unit = service ? "tool" : "rule";
  const count = children.length + " " + unit + (children.length === 1 ? "" : "s");
  const mode = host ? folderActions(resource.mode) : resource.mode || "No permissions";
  heading.append(label, element("span", service ? catalogLabel(resource, count) : mode + (children.length ? " · " + count : ""), "mount-meta"));
  group.append(heading);
  if (host?.recovery?.includes(resource.path)) {
    label.append(element("small", "Recovery required · Calls paused until the saved catalog is verified."));
  }
  if (refresh) group.append(serviceButton(host, resource));
  if (!host) group.name = groupName;
  if (!children.length) return group;

  group.addEventListener("toggle", () => {
    if (!group.open || group.querySelector(".mount-items")) return;
    const list = element("div", "", "mount-items");
    list.tabIndex = 0;
    list.setAttribute("role", "region");
    list.setAttribute("aria-label", resource.path + (service ? " tools" : " rules"));
    for (const child of children) {
      const row = element("div", "");
      let detail = host ? folderActions(child.mode) : child.mode || "No permissions";
      if (service) {
        const status = child.available === undefined ? "Not checked" : child.available ? "Last seen" : "Missing from last listing";
        detail = child.discovery === "auto"
          ? "Service default " + modeLabel(suggestedMode(child)) + " · Local limit " + modeLabel(child.local_mode)
          : "Local " + modeLabel(child.local_mode) + " · " + status;
      }
      row.append(element("code", child.path.slice(resource.path.length + 1)));
      if (service && child.local_mode === "deny") {
        if (child.available === false) row.append(element("small", "Missing from last listing"));
        row.append(hostLock(child));
      } else row.append(element("small", detail));
      if (child.description) row.append(element("small", child.description, "tool-description"));
      list.append(row);
    }
    group.append(list);
  });
  return group;
}

function manualUpdate(platform) {
  const panel = element("div", "", "manual-update");
  panel.append(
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
  install_directory: "The directory containing minsh is writable by group or others. Use a private installation directory or remove shared write access if appropriate, then check again.",
  install_binary: "The minsh executable is writable by group or others. Review its permissions and remove shared write access before retrying.",
  install_owner: "The client account must own both minsh and its directory. Check which account runs the client or ask the installation owner to update it.",
  install: "This installation could not be replaced. Check its location and permissions.",
  invalid: "Unexpected response from this client.",
  timeout: "The operation timed out. Refresh Hosts to verify the installed version.",
  disconnected: "Connection lost. Refresh Hosts to check the installed version."
};

function hostControls(host) {
  const bar = element("div", "", "client-update");
  const label = element("span", "");
  const check = element("button", "Check for updates", "quiet");
  const apply = element("button", "");
  const note = element("small", "");
  note.setAttribute("role", "status");
  const manual = element("button", "Manual update", "text");
  function toggleManual(open) {
    if (open) bar.append(manualUpdate(host.inventory?.os));
    else bar.querySelector(".manual-update")?.remove();
    manual.setAttribute("aria-expanded", String(open));
  }
  manual.onclick = () => toggleManual(manual.getAttribute("aria-expanded") !== "true");
  bar.append(label, check, apply, manual, note);
  let client = host.client || {status: host.online ? "legacy" : "offline"};
  let expected = ["installing", "restarting"].includes(client.status) ? client.target : "";
  let deadline = Date.now() + 240000;
  let reconnectUntil = 0;

  function fail(message, target = expected) {
    note.textContent = message;
    note.classList.add("update-error");
    manual.hidden = !target;
    toggleManual(false);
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
    manual.hidden = apply.hidden;
    toggleManual(false);
    apply.textContent = "Update to " + target;
    note.classList.remove("update-error");
    if (status === "install" && ["linux", "darwin"].includes(host.inventory?.os)) {
      return fail("Cannot replace the client. Check that the client account owns minsh and its directory. Neither should allow writes by the group or other users.", target);
    }
    if (updateErrors[status]) return fail(updateErrors[status], target);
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
    toggleManual(false);
    manual.hidden = true;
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
  return bar;
}

function inventoryPanel(host, maintenance = false) {
  const panel = maintenance ? element("div", "", "host-resources") : element("details", "", "inventory");
  const inventory = host.inventory;
  if (!maintenance) {
    panel.append(element("summary", inventory ? "Resources · " + inventory.os + "/" + inventory.arch : "Resources"));
    panel.addEventListener("toggle", () => {
      if (!panel.open) panel.querySelectorAll("details[open]").forEach(child => { child.open = false; });
    });
  }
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
      panel.append(resourceGroup(resource, children, "mounts-" + host.id, maintenance ? host : null));
    }
    if (!maintenance) {
      const note = element("small", "Local permissions");
      note.append(hint("local permissions", "l lists entries, r reads text, s searches, i opens images and p opens PDFs. Create (c), write (w) and delete (d) are inactive. Tool status reflects the last discovery on this host."));
      panel.append(note);
    }
  }
  if (host.services?.length) {
    const usage = element("details", "", "service-usage");
    usage.append(element("summary", "Service activity · last 7 days"));
    for (const count of host.services) {
      usage.append(element("small", count.service + " · " + count.outcome + " · " + count.calls + " requests"));
    }
    panel.append(usage);
  }
  return panel;
}

const fileActions = {l: "List", r: "Read", s: "Search", i: "Images", p: "PDF"};
function folderActions(mode = "") {
  return Object.entries(fileActions).filter(([bit]) => mode.includes(bit))
    .map(([, title]) => title).join(" · ") || "No permissions";
}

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

function suggestedMode(item) {
  if (item?.risk === "safe") return "allow";
  if (item?.risk === "unsafe") return "ask";
  return "deny";
}

function toolEditor(row, path, local, saved, auto, item, service) {
  const prefix = auto ? "auto-" : "";
  if (item?.local_mode === "deny") {
    row.append(hostLock(item));
    service?.tools.push({update: () => "deny", defaults() {}});
    // Keep an existing grant dormant when the owner edits another tool.
    // The owner can still revoke it without relaxing the host policy.
    if (!saved || auto !== saved.startsWith("auto-")) return () => null;
    const remove = check(row, "Remove saved " + (saved.endsWith("ask") ? "Ask" :
      saved.endsWith("x") ? "Allow" : "default"), false);
    return () => remove.checked || (["auto-safe", "auto-unsafe"].includes(saved) && !service.trusted()) ? null : saved;
  }
  const select = element("select", "");
  select.setAttribute("aria-label", "Key permission for " + path);
  for (const mode of ["deny", "ask", "allow"]) {
    const option = element("option", modeLabel(mode));
    option.value = mode;
    select.append(option);
  }
  const suggested = suggestedMode(item);
  const inherited = element("option", "Default · " + modeLabel(suggested));
  inherited.value = "default";
  if (service && suggested !== "deny") select.prepend(inherited);
  const fromPolicy = saved === "auto-safe" || saved === "auto-unsafe";
  select.value = saved === prefix + "x" ? "allow" : saved === prefix + "ask" ? "ask" :
    fromPolicy && service && saved === "auto-" + item.risk ? "default" : "deny";
  const label = element("label", auto ? "" : "Key ");
  label.append(select);
  const effective = element("small", "");
  const risk = row.querySelector(".risk");
  const reason = risk?.textContent;
  function update() {
    const active = service?.trusted();
    if (risk) risk.textContent = active ? reason : reason + " · Default " + modeLabel(suggested);
    inherited.disabled = !active;
    inherited.hidden = !active;
    const full = service?.full();
    label.hidden = !!full;
    const key = full || select.value === "default" ? (active ? suggested : "deny") : select.value;
    const modes = [local, key];
    const result = !local ? null : modes.includes("deny") ? "deny" : modes.includes("ask") ? "ask" : "allow";
    const blocked = result === "ask" && service && !service.canAsk();
    effective.hidden = !!service && !full && result === key && !blocked;
    effective.textContent = blocked ? "Ask blocked" : (full ? "" : "Effective ") + modeLabel(result);
    return result || "deny";
  }
  if (service) {
    let edited = !fromPolicy && (!!saved || service.preserveDenied);
    service.tools.push({
      update,
      defaults(enabled) {
        if (select.value === "default" && !enabled) select.value = "deny";
        if (enabled && !edited && suggested !== "deny") select.value = "default";
      }
    });
    select.addEventListener("change", () => { edited = select.value !== "default"; service.update(); });
  } else select.addEventListener("change", update);
  update();
  if (!service || local !== "allow") row.append(element("small", "Local limit " + modeLabel(local)));
  row.append(label, effective);
  if (!service) row.append(hint("Tool permissions", "The stricter rule wins. Deny hides the tool. Ask requires confirmation for each call. Allow permits calls only if the host allows them too."));
  return () => {
    if (select.value === "default") return service.trusted() ? "auto-" + item.risk : null;
    return select.value === "allow" ? prefix + "x" : select.value === "ask" ? prefix + "ask" : null;
  };
}

// New assignments and existing default grants start from the host limits.
// An empty saved Custom grant deliberately denies everything.
function customDefaults(host) {
  const rules = Object.create(null);
  for (const item of host.inventory.resources) {
    if (item.kind === "filesystem") {
      rules[item.path] = [...item.mode].filter(bit => Object.hasOwn(fileActions, bit)).join("");
    } else if (item.kind === "tool" && host.tool_modes && item.discovery !== "auto") {
      if (item.local_mode === "allow") rules[item.path] = "x";
      if (item.local_mode === "ask") rules[item.path] = "ask";
    }
  }
  return rules;
}

function resourceEditor(parent, host, saved, key, full, forms) {
  const grid = element("div", "", "resources");
  const items = host.inventory?.resources || [];
  const paths = new Map();
  const pins = Object.assign(Object.create(null), key.trusted_mcp?.[host.id]);
  const services = [];
  const existingCustom = Object.hasOwn(key.rules || {}, host.id);
  function add(path, mode, tool, local, item, container = grid, service) {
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
      if (auto && item) {
        const risk = {safe:"Read only", unsafe:"May change data", harmful:"Destructive"}[item.risk] || "Unclassified";
        row.append(element("small", risk, "risk"));
      }
      if (!item && (current === "auto-safe" || current === "auto-unsafe")) {
        row.append(element("small", "Default paused · review when available"));
        paths.set(path, () => pins[path.split("/")[0]] ? current : null);
      } else {
        paths.set(path, toolEditor(row, path, host.tool_modes ? local : null, current, auto, item, service));
      }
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
  const missing = Object.keys(pins).filter(name => !items.some(i => i.path === name && i.discovery === "auto"));
  for (const item of [...items, ...missing.map(path => ({kind:"mcp", discovery:"auto", path}))]) {
    if (item.kind === "filesystem") {
      const folder = element("div", "", "folder-default");
      folder.append(element("code", item.path + "/"), element("small", folderActions(item.mode)));
      grid.append(folder);
      add(item.path, item.mode, false);
    }
    if (item.kind === "mcp" && item.discovery !== "auto") {
      const manual = element("div", "", "folder-default");
      manual.append(element("code", item.path), element("small", "Uses permissions set on the host"));
      grid.append(manual);
      if (existingCustom && !key.playground && item.rediscover) grid.append(serviceButton(host, item, key));
    }
    if (item.kind === "tool" && item.discovery !== "auto") add(item.path, item.mode, true, item.local_mode, item);
    if (item.kind !== "mcp" || item.discovery !== "auto") continue;
    const tools = items.filter(t => t.kind === "tool" && t.path.startsWith(item.path + "/bin/"));
    const card = element("div", "", "provider");
    const group = element("details", "", "discovered");
    const summary = element("summary", "");
    const counts = element("small", "");
    summary.append(element("span", item.path), counts);
    group.append(summary);
    const pin = host.tool_modes && item.provider_id;
    const changed = pin && pins[item.path] && pins[item.path] !== pin;
    if (changed) delete pins[item.path];
    const toggle = check(card, "Trust this MCP", !!pins[item.path] && (!pin || pins[item.path] === pin));
    toggle.setAttribute("aria-label", "Trust " + item.path + (key.playground ? " in Playground" : " for this key"));
    toggle.disabled = !pin && !pins[item.path];
    toggle.parentElement.append(hint("Trust this MCP",
      "Use this service’s own safety hints. Read-only tools can expose private data. Trust only services you have reviewed. Explicit tool grants are separate."));
    const notice = element("small", "");
    const service = {
      tools: [],
      preserveDenied: existingCustom,
      trusted: () => !!pin && pins[item.path] === pin,
      full: () => full.checked,
      canAsk: () => forms.checked && host.elicitation,
      update() {
        const total = {allow:0, ask:0, deny:0};
        for (const tool of service.tools) total[tool.update()]++;
        counts.textContent = tools.length ? total.allow + " allowed · " + total.ask + " ask · " + total.deny + " denied" :
          catalogLabel(item, "No tools");
        notice.textContent = !pin ? (pins[item.path] ? "Trust paused. Uncheck to revoke." :
          item.catalog === "ready" ? "Automatic permissions unavailable. Check your client version." : "") :
          changed && !service.trusted() ? "Service changed. Saving clears previous trust unless you review and trust it again." :
          !service.trusted() ? "Trust this service to use its defaults. Manual choices work independently." :
          existingCustom && !full.checked ? "Saved custom choices stay in place. Select a tool’s default to follow the service." : "";
        notice.hidden = !notice.textContent;
      }
    };
    services.push(service);
    toggle.addEventListener("change", () => {
      if (toggle.checked && pin) pins[item.path] = pin;
      else delete pins[item.path];
      for (const tool of service.tools) tool.defaults(service.trusted());
      service.update();
    });
    group.append(element("small", "Read only → Allow · Changes → Ask · Destructive or unknown → Deny. Host limits always apply."));
    if (existingCustom && !key.playground && item.rediscover) group.append(serviceButton(host, item, key));
    const list = element("div", "", "discovered-tools");
    const rows = tools.map(t => ({
      row: add(t.path, t.mode, true, t.local_mode, t, list, service),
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
    if (!existingCustom && service.trusted()) {
      for (const tool of service.tools) tool.defaults(true);
    }
    card.append(group);
    card.append(notice);
    grid.append(card);
  }
  for (const [path, mode] of Object.entries(saved)) {
    if (!paths.has(path)) add(path, mode, ["x", "ask", "auto-x", "auto-ask", "auto-safe", "auto-unsafe"].includes(mode));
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
    grid.insertBefore(extra, grid.querySelector(".provider"));
  }
  parent.append(grid);
  function sync() {
    parent.classList.toggle("full-mode", full.checked);
    for (const service of services) service.update();
  }
  function read() {
    const rules = Object.create(null);
    for (const [path, read] of paths) {
      const mode = read();
      if (mode !== null) rules[path] = mode;
    }
    return rules;
  }
  return {sync, read, pins};
}

function chooseHosts(panel, hosts, key = {hosts: []}) {
  const test = key.playground;
  const title = element("legend", "Host access");
  title.append(hint("Host access", "Select hosts this key can use. Unchecking a host removes this key’s access when you save. Other keys stay unchanged."));
  panel.replaceChildren(...(test ? [] : [title]));
  const editors = [];
  for (const host of hosts.filter(h => h.status === "ACTIVE")) {
    const granted = key.hosts.includes(host.id);
    const wasFull = granted && !Object.hasOwn(key.rules || {}, host.id);
    const group = element("div", "", "grant-host");
    const name = host.alias || host.name;
    const box = check(group, name, granted);
    box.name = test ? "test-hosts" : "hosts";
    box.value = host.id;
    box.parentElement.append(element("small", host.online ? "Online" : "Offline", host.online ? "status online" : "status"));
    const body = element("div", "");
    const modes = element("div", "", "modes");
    modes.setAttribute("role", "radiogroup");
    modes.setAttribute("aria-label", name + " access");
    function mode(title, checked, help) {
      const option = element("span", "", "option");
      const input = check(option, title, checked);
      input.type = "radio";
      input.defaultChecked = checked;
      input.name = (test ? "test-mode-" : "mode-") + host.id;
      option.append(hint(title, help));
      modes.append(option);
      return input;
    }
    const useDefaults = !granted || wasFull;
    const full = mode("Default service settings", useDefaults, "Follow the host’s read-only folder permissions and the defaults of trusted MCP services, including future tools. Saving replaces any custom rules.");
    const custom = mode("Custom access", !useDefaults, "Choose folders, operations and tools. Only selected permissions apply after you save. The host can restrict them further.");
    custom.disabled = useDefaults && (!host.scoped || !host.inventory || host.inventory.truncated);
    if (test && !host.online && !granted) box.disabled = true;
    const editor = element("div", "");
    const note = element("small", "");
    const forms = element("div", "", "form-trust");
    const warning = element("small", "");
    const trust = check(forms, test ? "Confirm Ask calls in Playground" : "Trust this app to confirm Ask calls",
      !!key.trusted_hosts?.includes(host.id));
    if (!test) trust.parentElement.append(hint("Trust this app", "The app using this key must show a confirmation form to a person. An app can answer automatically. Enable only for a trusted integration, and never share its key."));
    let resources;
    const sync = () => {
      body.hidden = !box.checked;
      if (custom.disabled) {
        note.textContent = "Custom access needs a complete resource list. Connect or update the host and refresh.";
      } else {
        note.textContent = full.checked && !useDefaults ? "Saving replaces this key’s custom rules." : "";
      }
      note.hidden = !note.textContent;
      warning.textContent = !trust.checked ? (test ? "Ask calls are blocked." : "Ask calls are blocked for this key on this host.")
        : !host.elicitation ? "Ask requires a connected host with confirmation support."
        : test ? "Ask requires your confirmation for each call."
        : "Ask requires a one-time confirmation in the chat. The app must support MCP forms.";
      if (test && !custom.disabled) note.hidden = true;
      if (box.checked && !resources) {
        const initial = useDefaults && host.inventory ? customDefaults(host) : key.rules?.[host.id] || {};
        resources = resourceEditor(editor, host, initial, key, full, trust);
      }
      resources?.sync();
    };
    box.addEventListener("change", sync);
    trust.addEventListener("change", sync);
    modes.addEventListener("change", sync);
    sync();
    body.append(modes, note, editor, forms, warning);
    group.append(body);
    panel.append(group);
    editors.push(access => {
      if (!box.checked) return;
      access.hosts.push(host.id);
      const previous = key.trusted_mcp?.[host.id] || {};
      if (test || Object.keys(previous).length !== Object.keys(resources.pins).length ||
          Object.keys(resources.pins).some(name => previous[name] !== resources.pins[name])) {
        access.trusted_mcp[host.id] = resources.pins;
      }
      if (trust.checked) access.trusted_hosts.push(host.id);
      if (full.checked) {
        // Preserve unchanged grants without overriding newer restrictions from another tab.
        if (test || !wasFull) access.full_access.push(host.id);
        return;
      }
      access.rules[host.id] = resources.read();
    });
  }
  if (!editors.length) panel.append("Authorize a host to grant access.");
  return () => {
    const access = {hosts: [], rules: Object.create(null), full_access: [], trusted_hosts: [], trusted_mcp: Object.create(null)};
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
  form.addEventListener("change", event => {
    if (event.target.type !== "search") form.dataset.edited = "yes";
  });
  bind(form, async () => {
    const changes = access();
    const reset = hosts.filter(h => changes.full_access.includes(h.id) && Object.hasOwn(key.rules || {}, h.id));
    if (reset.length && !confirm("Replace all folder and tool rules for “" + key.label + "” on " +
      reset.map(h => h.alias || h.name).join(", ") + "? This can expand access. To reset only one MCP, use Restore defaults under that service.")) return;
    await api("grant-hosts", {id: key.id, ...changes});
    await load(key.id);
    notice("Host access updated.");
  });
  return form;
}

function hostList(hosts) {
  const list = $("host-list");
  list.replaceChildren();
  if (!hosts.length) list.append(element("li", "No hosts connected yet."));
  for (const host of hosts) {
    const active = host.status === "ACTIVE";
    const name = host.alias || host.name;
    const card = element("li", "", "host-card");
    const header = element("div", "", "host-heading");
    const title = element("div", "", "host-title");
    title.append(ownerConsole.icon("hosts"), element("h3", name),
      active ? ownerConsole.status(host) : element("span", "Revoked", "status"));
    if (host.inventory?.os) title.append(element("small", host.inventory.os + "/" + host.inventory.arch));
    const {success = 0, denied = 0, error = 0} = host.usage;
    const info = element("small", "Last 7 days · " + success + " succeeded, " + denied + " denied, " + error + " failed");
    info.append(element("span", host.id));
    header.append(title, info);
    if (active || host.status === "REVOKED") {
      const action = active ? "Revoke" : "Delete";
      const button = element("button", action, "danger");
      bind(button, async () => {
        const detail = active
          ? " All API keys will lose access to this host. After re-enrollment, assign it to each key again."
          : " This removes the registration and usage history for " + host.id + ". To reconnect, run minsh login --new-device and approve a new code.";
        if (confirm(action + " “" + name + "”?" + detail)) {
          await changeAccess(active ? "revoke-host" : "delete-host", host.id);
        }
      });
      header.append(button);
    }
    card.append(header);
    if (active) card.append(hostControls(host), inventoryPanel(host, true));
    list.append(card);
  }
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
    const [name, description, action, callback] = render(item);
    const li = document.createElement("li");
    const title = document.createElement("div");
    const info = document.createElement("small");
    title.textContent = name;
    info.textContent = description;
    title.append(info);
    li.append(title);
    if (action) {
      const button = document.createElement("button");
      button.className = "danger";
      button.textContent = action;
      bind(button, async () => {
        if (confirm(action + " “" + name + "”?")) await callback();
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

// Renaming an agent must never submit the access editor's draft.
function agentForm(key, caption) {
  const form = element("form", "", "agent-form");
  const label = element("label", "Agent name (optional)");
  const input = element("input");
  input.name = "agent_name";
  input.maxLength = 80;
  input.placeholder = "AI Agent";
  input.value = key.agent_name || "";
  label.append(input);
  const save = element("button", "Save name", "quiet");
  form.append(label, save);
  bind(form, async () => {
    const {agent_name} = await api("rename-agent", {id:key.id, agent_name:input.value});
    input.value = key.agent_name = agent_name;
    caption.textContent = agent_name;
    notice(agent_name ? "Agent name updated." : "Agent name cleared.");
  });
  return form;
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
    const title = element("span", key.label);
    const caption = element("small", key.agent_name || "");
    title.append(caption);
    summary.append(
      title,
      element("span", count + (count === 1 ? " host" : " hosts"), "count"),
      element("small", key.used ? "Last used " + new Date(key.used).toLocaleString() : "Never used")
    );
    panel.append(summary);
    panel.addEventListener("toggle", () => {
      if (panel.open && !panel.querySelector("form")) {
        panel.append(element("small", "Key ID " + key.id), agentForm(key, caption), grantForm(hosts, key));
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
  hostList(state.hosts);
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
  playground.clear();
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
async function navigate(name, expanded, request) {
  history.replaceState(null, "", "?section=" + name);
  select(name, request);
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
  const result = await api("create-key", {
    label: form.elements.label.value, agent_name: form.elements.agent_name.value, ...access
  });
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
