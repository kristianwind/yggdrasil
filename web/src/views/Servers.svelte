<script>
  import { onMount, onDestroy } from "svelte";
  import { api, wsURL } from "../lib/api.js";
  import { livePoll } from "../lib/livePoll.js";
  import { toast } from "../lib/toast.js";
  import { navigate, route } from "../lib/router.js";
  import { get } from "svelte/store";
  import { user } from "../lib/auth.js";
  import { profile, terms, groupByKind } from "../lib/profile.js";
  import { confirmDialog } from "../lib/dialog.js";
  import VarForm from "../components/VarForm.svelte";
  import MiniSpark from "../components/MiniSpark.svelte";

  // can(server, perm) — the API attaches each server's effective `perms` for the
  // caller (admins get all). Lets a delegated user see only the actions they hold.
  const can = (s, p) => s?.perms?.includes(p) ?? false;

  let servers = $state([]);
  let realms = $state([]);
  let gameskills = $state([]);
  let backupTargets = $state([]);
  let crashes = $state({}); // server_id -> unexpected-exit count in the last 24h
  let miniMetrics = $state({}); // server_id -> recent CPU series for the inline sparkline
  let loading = $state(true);
  let stopPolling;

  // Pull a server directly from another panel (admin only).
  //
  // This exists because uploading a bundle can't work behind a tunnel: an export
  // streams fine, but an upload is a request body and Cloudflare caps those at
  // 100 MB, while a real server's data dir is gigabytes. Pulling turns the
  // transfer into a large response, which nothing caps, and keeps the browser
  // out of the data path — it only starts the transfer and waits for the result.
  let pullOpen = $state(false);
  let pull = $state({ url: "", token: "" });
  // Saved connections. The token is never sent back by the API — a saved one is
  // used by id, and the field stays empty unless you are replacing it.
  let saved = $state([]);
  let savedID = $state("");   // "" = type an address by hand
  let saveThis = $state(false);
  let saveName = $state("");
  let pullList = $state(null); // null = not listed yet
  let pullBusy = $state(false);
  let pullingID = $state("");

  async function loadSavedPanels() {
    try {
      saved = await api.get("/panel/remotes");
    } catch {
      saved = []; // not an admin, or none saved yet — the form still works by hand
    }
  }

  // What every remote call sends: a saved connection by id, or an address and a
  // token typed here. A token typed alongside a saved connection overrides it
  // for this request without being stored.
  function remoteArgs() {
    return savedID
      ? { remote_id: savedID, token: pull.token.trim() }
      : { url: pull.url.trim(), token: pull.token.trim() };
  }

  async function listRemote() {
    if (!savedID && (!pull.url.trim() || !pull.token.trim()))
      return toast("Address and token are required", "warn");
    pullBusy = true;
    try {
      pullList = await api.post("/panel/remote/servers", remoteArgs());
      if (saveThis && !savedID) {
        // Only after the connection has been proven to work — saving one that
        // does not is how a broken entry becomes permanent.
        try {
          await api.post("/panel/remotes", {
            name: saveName.trim() || pull.url.trim(),
            url: pull.url.trim(),
            token: pull.token.trim(),
          });
          await loadSavedPanels();
          toast("Connection saved — pick it from the list next time", "success");
        } catch (e) {
          toast("Listed the servers, but could not save the connection: " + e.message, "warn");
        }
      }
      if (!pullList.length) toast("That panel has no servers", "info");
    } catch (e) {
      pullList = null;
      toast(e.message, "error");
    } finally {
      pullBusy = false;
    }
  }

  async function pullServer(rs) {
    if (
      !(await confirmDialog({
        title: `Import “${rs.name}”`,
        body: "The whole data directory is copied over the network — this can take a while for a large server. Leave this page open.",
        confirmText: "Import",
      }))
    )
      return;
    pullingID = rs.id;
    try {
      const started = await api.post("/panel/remote/import", { ...remoteArgs(), server_id: rs.id });
      // The pull now answers immediately with a job and copies in the
      // background — a multi-gigabyte site used to die on whatever timeout sat
      // between the browser and the panel (a Cloudflare 524, typically) while
      // the transfer itself was running fine.
      const r = await followTransfer(started.job_id, rs.name);
      if (!r) return;
      if (r.ports_changed?.length) {
        toast(
          `Imported “${r.name}”, but ${r.ports_changed.length} port(s) were already in use and moved: ${r.ports_changed.join(", ")}. The tunnel rule is rebuilt from this panel's own port, so there is nothing to repoint unless you forward ports by hand.`,
          "warn",
          10000,
        );
      } else {
        toast(`Imported “${r.name}” — ports preserved. Set it up under Settings, then Start.`, "success");
      }
      if (r.hostnames_dropped?.length) {
        toast(
          `${r.hostnames_dropped.join(", ")} — already used by another server here, so ${r.hostnames_dropped.length > 1 ? "they were" : "it was"} not copied.`,
          "warn",
          10000,
        );
      }
      // The copy holds the hostnames but does not serve them: the source still
      // does, and its DNS still points there. Offer the handover as its own step,
      // so the operator can check the copy first and hand over when ready.
      handover = { targetID: r.id, name: r.name, sourceID: rs.id };
      await load();
    } catch (e) {
      toast(e.message, "error");
    } finally {
      pullingID = "";
    }
  }

  // --- Following a pull --------------------------------------------------------
  let progress = $state(null); // { name, lines: [], bytes }

  // Progress streams over the same WebSocket machinery the install log uses, and
  // the job is polled alongside it. Two channels on purpose: the socket is the
  // running commentary, the poll is the answer — if the socket drops on a flaky
  // link the transfer still finishes and we still learn how it went.
  async function followTransfer(jobID, name) {
    progress = { name, lines: [], bytes: 0 };
    let ws = null;
    try {
      ws = new WebSocket(wsURL(`/panel/transfers/${jobID}/log`));
      ws.onmessage = (ev) => {
        progress = { ...progress, lines: [...progress.lines.slice(-200), ev.data] };
      };
    } catch {
      // No stream is survivable; the poll below is what decides the outcome.
    }
    try {
      for (;;) {
        await new Promise((r) => setTimeout(r, 2000));
        const job = await api.get(`/panel/transfers/${jobID}`);
        progress = { ...progress, bytes: job.bytes || 0 };
        if (job.status === "running") continue;
        if (job.status === "failed") {
          toast(`${name}: ${job.error}`, "error", 12000);
          return null;
        }
        return job.result || {};
      }
    } catch (e) {
      toast(`Lost track of the transfer: ${e.message}. It may still be running — check the Servers list.`, "warn", 12000);
      return null;
    } finally {
      try { ws && ws.close(); } catch { /* already gone */ }
      progress = null;
    }
  }

  // --- Hostname handover -----------------------------------------------------
  // Claiming a hostname the source still holds cannot work and half-succeeds if
  // tried: EnsureDNS refuses a CNAME pointing at another tunnel, so the ingress
  // rule lands here while DNS stays there, and the only trace is a line in the
  // panel log. The source therefore releases first, and the API refuses to claim
  // if that release did not happen.
  let handover = $state(null); // { targetID, name, sourceID }
  let handoverBusy = $state(false);

  async function takeOverDomains() {
    const h = handover;
    if (
      !(await confirmDialog({
        title: `Move ${h.name}'s domains to this panel`,
        body:
          "The source panel gives up its tunnel rules and DNS records for this server, then this panel creates its own. " +
          "The site is unreachable for the few seconds in between, and the copy here starts serving it. " +
          "The source keeps running — stop it yourself once you are happy.",
        confirmText: "Hand over",
      }))
    )
      return;
    handoverBusy = true;
    try {
      const r = await api.post(`/servers/${h.targetID}/takeover-domains`, {
        ...remoteArgs(),
        source_server_id: h.sourceID,
      });
      toast(
        r.claimed?.length
          ? `${r.claimed.join(", ")} now served from this panel.`
          : `Released on the source. Start the server here to publish its hostnames.`,
        "success",
        8000,
      );
      handover = null;
      await load();
    } catch (e) {
      toast(e.message, "error", 12000);
    } finally {
      handoverBusy = false;
    }
  }

  // Import a server bundle exported from another panel (admin only).
  let importFile = $state(null);
  let importing = $state(false);
  async function importServer(e) {
    const f = e.target.files?.[0];
    e.target.value = ""; // allow re-picking the same file
    if (!f) return;
    importing = true;
    try {
      // The endpoint reads a raw gzip stream, so send the file directly rather
      // than through api.post (which would JSON-encode it).
      const resp = await api.raw("/servers/import", {
        method: "POST",
        headers: { "Content-Type": "application/gzip" },
        body: f,
      });
      if (!resp.ok) {
        const e = await resp.json().catch(() => ({}));
        throw new Error(e.error || "Import failed");
      }
      const r = await resp.json();
      if (r.ports_changed?.length) {
        // Some ports collided on this panel and were reassigned — the operator must
        // repoint just these in their forwarding (NPM/tunnel/DNS).
        toast(
          `Imported “${r.name}”, but ${r.ports_changed.length} port(s) were already in use and moved: ${r.ports_changed.join(", ")}. Update your forwarding for these.`,
          "warn",
          10000,
        );
      } else {
        toast(`Imported “${r.name}” — ports preserved. Set it up under Settings, then Start.`, "success");
      }
      navigate(`/servers/${r.id}`);
    } catch (err) {
      toast(err.message || "Import failed", "error");
    } finally {
      importing = false;
    }
  }

  // View mode (grid cards vs. compact table), remembered per browser.
  let view = $state(localStorage.getItem("ygg_servers_view") || "grid");
  function setView(v) {
    view = v;
    localStorage.setItem("ygg_servers_view", v);
  }
  // The compact table is unusable on a phone — force the card grid on narrow
  // screens regardless of the saved preference (and hide the toggle there).
  let isMobile = $state(false);
  const effectiveView = $derived(isMobile ? "grid" : view);

  // Sort order within each group, remembered per browser. Status sorts by a
  // usefulness rank (running first) rather than alphabetically.
  let sortKey = $state(localStorage.getItem("ygg_servers_sortkey") || "name");
  let sortDir = $state(localStorage.getItem("ygg_servers_sortdir") || "asc");
  function setSort(key) {
    if (sortKey === key) {
      sortDir = sortDir === "asc" ? "desc" : "asc";
    } else {
      sortKey = key;
      sortDir = "asc";
    }
    localStorage.setItem("ygg_servers_sortkey", sortKey);
    localStorage.setItem("ygg_servers_sortdir", sortDir);
  }
  const sortArrow = (key) => (sortKey === key ? (sortDir === "asc" ? " ▲" : " ▼") : "");
  // A rune updates itself from the catalog, but a running container keeps the
  // startup script, env and mounts it was created with until the server is
  // restarted. Without saying so, a rune fix that is published but not yet in
  // effect looks exactly like one that didn't work — which has already led to a
  // fixed rune being reported as still broken. 0 = created before this was
  // tracked, so say nothing rather than guess.
  const runeStale = (s) =>
    s.rune_version_applied > 0 && s.rune_version > 0 && s.rune_version_applied < s.rune_version;

  const statusRank = { running: 0, starting: 1, stopping: 2, stopped: 3 };
  function sortServers(list) {
    const dir = sortDir === "asc" ? 1 : -1;
    return [...list].sort((a, b) => {
      let av, bv;
      if (sortKey === "status") {
        av = statusRank[a.status] ?? 9;
        bv = statusRank[b.status] ?? 9;
      } else if (sortKey === "rune") {
        av = (a.gameskill_id || "").toLowerCase();
        bv = (b.gameskill_id || "").toLowerCase();
      } else {
        av = (a.name || "").toLowerCase();
        bv = (b.name || "").toLowerCase();
      }
      if (av < bv) return -dir;
      if (av > bv) return dir;
      return (a.name || "").localeCompare(b.name || ""); // stable tiebreak by name
    });
  }

  // Create modal state
  let showCreate = $state(false);
  let selectedSkill = $state(null);
  let skillDetail = $state(null);
  let form = $state({ name: "", env: {}, cpu_percent: 0, memory_mb: 0, subdomain: "", realm_id: "", autostart: true, ports: {} });
  let creating = $state(false);

  // External reachability per server (id -> {reachable,...}), for the at-a-glance
  // "online from outside" indicator. Probed in parallel for running servers.
  let reach = $state({});
  async function loadReach() {
    const running = servers.filter((s) => s.status === "running" || s.status === "starting");
    await Promise.all(
      running.map(async (s) => {
        const r = await api.get(`/servers/${s.id}/reachability`).catch(() => null);
        if (r) reach = { ...reach, [s.id]: r };
      }),
    );
  }

  // refreshStatuses updates just the status of each row, so the list stops
  // showing whatever was true when it was opened — a server that finishes
  // starting, crashes, or is stopped from another tab now changes here on its
  // own. Deliberately narrower than load(): that one refetches realms, runes,
  // backup targets, crash summaries, sparklines and reachability, and toasts on
  // failure, none of which should happen every few seconds.
  async function refreshStatuses() {
    const fresh = await api.get("/servers");
    if (!Array.isArray(fresh)) return;
    const next = new Map(fresh.map((s) => [s.id, s]));
    // Only touch the array when something actually moved, so the list isn't
    // re-rendered (and any sort/filter work redone) on every quiet tick.
    let changed = fresh.length !== servers.length;
    if (!changed) {
      changed = servers.some((s) => {
        const f = next.get(s.id);
        return !f || f.status !== s.status || f.install_status !== s.install_status;
      });
    }
    if (!changed) return;
    // A server appearing or disappearing is a structural change (created or
    // deleted elsewhere), and the row needs the fields only load() fetches.
    if (fresh.length !== servers.length) {
      await load(true);
      return;
    }
    servers = servers.map((s) => {
      const f = next.get(s.id);
      return f ? { ...s, status: f.status, install_status: f.install_status, installed: f.installed } : s;
    });
  }

  // quiet skips the loading flag. The spinner replaces the whole list, which is
  // right on first paint and wrong for a background refresh — a poll that found
  // a new server would otherwise blank the page for a moment every time.
  async function load(quiet = false) {
    if (!quiet) loading = true;
    try {
      [servers, realms, gameskills, backupTargets, crashes] = await Promise.all([
        api.get("/servers"),
        api.get("/realms"),
        api.get("/gameskills"),
        api.get("/backup/targets").catch(() => []), // admin-only; [] for delegates
        api.get("/crashes/summary").catch(() => ({})), // flapping badges; {} if unavailable
      ]);
      api.get("/fleet/metrics").then((m) => (miniMetrics = m || {})).catch(() => (miniMetrics = {})); // inline sparklines
      loadReach();
    } catch (e) {
      toast(e.message, "error");
    } finally {
      loading = false;
    }
  }
  onMount(async () => {
    const mq = window.matchMedia("(max-width: 639px)");
    isMobile = mq.matches;
    mq.addEventListener("change", (e) => (isMobile = e.matches));
    await load();
    // Opened from a "+ New Server" button (#/servers?new=1) or a rune's "Create
    // server" button (#/servers?new=<runeId>): launch the create modal pre-selected
    // on that rune, then drop the param so a refresh doesn't re-open it.
    const newParam = get(route).query.get("new");
    if (newParam && gameskills.length > 0) {
      await openCreate(newParam === "1" ? null : newParam);
      navigate("/servers");
    }
    // 5s rather than the detail view's 4s: this is one request for the whole
    // fleet and nobody watches a list as closely as the server they just acted on.
    stopPolling = livePoll(refreshStatuses, 5000);
  });
  onDestroy(() => stopPolling?.());

  // Group servers by realm name for display.
  // Filters: a tag filter (click a tag) + a free-text search over name/rune/tags.
  let tagFilter = $state("");
  let search = $state("");
  let allTags = $derived.by(() => {
    const set = new Set();
    for (const s of servers) for (const t of s.tags || []) set.add(t);
    return [...set].sort();
  });

  function matchesFilters(s) {
    if (tagFilter && !(s.tags || []).includes(tagFilter)) return false;
    const q = search.trim().toLowerCase();
    if (!q) return true;
    return (
      s.name.toLowerCase().includes(q) ||
      (s.gameskill_id || "").toLowerCase().includes(q) ||
      (s.tags || []).some((t) => t.includes(q))
    );
  }

  // Groups in the admin-defined realm order (realms arrive sorted by sort_order),
  // each carrying its server-side collapsed state; unrealmed servers go last.
  let groups = $derived.by(() => {
    const byRealm = {};
    const ungrouped = [];
    const realmIds = new Set(realms.map((r) => r.id));
    for (const s of servers) {
      if (!matchesFilters(s)) continue;
      if (s.realm_id && realmIds.has(s.realm_id)) (byRealm[s.realm_id] ||= []).push(s);
      else ungrouped.push(s);
    }
    const out = [];
    for (const r of realms) {
      const list = byRealm[r.id];
      if (list?.length) out.push({ id: r.id, name: r.name, collapsed: !!r.collapsed, list: sortServers(list) });
    }
    if (ungrouped.length) out.push({ id: null, name: "Ungrouped", collapsed: false, list: sortServers(ungrouped) });
    return out;
  });

  // Fold a realm group. Persisted server-side so it carries across devices; the
  // local realms state is updated optimistically so the fold is instant.
  async function toggleRealmCollapse(grp) {
    if (grp.id == null) return; // "Ungrouped" isn't a real realm
    const next = !grp.collapsed;
    realms = realms.map((r) => (r.id === grp.id ? { ...r, collapsed: next } : r));
    try {
      await api.put(`/realms/${grp.id}/collapsed`, { collapsed: next });
    } catch {
      /* revert on failure */
      realms = realms.map((r) => (r.id === grp.id ? { ...r, collapsed: !next } : r));
    }
  }

  // The caller's create-scopes from /auth/me. Create permission is a function of
  // (realm × rune): global = any realm/rune; a realm grant = any rune in that
  // realm; a gameskill grant = that rune in any realm.
  let createScope = $derived($user?.create || { global: false, realms: [], gameskills: [] });

  // Realms the user may target. Global/gameskill creators can place into any realm
  // (gameskill grants are realm-agnostic) and into "no realm"; a realm-only creator
  // is limited to their realms and can't create unrealmed (a realm grant needs a match).
  let createRealmOptions = $derived.by(() => {
    const c = createScope;
    const anyRealm = c.global || (c.gameskills?.length > 0);
    const ids = anyRealm ? realms.map((r) => r.id) : c.realms || [];
    return { allowNoRealm: anyRealm, realms: realms.filter((r) => ids.includes(r.id)) };
  });

  // Runes creatable for the chosen realm: a realm the user owns (or global) unlocks
  // every rune; otherwise only their gameskill-creatable runes (g.creatable).
  function runesForRealm(realmId) {
    const c = createScope;
    if (c.global || (realmId && (c.realms || []).includes(realmId))) return gameskills;
    return gameskills.filter((g) => g.creatable);
  }
  let availableSkills = $derived(runesForRealm(form.realm_id));
  // The picker lists the panel's own kind first (apps before games on an apps
  // panel), and preselects from it. Nothing is left out.
  let skillGroups = $derived(groupByKind(availableSkills, $profile));

  function openCreate(preselectId) {
    if (!$user?.can_create) return toast("You don't have permission to create servers", "warn");
    const ro = createRealmOptions;
    const realmId = ro.allowNoRealm ? "" : ro.realms[0]?.id || "";
    const skills = runesForRealm(realmId);
    if (skills.length === 0) return toast("No runes available with your permissions", "warn");
    form = { name: "", env: {}, cpu_percent: 0, memory_mb: 0, subdomain: "", realm_id: realmId, autostart: true, ports: {} };
    // preselectId is a rune id when opened from a "Create server" button; when the
    // handler is wired straight to onclick it's a click Event — ignore non-strings.
    selectedSkill =
      typeof preselectId === "string" && skills.some((g) => g.id === preselectId)
        ? preselectId
        : groupByKind(skills, $profile)[0].runes[0].id;
    // Open the modal synchronously (in the click frame) so Svelte flushes it, THEN
    // load the rune's variables — fetching first and setting showCreate after the
    // await left the modal stuck closed. VarForm fills in once skillDetail loads.
    skillDetail = null;
    showCreate = true;
    loadSkill();
  }

  // When the realm changes, keep the selected rune valid for that realm.
  async function onRealmChange() {
    const skills = runesForRealm(form.realm_id);
    if (!skills.some((g) => g.id === selectedSkill)) {
      selectedSkill = skills[0]?.id || null;
      await loadSkill();
    }
  }
  async function loadSkill() {
    if (!selectedSkill) return;
    try {
      skillDetail = await api.get(`/gameskills/${selectedSkill}`);
    } catch (e) {
      toast(e.message, "error");
    }
  }

  // Drop blank/invalid entries so the server only sees explicit port choices.
  function cleanPorts(ports) {
    const out = {};
    for (const [name, v] of Object.entries(ports || {})) {
      const n = parseInt(v, 10);
      if (n > 0) out[name] = n;
    }
    return out;
  }

  async function create() {
    if (!form.name) return toast("Name is required", "warn");
    creating = true;
    try {
      const env = {};
      for (const [k, v] of Object.entries(form.env)) env[k] = String(v);
      const res = await api.post("/servers", {
        name: form.name,
        gameskill_id: selectedSkill,
        realm_id: form.realm_id || "",
        env,
        cpu_percent: Number(form.cpu_percent) || 0,
        memory_mb: Number(form.memory_mb) || 0,
        subdomain: form.subdomain || "",
        autostart: !!form.autostart,
        ports: cleanPorts(form.ports),
      });
      toast("Server created", "success");
      showCreate = false;
      navigate(`/servers/${res.id}`);
    } catch (e) {
      toast(e.message, "error");
    } finally {
      creating = false;
    }
  }

  // Same guard as the server page: a stop or a restart acts immediately, and here
  // the buttons repeat down a list of rows/cards where the wrong one is a row
  // away. Start is left alone.
  async function action(s, verb) {
    if ($user?.confirm_actions !== false && verb !== "start") {
      const ok = await confirmDialog({
        title: verb === "stop" ? "Stop server" : "Restart server",
        body:
          verb === "stop"
            ? `${s.name} — stopped now. Anyone connected is disconnected immediately.`
            : `${s.name} — restarted now, with no warning to anyone connected.`,
        confirmText: verb === "stop" ? "Stop" : "Restart",
      });
      if (!ok) return;
    }
    try {
      await api.post(`/servers/${s.id}/${verb}`);
      toast(`${s.name}: ${verb}`, "success");
      await load();
    } catch (e) {
      toast(e.message, "error");
    }
  }

  // --- Bulk selection + actions ---
  // Operates on the currently-visible (tag-filtered) servers the caller can control.
  let visibleServers = $derived(servers.filter(matchesFilters));
  let controllable = $derived(visibleServers.filter((s) => can(s, "server.control")));
  let selected = $state(new Set());
  let bulkBusy = $state(false);
  function toggleSel(id) {
    const n = new Set(selected);
    n.has(id) ? n.delete(id) : n.add(id);
    selected = n;
  }
  function selectAll() {
    selected = new Set(controllable.map((s) => s.id));
  }
  function clearSel() {
    selected = new Set();
  }
  // Bulk backup: back up every selected server the caller can back up, to one target.
  let showBulkBackup = $state(false);
  let bulkTargetId = $state("");
  function openBulkBackup() {
    bulkTargetId = backupTargets[0]?.id || "";
    showBulkBackup = true;
  }
  async function runBulkBackup() {
    if (!bulkTargetId) return;
    const targets = visibleServers.filter((s) => selected.has(s.id) && can(s, "server.backup") && s.installed);
    if (!targets.length) return toast("No selected servers can be backed up", "warn");
    bulkBusy = true;
    try {
      const results = await Promise.allSettled(
        targets.map((s) => api.post(`/servers/${s.id}/backup`, { target_id: bulkTargetId })),
      );
      const ok = results.filter((r) => r.status === "fulfilled").length;
      const fail = results.length - ok;
      toast(`Backup started for ${ok} server${ok === 1 ? "" : "s"}${fail ? `, ${fail} failed` : ""}`, fail ? "warn" : "success");
      showBulkBackup = false;
      clearSel();
    } finally {
      bulkBusy = false;
    }
  }

  async function bulkAction(verb) {
    const targets = controllable.filter((s) => selected.has(s.id));
    // Only act where it makes sense: start stopped servers; stop/restart running ones.
    const eligible = targets.filter((s) => {
      const up = s.status === "running" || s.status === "starting";
      return verb === "start" ? !up : up;
    });
    if (!eligible.length) return toast(`No selected servers to ${verb}`, "warn");
    // Ask before stopping or restarting several live servers at once — the same
    // guard the single-server buttons have, and this is where a mis-click is
    // widest. Names them, because "3 servers" is not enough to check against.
    if ($user?.confirm_actions !== false && verb !== "start") {
      const names = eligible.map((s) => s.name).join(", ");
      const ok = await confirmDialog({
        title: `${verb === "stop" ? "Stop" : "Restart"} ${eligible.length} server${eligible.length === 1 ? "" : "s"}`,
        body:
          verb === "stop"
            ? `${names} — stopped now. Anyone connected to them is disconnected immediately.`
            : `${names} — restarted now, with no warning to anyone connected.`,
        confirmText: verb === "stop" ? "Stop them" : "Restart them",
      });
      if (!ok) return;
    }
    bulkBusy = true;
    try {
      const results = await Promise.allSettled(eligible.map((s) => api.post(`/servers/${s.id}/${verb}`)));
      const ok = results.filter((r) => r.status === "fulfilled").length;
      const fail = results.length - ok;
      toast(`${verb}: ${ok} ok${fail ? `, ${fail} failed` : ""}`, fail ? "warn" : "success");
      clearSel();
      await load();
    } finally {
      bulkBusy = false;
    }
  }
</script>

<div class="flex flex-wrap items-center justify-between gap-2 mb-6">
  <h1 class="text-2xl font-semibold">{$terms.Servers}</h1>
  <div class="flex flex-wrap items-center gap-2">
    {#if servers.length > 0}
      <!-- The view toggle is desktop-only; phones are always the card grid. -->
      <div class="hidden sm:inline-flex rounded-md border border-border overflow-hidden">
        <button
          class="px-2.5 py-2 text-sm {view === 'grid' ? 'bg-panel2 text-fg' : 'text-muted hover:bg-panel2/50'}"
          title="Grid view"
          aria-label="Grid view"
          onclick={() => setView("grid")}>▦</button
        >
        <button
          class="px-2.5 py-2 text-sm border-l border-border {view === 'table' ? 'bg-panel2 text-fg' : 'text-muted hover:bg-panel2/50'}"
          title="Table view"
          aria-label="Table view"
          onclick={() => setView("table")}>☰</button
        >
      </div>
    {/if}
    {#if servers.length > 1}
      <select
        class="input w-auto text-sm"
        value={`${sortKey}:${sortDir}`}
        onchange={(e) => {
          const [k, d] = e.target.value.split(":");
          sortKey = k;
          sortDir = d;
          localStorage.setItem("ygg_servers_sortkey", k);
          localStorage.setItem("ygg_servers_sortdir", d);
        }}
        title="Sort servers within each group"
        aria-label="Sort servers"
      >
        <option value="name:asc">Name A–Z</option>
        <option value="name:desc">Name Z–A</option>
        <option value="status:asc">Status (running first)</option>
        <option value="rune:asc">Rune A–Z</option>
      </select>
    {/if}
    {#if $user?.can_create}
      <button class="btn-primary" onclick={openCreate} disabled={gameskills.length === 0}
        title={gameskills.length === 0 ? `Add a rune first (Runes → Browse GitHub) before creating ${$terms.server === "server" ? "a server" : "an application"}.` : `Create a new ${$terms.server} from one of your runes.`}>
        + {$terms.newServer}
      </button>
    {/if}
    {#if $user?.role === "admin"}
      <button class="btn-ghost" onclick={() => { pullOpen = !pullOpen; if (pullOpen) loadSavedPanels(); }}
        title="Copy a server straight from another Yggdrasil panel over the network — works for large servers, where uploading a bundle would hit a proxy's upload limit.">
        ⇄ From another panel
      </button>
      <button class="btn-ghost" onclick={() => importFile?.click()} disabled={importing}
        title="Import a server exported from another Yggdrasil panel (a .yggserver.tar.gz bundle): its config, rune and data.">
        {importing ? "Importing…" : "⤒ Import server"}
      </button>
      <input type="file" accept=".gz,.tar.gz" class="hidden" bind:this={importFile} onchange={importServer} />
    {/if}
  </div>
</div>

{#if pullOpen}
  <div class="card p-4 mb-6 space-y-3">
    <div class="flex items-start gap-2">
      <div class="flex-1">
        <h3 class="font-semibold">Import from another panel</h3>
        <p class="text-xs text-muted mt-1">
          This panel copies the server <b>from</b> the other one, so the transfer isn't limited by a
          proxy's upload cap — the way sending a bundle up through a tunnel is. Both panels stay
          running; nothing is removed from the source.
          <b>Tip:</b> if both are on the same Tailscale/VPN, use that address
          (<span class="font-mono">http://100.x.x.x:8080</span>) and the copy skips the internet entirely.
        </p>
      </div>
      <button class="btn-ghost px-2 py-1 shrink-0" onclick={() => (pullOpen = false)} aria-label="Close">✕</button>
    </div>

    {#if saved.length}
      <div>
        <label class="label" for="pull-saved">Panel</label>
        <select id="pull-saved" class="input" bind:value={savedID}>
          <option value="">Type an address…</option>
          {#each saved as p}
            <option value={p.id}>
              {p.name}{p.has_token ? "" : " (no saved token)"}
            </option>
          {/each}
        </select>
      </div>
    {/if}

    {#if !savedID}
      <div class="grid sm:grid-cols-2 gap-2">
        <div>
          <label class="label" for="pull-url">Source panel address</label>
          <input id="pull-url" class="input" bind:value={pull.url} placeholder="http://100.80.130.8:8080" autocomplete="off" />
        </div>
        <div>
          <label class="label" for="pull-token">API token from that panel</label>
          <input id="pull-token" class="input" type="password" bind:value={pull.token}
            placeholder="create one there under Settings → API tokens" autocomplete="off" />
        </div>
      </div>
      <label class="flex items-center gap-2 text-sm">
        <input type="checkbox" bind:checked={saveThis} />
        Remember this panel
      </label>
      {#if saveThis}
        <input class="input" bind:value={saveName} placeholder="Name it — e.g. kw01" autocomplete="off" />
        <p class="text-xs text-muted">
          Saved after the connection is proven to work. The token is encrypted here and never shown
          again, not even to you. Create it on the source panel as a <b>Transfer only</b> token so
          this panel holds a key that can read server bundles &mdash; not one that can control it.
        </p>
      {/if}
    {:else}
      {@const p = saved.find((x) => x.id === savedID)}
      {#if p && !p.has_token}
        <div>
          <label class="label" for="pull-token2">API token from that panel</label>
          <input id="pull-token2" class="input" type="password" bind:value={pull.token}
            placeholder="no token saved for this one" autocomplete="off" />
          <p class="text-xs text-muted">Used for this transfer only; it is not saved.</p>
        </div>
      {:else}
        <p class="text-xs text-muted">
          Using the saved token for <b>{p?.name}</b>. Manage saved panels under Settings → Integrations.
        </p>
      {/if}
    {/if}
    <p class="text-xs text-muted">
      The bundle carries <b>decrypted</b> secrets, so pull over HTTPS or a private network — not plain
      HTTP across the internet.
    </p>
    <button class="btn-primary" onclick={listRemote} disabled={pullBusy}>
      {pullBusy ? "Connecting…" : "List its servers"}
    </button>

    {#if pullList}
      {#if pullList.length}
        <div class="divide-y divide-border">
          {#each pullList as rs}
            <div class="flex items-center gap-3 py-2">
              <div class="flex-1 min-w-0">
                <div class="text-sm truncate">
                  {rs.name}
                  {#if rs.exists_here}<span class="badge bg-warn/20 text-warn ml-1">already here</span>{/if}
                </div>
                <div class="text-xs text-muted">{rs.gameskill_id} · {rs.status}</div>
              </div>
              <button class="btn-ghost px-2 py-1 shrink-0" disabled={!!pullingID}
                onclick={() => pullServer(rs)}>
                {pullingID === rs.id ? "Copying…" : "Import"}
              </button>
            </div>
          {/each}
        </div>
        {#if progress}
          <div class="card p-3 mt-3">
            <div class="text-sm font-medium mb-1">
              Copying {progress.name}{progress.bytes ? ` — ${(progress.bytes / 1024 / 1024).toFixed(0)} MB` : ""}
            </div>
            <p class="text-xs text-muted mb-2">
              The copy runs on the panel, not in this tab. Closing the page will not stop it — but you
              will stop seeing it, and the result is only reported here.
            </p>
            {#if progress.lines.length}
              <div class="term max-h-40 overflow-auto text-xs">
                {#each progress.lines.slice(-8) as l}<div>{l}</div>{/each}
              </div>
            {/if}
          </div>
        {:else if pullingID}
          <p class="text-xs text-muted">Starting…</p>
        {/if}
      {:else}
        <p class="text-sm text-muted">That panel has no servers.</p>
      {/if}
    {/if}

    {#if handover}
      <div class="card p-3 mt-4 border border-accent2/40">
        <div class="font-medium text-sm mb-1">Move {handover.name}&rsquo;s domains here?</div>
        <p class="text-xs text-muted mb-3">
          The copy holds the same hostnames, but the source panel is still serving them &mdash; its
          tunnel rules and DNS records point at it. This asks the source to give them up and then
          claims them here, in that order. Check the copy first; the source keeps running either way.
        </p>
        <div class="flex gap-2">
          <button class="btn-primary" onclick={takeOverDomains} disabled={handoverBusy}>
            {handoverBusy ? "Handing over…" : "Hand over the domains"}
          </button>
          <button class="btn-ghost" onclick={() => (handover = null)} disabled={handoverBusy}>
            Not now
          </button>
        </div>
      </div>
    {/if}
  </div>
{/if}

{#if servers.length > 3}
  <div class="mb-4 max-w-sm relative">
    <input class="input pr-8" placeholder="Search servers by name, rune or tag…" bind:value={search} />
    {#if search}
      <button class="absolute right-2 top-1/2 -translate-y-1/2 text-muted hover:text-text" onclick={() => (search = "")} aria-label="Clear search">✕</button>
    {/if}
  </div>
{/if}

{#if allTags.length}
  <div class="flex flex-wrap items-center gap-1.5 mb-4">
    <span class="text-xs text-muted mr-1">Filter:</span>
    <button
      class="badge {tagFilter === '' ? 'bg-accent2/20 text-accent' : 'bg-panel2 border border-border text-muted hover:text-text'}"
      onclick={() => (tagFilter = "")}>All</button>
    {#each allTags as t}
      <button
        class="badge {tagFilter === t ? 'bg-accent2/20 text-accent' : 'bg-panel2 border border-border text-muted hover:text-text'}"
        onclick={() => (tagFilter = tagFilter === t ? "" : t)}>{t}</button>
    {/each}
  </div>
{/if}

{#if controllable.length}
  <div class="flex items-center gap-2 flex-wrap mb-4 text-sm">
    {#if selected.size}
      <span class="font-medium">{selected.size} selected</span>
      <button class="btn-primary px-2.5 py-1" disabled={bulkBusy} onclick={() => bulkAction("start")}>Start</button>
      <button class="btn-ghost px-2.5 py-1" disabled={bulkBusy} onclick={() => bulkAction("restart")}>Restart</button>
      <button class="btn-ghost px-2.5 py-1" disabled={bulkBusy} onclick={() => bulkAction("stop")}>Stop</button>
      {#if backupTargets.length}
        <button class="btn-ghost px-2.5 py-1" disabled={bulkBusy} onclick={openBulkBackup}>Back up</button>
      {/if}
      <button class="btn-ghost px-2.5 py-1 ml-auto" onclick={clearSel}>Clear</button>
    {:else}
      <button class="text-muted hover:text-text" onclick={selectAll}>☑ Select all{tagFilter ? " filtered" : ""}</button>
    {/if}
  </div>
{/if}

{#if loading}
  <div class="text-muted">Loading…</div>
{:else if servers.length === 0}
  <div class="card p-8 text-center text-muted">
    No {$terms.servers} yet. Click <b>{$terms.newServer}</b> to deploy one from a Rune.
  </div>
{:else}
  {#each groups as grp}
    <button
      class="flex items-center gap-1.5 text-sm uppercase tracking-wide text-muted hover:text-text mt-6 mb-2 w-full text-left"
      onclick={() => toggleRealmCollapse(grp)}
      disabled={grp.id == null}
    >
      <span class="w-3 text-center">{grp.id == null ? "" : grp.collapsed ? "▸" : "▾"}</span>
      <span>{grp.name}</span>
      <span class="text-muted/70 normal-case">· {grp.list.length}</span>
    </button>
    {#if !grp.collapsed}
    {#if effectiveView === "table"}
      <div class="card overflow-x-auto">
        <!-- Fixed layout + identical column widths so every rune group's table aligns. -->
        <table class="w-full text-sm" style="table-layout:fixed">
          <thead class="text-muted text-xs uppercase tracking-wide border-b border-border">
            <tr>
              <th class="text-left font-medium px-4 py-2" style="width:22%">
                <button class="uppercase tracking-wide hover:text-text {sortKey === 'name' ? 'text-text' : ''}" onclick={() => setSort("name")}>Name{sortArrow("name")}</button>
              </th>
              <th class="text-left font-medium px-4 py-2" style="width:18%">
                <button class="uppercase tracking-wide hover:text-text {sortKey === 'rune' ? 'text-text' : ''}" onclick={() => setSort("rune")}>Rune{sortArrow("rune")}</button>
              </th>
              <th class="text-left font-medium px-4 py-2" style="width:16%">
                <button class="uppercase tracking-wide hover:text-text {sortKey === 'status' ? 'text-text' : ''}" onclick={() => setSort("status")}>Status{sortArrow("status")}</button>
              </th>
              <th class="text-left font-medium px-4 py-2 hidden sm:table-cell" style="width:28%">Ports</th>
              <th class="text-right font-medium px-4 py-2" style="width:16%">Actions</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-border">
            {#each grp.list as s}
              <tr class="hover:bg-panel2/40">
                <td class="px-4 py-2 truncate">
                  <div class="flex items-center gap-2">
                    {#if can(s, "server.control")}
                      <input type="checkbox" class="shrink-0" checked={selected.has(s.id)} onchange={() => toggleSel(s.id)} aria-label="Select {s.name}" />
                    {/if}
                    <a href={`#/servers/${s.id}`} class="font-medium hover:underline truncate">{s.name}</a>
                  </div>
                  {#if s.tags?.length}
                    <div class="flex flex-wrap gap-1 mt-0.5">
                      {#each s.tags as t}
                        <button class="badge bg-panel2 border border-border text-muted text-[10px] hover:text-text" onclick={() => (tagFilter = t)}>{t}</button>
                      {/each}
                    </div>
                  {/if}
                </td>
                <td class="px-4 py-2 text-muted truncate">{s.gameskill_id}{#if s.rune_version}&nbsp;<span class="text-xs opacity-70">v{s.rune_version}</span>{/if}{#if runeStale(s)}<span class="text-warn text-xs" title="The rune has been updated since this container was created — restart to apply v{s.rune_version}.">*</span>{/if}</td>
                <td class="px-4 py-2 whitespace-nowrap">
                  <span
                    class="badge {s.status === 'running' ? 'bg-accent2/20 text-accent' : s.status === 'starting' ? 'bg-warn/20 text-warn' : 'bg-border text-muted'}"
                    >{s.status}</span
                  >
                  {#if reach[s.id]}
                    <span
                      class="ml-1"
                      title={reach[s.id].reachable
                        ? "Reachable from the internet"
                        : "Not responding from outside — check the port forward"}
                      >{reach[s.id].reachable ? "🌐" : "🚫"}</span
                    >
                  {/if}
                  {#if crashes[s.id] > 0}
                    <a href={`#/servers/${s.id}`} class="badge bg-warn/20 text-warn ml-1"
                      title="{crashes[s.id]} unexpected exit{crashes[s.id] === 1 ? '' : 's'} in the last 24h — click for the crash history">⚠ {crashes[s.id]}×</a>
                  {/if}
                  {#if s.status === "running" && miniMetrics[s.id]?.length > 1}
                    <span class="ml-2" title="CPU, last ~3h"><MiniSpark values={miniMetrics[s.id]} width={44} height={14} /></span>
                  {/if}
                </td>
                <td class="px-4 py-2 hidden sm:table-cell">
                  {#if s.ports && Object.keys(s.ports).length}
                    <div class="flex flex-wrap gap-1">
                      {#each Object.entries(s.ports) as [name, port]}
                        <span class="badge bg-panel2 border border-border text-muted font-mono text-[11px]">
                          {name}:{port}
                        </span>
                      {/each}
                    </div>
                  {:else}
                    <span class="text-muted">—</span>
                  {/if}
                </td>
                <td class="px-4 py-2">
                  <div class="flex gap-2 justify-end">
                    {#if can(s, "server.control")}
                      {#if s.status === "running" || s.status === "starting"}
                        <button class="btn-ghost px-2 py-1" onclick={() => action(s, "restart")} title="Restart this server now (no player warning).">Restart</button>
                        <button class="btn-ghost px-2 py-1" onclick={() => action(s, "stop")} title="Stop this server now.">Stop</button>
                      {:else}
                        <button class="btn-primary px-2 py-1" onclick={() => action(s, "start")} title="Start this server now.">Start</button>
                      {/if}
                    {/if}
                  </div>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {:else}
      <div class="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3">
        {#each grp.list as s}
          <div class="card p-4">
            <div class="flex items-start justify-between">
              <div class="flex items-center gap-2 min-w-0">
                {#if can(s, "server.control")}
                  <input type="checkbox" class="shrink-0" checked={selected.has(s.id)} onchange={() => toggleSel(s.id)} aria-label="Select {s.name}" />
                {/if}
                <a href={`#/servers/${s.id}`} class="font-medium hover:underline truncate">{s.name}</a>
              </div>
              <div class="flex items-center gap-1 shrink-0">
                <span
                  class="badge {s.status === 'running' ? 'bg-accent2/20 text-accent' : s.status === 'starting' ? 'bg-warn/20 text-warn' : 'bg-border text-muted'}"
                  >{s.status}</span
                >
                {#if reach[s.id]}
                  <span
                    title={reach[s.id].reachable
                      ? "Reachable from the internet"
                      : "Not responding from outside — check the port forward"}
                    >{reach[s.id].reachable ? "🌐" : "🚫"}</span
                  >
                {/if}
                {#if crashes[s.id] > 0}
                  <span class="badge bg-warn/20 text-warn"
                    title="{crashes[s.id]} unexpected exit{crashes[s.id] === 1 ? '' : 's'} in the last 24h">⚠ {crashes[s.id]}×</span>
                {/if}
              </div>
            </div>
            <div class="flex items-center justify-between gap-2 mt-1">
              <div class="text-xs text-muted truncate">{s.gameskill_id}{#if s.rune_version}&nbsp;v{s.rune_version}{/if}{#if runeStale(s)}<span class="text-warn" title="The rune has been updated since this container was created — restart to apply v{s.rune_version}.">*</span>{/if}</div>
              {#if s.status === "running" && miniMetrics[s.id]?.length > 1}
                <span class="shrink-0" title="CPU, last ~3h"><MiniSpark values={miniMetrics[s.id]} /></span>
              {/if}
            </div>
            {#if s.tags?.length}
              <div class="flex flex-wrap gap-1 mt-2">
                {#each s.tags as t}
                  <button class="badge bg-panel2 border border-border text-muted text-[10px] hover:text-text" onclick={() => (tagFilter = t)}>{t}</button>
                {/each}
              </div>
            {/if}
            {#if s.ports && Object.keys(s.ports).length}
              <div class="flex flex-wrap gap-1 mt-2">
                {#each Object.entries(s.ports) as [name, port]}
                  <span class="badge bg-panel2 border border-border text-muted font-mono text-[11px]">
                    {name}:{port}
                  </span>
                {/each}
              </div>
            {/if}
            {#if can(s, "server.control")}
              <div class="flex gap-2 mt-3">
                {#if s.status === "running" || s.status === "starting"}
                  <button class="btn-ghost flex-1" onclick={() => action(s, "restart")} title="Restart this server now (no player warning).">Restart</button>
                  <button class="btn-ghost flex-1" onclick={() => action(s, "stop")} title="Stop this server now.">Stop</button>
                {:else}
                  <button class="btn-primary flex-1" onclick={() => action(s, "start")} title="Start this server now.">Start</button>
                {/if}
              </div>
            {/if}
          </div>
        {/each}
      </div>
    {/if}
    {/if}
  {/each}
{/if}

{#if showBulkBackup}
  <div class="fixed inset-0 z-50 bg-black/60 grid place-items-center p-4">
    <div class="card p-5 w-full max-w-sm space-y-4">
      <h2 class="text-lg font-semibold">Back up {selected.size} server{selected.size === 1 ? "" : "s"}</h2>
      <p class="text-sm text-muted">Runs a backup now for each selected server you can back up (skips ones still installing).</p>
      <div>
        <label class="label" for="bulk-target">Backup target</label>
        <select id="bulk-target" class="input" bind:value={bulkTargetId}>
          {#each backupTargets as t}<option value={t.id}>{t.name}</option>{/each}
        </select>
      </div>
      <div class="flex gap-2">
        <button class="btn-primary flex-1" disabled={bulkBusy || !bulkTargetId} onclick={runBulkBackup}>
          {bulkBusy ? "Starting…" : "Back up"}
        </button>
        <button class="btn-ghost" disabled={bulkBusy} onclick={() => (showBulkBackup = false)}>Cancel</button>
      </div>
    </div>
  </div>
{/if}

{#if showCreate}
  <div class="fixed inset-0 z-50 bg-black/60 grid place-items-center p-4">
    <div class="card w-full max-w-lg max-h-[90vh] overflow-auto p-5 space-y-4">
      <div class="flex items-center justify-between">
        <h2 class="text-lg font-semibold">{$terms.newServer}</h2>
        <button class="btn-ghost px-2 py-1" aria-label="Close" onclick={() => (showCreate = false)}>✕</button>
      </div>

      {#if createRealmOptions.realms.length > 0}
        <div>
          <label class="label" for="realm">Realm</label>
          <select id="realm" class="input" bind:value={form.realm_id} onchange={onRealmChange}>
            {#if createRealmOptions.allowNoRealm}<option value="">No realm</option>{/if}
            {#each createRealmOptions.realms as r}<option value={r.id}>{r.name}</option>{/each}
          </select>
        </div>
      {/if}

      <div>
        <label class="label" for="skill">Rune</label>
        <select
          id="skill"
          class="input"
          bind:value={selectedSkill}
          onchange={loadSkill}
        >
          {#if skillGroups.length > 1}
            {#each skillGroups as grp}
              <optgroup label={grp.label}>
                {#each grp.runes as g}<option value={g.id}>{g.name}</option>{/each}
              </optgroup>
            {/each}
          {:else}
            {#each availableSkills as g}
              <option value={g.id}>{g.name}</option>
            {/each}
          {/if}
        </select>
      </div>

      <div>
        <label class="label" for="name">{$terms.Server} name</label>
        <input id="name" class="input" bind:value={form.name} placeholder={$profile === "apps" ? "My App" : "My Server"} />
      </div>

      {#if skillDetail}
        <VarForm variables={skillDetail.variables || []} bind:values={form.env} />
      {/if}

      <div class="grid grid-cols-2 gap-3">
        <div>
          <label class="label" for="cpu">CPU limit (%, 0=unlimited)</label>
          <input id="cpu" class="input" type="number" bind:value={form.cpu_percent} />
        </div>
        <div>
          <label class="label" for="mem">RAM limit (MB, 0=unlimited)</label>
          <input id="mem" class="input" type="number" bind:value={form.memory_mb} />
        </div>
      </div>

      {#if skillDetail?.ports?.some((p) => p.name === "web")}
        <div>
          <label class="label" for="subdomain">Subdomain (optional)</label>
          <input id="subdomain" class="input" placeholder="e.g. notes" bind:value={form.subdomain} />
          <p class="text-xs text-muted mt-1">
            Routes <code>{form.subdomain || "sub"}.&lt;your base domain&gt;</code> to this app via
            Nginx Proxy Manager or Cloudflare Tunnel (set up under Settings → Network). Leave blank to disable.
          </p>
        </div>
      {/if}

      {#if skillDetail?.ports?.length}
        <details class="text-sm">
          <summary class="cursor-pointer text-muted select-none">Advanced: host ports</summary>
          <div class="mt-2 space-y-2">
            <p class="text-xs text-muted">
              Leave blank to auto-assign from the panel's range. Set one only if you need a
              specific host port (e.g. to match an existing NPM/tunnel/DNS forward).
            </p>
            {#each skillDetail.ports as p}
              <div class="flex items-center gap-2">
                <label class="label mb-0 w-40 truncate" for={`port-${p.name}`}>
                  {p.name} <span class="text-muted">({p.protocol || "tcp"})</span>
                </label>
                <input id={`port-${p.name}`} class="input" type="number" min="1" max="65535"
                  placeholder={`auto (was ${p.default})`} bind:value={form.ports[p.name]} />
              </div>
            {/each}
          </div>
        </details>
      {/if}

      <label class="flex items-center gap-2 text-sm cursor-pointer">
        <input type="checkbox" bind:checked={form.autostart} />
        Start automatically after a reboot
      </label>

      <div class="flex gap-2 pt-2">
        <button class="btn-ghost flex-1" onclick={() => (showCreate = false)}>Cancel</button>
        <button class="btn-primary flex-1" onclick={create} disabled={creating}>
          {creating ? "Creating…" : "Create server"}
        </button>
      </div>
    </div>
  </div>
{/if}
