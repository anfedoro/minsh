"use strict";

// The stream and history carry metadata. Only the selected entry fetches private details.
const activity = (() => {
  let snapshot, view, offset = 0, ticket = 0, stream, key;
  let missed = false, motionCount = 0, returnTo;
  const entries = new Map();
  const labels = {
    responded:"Response sent", rpc_error:"JSON-RPC error", http_error:"Transport error",
    output_limit:"Output limit exceeded", host_error:"Host reported an error", offline:"Host offline", busy:"Host busy",
    denied:"Access denied", success:"Success", interrupted:"Interrupted · outcome unknown",
    timeout:"Timed out · outcome unknown", cancelled:"Cancelled", invalid_command:"Invalid command",
    invalid_cache:"Invalid cache response", internal_error:"Server error", disconnected:"Disconnected",
    connected:"Connected", invalid_key:"Failed authentication"
  };
  const host = row => snapshot.hosts.find(h => h.id === row.host);
  const grant = row => snapshot.keys.find(k => k.id === row.key);
  const hostName = row => host(row)?.alias || host(row)?.name || (row.host ? "Deleted host" : "");
  const keyName = row => grant(row)?.label || (row.key ? "Revoked key" : "");
  const join = parts => parts.filter(Boolean).join(" · ");
  const reason = row => join([labels[row.reason] || row.reason?.replaceAll("-", " "),
    row.http && "HTTP " + row.http]);
  const verb = row => (row.background ? "nohup " : "") + (row.action || "minsh");
  const tool = row => [row.service,row.tool].filter(Boolean).join(" / ");
  const result = row => join([reason(row), row.approval && "Ask " + row.approval.replaceAll("_"," "),
    row.duration != null && Math.round(row.duration).toLocaleString("en-US") + " ms"]);
  const stamp = row => row.time.slice(11,19);
  const reduced = matchMedia("(prefers-reduced-motion: reduce)");

  function state(data) {
    snapshot = data;
    $("gaps").hidden = !data.monitor?.gaps;
    const day = $("event-day");
    const selected = day.value;
    day.replaceChildren(new Option("Last 7 days",""));
    for (let i=0; i<7; i++) {
      const d = new Date(data.today + "T00:00:00Z");
      d.setUTCDate(d.getUTCDate()-i);
      const date = d.toISOString().slice(0,10);
      day.append(new Option(date,date));
      if (date === selected) day.value = date;
    }
  }

  function record(row) {
    const item = element("details", "", "record");
    const summary = element("summary");
    const protocol = row.kind === "protocol", call = row.kind === "call" || protocol, auth = row.kind === "auth";
    const title = call ? join([verb(row),tool(row)]) : auth ?
      row.count + " failed API key checks" : reason(row);
    const subtitle = call ? join([keyName(row),protocol ? "MCP protocol" : hostName(row)]) :
      auth ? "Hourly total · identity unknown" : row.kind === "access" ?
      accessLabel(row.target,row.name) : hostName(row);
    const info = element("div",title);
    info.append(element("small", subtitle));
    const badge = element("span", call ? reason(row) : auth ? "Auth" :
      row.kind === "access" ? "Access" : "Connection", "badge " + (row.outcome || row.kind));
    const time = element("time", row.time.slice(0,10) + " " + stamp(row));
    summary.append(time, info, badge);
    item.append(summary);
    if (call) {
      const path = row.returned ? "Host replied" : row.sent ? "Sent · no host reply" : "Handled at server";
      item.append(element("p",join(["#" + row.id, path, result(row)])));
      if (grant(row)) {
        const edit = element("button","Current permissions →","text");
        bind(edit, () => navigate("keys", row.key));
        item.append(edit);
        if (grant(row).hosts.includes(row.host)) {
          const map = element("button","Show on map →","text");
          bind(map, () => navigate("map", undefined, row));
          item.append(map);
        }
      }
    } else {
      item.append(element("p",auth ? "Rejected bearer credentials. No key or host was identified." :
        row.kind === "access" ? "Owner permission history · " + row.time : "Host connection · " + row.time));
    }
    return item;
  }

  function drawRequest(panel, row) {
    const summary = element("div", "", "split request-summary");
    const title = element("h2", "Recorded request");
    title.tabIndex = -1;
    const time = element("time", row.time.slice(0,10) + " " + stamp(row) + " UTC");
    time.dateTime = row.time;
    summary.append(title, time);
    const ref = element("code", "#" + row.id);
    const sent = row.sent || row.returned;
    const path = element("div", "", "request-path");
    function node(icon, name, caption) {
      const card = element("div", "", "node");
      card.append(ownerConsole.icon(icon), element("strong", name), element("small", caption));
      return card;
    }
    const source = node("agent", grant(row)?.agent_name || "AI Agent", "API key · " + keyName(row));
    const server = node("tool", "MINSH", sent ? "Forwarded to host" : "Handled at server");
    const destination = node("hosts", hostName(row), row.returned ? "Host replied" :
      sent ? "No reply recorded" : "Not contacted");
    const branch = element("span", "", "request-link" + (sent ? "" : " unsent"));
    if (!sent) destination.classList.add("unsent");
    if (row.returned) branch.classList.add("reply");
    // A missing reply does not establish that the host received or failed the call.
    if (!sent) server.classList.add("endpoint-result", row.outcome);
    else if (!row.returned) branch.classList.add("unconfirmed");
    else if (row.reason === "host_error" || row.outcome === "success") {
      destination.classList.add("endpoint-result", row.outcome);
    }
    path.append(source, element("span", "", "request-link"), server, branch, destination);

    const details = element("div", "", "request-result");
    const action = row.action === "tool" && !row.background ? "Tool call" : verb(row);
    details.append(element("code", join([action, tool(row)])),
      element("span", result(row), "badge " + row.outcome));
    if (row.background) details.append(element("small", "This event covers submission only."));
    if (sent && row.action === "tool" && !row.tool) {
      details.append(element("small", row.service ? "Tool name not recorded." :
        "Service and tool names were not recorded for this request."));
    }
    panel.replaceChildren(summary, ref, path, details);
  }

  function recordedRoute(row) {
    const panel = $("recorded-route");
    const header = element("div", "", "split");
    const back = element("button", "← Back to events", "text");
    bind(back, () => {
      returnTo = row.id;
      return navigate("events");
    });
    const live = element("button", "Live map →", "quiet");
    bind(live, () => ownerConsole.showRoute(row.key, row.host));
    const trace = element("input");
    trace.type = "checkbox";
    const toggle = element("label", "", "trace-toggle");
    toggle.append(trace, "Tracing");
    trace.onchange = async () => {
      await ownerConsole.showRoute(row.key, row.host);
      if (!$("tracing").checked) $("tracing").click();
    };
    header.append(back, toggle, live);

    const diagram = element("div", "", "diagram");
    const options = element("div");
    const history = element("details", "", "history");
    history.open = true;
    history.append(element("summary", "Request log · History · UTC"));
    const list = element("div", "", "timeline");
    list.tabIndex = 0;
    history.append(list);
    panel.replaceChildren(header, diagram, options, history);
    drawRequest(diagram, row);
    diagram.querySelector("h2").focus({preventScroll:true});
    logging(options, row);
    browse(list, diagram, row);
  }

  function logging(container, row) {
    const bar = element("div", "", "logging");
    const scope = {id:row.key, host:row.host};
    clearTimeout(container.expiration);
    const name = keyName(row) + " → " + hostName(row);
    const select = element("select");
    select.setAttribute("aria-label", "Logging for " + name);
    select.append(new Option("Standard", "standard"), new Option("Errors only", "errors"),
      new Option("Debug", "debug"));
    const caption = element("label", "Logging ");
    caption.append(select);
    const status = element("small");
    const clear = element("button", "Clear details", "text");
    clear.hidden = select.disabled = true;
    bar.append(caption, element("span", name), status, clear);
    container.replaceChildren(bar);
    let current;
    function show(data) {
      if (!bar.isConnected) return;
      clearTimeout(container.expiration);
      current = select.value = data.mode;
      select.disabled = false;
      clear.hidden = current === "standard" && !data.count;
      if (current === "standard") {
        status.textContent = data.count ? "New calls · metadata only" : "Metadata only";
      } else {
        const end = new Date(Date.now() + data.remaining * 1000);
        status.textContent = "Recording " + (current === "errors" ? "errors" : "all calls") +
          " until " + end.toISOString().slice(11,19) + " UTC";
        container.expiration = setTimeout(() => { if (bar.isConnected) refreshMode(); }, data.remaining * 1000 + 100);
      }
    }
    async function refreshMode() {
      try {
        show(await api("logging", scope));
      } catch {
        bar.replaceChildren(element("small", "Logging settings unavailable. Refresh the map."));
      }
    }
    async function change(mode) {
      select.disabled = true;
      try {
        show(await api("logging", {...scope, mode}));
        return true;
      } catch (error) {
        notice(error.message, true);
        await refreshMode();
      }
    }
    select.onchange = () => {
      const mode = select.value;
      const calls = mode === "errors" ? "failed calls only (excludes denied calls)" : "all calls, including denied calls";
      if (mode !== "standard" && !confirm("Record " + calls + " for " + name + " for 15 minutes? " +
          "Commands and responses may contain secrets or file contents. The owner can view them " +
          "for up to one hour in server memory. Tracing is independent.")) {
        select.value = current;
        return;
      }
      change(mode);
    };
    bind(clear, async () => {
      if (!confirm("Stop recording and delete stored details for " + name + "?")) return;
      if (!await change("clear")) return;
      if (bar.isConnected && view === "recorded") {
        const detail = $("recorded-route").querySelector(".payload");
        if (detail) {
          clearTimeout(expiry);
          detail.replaceWith(element("div", "Details cleared.", "payload"));
        }
      }
    });
    refreshMode();
  }

  let expiry;
  async function showDetails(block, row) {
    clearTimeout(expiry);
    if (!row.capture) {
      block.append(element("small", "Command and response were not recorded for this call."));
      return;
    }
    block.textContent = "Loading details…";
    try {
      const {detail} = await api("request-detail", {id:row.key, host:row.host, request:row.id});
      if (!block.isConnected) return;
      const expired = () => { block.textContent = "Details expired or cleared. Only metadata remains."; };
      if (!detail) return expired();
      const request = element("div");
      request.append(element("strong", "Request"), element("pre", detail.command));
      const response = element("div");
      response.append(element("strong", row.sequence ? "Operation result" : "Response"));
      const raw = element("pre", detail.response || "No response recorded.");
      let content;
      try {
        content = JSON.parse(detail.response).content;
      } catch {
        // A truncated preview may end mid-field. Keep the original text.
      }
      if (Array.isArray(content) && content.length && content.every(b => b.type === "text")) {
        const full = element("details");
        full.append(element("summary", "Response JSON"), raw);
        response.append(element("pre", content.map(b => b.text).join("\n")), full);
      } else response.append(raw);
      block.replaceChildren(request, response);
      const mode = row.capture === "errors" ? "Errors only" : "Debug";
      block.append(element("small", "Recorded in " + mode + (detail.truncated ? " · Preview truncated at 64 KiB per field." : "")));
      if (row.sequence) block.append(element("small", "One command from a sequence. Other commands are recorded separately."));
      expiry = setTimeout(expired, detail.remaining * 1000);
    } catch {
      block.textContent = "Could not load request details. Check access and reopen this event.";
    }
  }

  async function browse(list, diagram, selected) {
    const params = new URLSearchParams({key:selected.key, host:selected.host});
    let rows = [];
    try {
      rows = (await api("events/history?" + params)).events;
    } catch {
      list.before(element("small", "Nearby requests unavailable."));
    }
    if (!list.isConnected) return;
    let index = rows.findIndex(r => r.id === selected.id);
    // A live event can reach the browser just before the journal writer flushes.
    if (index < 0) {
      index = rows.findIndex(r => r.time > selected.time);
      if (index < 0) index = rows.length;
      rows.splice(index, 0, selected);
    }
    const before = element("button", "Load earlier calls", "text");
    const after = element("button", "Load later calls", "text");
    list.append(before, after);
    function choose(button, row) {
      list.querySelector('[aria-current]')?.removeAttribute("aria-current");
      list.querySelector(".payload")?.remove();
      button.setAttribute("aria-current", "true");
      const block = element("div", "", "payload");
      button.after(block);
      drawRequest(diagram, row);
      function align() {
        list.scrollTop += button.getBoundingClientRect().top - list.getBoundingClientRect().top - 40;
      }
      align();
      const position = list.scrollTop;
      showDetails(block, row).then(() => {
        if (block.isConnected && list.scrollTop === position) align();
      });
    }
    function entry(row) {
      const button = element("button", "", "history-entry");
      button.append(element("time", row.time.slice(5,10) + " " + stamp(row)),
        element("span", join([verb(row), tool(row)])), element("span", result(row), "badge " + row.outcome));
      button.onclick = () => choose(button, row);
      return button;
    }
    let first = index, last = index + 1;
    const anchor = entry(selected);
    before.after(anchor);
    function earlier() {
      const start = Math.max(0, first - 20);
      before.after(...rows.slice(start, first).map(entry));
      first = start;
      before.hidden = !first;
    }
    function later() {
      after.before(...rows.slice(last, last + 20).map(entry));
      last += 20;
      after.hidden = last >= rows.length;
    }
    before.onclick = () => {
      const top = list.scrollTop, height = list.scrollHeight;
      earlier();
      list.scrollTop = top + list.scrollHeight - height;
    };
    after.onclick = later;
    earlier();
    later();
    choose(anchor, selected);
  }

  function accessLabel(target, name) {
    const describe = id => snapshot.keys.find(k => k.id === id)?.label ||
      snapshot.hosts.find(h => h.id === id)?.alias || id;
    return join([describe(target),describe(name)]);
  }

  let shellTicket = 0;
  async function shellStats() {
    const serial = ++shellTicket;
    if (!$("shell-stats").open) return;
    const panel = $("shell-groups");
    const day = $("event-day").value;
    panel.replaceChildren(element("small", "Loading…"));
    try {
      const {groups, totals, gaps} = await api("events/shell?" + new URLSearchParams({day}));
      if (serial !== shellTicket) return;
      const hints = {
        flag: "Unsupported or repeated flag", quoting: "Unfinished quote or escape",
        host_path: "Invalid host path", multiple_paths: "Unsupported path combination",
        host_glob: "Wildcard in host name", context: "Invalid grep context range",
        grep_filter: "Invalid grep filter", regexp: "Invalid regular expression",
        include: "Invalid filename filter", glob: "Invalid glob", expansion: "Shell expansion",
        redirect: "Unsupported redirect", conditional: "Conditional operator",
        operands: "Missing or misplaced argument", approval_declined: "Approval declined",
        command_line: "Invalid command line", empty_stage: "Empty pipeline stage",
        pipeline: "Invalid pipeline", shell_operator: "Unsupported shell operator",
        sequence_limit: "Too many commands", pipeline_limit: "Too many stages",
        search: "Incomplete search", access: labels.denied, access_changed: "Access changed",
        arguments: "Invalid arguments", syntax: "Invalid syntax", address: "Invalid path",
        transport: "Connection problem", limit: "Limit reached", execution: "Execution failed",
        unavailable_or_denied: "Unavailable or access denied", unknown: "Unknown outcome"
      };
      const location = {
        validation: "During validation", router: "At the router", transport: "In transit",
        client: "On the client", provider: "At the provider", local: "On the server"
      };
      const label = s => s.replaceAll("_", " ");
      const n = value => value.toLocaleString("en-US");
      const line = element("div", join([day || "Last 7 UTC days", "MCP " + n(totals.mcp),
        "Playground " + n(totals.playground), "All categories and results"]));
      panel.replaceChildren(line);
      if (gaps) panel.append(element("small", "Some observations may be missing."));
      if (!groups.length) {
        panel.append(element("small", "No unsuccessful commands recorded for this period."));
        return;
      }
      const rows = element("div", "", "shell-rows");
      for (const g of groups) {
        const row = element("div", "", "shell-row");
        const who = element("div", g.source === "mcp" ? "External MCP" : "Playground");
        const model = join([g.model !== "unknown" && g.model, g.effort !== "unknown" && "Effort " + g.effort]);
        if (model) who.append(element("small", model));
        const detail = g.construct !== "unknown" && g.construct !== g.category;
        const code = detail ? g.construct : g.category;
        const issue = element("div", hints[code] || labels[code] || label(code));
        issue.append(element("small", join([location[g.stage] || label(g.stage), detail && label(g.category)])));
        const count = element("div", n(g.calls) + " of " + n(g.total) + (g.total === 1 ? " call" : " calls"));
        count.append(element("small", g.corrected || g.failed ?
          join([n(g.corrected) + " corrected", n(g.failed) + " failed again", n(g.unknown) + " unknown"]) :
          "Correction unknown"));
        row.append(element("code", g.verb), who, issue, count);
        rows.append(row);
      }
      panel.append(rows, element("small", "Totals cover the same command, source, model and effort. Unknown model details are omitted. Only explicitly linked corrections count."));
    } catch {
      if (serial === shellTicket) panel.replaceChildren(element("small", "Shell diagnostics unavailable. Reopen to retry."));
    }
  }

  async function refresh(focusId) {
    const serial = ++ticket;
    shellStats();
    const params = new URLSearchParams({day:$("event-day").value, category:$("event-category").value,
      outcome:$("event-result").value, offset});
    try {
      const data = await api("events?" + params);
      if (serial !== ticket) return;
      const records = data.events.map(record);
      $("records").replaceChildren(...records);
      const previous = focusId && records[data.events.findIndex(row => row.id === focusId)];
      if (previous) {
        previous.open = true;
        previous.querySelector("summary").focus({preventScroll:true});
        previous.scrollIntoView({block:"center"});
      }
      if (!data.events.length) $("records").append(element("p",
        "No retained events match these filters. Older totals may predate the journal."));
      $("newer").disabled = offset === 0;
      $("older").disabled = !data.more;
      $("pages").hidden = !offset && !data.more;
      $("range").textContent = data.events.length ? (offset+1) + " – " + (offset+data.events.length) : "";
      if (data.gaps) $("gaps").hidden = false;
    } catch {
      if (serial === ticket) $("records").replaceChildren(element("p", "Events unavailable. Refresh to retry."));
    }
  }

  function open(category="", outcome="", day="") {
    $("event-category").value = category;
    $("event-result").querySelector('[value="denied"]').disabled = category === "protocol";
    $("event-result").value = outcome;
    $("event-day").value = day;
    offset = 0;
    navigate("events");
  }

  function pulse(row) {
    const area = $("routes"), wires = area.querySelector(".wires");
    if (!wires || !$("tracing").checked || reduced.matches || motionCount >= 18) return;
    const paths = [...wires.querySelectorAll("path")];
    const main = paths.find(p => p.dataset.target === "route-server");
    const branch = paths.find(p => row.host && p.dataset.target === row.host);
    const vertical = paths.find(p => p.dataset.target === "route-hosts");
    const destination = [...area.querySelectorAll("button[data-host]")].find(b => b.dataset.host === row.host);
    const leg = destination && (branch || vertical);
    const back = row.stage === "finished";
    const delay = back ? Math.max(0, (row.sent ? 620 : 300) - row.duration) :
      row.stage === "sent" ? 300 : 0;
    const legs = back ? [row.returned && leg,main].filter(Boolean) :
      row.stage === "sent" ? [leg].filter(Boolean) : row.stage === "received" ? [main] : [];
    if (!legs.length || !main) return;
    motionCount++;
    legs.forEach((path, i) => {
      setTimeout(() => {
        if (!wires.isConnected || !$("tracing").checked || reduced.matches) return;
        const ns = "http://www.w3.org/2000/svg";
        const dot = document.createElementNS(ns,"circle");
        dot.setAttribute("class","packet " + (back ? row.outcome : "outbound"));
        dot.setAttribute("r", "5");
        const animation = document.createElementNS(ns, "animateMotion");
        animation.setAttribute("path",path.getAttribute("d"));
        animation.setAttribute("dur","300ms");
        animation.setAttribute("begin","indefinite");
        animation.setAttribute("calcMode","linear");
        animation.setAttribute("keyTimes","0;1");
        animation.setAttribute("keyPoints", back ? "1;0" : "0;1");
        dot.append(animation);
        wires.append(dot);
        animation.beginElement();
        if (destination && path === leg) {
          destination.animate([{boxShadow:"0 0 0 3px var(--accent)"},{boxShadow:"none"}],550);
        }
        setTimeout(() => dot.remove(), 305);
      }, delay + i*300);
    });
    setTimeout(() => motionCount--,delay+legs.length*300);
  }

  function log(row) {
    if (row.stage === "gap") {
      missed = true;
      for (const entry of entries.values()) if (!entry.done) entry.reply.textContent = "← Stream gap · check Events";
      return;
    }
    if (!key || row.key !== key) return;
    pulse(row);
    let entry = entries.get(row.id);
    if (!entry) {
      const block = element("div","");
      const request = element("div","");
      const reply = element("div","… Routing");
      block.append(request,reply);
      $("terminal").prepend(block);
      entry = {request,reply,block, start:stamp(row)};
      entries.set(row.id,entry);
      if (entries.size > 60) {
        const oldest = entries.keys().next().value;
        entries.get(oldest).block.remove();
        entries.delete(oldest);
      }
    }
    entry.request.textContent = entry.start + "  #" + row.id.slice(0,8) + "  → " +
      join([verb(row),hostName(row),tool(row)]);
    if (row.stage === "sent") entry.reply.textContent = "… Awaiting host";
    if (row.stage === "asking") entry.reply.textContent = "… Waiting for approval in chat";
    if (row.stage === "finished") {
      if (row.service && row.returned) {
        const node = [...$("route-hosts").children].find(b => b.dataset.host === row.host);
        const caption = node?.querySelector("small");
        if (caption) {
          if (!caption.dataset.catalog) caption.dataset.catalog = caption.textContent;
          clearTimeout(caption.restore);
          caption.textContent = tool(row);
          caption.classList.add("reported");
          caption.restore = setTimeout(() => {
            caption.textContent = caption.dataset.catalog;
            caption.classList.remove("reported");
          }, 2400);
        }
      }
      entry.reply.textContent = stamp(row) + "  #" + row.id.slice(0,8) + "  ← " + result(row);
      entry.reply.className = row.outcome;
      if (row.host && grant(row)?.hosts.includes(row.host)) {
        const inspect = element("button", row.capture ? "Details" : "History", "inspect");
        bind(inspect, () => navigate("map", undefined, row));
        entry.reply.append(" ", inspect);
      }
      entry.done = true;
    }
    $("log-count").textContent = "· " + entries.size;
  }

  function keyChanged(value) {
    if (key === value) return;
    key = value;
    $("terminal").classList.toggle("idle", !$("tracing").checked);
    entries.clear();
    $("terminal").replaceChildren();
    $("log-count").textContent = "";
    missed = false;
  }
  function stop() {
    stream?.close();
    stream = null;
  }
  function connect() {
    if (stream || view !== "map" || !$("tracing").checked || document.hidden) return;
    $("stream-state").textContent = "Connecting…";
    const source = stream = new EventSource("/admin/stream");
    source.onmessage = event => {
      if (stream !== source) return;
      for (const item of JSON.parse(event.data)) log(item);
      $("stream-state").toggleAttribute("data-offline",missed);
      $("stream-state").textContent = missed ? "Live · gap in stream · see Events" : "Live · UTC";
    };
    source.addEventListener("expired", () => {clear(); location.reload();});
    source.onerror = () => {
      if (source !== stream) return;
      log({stage:"gap"});
      $("stream-state").toggleAttribute("data-offline",true);
      $("stream-state").textContent = "Connection lost · reconnecting…";
      api("state").then(data => {
        if (stream !== source) return;
        if (data.mode !== "admin") { clear(); location.reload(); }
        else if (source.readyState === EventSource.CLOSED) {
          stop();
          setTimeout(connect,3000);
        }
      }).catch(() => {
        if (source === stream && source.readyState === EventSource.CLOSED) {
          stop();
          setTimeout(connect,3000);
        }
      });
    };
  }
  function select(name, data, request) {
    clearTimeout(expiry);
    view = request ? "recorded" : name;
    ticket++;
    state(data);
    $("recorded-route").hidden = !request;
    $("live-map").hidden = Boolean(request);
    if (request) recordedRoute(request);
    else $("recorded-route").replaceChildren();
    if (name === "events") refresh(returnTo);
    returnTo = null;
    if (view === "map") connect();
    else {
      stop();
      keyChanged(null);
      $("tracing").checked = false;
      $("stream-state").textContent = "Tracing off";
      $("stream-state").removeAttribute("data-offline");
    }
  }
  function clear() {
    clearTimeout(expiry);
    view = null;
    ticket++;
    stop();
    keyChanged(null);
    shellTicket++;
    $("shell-stats").open = false;
    $("shell-groups").replaceChildren();
    $("records").replaceChildren();
    $("recorded-route").replaceChildren();
    snapshot = null;
  }
  function init() {
    $("shell-stats").ontoggle = shellStats;
    $("reset-events").onclick = () => open();
    for (const field of ["day","category","result"]) {
      $("event-"+field).onchange = () => {
        const category = $("event-category");
        if (field === "category") $("event-result").value = "";
        if (field === "result" && $("event-result").value && category.value !== "protocol") category.value = "call";
        $("event-result").querySelector('[value="denied"]').disabled = category.value === "protocol";
        offset = 0;
        refresh();
      };
    }
    for (const id of ["older","newer"]) $(id).onclick = () => {
      offset = Math.max(0,offset + (id === "older" ? 50 : -50));
      refresh();
      window.scrollTo(0,0);
    };
    $("tracing").checked = false;
    $("tracing").onchange = () => {
      $("terminal").classList.toggle("idle", !$("tracing").checked);
      if ($("tracing").checked) {
        $("request-log").open = true;
        connect();
      } else {
        stop();
        log({stage:"gap"});
        $("stream-state").textContent = "Tracing off";
        $("routes").querySelectorAll(".packet").forEach(dot => dot.remove());
      }
    };
    document.addEventListener("visibilitychange", () => {
      if (document.hidden && stream) {
        stop();
        log({stage:"gap"});
        $("stream-state").textContent = "Suspended";
      } else connect();
    });
    window.addEventListener("pagehide", stop);
    window.addEventListener("pageshow", e => { if (e.persisted) location.reload(); });
  }
  return {init,select,state,open,keyChanged,refresh,clear,accessLabel,logging};
})();
