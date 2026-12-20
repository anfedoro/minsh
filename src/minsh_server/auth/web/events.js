"use strict";

// Only server-selected metadata enters either view. No command reconstruction or replay.
const activity = (() => {
  let snapshot, view, offset = 0, ticket = 0, stream, paused = false, key;
  let missed = false, motionCount = 0;
  const entries = new Map();
  const labels = {
    responded:"Response sent", rpc_error:"JSON-RPC error", http_error:"Transport error",
    host_error:"Host reported an error", offline:"Host offline", busy:"Host busy",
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
          bind(map, () => ownerConsole.showRoute(row.key, row.host));
          item.append(map);
        }
      }
    } else {
      item.append(element("p",auth ? "Rejected bearer credentials. No key or host was identified." :
        row.kind === "access" ? "Owner permission history · " + row.time : "Host connection · " + row.time));
    }
    return item;
  }

  function accessLabel(target, name) {
    const describe = id => snapshot.keys.find(k => k.id === id)?.label ||
      snapshot.hosts.find(h => h.id === id)?.alias || id;
    return join([describe(target),describe(name)]);
  }

  async function refresh() {
    const serial = ++ticket;
    const params = new URLSearchParams({day:$("event-day").value, category:$("event-category").value,
      outcome:$("event-result").value, offset});
    try {
      const data = await api("events?" + params);
      if (serial !== ticket) return;
      $("records").replaceChildren(...data.events.map(record));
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
    if (!wires || !$("motion").checked || reduced.matches || motionCount >= 18) return;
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
        if (!wires.isConnected || paused || !$("motion").checked || reduced.matches) return;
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
      entry.done = true;
    }
    $("log-count").textContent = "· " + entries.size;
  }

  function keyChanged(value) {
    if (key === value) return;
    key = value;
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
    if (stream || view !== "map" || paused || document.hidden) return;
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
  function select(name, data) {
    view = name;
    ticket++;
    state(data);
    if (name === "events") refresh();
    if (name === "map") connect();
    else {
      stop();
      keyChanged(null);
      paused = false;
      $("pause").textContent = "Pause";
    }
  }
  function clear() {
    view = null;
    ticket++;
    stop();
    keyChanged(null);
    $("records").replaceChildren();
    snapshot = null;
  }
  function init() {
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
    $("pause").onclick = () => {
      paused = !paused;
      $("pause").textContent = paused ? "Resume" : "Pause";
      if (paused) {
        stop();
        log({stage:"gap"});
        $("stream-state").textContent = "Paused";
      } else connect();
    };
    $("motion").checked = !reduced.matches;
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
  return {init,select,state,open,keyChanged,refresh,clear,accessLabel};
})();
