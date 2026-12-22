"use strict";

// Load before the stylesheet so a saved theme also applies to the passkey screen.
const ownerConsole = (() => {
  const root = document.documentElement;
  function preference(key, value) {
    try {
      if (value !== undefined) localStorage.setItem("minsh." + key, value);
      return localStorage.getItem("minsh." + key);
    } catch {
      return null;
    }
  }
  const savedTheme = preference("theme");
  root.dataset.theme = ["light", "dark"].includes(savedTheme) ? savedTheme : "system";
  const phone = matchMedia("(max-width: 720px)");
  const narrow = matchMedia("(max-width: 1000px)");
  const icons = {
    newChat: "M12 5H5a2 2 0 0 0-2 2v12a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-7M17 4l3 3m-11 8 1-4L19 2l3 3-9 9z",
    agent: "M12 3v4m-7 0h14a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V9a2 2 0 0 1 2-2M8 12v2m8-2v2M1 12v3m22-3v3",
    protocol: "M3 7h17l-4-4m5 14H4l4 4M20 7l-4 4M4 17l4-4",
    events: "M3 5h2m4 0h12M3 12h2m4 0h12M3 19h2m4 0h12",
    auth: "M5 10h14v11H5zM8 10V7a4 4 0 1 1 8 0v3M12 14v3",
    overview: "M3 3h7v7H3zM14 3h7v7h-7zM3 14h7v7H3zM14 14h7v7h-7z",
    map: "M3 9h6v6H3zM15 3h6v6h-6zM15 15h6v6h-6zM9 12h3V6h3m-3 6v6h3",
    hosts: "M3 4h18v6H3zM3 14h18v6H3zM6 7h1M6 17h1",
    keys: "M14 14a6 6 0 1 0-4-4L3 17v4h4v-3h3v-2zM16 8h.1",
    security: "M4 12a8 8 0 0 1 16 0M3 16l1-1m16 0v3M7 18c1-3 0-10 5-10s3 7 6 12M12 12l-2 9m3-4 1 4",
    guide: "M12 6C9 4 6 4 2 4v15c4 0 7 0 10 2 3-2 6-2 10-2V4c-4 0-7 0-10 2v15",
    playground: "M9 3h6m-5 0v7L4 19q-1 2 2 2h12q3 0 2-2l-6-9V3M7 15h10",
    chat: "M21 15a3 3 0 0 1-3 3H9l-6 4V6a3 3 0 0 1 3-3h12a3 3 0 0 1 3 3z",
    sliders: "M3 7h3m4 0h11M3 17h11m4 0h3M6 5h4v4H6zM14 15h4v4h-4z",
    reasoning: "M9 17c0-4-4-4-4-9a7 7 0 0 1 14 0c0 5-4 5-4 9H9zM9 20h6m-5 3h4M12 17v-6L9 8m3 3 3-3",
    send: "M12 20V4m-7 7 7-7 7 7",
    download: "M12 3v12m-5-5 5 5 5-5M4 15v5h16v-5",
    replay: "M3 10a9 9 0 1 1 1 7M3 4v6h6",
    menu: "M3 4h18v16H3zM9 4v16",
    calls: "M2 12h5l3-9 4 18 3-9h5",
    denied: "M12 2l8 3v6q0 7-8 11-8-4-8-11V5zM9 12h6",
    error: "M12 3L2 21h20L12 3zM12 9v5m0 3v.2",
    service: "M9 3v5m6-5v5M5 8h14M7 8v4a5 5 0 0 0 10 0V8m-5 9v4",
    folder: "M2 5h8l2 3h10v12H2z",
    tool: "M4 6l6 6-6 6m9 0h7"
  };
  const ns = "http://www.w3.org/2000/svg";
  function svg(tag, attrs) {
    const node = document.createElementNS(ns, tag);
    for (const [k,v] of Object.entries(attrs)) node.setAttribute(k, v);
    return node;
  }
  function icon(name) {
    const node = svg("svg", {viewBox:"0 0 24 24", class:"glyph", "aria-hidden":"true"});
    node.append(svg("path", {d:icons[name]}));
    return node;
  }

  let state, active, selectedHost, timer, observer, series;
  let revision = 0;
  let staleEditors = false;
  const number = value => value.toLocaleString("en-US");
  const hostName = host => host.alias || host.name;
  const total = row => (row.success || 0) + (row.error || 0) + (row.denied || 0);
  const status = h => element("span", h.online ? "Online" : "Offline", "status" + (h.online ? " online" : ""));
  const activeHosts = () => state.hosts.filter(h => h.status === "ACTIVE");

  function layout(expanded) {
    const small = phone.matches;
    $("menu").setAttribute("aria-expanded", String(expanded));
    $("sidebar").hidden = !state || (small && !expanded);
    root.classList.toggle("compact", !small && !expanded);
    if (!expanded && !small) {
      for (const group of document.querySelectorAll("nav details")) group.open = true;
    }
  }
  function resetLayout() {
    const saved = preference("expanded");
    layout(!phone.matches && (saved === null ? !narrow.matches : saved === "true"));
  }

  function metric(name, title, value, note, paired = false) {
    const card = element("button", "", (paired ? "metric " : "panel metric ") + name);
    card.onclick = () => name === "hosts" ? navigate("hosts") :
      activity.open(["auth","protocol"].includes(name) ? name : "call", ["error","denied"].includes(name) ? name : "");
    const label = element("div", title);
    label.prepend(icon(name));
    card.append(label, element("strong", value), element("small", note));
    return card;
  }

  const sum = values => values.reduce((n, value) => n + value, 0);
  const quantity = (n, item) => number(n) + " " + item + (n === 1 ? "" : "s");

  function callTrend(days) {
    const calls = days.map(day => total(day.call));
    const errors = days.map(day => day.call.error || 0);
    const count = sum(calls), failed = sum(errors);
    const period = days.length && days.length < 7 ? "Since " + days[0].label : "Last 7 days";
    const rate = count && failed && failed / count < .001 ? "<0.1%" :
      (count ? failed / count : 0).toLocaleString("en-US", {style:"percent", maximumFractionDigits:1});
    const card = element("div", "", "panel call-trend");
    const failures = metric("error", "Failed calls", number(failed), count ? rate + " of calls" : "No calls", true);
    failures.title = "Includes invalid commands, timeouts and host or server errors. Select to view reasons.";
    card.append(metric("calls", "MCP calls", number(count), period, true), failures);
    addTrend(card, "calls", days, calls, errors);
    return card;
  }

  function trend(name, title, note, days, read) {
    const values = days.map(day => read(day) || 0);
    const card = metric(name, title, number(sum(values)), note);
    addTrend(card, name, days, values);
    return card;
  }

  function addTrend(card, name, days, values, errors) {
    if (days.length < 2 || !values.some(Boolean)) return;
    const peak = Math.max(...values);
    const mean = sum(values) / values.length;
    const peakErrors = errors && Math.max(...errors);
    const summary = errors ? ["Peak " + quantity(peak, "call"), peakErrors ? "Peak " + number(peakErrors) + " failed" : ""] :
      ["Avg " + mean.toLocaleString("en-US", {maximumFractionDigits:1}), "Peak " + number(peak)];
    const stats = element("span", "", "metric-stats");
    const left = element("span", summary[0]), right = element("span", summary[1]);
    stats.append(left, right);

    // Keep dates aligned with the weekly chart, leaving unrecorded days blank.
    const graph = element("span", "", "spark");
    graph.setAttribute("aria-hidden", "true");
    const plot = svg("svg", {viewBox:"0 0 180 44", preserveAspectRatio:"none"});
    graph.append(plot);
    const inset = errors ? 9 : 0;
    const step = (180 - 2 * inset) / 6;
    const first = inset + (7 - days.length) * step;
    const y = value => 37 - 32 * value / peak;
    function path(points) {
      let line = "M" + first + " " + y(points[0]);
      for (let i = 1; i < points.length; i++) {
        const x = first + i * step;
        line += " C" + [x-step+10, y(points[i-1]), x-10, y(points[i]), x, y(points[i])].join(" ");
      }
      return line;
    }
    const id = "fill-" + name;
    const gradient = svg("linearGradient", {id, x1:0, y1:0, x2:0, y2:1});
    gradient.append(svg("stop", {offset:0, "stop-color":"currentColor", "stop-opacity":.24}),
      svg("stop", {offset:1, "stop-color":"currentColor", "stop-opacity":.01}));
    const line = path(values);
    plot.append(gradient, svg("path", {d:line + " V44 H" + first + " Z", fill:"url(#" + id + ")"}));
    if (!errors && mean < peak) plot.append(svg("line", {x1:first, x2:180, y1:y(mean), y2:y(mean),
      stroke:"var(--muted)", "stroke-dasharray":"3 4", opacity:.6}));
    plot.append(svg("path", {d:line, fill:"none", stroke:"currentColor", "stroke-width":1.6,
      "vector-effect":"non-scaling-stroke"}));
    if (peakErrors) {
      plot.append(svg("path", {d:path(errors), fill:"none", stroke:"var(--danger)", "stroke-width":1.6,
        "vector-effect":"non-scaling-stroke"}));
      // Mark small counts without exaggerating their height relative to all calls.
      errors.forEach((value, i) => {
        if (!value) return;
        const label = element("span", number(value), "error-point");
        label.style.left = (first + i * step) / 180 * 100 + "%";
        label.style.top = y(value) / 44 * 100 + "%";
        if (value > peak / 2) label.classList.add("below");
        graph.append(label);
      });
    }
    const marker = svg("line", {y1:0, y2:44, stroke:"currentColor", opacity:0});
    plot.append(marker);
    graph.onpointermove = event => {
      const box = graph.getBoundingClientRect();
      const x = 180 * (event.clientX - box.left) / box.width;
      const index = Math.round((x - first) / step);
      if (!days[index]) return graph.onpointerleave();
      left.textContent = days[index].label + " UTC";
      right.textContent = errors ? quantity(values[index], "call") + " · " + number(errors[index]) + " failed" :
        number(values[index]);
      marker.setAttribute("transform", "translate(" + (first + index * step) + ")");
      marker.setAttribute("opacity", .6);
    };
    graph.onpointerleave = () => {
      left.textContent = summary[0];
      right.textContent = summary[1];
      marker.setAttribute("opacity", 0);
    };
    card.append(stats, graph);
  }

  function connections(hosts) {
    const online = hosts.filter(h => h.online).length;
    const card = metric("hosts", "Hosts online", online + " / " + hosts.length, "Connected now");
    if (!hosts.length) return card;
    const stats = element("span", "", "metric-stats");
    const ratio = online / hosts.length;
    stats.append(element("span", Math.round(100 * ratio) + "%"),
      element("span", hosts.length - online + " offline"));
    const gauge = element("span", "", "host-gauge");
    gauge.setAttribute("aria-hidden", "true");
    const segments = hosts.length <= 12 ? hosts.length : 1;
    for (let i = 0; i < segments; i++) {
      const segment = element("span", "");
      const fill = element("span", "");
      fill.style.width = (segments === 1 ? ratio * 100 : i < online ? 100 : 0) + "%";
      segment.append(fill);
      gauge.append(segment);
    }
    card.append(stats, gauge);
    return card;
  }

  function week() {
    // Host totals predate the journal and overlap with it. Never add the series.
    const start = state.monitor?.started.slice(0,10) || state.today;
    const source = state.daily || {};
    if (!series) series = Object.keys(source).some(id => id < start && total(source[id])) ? "host" : "call";
    return Array.from({length:7}, (_,i) => {
      const date = new Date(state.today + "T00:00:00Z");
      date.setUTCDate(date.getUTCDate() + i - 6);
      const id = date.toISOString().slice(0,10);
      const call = state.monitor?.daily[id] || {};
      const protocol = {success:call.protocol_success, error:call.protocol_error};
      return {id, recorded:id >= start, host:source[id] || {}, call, protocol, label:date.toLocaleDateString("en-GB",
        {month:"short",day:"numeric",timeZone:"UTC"})};
    });
  }

  function chart(days) {
    const start = state.monitor?.started.slice(0,10) || state.today;
    const high = Math.max(1, ...days.map(day => total(day[series])));
    for (const button of document.querySelectorAll("[data-series]")) {
      const name = button.dataset.series;
      const count = days.reduce((sum,d) => sum + total(d[name]),0);
      button.textContent = {host:"Host requests", call:"MCP calls", protocol:"Protocol"}[name] + " · " + number(count);
      button.setAttribute("aria-pressed", String(name === series));
      button.onclick = () => { series = name; chart(days); };
    }
    const host = series === "host";
    $("window").textContent = "7 days · UTC" + (host ? " · Host totals" :
      start >= days[0].id ? " · Since " + start : "");
    $("chart").replaceChildren(...days.map(day => {
      const {id,label} = day, stats = day[series];
      const bar = element("button", "", "day");
      const description = id + " · " + number(stats.success || 0) + " succeeded · " +
        number(stats.denied || 0) + " denied · " + number(stats.error || 0) + " failed";
      bar.setAttribute("aria-label", description);
      const plot = svg("svg", {viewBox:"0 0 30 100", preserveAspectRatio:"none", "aria-hidden":"true"});
      let y = 100;
      for (const result of ["success","denied","error"]) {
        const height = 100 * (stats[result] || 0) / high;
        y -= height;
        plot.append(svg("rect", {x:0, y, width:30, height, class:result}));
      }
      bar.disabled = !host && !day.recorded;
      bar.append(element("span", bar.disabled ? "—" : number(total(stats))), plot, element("small", label));
      if (bar.disabled) bar.setAttribute("aria-label", id + " · No monitoring data");
      else {
        const tip = element("span", description + (host ? " · Daily host totals" : " · View events →"), "day-tip");
        tip.setAttribute("role", "tooltip");
        bar.append(tip);
        bar.onclick = () => host ? bar.focus() : activity.open(series, "", id);
      }
      return bar;
    }));
  }

  function overview() {
    const days = week();
    const recorded = days.filter(day => day.recorded);
    const protocolErrors = recorded.reduce((n, d) => n + (d.protocol.error || 0), 0);
    const hosts = activeHosts();
    $("metrics").replaceChildren(
      callTrend(recorded),
      trend("denied", "Denied", "Access checks", recorded, d => d.call.denied),
      trend("protocol", "Protocol", quantity(protocolErrors, "protocol error"), recorded, d => total(d.protocol)),
      trend("auth", "Failed auth", "API key checks", recorded, d => d.call.auth),
      connections(hosts)
    );
    chart(days);
    const hostList = $("recent-hosts");
    hostList.replaceChildren();
    for (const h of hosts.sort((a,b) => total(b.usage)-total(a.usage)).slice(0,3)) {
      const row = element("div", "", "summary-row");
      const title = element("div", hostName(h));
      title.append(element("small", number(total(h.usage)) + " requests · 7 days"));
      row.append(icon("hosts"), title, status(h));
      hostList.append(row);
    }
    if (!hosts.length) hostList.append(element("p", "Connect your first host under Hosts."));
    const changes = $("recent-changes");
    changes.replaceChildren();
    for (const change of state.history.slice(0,3)) {
      const row = element("div", "", "summary-row");
      const title = element("div", change.action.replaceAll("-", " "));
      title.append(element("small", activity.accessLabel(change.target,change.host)));
      row.append(title, element("small", new Date(change.created).toLocaleString()));
      changes.append(row);
    }
    if (!state.history.length) changes.append(element("p", "No access changes yet."));
  }

  function drawRoutes() {
    const area = $("routes");
    const wires = area.querySelector("svg.wires");
    if (!wires || !area.offsetWidth) return;
    const rect = area.getBoundingClientRect();
    const vertical = getComputedStyle(area).flexDirection === "column";
    const edges = [];
    function connect(a, b, offline) {
      const from = a.getBoundingClientRect(), to = b.getBoundingClientRect();
      const x = (vertical ? from.left + from.width/2 : from.right) - rect.left;
      const y = (vertical ? from.bottom : from.top + from.height/2) - rect.top;
      const u = (vertical ? to.left + to.width/2 : to.left) - rect.left;
      const v = (vertical ? to.top : to.top + to.height/2) - rect.top;
      const midX = (x+u)/2, midY = (y+v)/2;
      const control = vertical ? [x,midY,u,midY] : [midX,y,midX,v];
      const d = "M" + x + " " + y + " C" + control.join(" ") + " " + u + " " + v;
      edges.push(svg("path", {d, class:offline ? "offline" : "", "data-target":b.dataset.host || b.id}));
    }
    const server = $("route-server");
    connect($("route-key"), server, false);
    if (vertical && $("route-hosts").querySelector("button")) connect(server, $("route-hosts"), false);
    else for (const h of $("route-hosts").querySelectorAll("button")) connect(server, h, h.classList.contains("offline"));
    wires.replaceChildren(...edges);
  }

  function routeDetail(host, key) {
    activity.logging($("logging"), {key:key.id, host:host.id});
    const custom = Object.hasOwn(key.rules, host.id);
    const panel = $("route-detail");
    panel.replaceChildren();
    const heading = element("div", "", "split");
    heading.append(element("h3", hostName(host)), element("span", custom ? "Custom access" : "Default service settings", "badge"));
    panel.append(heading);
    panel.append(element("small", key.trusted_hosts.includes(host.id) ?
      "Trusted for Ask confirmations" : "Ask confirmations disabled for this key"));
    for (const [name, pin] of Object.entries(key.trusted_mcp?.[host.id] || {})) {
      const active = host.inventory?.resources.some(item => item.path === name && item.provider_id === pin);
      panel.append(element("small", name + (active ? " · Trusted" : " · Trust paused")));
    }
    if (custom) {
      const rules = Object.entries(key.rules[host.id]);
      const list = element("details", "", "activity");
      list.append(element("summary", "Key rules · " + rules.length));
      for (const [path, value] of rules) {
        const row = element("div", "", "summary-row");
        row.append(element("code", path), element("span", value === "x" || value === "auto-x" ? "Allow" :
          value === "ask" || value === "auto-ask" ? "Ask" :
          value === "auto-safe" ? "Default · Allow" : value === "auto-unsafe" ? "Default · Ask" : value || "Deny"));
        list.append(row);
      }
      if (!rules.length) list.append(element("p", "No resources granted."));
      panel.append(list);
    }
    panel.append(element("small", "The host catalog below includes resources this key may not use."));
    const inventory = inventoryPanel(host);
    inventory.open = true;
    panel.append(inventory);
  }

  function routes() {
    const select = $("map-key");
    const previous = select.value;
    select.replaceChildren(...state.keys.map(key => new Option(key.label, key.id)));
    if (state.keys.some(k => k.id === previous)) select.value = previous;
    const key = state.keys.find(k => k.id === select.value);
    activity.keyChanged(select.value);
    const area = $("routes");
    observer?.disconnect();
    area.replaceChildren();
    $("route-detail").replaceChildren();
    $("logging").replaceChildren();
    select.disabled = !key;
    $("edit-access").textContent = key ? "Edit access" : "Create a key";
    const hosts = key ? activeHosts().filter(h => key.hosts.includes(h.id)) : [];
    if (!key) {
      select.append(new Option("No active keys", ""));
      area.append(element("p", "Create a key to inspect assignments."));
      return;
    }
    const source = element("div", "", "node");
    source.id = "route-key";
    source.append(icon("agent"), element("strong", key.agent_name || "AI Agent"), element("small", "API key · " + key.label));
    const server = element("div", "", "node server");
    server.id = "route-server";
    server.append(icon("tool"), element("strong", "MINSH"), element("code", "/mcp"));
    const targets = element("div", "");
    targets.id = "route-hosts";
    if (!hosts.length) targets.append(element("p", "No hosts assigned to this key."));
    if (!hosts.some(h => h.id === selectedHost)) selectedHost = hosts[0]?.id;
    for (const host of hosts) {
      const btn = element("button", "", "node" + (host.online ? "" : " offline"));
      btn.dataset.host = host.id;
      const mounts = host.inventory?.resources?.filter(r => ["filesystem","mcp"].includes(r.kind));
      const names = mounts?.slice(0,3).map(r => r.path).join(" · ");
      btn.append(element("strong", hostName(host)), status(host),
        element("small", host.inventory?.truncated ? "Partial catalog" : names ?
          names + (mounts.length > 3 ? " +" + (mounts.length - 3) : "") :
          mounts ? "No shared resources" : "Catalog unavailable"));
      function choose() {
        selectedHost = host.id;
        for (const node of targets.children) node.setAttribute("aria-pressed", String(node === btn));
        routeDetail(host, key);
      }
      targets.append(btn);
      btn.setAttribute("aria-pressed", String(host.id === selectedHost));
      if (host.id === selectedHost) routeDetail(host, key);
      btn.addEventListener("click", choose);
    }
    area.append(svg("svg", {class:"wires","aria-hidden":"true"}),source,server,targets);
    observer = new ResizeObserver(drawRoutes);
    observer.observe(area);
    observer.observe(targets);
    drawRoutes();
  }
  function updated() {
    $("updated").textContent = "Updated " + new Date().toLocaleTimeString();
  }

  // Background refresh never rebuilds an open grant editor or passkey form.
  async function sync() {
    const ticket = ++revision;
    try {
      const next = await api("state");
      if (ticket !== revision) return;
      if (next.mode !== "admin") return location.reload();
      const different = JSON.stringify(next) !== JSON.stringify(state);
      const routeState = s => JSON.stringify([s.hosts.map(({usage,services,...h}) => h),
        s.keys.map(({used,...k}) => k)]);
      const redraw = active === "map" && routeState(next) !== routeState(state);
      state = next;
      activity.state(state);
      if (active === "events") activity.refresh();
      if (different) {
        staleEditors = true;
        if (active === "overview") overview();
        if (redraw) routes();
      }
      updated();
    } catch {
      if (ticket === revision && !$("updated").textContent.startsWith("Stale")) {
        $("updated").textContent = "Stale · " + $("updated").textContent;
      }
    }
  }

  function selected(name, request) {
    active = name;
    clearInterval(timer);
    revision++;
    observer?.disconnect();
    if (phone.matches) layout(false);
    const monitor = ["overview","map"].includes(name) && !request;
    $("monitor-controls").hidden = !monitor && name !== "events";
    playground.select(name, state);
    activity.select(name, state, request);
    if (request) return;
    if (name === "overview") overview();
    if (name === "map") routes();
    if (monitor) timer = setInterval(() => {
      if (!document.hidden) sync();
    }, 30000);
  }

  function update(data) {
    const initial = !state;
    state = data;
    staleEditors = false;
    revision++;
    $("menu").hidden = !state;
    $("endpoint-bar").hidden = !state;
    root.classList.toggle("signed-in", !!state);
    if (!data) {
      playground.clear();
      activity.clear();
      clearInterval(timer);
      $("sidebar").hidden = true;
      return;
    }
    $("version").textContent = "v" + data.version;
    if (initial) resetLayout();
    updated();
  }

  function init() {
    playground.init();
    activity.init();
    function placeEndpoint() {
      if (narrow.matches) $("narrow-endpoint").append($("endpoint-bar"));
      else $("version").after($("endpoint-bar"));
    }
    placeEndpoint();
    narrow.addEventListener("change", placeEndpoint);
    $("theme").value = root.dataset.theme;
    $("theme").onchange = () => {
      preference("theme", $("theme").value);
      root.dataset.theme = $("theme").value;
    };
    for (const button of document.querySelectorAll("nav button")) {
      const name = button.textContent;
      button.setAttribute("aria-label", name);
      button.replaceChildren(icon(button.dataset.section), element("span", name));
    }
    $("menu").append(icon("menu"));
    $("menu").onclick = () => {
      const open = $("menu").getAttribute("aria-expanded") !== "true";
      if (!phone.matches) preference("expanded", String(open));
      layout(open);
    };
    phone.addEventListener("change", resetLayout);
    narrow.addEventListener("change", resetLayout);
    document.addEventListener("keydown", event => {
      if (event.key === "Escape" && phone.matches && !$("sidebar").hidden) {
        layout(false);
        $("menu").focus();
      }
    });
    for (const button of document.querySelectorAll("[data-open]")) {
      bind(button, async () => {
        await navigate("hosts");
        if (button.dataset.open === "history") {
          $("change-log").open = true;
          $("change-log").scrollIntoView();
        }
      });
    }
    $("map-key").onchange = routes;
    bind($("edit-access"), () => navigate("keys", $("map-key").value));
    bind($("sync"), sync);
  }

  async function showRoute(key, host) {
    selectedHost = host;
    await navigate("map");
    $("map-key").value = key;
    selectedHost = host;
    routes();
  }
  return {init, update, selected, showRoute, icon, status, preference, needsRefresh: name => staleEditors && ["hosts","keys","security"].includes(name)};
})();
