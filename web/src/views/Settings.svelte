<script>
  import ExposureNote from "../components/ExposureNote.svelte";
  import { onMount } from "svelte";
  import { api } from "../lib/api.js";
  import { toast } from "../lib/toast.js";
  import { formatTime } from "../lib/time.js";
  import { confirmDialog, promptDialog } from "../lib/dialog.js";
  import { registerPasskey, passkeysSupported } from "../lib/webauthn.js";
  import { loadUser } from "../lib/auth.js";
  import { PROFILES, profile, showGaming, guideRequested } from "../lib/profile.js";
  import RealmManager from "../components/RealmManager.svelte";
  import SectionNav from "../components/SectionNav.svelte";

  let settingsContent = $state(null); // the content column, scanned for section headings
  let targets = $state([]);
  let showCreate = $state(false);
  let editingId = $state(null); // null = creating a new target; else the target id being edited
  let form = $state(blank());

  // Report a problem. The bundle is built server-side from an allowlist
  // (internal/api/diagnostics.go) and is shown to the admin in full before it can
  // go anywhere: the panel itself transmits nothing. Fetched on demand rather
  // than on page load, so an admin who never files a bug never builds one.
  let diag = $state(null);
  let diagBusy = $state(false);

  async function loadDiagnostics() {
    diagBusy = true;
    try {
      diag = await api.get("/diagnostics");
    } catch (e) {
      toast(e.message || "Could not build the report", "error");
    } finally {
      diagBusy = false;
    }
  }

  // The base URL already carries ?template=, so these append with &. GitHub issue
  // forms prefill a field by its id in the template — version, host, diagnostics.
  function issueURL() {
    if (!diag) return "#";
    const q = new URLSearchParams({
      version: diag.version || "",
      host: diag.host || "",
      diagnostics: diag.report || "",
    });
    return `${diag.url}&${q}`;
  }

  async function copyDiagnostics() {
    try {
      await navigator.clipboard.writeText(diag.report);
      toast("Diagnostics copied", "success");
    } catch {
      // Clipboard access needs a secure context; a panel reached over plain HTTP
      // on a LAN address doesn't have one. The text is on screen and selectable.
      toast("Couldn't copy — select the text above and copy it", "error");
    }
  }

  // Settings are grouped into tabs so the page doesn't grow into one long scroll.
  const settingsTabs = [
    { id: "system", label: "System" },
    { id: "network", label: "Network" },
    { id: "domains", label: "Domains" },
    { id: "security", label: "Security" },
    { id: "realms", label: "Realms" },
    { id: "integrations", label: "Integrations" },
  ];
  let tab = $state(localStorage.getItem("ygg_settings_tab") || "system");

  // --- Search ---------------------------------------------------------------
  //
  // Six tabs and roughly forty sections: the hard part of Settings is not
  // reading a page, it is knowing WHICH page. So the index is built from the
  // rendered DOM rather than declared in a list here — the same reasoning
  // SectionNav uses, and for the same reason: a hand-kept list of settings would
  // be wrong within a week, and wrong in the worst way, because a missing entry
  // looks exactly like a setting that does not exist.
  //
  // This is why every tab is rendered and the inactive ones hidden with CSS
  // (`data-tab` + `class:hidden`) instead of being switched with {#if}. Nothing
  // else can see into a tab the user has not opened.
  let query = $state("");
  let settingsRoot = $state(null);
  let hits = $state([]);
  let hitIndex = $state(0);

  const tabLabel = (id) => settingsTabs.find((t) => t.id === id)?.label ?? id;

  // A section, plus the field labels under it, so "fingerprint" finds the PBS
  // target editor and not just headings that happen to contain the word.
  function buildSearchIndex() {
    if (!settingsRoot) return [];
    const out = [];
    for (const pane of settingsRoot.querySelectorAll("[data-tab]")) {
      const tabId = pane.dataset.tab;
      let current = null;
      // Walk headings and labels in document order so each label is attributed
      // to the heading above it.
      for (const el of pane.querySelectorAll("h2, label, h3")) {
        const text = (el.textContent || "").replace(/\s+/g, " ").trim();
        if (!text) continue;
        if (el.tagName === "H2") {
          current = { tab: tabId, id: el.id, title: text, terms: [text.toLowerCase()] };
          out.push(current);
        } else if (current && text.length < 60) {
          current.terms.push(text.toLowerCase());
        }
      }
    }
    return out;
  }

  function runSearch(q) {
    const needle = q.trim().toLowerCase();
    if (needle.length < 2) return [];
    const index = buildSearchIndex();
    const scored = [];
    for (const entry of index) {
      if (!entry.id) continue;
      // Rank a title match above a field match — "Backups" should land on the
      // Backups section, not on some other section that mentions the word.
      const inTitle = entry.title.toLowerCase().includes(needle);
      const field = entry.terms.slice(1).find((t) => t.includes(needle));
      if (!inTitle && !field) continue;
      scored.push({
        tab: entry.tab,
        id: entry.id,
        title: entry.title,
        // Show WHY it matched when the title alone does not explain it.
        detail: inTitle ? "" : field,
        rank: inTitle ? 0 : 1,
      });
    }
    scored.sort((a, b) => a.rank - b.rank);
    return scored.slice(0, 12);
  }

  $effect(() => {
    hits = runSearch(query);
    hitIndex = 0;
  });

  function goToHit(hit) {
    if (!hit) return;
    selectTab(hit.tab);
    query = "";
    // The target tab has to be visible before it can be scrolled to; hidden
    // elements have no layout, so scrollIntoView on one is a no-op.
    setTimeout(() => {
      const el = document.getElementById(hit.id);
      if (!el) return;
      el.scrollIntoView({ behavior: "smooth", block: "start" });
      // A brief highlight, because jumping to a heading in a page of headings
      // leaves people hunting for what just moved.
      el.classList.add("ygg-search-hit");
      setTimeout(() => el.classList.remove("ygg-search-hit"), 1600);
    }, 0);
  }

  function searchKeydown(e) {
    if (!hits.length) {
      if (e.key === "Escape") query = "";
      return;
    }
    if (e.key === "ArrowDown") {
      e.preventDefault();
      hitIndex = (hitIndex + 1) % hits.length;
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      hitIndex = (hitIndex - 1 + hits.length) % hits.length;
    } else if (e.key === "Enter") {
      e.preventDefault();
      goToHit(hits[hitIndex]);
    } else if (e.key === "Escape") {
      query = "";
    }
  }
  function selectTab(id) {
    tab = id;
    try {
      localStorage.setItem("ygg_settings_tab", id);
    } catch {
      /* ignore */
    }
  }

  // Two-factor auth
  let twofa = $state({ enabled: false });
  let twofaSetup = $state(null); // { secret, uri }
  let twofaCode = $state("");

  // Host OS updates — read-only. The panel says what's pending; applying is left
  // to the operator, because `apt upgrade` bounces Docker (and every server with
  // it) and that's not a call to make from a web button.
  let osUpd = $state(null);
  const staleAptCache = $derived(osUpd?.cache_age_hours != null && osUpd.cache_age_hours > 48);
  async function loadOSUpdates() {
    try {
      osUpd = await api.get("/system/os-updates");
    } catch {
      osUpd = { supported: false, note: "Could not read the host's update status." };
    }
  }
  async function copyAptCmd() {
    const cmd = "sudo apt update && sudo apt upgrade";
    try {
      if (navigator.clipboard && window.isSecureContext) {
        await navigator.clipboard.writeText(cmd);
      } else {
        // The panel is often reached over plain http on a LAN.
        const ta = document.createElement("textarea");
        ta.value = cmd;
        ta.style.position = "fixed";
        ta.style.opacity = "0";
        document.body.appendChild(ta);
        ta.select();
        document.execCommand("copy");
        document.body.removeChild(ta);
      }
      toast("Command copied", "success");
    } catch (e) {
      toast("Could not copy: " + e.message, "error");
    }
  }

  // Panel updates (self-update of the Yggdrasil panel binary)
  let build = $state(null);
  let updating = $state(false);
  let checking = $state(false);
  // Friendly panel display name (shown in the sidebar + browser tab).
  let panelName = $state("");
  let savingPanelName = $state(false);
  async function loadBuild() {
    try {
      build = await api.get("/version");
      panelName = build?.panel_name || "";
    } catch {
      build = null;
    }
  }
  async function savePanelName() {
    savingPanelName = true;
    try {
      const r = await api.put("/settings/panel-name", { name: panelName.trim() });
      panelName = r.panel_name || "";
      if (build) build.panel_name = panelName;
      document.title = panelName || "Yggdrasil Panel";
      toast("Panel name saved — reload to update the sidebar", "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingPanelName = false;
    }
  }
  async function checkUpdates() {
    checking = true;
    try {
      build = await api.post("/system/check-update", {});
      toast(build.update_available ? `Update available: ${build.latest}` : "You're on the latest version", "info");
    } catch (err) {
      toast(err.message, "error");
    } finally {
      checking = false;
    }
  }
  async function doUpdate() {
    if (!build?.latest) return;
    if (!(await confirmDialog({ title: "Update Yggdrasil", body: `Update to ${build.latest}? The panel will restart briefly.`, confirmText: "Update" }))) return;
    updating = true;
    try {
      await api.post("/system/update", {});
      toast(`Updating to ${build.latest}… the panel will restart`, "info");
      await waitForRestart(build.latest);
    } catch (err) {
      toast(err.message || "Update failed", "error");
      updating = false;
    }
  }
  async function waitForRestart(target) {
    const deadline = Date.now() + 90000;
    await new Promise((r) => setTimeout(r, 2000));
    while (Date.now() < deadline) {
      try {
        const v = await api.get("/version", { allow401: true });
        if (v && v.version === target) {
          toast(`Updated to ${target} — reloading`, "success");
          setTimeout(() => location.reload(), 800);
          return;
        }
      } catch {
        /* server mid-restart — keep polling */
      }
      // The download/verify runs in a background unit; surface a recorded failure.
      try {
        const st = await api.get("/system/update-status", { allow401: true });
        if (st?.state === "error") {
          toast(`Update failed: ${st.message || "see server logs"}`, "error");
          updating = false;
          return;
        }
      } catch {
        /* ignore while restarting */
      }
      await new Promise((r) => setTimeout(r, 2000));
    }
    toast("Update is taking longer than expected — reload the page in a moment", "info");
    updating = false;
  }

  // Scheduled auto-update (opt-in)
  let autoUpdate = $state({ enabled: false, hour: 4 });
  async function loadAutoUpdate() {
    try {
      autoUpdate = await api.get("/system/auto-update");
    } catch {
      /* keep defaults */
    }
  }
  async function saveAutoUpdate() {
    try {
      autoUpdate = await api.post("/system/auto-update", {
        enabled: autoUpdate.enabled,
        hour: Number(autoUpdate.hour),
      });
      toast("Auto-update settings saved", "success");
    } catch (err) {
      toast(err.message, "error");
    }
  }

  // Passkeys (WebAuthn)
  let passkeys = $state([]);
  let pkBusy = $state(false);
  const canPasskey = passkeysSupported();

  async function loadPasskeys() {
    try {
      passkeys = await api.get("/auth/passkey/credentials");
    } catch {
      passkeys = [];
    }
  }
  async function addPasskey() {
    // Run the WebAuthn ceremony immediately on this click (no blocking dialog
    // first — that would break the transient user activation create() needs).
    // Name it afterwards.
    pkBusy = true;
    try {
      const res = await registerPasskey();
      const name = await promptDialog({ title: "Name this passkey", label: "Name", value: "passkey", placeholder: "e.g. MacBook Touch ID" });
      if (name && name.trim() && name.trim() !== "passkey" && res?.id) {
        try {
          await api.put(`/auth/passkey/credentials/${res.id}`, { name: name.trim() });
        } catch {
          /* naming is best-effort; the passkey is already registered */
        }
      }
      toast("Passkey added", "success");
      await loadPasskeys();
    } catch (err) {
      if (err.name === "NotAllowedError" || err.name === "AbortError") {
        toast("Passkey creation was cancelled or timed out", "info");
      } else {
        toast(`Could not add passkey: ${err.name ? err.name + " — " : ""}${err.message || err}`, "error");
      }
    } finally {
      pkBusy = false;
    }
  }

  async function renamePasskey(pk) {
    const name = await promptDialog({ title: "Rename passkey", label: "Name", value: pk.name });
    if (name === null) return;
    try {
      await api.put(`/auth/passkey/credentials/${pk.id}`, { name: name.trim() || "passkey" });
      await loadPasskeys();
    } catch (err) {
      toast(err.message, "error");
    }
  }
  async function delPasskey(pk) {
    if (!(await confirmDialog({ title: "Remove passkey", body: `Remove "${pk.name}"?`, danger: true, confirmText: "Remove" }))) return;
    try {
      await api.del(`/auth/passkey/credentials/${pk.id}`);
      toast("Passkey removed", "success");
      await loadPasskeys();
    } catch (err) {
      toast(err.message, "error");
    }
  }

  async function load2fa() {
    try {
      twofa = await api.get("/auth/2fa");
    } catch (e) {
      /* ignore */
    }
  }
  async function start2fa() {
    try {
      twofaSetup = await api.post("/auth/2fa/setup");
    } catch (e) {
      toast(e.message, "error");
    }
  }
  async function enable2fa() {
    try {
      await api.post("/auth/2fa/enable", { code: twofaCode });
      toast("2FA enabled", "success");
      twofaSetup = null;
      twofaCode = "";
      await load2fa();
    } catch (e) {
      toast(e.message, "error");
    }
  }
  async function disable2fa() {
    const c = await promptDialog({ title: "Disable 2FA", label: "Enter a current 2FA code", placeholder: "123456", confirmText: "Disable", danger: true });
    if (c === null) return;
    try {
      await api.post("/auth/2fa/disable", { code: c });
      toast("2FA disabled", "success");
      await load2fa();
    } catch (e) {
      toast(e.message, "error");
    }
  }

  // GitHub token — lets the rune browser read private repositories
  let gh = $state({ configured: false });
  let ghInput = $state("");
  let ghBusy = $state(false);
  let ghTesting = $state(false);
  async function loadGithub() {
    gh = await api.get("/settings/github").catch(() => ({ configured: false }));
  }
  async function saveGithub() {
    ghBusy = true;
    try {
      gh = await api.put("/settings/github", { token: ghInput.trim() });
      ghInput = "";
      toast(gh.configured ? "GitHub token saved" : "GitHub token cleared", "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      ghBusy = false;
    }
  }
  async function testGithub() {
    ghTesting = true;
    try {
      const res = await api.post("/settings/github/test", {});
      toast(`GitHub token works — authenticated as ${res.login}`, "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      ghTesting = false;
    }
  }

  // Container registry logins — let runes name PRIVATE images (your own Gitea's
  // packages, a private GHCR image). Secrets are write-only.
  let regLogins = $state([]);
  let regForm = $state({ registry: "", username: "", secret: "" });
  let regBusy = $state(false);
  let regTesting = $state("");
  async function loadRegistries() {
    regLogins = await api.get("/registry-logins").catch(() => []);
  }
  async function saveRegistry() {
    regBusy = true;
    try {
      const saved = await api.post("/registry-logins", {
        registry: regForm.registry.trim(),
        username: regForm.username.trim(),
        secret: regForm.secret.trim(),
      });
      toast(`Login for ${saved.registry} saved`, "success");
      regForm = { registry: "", username: "", secret: "" };
      await loadRegistries();
    } catch (e) {
      toast(e.message, "error");
    } finally {
      regBusy = false;
    }
  }
  async function testRegistry(l) {
    regTesting = l.id;
    try {
      const res = await api.post(`/registry-logins/${l.id}/test`, {});
      toast(`${res.registry}: ${res.status || "login works"}`, "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      regTesting = "";
    }
  }
  async function removeRegistry(l) {
    if (!(await confirmDialog({ title: "Remove registry login", body: `Remove the login for ${l.registry}? Servers whose image is on it will fail to pull a new version.`, danger: true, confirmText: "Remove" }))) return;
    try {
      await api.del(`/registry-logins/${l.id}`);
      await loadRegistries();
    } catch (e) {
      toast(e.message, "error");
    }
  }

  // IP blocking (attack mitigation)
  let blockCfg = $state({ enabled: false, mode: "propose", nft_enabled: false, nft_available: false, cf_configured: false, allowlist: "" });
  let blocks = $state([]);
  let newBlock = $state({ ip: "", host: "", reason: "" });
  let blockBusy = $state(false);

  async function loadBlocking() {
    try {
      blockCfg = await api.get("/settings/blocking");
      blocks = await api.get("/blocks");
    } catch (e) {
      /* admin-only; ignore for non-admins */
    }
  }
  async function saveBlocking() {
    try {
      const res = await api.put("/settings/blocking", {
        enabled: blockCfg.enabled,
        mode: blockCfg.mode,
        nft_enabled: blockCfg.nft_enabled,
        allowlist: blockCfg.allowlist,
      });
      blockCfg = { ...blockCfg, ...res };
      toast("Blocking settings saved", "success");
    } catch (e) {
      toast(e.message, "error");
      await loadBlocking(); // re-sync (e.g. nft enable rejected for missing privileges)
    }
  }
  async function addBlock() {
    if (!newBlock.ip.trim()) return toast("Enter an IP to block", "warn");
    blockBusy = true;
    try {
      await api.post("/blocks", {
        ip: newBlock.ip.trim(),
        host: newBlock.host.trim(),
        reason: newBlock.reason.trim(),
      });
      newBlock = { ip: "", host: "", reason: "" };
      toast("IP blocked", "success");
      await loadBlocking();
    } catch (e) {
      toast(e.message, "error");
    } finally {
      blockBusy = false;
    }
  }
  async function removeBlock(b) {
    if (!(await confirmDialog({ title: "Unblock IP", body: `Unblock ${b.ip}?`, confirmText: "Unblock" }))) return;
    try {
      await api.del(`/blocks/${b.id}`);
      toast("Unblocked", "success");
      await loadBlocking();
    } catch (e) {
      toast(e.message, "error");
    }
  }

  // Message templates
  let templates = $state([]);
  let editing = $state(null); // { id?, name, body }

  // Steam authorization
  let steam = $state(null);
  let steamForm = $state({ username: "", password: "", guard_code: "" });
  let steamStep = $state(1); // 1 = credentials, 2 = guard code
  let steamBusy = $state(false);

  async function loadSteam() {
    try {
      steam = await api.get("/steam/account");
    } catch (e) {
      toast(e.message, "error");
    }
  }
  // Step 1: trigger Steam to email a Guard code (login without a code).
  async function sendSteamCode() {
    if (!steamForm.username || !steamForm.password) return toast("Username and password required", "warn");
    steamBusy = true;
    try {
      const res = await api.post("/steam/send-code", {
        username: steamForm.username,
        password: steamForm.password,
      });
      if (res.status === "no_guard_needed") {
        await authorizeSteam(); // no Guard — finish immediately
      } else {
        steamStep = 2;
        toast("Steam Guard code sent to your account's email", "info");
      }
    } catch (e) {
      toast(e.message, "error");
    } finally {
      steamBusy = false;
    }
  }
  // Step 2: complete authorization with the emailed code.
  async function authorizeSteam() {
    steamBusy = true;
    try {
      await api.post("/steam/authorize", steamForm);
      toast("Steam account authorized", "success");
      steamForm = { username: "", password: "", guard_code: "" };
      steamStep = 1;
      await loadSteam();
    } catch (e) {
      toast(e.message, "error");
    } finally {
      steamBusy = false;
    }
  }
  async function forgetSteam() {
    if (!(await confirmDialog({ title: "Forget Steam account", body: "The cached login is kept on disk so re-adding won't re-trigger Steam Guard.", confirmText: "Forget" }))) return;
    try {
      await api.del("/steam/account");
      await loadSteam();
    } catch (e) {
      toast(e.message, "error");
    }
  }

  // Steam Web API key — for DayZ Workshop mod search (write-only; separate from the
  // SteamCMD login above, which downloads mods).
  let steamKey = $state({ configured: false });
  let steamKeyInput = $state("");
  let steamKeyBusy = $state(false);
  async function loadSteamKey() {
    steamKey = await api.get("/settings/steam-web-api-key").catch(() => ({ configured: false }));
  }
  async function saveSteamKey() {
    steamKeyBusy = true;
    try {
      steamKey = await api.put("/settings/steam-web-api-key", { key: steamKeyInput.trim() });
      steamKeyInput = "";
      toast(steamKey.configured ? "Steam Web API key saved" : "Steam Web API key cleared", "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      steamKeyBusy = false;
    }
  }

  // API tokens
  let tokens = $state([]);
  let newTokenName = $state("");
  let newTokenScope = $state(""); // "" = full; "transfer" = export only
  let createdToken = $state(null); // plaintext shown once

  // Notifications
  let channels = $state([]);
  let notifyServers = $state([]); // for the per-channel "scope to a server" picker
  let showNotify = $state(false);
  let notifyForm = $state({
    type: "telegram",
    token: "",
    chat_id: "",
    url: "",
    host: "",
    port: 587,
    username: "",
    password: "",
    from: "",
    to: "",
    server_id: "",
  });

  async function loadTokens() {
    try {
      tokens = await api.get("/tokens");
    } catch (e) {
      toast(e.message, "error");
    }
  }
  async function createToken() {
    if (!newTokenName) return toast("Name required", "warn");
    try {
      const res = await api.post("/tokens", { name: newTokenName, scope: newTokenScope });
      createdToken = res.token;
      newTokenName = "";
      newTokenScope = "";
      await loadTokens();
    } catch (e) {
      toast(e.message, "error");
    }
  }
  async function deleteToken(t) {
    if (!(await confirmDialog({ title: "Delete token", body: `Delete "${t.name}"?`, danger: true, confirmText: "Delete" }))) return;
    try {
      await api.del(`/tokens/${t.id}`);
      await loadTokens();
    } catch (e) {
      toast(e.message, "error");
    }
  }

  async function loadChannels() {
    try {
      channels = await api.get("/notifications");
      notifyServers = await api.get("/servers").catch(() => []);
    } catch (e) {
      toast(e.message, "error");
    }
  }
  async function createChannel() {
    try {
      await api.post("/notifications", notifyForm);
      toast("Channel added", "success");
      showNotify = false;
      notifyForm = { type: "telegram", token: "", chat_id: "", url: "", host: "", port: 587, username: "", password: "", from: "", to: "", server_id: "" };
      await loadChannels();
    } catch (e) {
      toast(e.message, "error");
    }
  }
  async function testChannel(c) {
    try {
      await api.post(`/notifications/${c.id}/test`);
      toast("Test sent", "success");
    } catch (e) {
      toast(e.message, "error");
    }
  }
  async function deleteChannel(c) {
    if (!(await confirmDialog({ title: "Delete channel", body: "Delete this notification channel?", danger: true, confirmText: "Delete" }))) return;
    try {
      await api.del(`/notifications/${c.id}`);
      await loadChannels();
    } catch (e) {
      toast(e.message, "error");
    }
  }

  async function loadTemplates() {
    try {
      templates = await api.get("/templates");
    } catch (e) {
      toast(e.message, "error");
    }
  }
  async function saveTemplate() {
    if (!editing.name || !editing.body) return toast("Name and body required", "warn");
    try {
      await api.post("/templates", editing);
      toast("Template saved", "success");
      editing = null;
      await loadTemplates();
    } catch (e) {
      toast(e.message, "error");
    }
  }
  async function deleteTemplate(t) {
    if (!(await confirmDialog({ title: "Delete template", body: `Delete "${t.name}"?`, danger: true, confirmText: "Delete" }))) return;
    try {
      await api.del(`/templates/${t.id}`);
      await loadTemplates();
    } catch (e) {
      toast(e.message, "error");
    }
  }

  function blank() {
    return {
      name: "",
      type: "local",
      path: "",
      host: "",
      port: 0,
      username: "",
      password: "",
      datastore: "",
      namespace: "",
      fingerprint: "",
      share: "",
      bucket: "",
      region: "",
      provider: "jottacloud",
      keep_n: 0,
      keep_days: 0,
    };
  }

  async function load() {
    try {
      targets = await api.get("/backup/targets");
    } catch (e) {
      toast(e.message, "error");
    }
  }
  // Network (public hostname / connect address)
  let network = $state({ public_hostname: "", detected: "", internal: "", effective: "" });
  let savingNetwork = $state(false);
  async function loadNetwork() {
    try {
      network = await api.get("/settings/network");
    } catch (e) {
      /* non-fatal */
    }
  }
  async function saveNetwork() {
    savingNetwork = true;
    try {
      const res = await api.put("/settings/network", {
        public_hostname: network.public_hostname,
        upnp_enabled: !!network.upnp_enabled,
        battlemetrics_token: network.battlemetrics_token ?? "",
      });
      network = { ...network, ...res };
      toast("Network settings saved", "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingNetwork = false;
    }
  }
  // Email (SMTP) — outbound mail for password-reset links, plus a test button.
  // The password is write-only: the API returns has_password, never the value.
  let email = $state({ host: "", port: "587", username: "", from: "", has_password: false, configured: false });
  let emailPw = $state("");
  let savingEmail = $state(false);
  let testEmailTo = $state("");
  let testingEmail = $state(false);
  async function loadEmail() {
    try {
      email = await api.get("/settings/email");
    } catch {
      /* non-fatal */
    }
  }
  async function saveEmail() {
    savingEmail = true;
    try {
      const body = {
        host: email.host || "",
        port: String(email.port || ""),
        username: email.username || "",
        from: email.from || "",
      };
      if (emailPw) body.password = emailPw; // blank = keep the stored password
      await api.put("/settings/email", body);
      emailPw = "";
      await loadEmail();
      toast("Email settings saved", "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingEmail = false;
    }
  }
  async function sendTestEmail() {
    testingEmail = true;
    try {
      await api.post("/settings/email/test", { to: testEmailTo || "" });
      toast("Test email sent", "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      testingEmail = false;
    }
  }

  // Public status page (opt-in up/down board at /status)
  let statusPage = $state({ enabled: false, title: "Server Status" });
  let savingStatusPage = $state(false);
  async function loadStatusPage() {
    try {
      statusPage = await api.get("/settings/status-page");
    } catch (e) {
      /* non-fatal */
    }
  }
  async function saveStatusPage() {
    savingStatusPage = true;
    try {
      statusPage = await api.put("/settings/status-page", {
        enabled: !!statusPage.enabled,
        title: statusPage.title || "",
      });
      toast("Status page settings saved", "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingStatusPage = false;
    }
  }

  // Beacon (voluntary, opt-in install ping)
  let beacon = $state({ enabled: false, url: "", instance_id: "", version: "", receiver_enabled: false });
  let savingBeacon = $state(false);
  let testingBeacon = $state(false);
  let beaconStats = $state(null);
  async function testBeacon() {
    testingBeacon = true;
    try {
      const r = await api.post("/settings/beacon/test", { url: beacon.url || "" });
      if (r.ok) toast(`Collector reachable (HTTP ${r.status})`, "success");
      else toast(r.error || "Collector not reachable", "error");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      testingBeacon = false;
    }
  }
  async function loadBeacon() {
    try {
      beacon = await api.get("/settings/beacon");
      if (beacon.receiver_enabled) loadBeaconStats();
    } catch (e) {
      /* non-fatal */
    }
  }
  async function loadBeaconStats() {
    try {
      beaconStats = await api.get("/beacon/stats");
    } catch (e) {
      beaconStats = null;
    }
  }
  async function saveBeacon() {
    savingBeacon = true;
    try {
      // Don't send receiver_enabled — the collector role is managed out-of-band, so
      // saving client settings here must never flip it. The backend leaves any field
      // we omit unchanged.
      const body = {
        enabled: !!beacon.enabled,
        url: beacon.url || "",
      };
      // The publish settings only exist on a collector, and only send when they're
      // on screen — on every other instance those fields aren't rendered and would
      // post undefined.
      if (beacon.receiver_enabled) {
        body.public_count_enabled = !!beacon.public_count_enabled;
        const min = parseInt(beacon.public_count_min, 10);
        if (!isNaN(min)) body.public_count_min = min;
      }
      beacon = await api.put("/settings/beacon", body);
      toast("Beacon settings saved", "success");
      if (beacon.receiver_enabled) loadBeaconStats();
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingBeacon = false;
    }
  }

  // Nightly backup verification
  // Panel-wide nightly backup policy (a managed global backup schedule).
  let backupPolicy = $state({ enabled: false, hour: 3, target_id: "" });
  let savingBackupPolicy = $state(false);
  async function loadBackupPolicy() {
    try {
      backupPolicy = await api.get("/backup-policy");
    } catch {
      /* non-fatal */
    }
  }
  async function saveBackupPolicy() {
    if (backupPolicy.enabled && !backupPolicy.target_id) {
      return toast("Pick a backup target first", "warn");
    }
    savingBackupPolicy = true;
    try {
      backupPolicy = await api.put("/backup-policy", {
        enabled: !!backupPolicy.enabled,
        hour: Number(backupPolicy.hour) || 0,
        target_id: backupPolicy.target_id || "",
      });
      toast("Backup policy saved", "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingBackupPolicy = false;
    }
  }

  // Backing up the PANEL itself — the database and the one key every stored
  // credential is encrypted with. See internal/panelbackup for why the archive
  // must contain that key, and therefore why it must be encrypted.
  let panelBackup = $state({ enabled: false, hour: 4, keep: 7, target_id: "", passphrase_set: false, last_day: "" });
  let panelPass = $state("");
  let savingPanelBackup = $state(false);
  let runningPanelBackup = $state(false);
  let panelBackupHistory = $state([]);
  async function loadPanelBackup() {
    try {
      panelBackup = await api.get("/panel/backup");
      panelBackupHistory = await api.get("/panel/backup/history");
    } catch {
      /* non-fatal */
    }
  }
  async function savePanelBackup() {
    savingPanelBackup = true;
    try {
      panelBackup = await api.put("/panel/backup", {
        enabled: !!panelBackup.enabled,
        target_id: panelBackup.target_id || "",
        hour: Number(panelBackup.hour) || 0,
        keep: Number(panelBackup.keep) || 0,
        passphrase: panelPass,
      });
      panelPass = "";
      toast("Panel backup saved", "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingPanelBackup = false;
    }
  }
  async function runPanelBackupNow() {
    runningPanelBackup = true;
    try {
      const r = await api.post("/panel/backup/run", {});
      toast("Panel backup written: " + r.path, "success");
      panelBackupHistory = await api.get("/panel/backup/history");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      runningPanelBackup = false;
    }
  }

  // Confirmation prompts before a stop or a restart. Panel-wide and on by
  // default; the value also rides on /auth/me, so after saving the user store is
  // reloaded and the buttons change behaviour without a page refresh.
  // Operator-supplied analytics. Empty by default and empty on every install that
  // never touches it — the panel itself measures nothing.
  let analytics = $state({ snippet: "", origins: [] });
  let savingAnalytics = $state(false);
  async function loadAnalytics() {
    try {
      analytics = await api.get("/settings/analytics");
    } catch {
      /* non-fatal */
    }
  }
  async function saveAnalytics() {
    savingAnalytics = true;
    try {
      analytics = await api.put("/settings/analytics", { snippet: analytics.snippet || "" });
      toast(
        analytics.snippet
          ? `Saved. Allowed: ${analytics.origins.join(", ") || "nothing external"}`
          : "Analytics removed",
        "success",
      );
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingAnalytics = false;
    }
  }

  // Panel profile. Chosen here or in the setup guide; the effective value rides
  // on /auth/me, so loadUser() after a change moves the whole UI at once.
  let panelProfile = $state(null); // GET /settings/panel-profile
  let savingProfile = $state(false);
  async function loadPanelProfile() {
    try {
      panelProfile = await api.get("/settings/panel-profile");
    } catch {
      /* non-fatal */
    }
  }
  async function savePanelProfile(body, msg) {
    savingProfile = true;
    try {
      panelProfile = await api.put("/settings/panel-profile", body);
      await loadUser();
      if (msg) toast(msg, "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingProfile = false;
    }
  }
  // Reload when the guide closes, so a choice made there shows here too.
  $effect(() => {
    if (!$guideRequested) loadPanelProfile();
  });

  let confirmActions = $state({ enabled: true });
  let savingConfirmActions = $state(false);
  async function loadConfirmActions() {
    try {
      confirmActions = await api.get("/settings/confirm-actions");
    } catch {
      /* non-fatal */
    }
  }
  async function saveConfirmActions() {
    savingConfirmActions = true;
    try {
      confirmActions = await api.put("/settings/confirm-actions", { enabled: !!confirmActions.enabled });
      await loadUser();
      toast(confirmActions.enabled ? "Stop and restart will ask first" : "Stop and restart act immediately", "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingConfirmActions = false;
    }
  }

  // Claude connector (MCP). The panel speaks the Model Context Protocol at
  // /api/mcp; adding it in Claude runs an OAuth flow against this panel, so the
  // only thing to show here is the URL, what is connected, and a way to cut it.
  let mcp = $state(null); // { url, public, tools }
  let connections = $state([]);
  async function loadMCP() {
    mcp = await api.get("/mcp/info").catch(() => null);
    connections = (await api.get("/mcp/connections").catch(() => [])) || [];
  }
  async function revokeConnection(c) {
    if (!(await confirmDialog({
      title: "Disconnect " + c.name,
      body: c.name + " will lose access to this panel immediately. It can reconnect only by asking you to approve again.",
      confirmText: "Disconnect",
      danger: true,
    }))) return;
    try {
      await api.del(`/mcp/connections/${c.client_id}`);
      toast(c.name + " disconnected", "success");
      await loadMCP();
    } catch (e) {
      toast(e.message, "error");
    }
  }

  let backupVerify = $state({ enabled: false, last_run: "" });
  let savingBackupVerify = $state(false);
  async function loadBackupVerify() {
    try {
      backupVerify = await api.get("/settings/backup-verify");
    } catch {
      /* non-fatal */
    }
  }
  async function saveBackupVerify() {
    savingBackupVerify = true;
    try {
      backupVerify = await api.put("/settings/backup-verify", { enabled: !!backupVerify.enabled });
      toast("Backup verification settings saved", "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingBackupVerify = false;
    }
  }

  // Discord status board (auto-updating embed via webhook)
  let discord = $state({ enabled: false, configured: false });
  let discordWebhook = $state("");
  let savingDiscord = $state(false);
  let postingDiscord = $state(false);
  async function loadDiscord() {
    try {
      discord = await api.get("/settings/discord-status");
    } catch (e) {
      /* non-fatal */
    }
  }
  async function saveDiscord() {
    savingDiscord = true;
    try {
      const body = { enabled: !!discord.enabled };
      if (discordWebhook.trim()) body.webhook = discordWebhook.trim();
      discord = await api.put("/settings/discord-status", body);
      discordWebhook = "";
      toast("Discord status board saved", "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingDiscord = false;
    }
  }
  async function postDiscord() {
    postingDiscord = true;
    try {
      await api.post("/settings/discord-status/post", {});
      toast("Posted to Discord", "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      postingDiscord = false;
    }
  }

  // Discord control bot (two-way slash commands). Token is write-only; the API
  // only reports whether one is configured.
  let bot = $state({ configured: false, control_channel: "" });
  let botToken = $state("");
  let savingBot = $state(false);
  async function loadBot() {
    try {
      bot = await api.get("/settings/discord-bot");
    } catch {
      /* admin-only; leave defaults */
    }
  }
  async function saveBot() {
    savingBot = true;
    try {
      const body = { control_channel: bot.control_channel || "" };
      if (botToken.trim()) body.token = botToken.trim();
      bot = await api.put("/settings/discord-bot", body);
      botToken = "";
      toast("Discord bot saved — reconnecting", "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingBot = false;
    }
  }

  let upnpStatus = $state(null);
  let checkingUpnp = $state(false);
  async function checkUpnp() {
    checkingUpnp = true;
    try {
      upnpStatus = await api.get("/upnp/status");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      checkingUpnp = false;
    }
  }

  // UniFi port forwarding
  let unifi = $state({ url: "", username: "", password: "", site: "default", enabled: false, configured: false });
  let orphans = $state(null);      // null = not looked yet; [] = looked, nothing found
  let orphanHost = $state("");
  let orphanBusy = $state(false);

  async function findOrphans() {
    orphanBusy = true;
    try {
      const res = await api.get("/settings/unifi/orphans");
      orphans = res.orphans || [];
      orphanHost = res.this_host || "";
    } catch (e) {
      toast(e.message, "error", 9000);
    } finally {
      orphanBusy = false;
    }
  }

  async function cleanupOrphans() {
    if (!(await confirmDialog({
      title: `Delete ${orphans.length} port-forward rule${orphans.length === 1 ? "" : "s"}`,
      body: "They are removed from your UniFi controller now. Rules belonging to your other panels are not touched.",
      confirmText: "Delete",
    }))) return;
    orphanBusy = true;
    try {
      const res = await api.post("/settings/unifi/cleanup");
      toast(`Deleted ${(res.deleted || []).length}`, "success");
      if ((res.failed || []).length) toast(`${res.failed.length} could not be deleted: ${res.failed[0]}`, "error", 12000);
      await findOrphans();
    } catch (e) {
      toast(e.message, "error", 9000);
    } finally {
      orphanBusy = false;
    }
  }
  let savingUnifi = $state(false);
  let testingUnifi = $state(false);
  async function loadUnifi() {
    try {
      unifi = { ...unifi, ...(await api.get("/settings/unifi")), password: "" };
    } catch (e) {
      /* non-fatal */
    }
  }
  async function saveUnifi() {
    savingUnifi = true;
    try {
      const res = await api.put("/settings/unifi", unifi);
      unifi = { ...unifi, ...res, password: "" };
      toast("UniFi settings saved", "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingUnifi = false;
    }
  }
  async function testUnifi() {
    testingUnifi = true;
    try {
      const res = await api.post("/settings/unifi/test", unifi);
      toast(`UniFi connected — ${res.rules} port-forward rules found`, "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      testingUnifi = false;
    }
  }

  // AI assistant (advisory features — admin brings their own LLM)
  let ai = $state({ provider: "openai", model: "", base_url: "", api_key: "", enabled: false, configured: false, digest_enabled: false, digest_hour: 8, actions_enabled: false, proactive_level: 0, proactive_triggers: "crash,slowstart,resource,host", chat_data_level: 1, llm_local: false, llm_host: "" });
  // Kvasir proactive trigger checkboxes ↔ the csv string on `ai`.
  const PROACTIVE_TRIGGERS = [
    ["crash", "Crashes / faults"],
    ["slowstart", "Slow / failed starts"],
    ["resource", "Resource alarms"],
    ["host", "Panel / host problems"],
    ["anomaly", "Player / traffic anomalies"],
  ];
  function toggleTrigger(key) {
    const set = new Set((ai.proactive_triggers || "").split(",").map((t) => t.trim()).filter(Boolean));
    set.has(key) ? set.delete(key) : set.add(key);
    ai.proactive_triggers = [...set].join(",");
  }
  const hasTrigger = (key) => (ai.proactive_triggers || "").split(",").map((t) => t.trim()).includes(key);
  let savingAi = $state(false);
  let testingAi = $state(false);
  const aiProviders = ["openai", "anthropic", "openrouter", "deepseek", "mistral", "ollama", "custom"];
  async function loadAi() {
    try {
      ai = { ...ai, ...(await api.get("/ai/config")), api_key: "" };
    } catch (e) {
      /* non-fatal */
    }
  }
  async function saveAi() {
    savingAi = true;
    try {
      await api.put("/ai/config", ai);
      toast("AI settings saved", "success");
      await loadAi();
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingAi = false;
    }
  }
  async function testAi() {
    testingAi = true;
    try {
      const r = await api.post("/ai/config/test", {});
      toast(`AI connected — replied: ${r.reply}`, "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      testingAi = false;
    }
  }

  // NPM (Nginx Proxy Manager) subdomain routing
  let npm = $state({ url: "", email: "", password: "", base_domain: "", internal_host: "", le_email: "", enabled: false, configured: false });
  let savingNpm = $state(false);
  let testingNpm = $state(false);
  async function loadNpm() {
    try {
      npm = { ...npm, ...(await api.get("/settings/npm")), password: "" };
    } catch (e) {
      /* non-fatal */
    }
  }
  async function saveNpm() {
    savingNpm = true;
    try {
      const res = await api.put("/settings/npm", npm);
      npm = { ...npm, ...res, password: "" };
      toast("NPM settings saved", "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingNpm = false;
    }
  }
  async function testNpm() {
    testingNpm = true;
    try {
      const res = await api.post("/settings/npm/test", npm);
      toast(`NPM connected — ${res.hosts} proxy hosts found`, "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      testingNpm = false;
    }
  }

  // Cloudflare Tunnel subdomain routing
  let cf = $state({ token: "", account_id: "", zone_id: "", tunnel_id: "", base_domain: "", internal_host: "", enabled: false, configured: false });
  let savingCf = $state(false);
  let testingCf = $state(false);
  async function loadCf() {
    try {
      cf = { ...cf, ...(await api.get("/settings/cloudflare")), token: "" };
    } catch (e) {
      /* non-fatal */
    }
  }
  async function saveCf() {
    savingCf = true;
    try {
      const res = await api.put("/settings/cloudflare", cf);
      cf = { ...cf, ...res, token: "" };
      toast("Cloudflare settings saved", "success");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingCf = false;
    }
  }
  async function testCf() {
    testingCf = true;
    try {
      const res = await api.post("/settings/cloudflare/test", cf);
      toast(`Cloudflare token OK${res.zone_id ? " — zone resolved" : ""}`, "success");
      if (res.zone_id) cf.zone_id = res.zone_id;
    } catch (e) {
      toast(e.message, "error");
    } finally {
      testingCf = false;
    }
  }

  // Kvasir Watchers — log-pattern rules.
  let watchers = $state([]);
  let watcherServers = $state([]); // for the per-server scope dropdown
  const WATCHER_PRESETS = [
    { name: "Failed logins", pattern: "(?i)failed (login|password|authentication)|authentication failure|invalid user", threshold: 5, window_secs: 120, action: "kvasir" },
    { name: "HTTP 5xx spike", pattern: "\" 5\\d\\d ", threshold: 10, window_secs: 60, action: "kvasir" },
    { name: "Database errors", pattern: "(?i)(deadlock|too many connections|out of memory|corrupt|SQLSTATE|slow query)", threshold: 3, window_secs: 120, action: "kvasir" },
    { name: "DayZ: suspicious admin log", pattern: "(?i)(hit by Player|killed by Player).*", threshold: 8, window_secs: 60, action: "notify" },
    { name: "Out of memory", pattern: "(?i)(out of memory|OOM|java.lang.OutOfMemoryError|Killed process)", threshold: 1, window_secs: 300, action: "kvasir" },
  ];
  let watcherForm = $state(null); // null = closed; else the editing/creating object
  let watcherBusy = $state(false);
  async function loadWatchers() {
    watchers = await api.get("/watchers").catch(() => []);
  }
  function newWatcher(preset) {
    watcherForm = {
      id: "", server_id: "", name: "", pattern: "", threshold: 3, window_secs: 60, action: "kvasir", enabled: true,
      ...(preset || {}),
    };
  }
  function editWatcher(w) {
    watcherForm = { ...w };
  }
  async function saveWatcher() {
    if (!watcherForm.name.trim() || !watcherForm.pattern.trim()) {
      toast("Name and pattern are required", "error");
      return;
    }
    watcherBusy = true;
    try {
      if (watcherForm.id) await api.put(`/watchers/${watcherForm.id}`, watcherForm);
      else await api.post("/watchers", watcherForm);
      toast("Watcher saved", "success");
      watcherForm = null;
      await loadWatchers();
    } catch (e) {
      toast(e.message, "error");
    } finally {
      watcherBusy = false;
    }
  }
  async function deleteWatcher(w) {
    if (!(await confirmDialog({ title: "Delete watcher", body: `Delete "${w.name}"?`, danger: true, confirmText: "Delete" }))) return;
    try {
      await api.del(`/watchers/${w.id}`);
      await loadWatchers();
    } catch (e) {
      toast(e.message, "error");
    }
  }
  async function loadWatcherServers() {
    watcherServers = await api.get("/servers").then((r) => r.map((s) => ({ id: s.id, name: s.name }))).catch(() => []);
  }
  // Kvasir watcher suggestions — the AI reads one server's rune type + recent log
  // and proposes rules; each is added explicitly, nothing is created on its own.
  let suggestServerId = $state("");
  let suggestBusy = $state(false);
  let watcherSuggestions = $state(null); // null = nothing requested yet, [] = none found
  // The server the current suggestions belong to — captured at request time, so a
  // later dropdown change can't silently re-target where "+ Add" lands.
  let suggestedFor = $state(null); // { id, name }
  async function suggestWatchers() {
    if (!suggestServerId) return;
    suggestBusy = true;
    watcherSuggestions = null;
    suggestedFor = { id: suggestServerId, name: watcherServers.find((s) => s.id === suggestServerId)?.name || "server" };
    try {
      const r = await api.post(`/servers/${suggestServerId}/watchers/suggest`);
      watcherSuggestions = r.suggestions || [];
    } catch (e) {
      toast(e.message, "error");
      suggestedFor = null;
    } finally {
      suggestBusy = false;
    }
  }
  async function addSuggestion(sg) {
    try {
      await api.post("/watchers", {
        server_id: suggestedFor.id, name: sg.name, pattern: sg.pattern,
        threshold: sg.threshold, window_secs: sg.window_secs, action: sg.action, enabled: true,
      });
      watcherSuggestions = watcherSuggestions.filter((x) => x !== sg);
      toast(`Watcher added to ${suggestedFor.name}`, "success");
      await loadWatchers();
    } catch (e) {
      toast(e.message, "error");
    }
  }

  // Host migration — export/import a panel-settings bundle (Settings → System).
  const MIGRATE_GROUPS = [
    ["channels", "Notification channels"],
    ["ai", "Kvasir / AI config"],
    ["integrations", "Integrations (Steam, Discord, BattleMetrics)"],
    ["network", "Network (NPM, Cloudflare, UniFi, domains)"],
    ["rune_repos", "Rune repositories"],
    ["watchers", "Global watchers"],
    ["users", "Users & permissions"],
  ];
  let migrateSel = $state({ channels: true, ai: true, integrations: true, network: false, rune_repos: true, watchers: true, users: false });
  let migrateSrvSel = $state({}); // server id -> include in the archive
  let migrateSkipExisting = $state(true);
  let migrateResult = $state(null); // settings summary (json import)
  let migrateServersResult = $state(null); // per-server rows (archive import)
  let migrateAllServers = $derived(watcherServers.length > 0 && watcherServers.every((sv) => migrateSrvSel[sv.id]));
  function toggleAllMigrateServers() {
    const on = !migrateAllServers;
    const next = {};
    for (const sv of watcherServers) next[sv.id] = on;
    migrateSrvSel = next;
  }
  // Export/import progress — an archive can be gigabytes, so a dead button reads
  // as a hang. Export streams (bytes received); import uses XHR for real upload
  // percentage, then a processing phase while the target unpacks.
  let migrateExporting = $state(false);
  let migrateExportedBytes = $state(0);
  let migrateImporting = $state(""); // "" | "uploading" | "processing"
  let migrateUploadPct = $state(0);
  function fmtMB(n) {
    return `${(n / 1048576).toFixed(1)} MB`;
  }
  async function exportPanelSettings() {
    if (migrateExporting) return;
    const include = Object.entries(migrateSel).filter(([, v]) => v).map(([k]) => k).join(",");
    const servers = Object.entries(migrateSrvSel).filter(([, v]) => v).map(([k]) => k).join(",");
    if (servers) {
      // The archive can be many gigabytes. Buffering it in page memory kills the
      // tab (Safari reloaded a real 9 GB export), so hand it to the browser's own
      // download manager via plain navigation — it streams to disk and shows its
      // own progress. The cookie rides along; Content-Disposition makes it save.
      const a = document.createElement("a");
      a.href = `/api/migration/export?include=${include}&servers=${servers}`;
      a.download = "panel-migration.ygg.tar.gz";
      a.click();
      toast("Download started — follow it in the browser's download list. The file holds secrets; treat it like a password.", "info");
      return;
    }
    // Settings-only bundles are tiny — fetch keeps the nicer error handling.
    migrateExporting = true;
    migrateExportedBytes = 0;
    try {
      const res = await api.raw(`/panel/export?include=${include}`);
      if (!res.ok) throw new Error((await res.json().catch(() => ({}))).error || `HTTP ${res.status}`);
      const blob = await res.blob();
      const a = document.createElement("a");
      a.href = URL.createObjectURL(blob);
      a.download = "panel-settings.yggpanel.json";
      a.click();
      URL.revokeObjectURL(a.href);
      toast("Bundle downloaded — it contains secrets, treat it like a password", "info");
    } catch (e) {
      toast(e.message, "error");
    } finally {
      migrateExporting = false;
    }
  }
  async function importPanelSettings(ev) {
    const file = ev.target.files?.[0];
    ev.target.value = "";
    if (!file) return;
    migrateResult = null;
    migrateServersResult = null;
    try {
      if (file.name.endsWith(".json")) {
        const bundle = JSON.parse(await file.text());
        migrateResult = await api.post("/panel/import", bundle);
        toast("Settings bundle merged", "success");
      } else {
        migrateImporting = "uploading";
        migrateUploadPct = 0;
        const data = await new Promise((resolve, reject) => {
          const xhr = new XMLHttpRequest();
          xhr.open("POST", `/api/migration/import?skip_existing=${migrateSkipExisting ? 1 : 0}`);
          xhr.upload.onprogress = (e) => {
            if (e.lengthComputable) migrateUploadPct = Math.round((e.loaded / e.total) * 100);
            if (e.loaded >= e.total) migrateImporting = "processing"; // upload done; target is unpacking
          };
          xhr.onload = () => {
            try {
              const d = JSON.parse(xhr.responseText);
              xhr.status < 400 ? resolve(d) : reject(new Error(d.error || `HTTP ${xhr.status}`));
            } catch {
              reject(new Error(`HTTP ${xhr.status}`));
            }
          };
          xhr.onerror = () => reject(new Error("upload failed"));
          xhr.send(file);
        });
        migrateResult = data.panel || null;
        migrateServersResult = data.servers || [];
        toast("Migration archive imported", "success");
      }
    } catch (e) {
      toast(e.message, "error");
    } finally {
      migrateImporting = "";
    }
  }

  onMount(() => {
    load();
    loadTemplates();
    loadTokens();
    loadChannels();
    loadSteam();
    loadSteamKey();
    loadWatchers();
    loadWatcherServers();
    load2fa();
    loadPasskeys();
    loadBlocking();
    loadGithub();
    loadRegistries();
    loadBuild();
    loadAutoUpdate();
    loadOSUpdates();
    loadNetwork();
    loadEmail();
    loadStatusPage();
    loadBeacon();
    loadDiscord();
    loadBot();
    loadConfirmActions();
    loadAnalytics();
    loadMCP();
    loadBackupVerify();
    loadBackupPolicy();
    loadPanelBackup();
    loadUnifi();
    loadNpm();
    loadCf();
    loadAi();
  });

  // Saving an rclone target logs in to the service, which takes seconds — and
  // a Jottacloud token works once, so a second click must not send it again.
  let savingTarget = $state(false);
  async function saveTarget() {
    if (!form.name) return toast("Name required", "warn");
    if (savingTarget) return;
    savingTarget = true;
    try {
      const body = { ...form, port: Number(form.port) || 0 };
      if (editingId) {
        await api.put(`/backup/targets/${editingId}`, body);
        toast("Target saved", "success");
      } else {
        await api.post("/backup/targets", body);
        toast("Target created", "success");
      }
      showCreate = false;
      editingId = null;
      form = blank();
      await load();
    } catch (e) {
      toast(e.message, "error");
    } finally {
      savingTarget = false;
    }
  }

  function startEdit(t) {
    editingId = t.id;
    // Prefill everything the list exposes; the password is never sent back, so it
    // stays blank and "leave blank to keep current" applies on save.
    form = {
      name: t.name, type: t.type, path: t.path || "", host: t.host || "",
      port: t.port || 0, username: t.username || "", password: "",
      share: t.share || "", keep_n: t.keep_n || 0, keep_days: t.keep_days || 0,
      has_password: !!t.has_password,
      // Without these an edit would post empty strings over a working PBS target
      // and break it on save — the same class of bug as the password, but with no
      // "leave blank to keep" to soften it.
      datastore: t.datastore || "", namespace: t.namespace || "", fingerprint: t.fingerprint || "",
      bucket: t.bucket || "", region: t.region || "", provider: t.provider || "jottacloud",
    };
    showCreate = true;
  }

  // Object storage: no host login, a bucket instead, and the path is a folder in it.
  const cloudTypes = ["s3", "gcs", "azure"];
  const isCloud = (t) => cloudTypes.includes(t);
  // Services reached through rclone. Those marked oauth log in through
  // `rclone authorize` on the admin's own computer, which prints a token.
  const rcloneServices = [
    { id: "jottacloud", label: "Jottacloud" },
    { id: "dropbox", label: "Dropbox", oauth: true },
    { id: "onedrive", label: "OneDrive", oauth: true },
    { id: "drive", label: "Google Drive", oauth: true },
    { id: "box", label: "Box", oauth: true },
    { id: "pcloud", label: "pCloud", oauth: true },
    { id: "mega", label: "Mega" },
    { id: "webdav", label: "WebDAV / Nextcloud / ownCloud" },
    { id: "custom", label: "Other (paste an rclone config section)" },
  ];
  const rcloneService = (id) => rcloneServices.find((x) => x.id === id) || rcloneServices[0];

  function newTarget() {
    editingId = null;
    form = blank();
    browseOpen = false;
    showCreate = true;
  }

  // Directory picker for a "local" target path — a read-only host dir listing so
  // you don't have to remember/type the exact mountpoint.
  let browseOpen = $state(false);
  let browsePath = $state("/");
  let browseParent = $state("/");
  let browseDirs = $state([]);
  let browseLoading = $state(false);
  async function browseLoad(p) {
    browseLoading = true;
    try {
      const r = await api.get(`/backup/browse?path=${encodeURIComponent(p)}`);
      browsePath = r.path;
      browseParent = r.parent;
      browseDirs = r.dirs || [];
    } catch (e) {
      toast(e.message, "error");
    } finally {
      browseLoading = false;
    }
  }
  function openBrowse() {
    browseOpen = true;
    browseLoad(form.path && form.path.startsWith("/") ? form.path : "/");
  }
  function pickBrowse() {
    form.path = browsePath;
    browseOpen = false;
  }

  async function test(t) {
    try {
      await api.post(`/backup/targets/${t.id}/test`);
      toast(`${t.name}: reachable`, "success");
    } catch (e) {
      toast(`${t.name}: ${e.message}`, "error");
    }
  }

  async function del(t) {
    if (!(await confirmDialog({ title: "Delete backup target", body: `Delete "${t.name}"?`, danger: true, confirmText: "Delete" }))) return;
    try {
      await api.del(`/backup/targets/${t.id}`);
      await load();
    } catch (e) {
      toast(e.message, "error");
    }
  }
</script>

<div class="flex flex-wrap items-center gap-3 mb-4">
  <h1 class="text-2xl font-semibold">Settings</h1>
  <!-- Search across every tab, not just this one: the hard part here is knowing
       which tab a setting lives in. -->
  <div class="relative ml-auto w-full sm:w-80">
    <input
      class="input w-full"
      type="search"
      placeholder="Search settings…"
      aria-label="Search settings"
      bind:value={query}
      onkeydown={searchKeydown}
    />
    {#if query.trim().length >= 2}
      <div class="absolute z-40 mt-1 w-full card p-1 max-h-80 overflow-auto shadow-lg">
        {#if hits.length === 0}
          <!-- "No SECTION matches", not "no setting". Sections are indexed
               completely; fields are only indexed where they are rendered, so
               anything inside a dialog (a backup target's fields, a rune's
               variables) is invisible here. Claiming no setting matches would be
               the worst kind of wrong: it reads as "that does not exist". -->
          <div class="px-3 py-2 text-sm text-muted">
            No section matches “{query.trim()}”. Fields inside dialogs aren’t searched —
            try the section they live in.
          </div>
        {:else}
          {#each hits as h, i}
            <button
              class="w-full text-left px-3 py-2 rounded text-sm {i === hitIndex
                ? 'bg-panel2 text-text'
                : 'hover:bg-panel2 text-text'}"
              onclick={() => goToHit(h)}
              onmouseenter={() => (hitIndex = i)}
            >
              <div class="flex items-baseline gap-2">
                <span class="truncate">{h.title}</span>
                <span class="ml-auto shrink-0 text-[11px] uppercase tracking-wide text-muted">
                  {tabLabel(h.tab)}
                </span>
              </div>
              {#if h.detail}
                <div class="text-xs text-muted truncate">{h.detail}</div>
              {/if}
            </button>
          {/each}
        {/if}
      </div>
    {/if}
  </div>
</div>

<div class="flex flex-wrap gap-1 border-b border-border mb-6">
  {#each settingsTabs as t}
    <button
      class="px-3 py-2 text-sm border-b-2 -mb-px {tab === t.id
        ? 'border-accent text-text font-medium'
        : 'border-transparent text-muted hover:text-text'}"
      onclick={() => selectTab(t.id)}
    >
      {t.label}
    </button>
  {/each}
</div>

<!-- Two columns: the settings themselves, and a sticky index of the current tab's
     sections. These pages run to thousands of lines rendered, so finding one
     setting meant scrolling and hoping. SectionNav reads the headings from the DOM,
     so it stays correct as sections are added. -->
<div class="flex gap-6 items-start" bind:this={settingsRoot}>
  <div class="flex-1 min-w-0" bind:this={settingsContent}>

<div data-tab="system" class:hidden={tab !== "system"}>
<!-- Panel profile -->
<h2 class="text-xl font-semibold mb-2">Panel profile</h2>
<p class="text-muted mb-3 text-sm">
  What this panel runs. It decides what the menu and dashboard show — an Apps &amp; Web panel has no
  player counts, bans or Steam settings — and nothing else: servers, runes and settings stay as they are.
  Each server still shows only what its own rune supports.
</p>
<div class="card p-4 mb-10 max-w-3xl space-y-3">
  <div class="grid gap-2 sm:grid-cols-3" role="radiogroup" aria-label="Panel profile">
    {#each PROFILES as p}
      <button
        type="button"
        role="radio"
        aria-checked={$profile === p.id}
        disabled={savingProfile}
        class="text-left rounded-lg border p-3 transition-colors {$profile === p.id
          ? 'border-accent bg-accent/10'
          : 'border-border hover:bg-panel2/60'}"
        onclick={() => $profile !== p.id && savePanelProfile({ profile: p.id }, `Panel profile: ${p.label}`)}
      >
        <div class="font-medium"><span aria-hidden="true">{p.icon}</span> {p.label}</div>
        <div class="text-xs text-muted mt-0.5">{p.blurb}</div>
      </button>
    {/each}
  </div>
  {#if panelProfile && !panelProfile.chosen}
    <p class="text-xs text-muted">
      No profile chosen yet, so everything is shown (the same as Hybrid){panelProfile.suggested
        ? ` — the guide suggests ${PROFILES.find((x) => x.id === panelProfile.suggested)?.label}`
        : ""}.
    </p>
  {/if}
  <div class="flex flex-wrap items-center gap-2 pt-1">
    <button class="btn-ghost" onclick={() => guideRequested.set(true)}>Open the setup guide</button>
    {#if panelProfile?.guide_dismissed}
      <span class="text-xs text-muted">The guide is hidden for good and only opens from here.</span>
      {#if !panelProfile.chosen}
        <button class="btn-ghost text-xs" disabled={savingProfile}
          onclick={() => savePanelProfile({ guide_dismissed: false }, "The guide will open by itself until a profile is chosen")}
          title="Let the guide open by itself again on the next visit, until a profile is chosen.">Let it open by itself again</button>
      {/if}
    {/if}
  </div>
</div>

<!-- Panel name -->
<h2 class="text-xl font-semibold mb-2 mt-10">Panel name</h2>
<p class="text-muted mb-3 text-sm">
  A friendly name for this panel, shown in the sidebar and the browser tab — handy when you run
  several panels. Leave blank for the default "Yggdrasil Panel".
</p>
<div class="card p-4 mb-10 max-w-xl flex gap-2">
  <input class="input flex-1" bind:value={panelName} maxlength="60" placeholder="Yggdrasil Panel"
    onkeydown={(e) => e.key === "Enter" && savePanelName()} />
  <button class="btn-primary shrink-0" onclick={savePanelName} disabled={savingPanelName}>Save</button>
</div>

<!-- Confirmations -->
<h2 class="text-xl font-semibold mb-2 mt-10">Confirmations</h2>
<p class="text-muted mb-3 text-sm">
  Stop and Restart act the instant they are pressed — anyone connected is disconnected, with no undo
  — and they sit right next to each other. With this on, both ask first, on a single server and on a
  selection. Start is never held up, and this is a guard against mis-clicks, not a permission:
  schedules, the Discord bot and the API are unaffected.
</p>
<div class="card p-4 mb-10 max-w-xl">
  <label class="inline-flex items-center gap-2 text-sm cursor-pointer">
    <input type="checkbox" bind:checked={confirmActions.enabled} onchange={saveConfirmActions} disabled={savingConfirmActions} />
    Ask before stopping or restarting a server
  </label>
</div>

<!-- Claude connector -->
<h2 class="text-xl font-semibold mb-2 mt-10">Claude connector</h2>
<p class="text-muted mb-3 text-sm">
  Let Claude read and drive this panel in conversation — "is anything down?", "show me the last
  hundred lines from the Minecraft server", "restart it". Add the URL below in Claude under
  <b>Settings → Connectors → Add custom connector</b>; Claude opens this panel so you can approve it,
  and it then acts with <em>your</em> permissions and shows up in the audit log like anything else.
</p>
<div class="card p-4 mb-10 max-w-xl">
  {#if mcp}
    <div class="flex gap-2 items-center">
      <input class="input flex-1 font-mono text-sm" readonly value={mcp.url} onclick={(e) => e.target.select()} />
      <button class="btn-ghost shrink-0" onclick={() => { navigator.clipboard.writeText(mcp.url); toast("Copied", "success"); }}>Copy</button>
    </div>
    <p class="text-xs text-muted mt-2">{mcp.tools} tools available to a connected client.</p>
    {#if !mcp.public}
      <p class="text-xs text-warn mt-2">
        This address is not reachable from the internet, so Claude's servers cannot connect to it.
        A connector needs a public HTTPS address; on a LAN-only panel, use an API token with a local
        MCP client instead.
      </p>
    {/if}
    {#if connections.length}
      <div class="mt-4 border-t border-border pt-3">
        <p class="text-sm font-medium mb-2">Connected</p>
        {#each connections as c}
          <div class="flex items-center justify-between gap-2 py-1">
            <span class="text-sm">{c.name} <span class="text-muted text-xs">· since {formatTime(c.connected_at)}</span></span>
            <button class="btn-ghost text-warn px-2 py-1 text-xs" onclick={() => revokeConnection(c)}>Disconnect</button>
          </div>
        {/each}
      </div>
    {/if}
  {:else}
    <p class="text-muted text-sm">Loading…</p>
  {/if}
</div>

<!-- Panel updates -->
<h2 class="text-xl font-semibold mb-2">Panel updates</h2>
<div class="card p-4 mb-10">
  {#if build}
    <div class="flex items-center gap-3 flex-wrap">
      <span class="text-sm">Version <span class="font-mono">{build.version}</span></span>
      {#if build.update_available}
        <span class="badge bg-warn/20 text-warn">{build.latest} available</span>
      {:else}
        <span class="badge bg-accent2/20 text-accent">up to date</span>
      {/if}
      <div class="flex-1"></div>
      <button class="btn-ghost" disabled={checking} onclick={checkUpdates}
        title="Check GitHub for a newer Yggdrasil panel release.">
        {checking ? "Checking…" : "Check now"}
      </button>
      {#if build.update_available && build.can_self_update}
        <button class="btn-primary" disabled={updating} onclick={doUpdate}
          title="Download the new panel binary and restart into it. Game servers keep running; the panel is briefly unavailable during the swap.">
          {updating ? "Updating…" : `Update to ${build.latest}`}
        </button>
      {:else if build.update_available}
        <a class="btn-ghost" href={`${build.repo}/releases/latest`} target="_blank" rel="noopener">View release ↗</a>
      {/if}
    </div>
    {#if build.update_available && !build.can_self_update}
      <p class="text-xs text-muted mt-2">
        In-panel update isn't available here (dev build, or the update helper isn't installed). Re-run
        <code>install.sh</code> on the host once to enable one-click updates.
      </p>
    {/if}
    {#if updating}
      <p class="text-xs text-muted mt-2">Downloading &amp; installing, then the panel restarts — this page reconnects automatically.</p>
    {/if}

    <div class="border-t border-border mt-4 pt-4">
      <label class="inline-flex items-center gap-2 text-sm">
        <input type="checkbox" class="accent-accent2 w-4 h-4" bind:checked={autoUpdate.enabled} onchange={saveAutoUpdate} />
        <span>Automatically install updates</span>
      </label>
      <div class="flex items-center gap-2 mt-2 text-sm {autoUpdate.enabled ? '' : 'opacity-50'}">
        <span class="text-muted">Daily at</span>
        <select class="input w-auto py-1" bind:value={autoUpdate.hour} onchange={saveAutoUpdate} disabled={!autoUpdate.enabled}>
          {#each Array(24) as _, h}
            <option value={h}>{String(h).padStart(2, "0")}:00</option>
          {/each}
        </select>
        <span class="text-muted">server time</span>
      </div>
      <p class="text-xs text-muted mt-2">
        Off by default. When on, the panel checks daily and installs a newer release automatically — only the
        panel restarts (a few seconds); your game &amp; app servers keep running.
      </p>
    </div>
  {:else}
    <p class="text-sm text-muted">Checking for updates…</p>
  {/if}
</div>


<!-- Host OS updates (read-only: the panel reports, it doesn't apply) -->
<h2 class="text-xl font-semibold mb-2 mt-10">Operating system</h2>
<div class="card p-4 mb-10 max-w-xl">
  {#if !osUpd}
    <p class="text-sm text-muted">Checking…</p>
  {:else if !osUpd.supported}
    <p class="text-sm text-muted">{osUpd.note || "The panel can't read this host's update status."}</p>
  {:else}
    <div class="flex items-center gap-3 flex-wrap">
      <span class="text-sm">
        {#if osUpd.total === 0}
          <span class="badge bg-accent2/20 text-accent">up to date</span>
        {:else}
          <b>{osUpd.total}</b> update{osUpd.total === 1 ? "" : "s"} available
        {/if}
      </span>
      {#if osUpd.security != null && osUpd.security > 0}
        <span class="badge bg-warn/20 text-warn">{osUpd.security} security</span>
      {/if}
      {#if osUpd.reboot_required}
        <span class="badge bg-warn/20 text-warn">reboot needed</span>
      {/if}
      {#if osUpd.kernel_update}
        <span class="badge bg-warn/20 text-warn">kernel</span>
      {/if}
      {#if osUpd.docker_update}
        <span class="badge bg-warn/20 text-warn">docker</span>
      {/if}
    </div>

    <!-- A count alone doesn't say whether applying it costs anything. These two do:
         one means a reboot before it takes effect, the other means every server
         bounces the moment apt runs. Both are string matches on the package list,
         not a judgement — so they work the same on every install. -->
    {#if osUpd.kernel_update || osUpd.docker_update}
      <p class="text-xs text-muted mt-2">
        {#if osUpd.kernel_update}A <b>kernel</b> update is waiting — it only takes effect after a reboot.{/if}
        {#if osUpd.docker_update}{osUpd.kernel_update ? " " : ""}A <b>Docker</b> update is waiting — applying it restarts Docker, which stops every running server.{/if}
      </p>
    {/if}

    {#if osUpd.reboot_required}
      <p class="text-xs text-muted mt-2">
        Something installed needs a reboot to take effect{osUpd.reboot_pkgs?.length
          ? ` — ${osUpd.reboot_pkgs.join(", ")}`
          : ""}. Rebooting stops every server, so pick your moment; autostart brings the running
        ones back.
      </p>
    {/if}

    {#if osUpd.security == null && osUpd.total > 0}
      <p class="text-xs text-muted mt-2">
        No security breakdown on this host — {osUpd.note || "install update-notifier-common for one"}.
      </p>
    {/if}

    {#if staleAptCache}
      <p class="text-xs text-warn mt-2">
        The package list was last refreshed {Math.round(osUpd.cache_age_hours)} hours ago, so this
        count may be out of date. <span class="font-mono">sudo apt update</span> refreshes it.
      </p>
    {/if}

    <div class="border-t border-border mt-4 pt-4 space-y-2">
      <p class="text-xs text-muted">
        Yggdrasil reports these but doesn't install them — that's a decision with your players on
        it. Apply them over SSH:
      </p>
      <div class="install-cmd flex items-center gap-2">
        <code class="text-xs font-mono text-accent2 break-all">sudo apt update &amp;&amp; sudo apt upgrade</code>
        <button class="btn-ghost text-xs ml-auto shrink-0" onclick={copyAptCmd}>Copy</button>
      </div>
      <p class="text-xs text-muted">
        Upgrading Docker restarts it, which stops every running server. Do it when it's quiet — a
        server's <b>Auto-restart</b> dialog will tell you its calmest hour.
      </p>
    </div>
  {/if}
</div>

<!-- Beacon (voluntary install ping) -->
<h2 class="text-xl font-semibold mb-2 mt-10">Beacon</h2>
<p class="text-muted mb-4 text-sm">
  Off by default. When on, this panel sends a small daily ping so the project can gauge how many
  installs are out there. It sends <b>only</b> the two values shown below — a random anonymous ID and the
  version — and <b>nothing else</b>: no IP, no server names, no addresses, no usage data.
</p>
<div class="card p-4 mb-10 max-w-xl space-y-3">
  <label class="inline-flex items-center gap-2 text-sm cursor-pointer">
    <input type="checkbox" bind:checked={beacon.enabled} />
    Send an anonymous daily beacon
  </label>
  {#if beacon.enabled && beacon.last_sent}
    <div class="text-xs text-muted">Last ping: {beacon.last_sent}</div>
  {/if}
  {#if beacon.enabled && beacon.last_error}
    <!-- A beacon that can't reach its collector used to fail in total silence and
         retry forever. Say so where the switch is. -->
    <div class="rounded-lg bg-warn/10 border border-warn/35 p-3 text-xs">
      <div class="text-warn font-medium mb-1">The last ping didn't land</div>
      <div class="text-muted font-mono break-all">{beacon.last_error}</div>
      <div class="text-muted mt-1">
        {beacon.last_sent
          ? `Nothing has been counted since ${beacon.last_sent}.`
          : "This panel has never been counted."}
        It keeps retrying every 30 minutes. <b>Test</b> checks a URL before you commit to it.
      </div>
    </div>
  {/if}
  <div class="rounded-lg bg-panel2/50 border border-border p-3 text-xs font-mono break-all">
    <div class="text-muted mb-1">Exactly what is sent — nothing more:</div>
    {'{'} "instance_id": "{beacon.instance_id}", "version": "{beacon.version}" {'}'}
  </div>
  <div>
    <label class="label" for="beacon-url">Collector URL</label>
    <div class="flex gap-2">
      <input id="beacon-url" class="input" bind:value={beacon.url} placeholder="https://beacon.yggdrasilpanel.com/api/beacon" />
      <button class="btn-ghost shrink-0" onclick={testBeacon} disabled={testingBeacon}>
        {testingBeacon ? "Testing…" : "Test"}
      </button>
    </div>
    <p class="text-xs text-muted mt-1">
      Where the ping goes. Leave as the default unless you run your own collector. Use <b>Test</b> to check
      it's reachable.
    </p>
  </div>

  <!-- The collector role is a project-maintainer concern, not something every
       self-hoster needs — so it's enabled out-of-band (a DB/config setting on the
       one instance that gathers counts), not a toggle here. When this instance IS
       the collector, we surface the tallies. -->
  {#if beacon.receiver_enabled}
    <div class="border-t border-border pt-3">
      <div class="text-sm font-medium">📡 This instance is the beacon collector</div>
      <p class="text-xs text-muted mt-1">Receiving anonymous pings (ID + version only — never any IP).</p>
      {#if beaconStats}
        <div class="grid grid-cols-3 gap-2 mt-3 text-center">
          <div class="rounded-lg bg-panel2/50 border border-border p-2">
            <div class="text-lg font-semibold">{beaconStats.total}</div>
            <div class="text-[10px] text-muted uppercase tracking-wide">Total</div>
          </div>
          <div class="rounded-lg bg-panel2/50 border border-border p-2">
            <div class="text-lg font-semibold">{beaconStats.active_7d}</div>
            <div class="text-[10px] text-muted uppercase tracking-wide">Active 7d</div>
          </div>
          <div class="rounded-lg bg-panel2/50 border border-border p-2">
            <div class="text-lg font-semibold">{beaconStats.active_30d}</div>
            <div class="text-[10px] text-muted uppercase tracking-wide">Active 30d</div>
          </div>
        </div>
        {#if beaconStats.versions?.length}
          <div class="mt-2 text-xs text-muted">
            By version (30d): {beaconStats.versions.map((v) => `${v.version} ×${v.count}`).join(", ")}
          </div>
        {/if}
      {/if}

      <!-- Publishing the count is a second, separate decision: receiving pings
           privately and putting a number on a public page are not the same thing,
           so opting into one must not opt you into the other. -->
      <div class="mt-4 pt-3 border-t border-border">
        <label class="flex items-center gap-2 text-sm">
          <input type="checkbox" bind:checked={beacon.public_count_enabled} />
          Publish the count at <code class="text-xs">/api/beacon/count</code>
        </label>
        <p class="text-xs text-muted mt-1">
          Unauthenticated, cached 60s. Reports installs seen in the last 30 days — not a running total,
          which would only ever climb.
        </p>
        {#if beacon.public_count_enabled}
          <div class="mt-3">
            <label class="label" for="beacon-count-min">Withhold below</label>
            <input
              id="beacon-count-min"
              class="input w-32"
              type="number"
              min="1"
              bind:value={beacon.public_count_min}
            />
            <p class="text-xs text-muted mt-1">
              Under this many, the endpoint answers <code>null</code> instead of a number. A count can
              fall for reasons that aren't real — a collector outage, pings that quietly stop arriving —
              and a small number published as fact is worse than no number.
              {#if beaconStats && beaconStats.active_30d < (beacon.public_count_min || 0)}
                <span class="block mt-1 text-warn">
                  Currently {beaconStats.active_30d} active — below the floor, so nothing is published yet.
                </span>
              {/if}
            </p>
          </div>
        {/if}
      </div>
    </div>
  {/if}

  <button class="btn-primary" onclick={saveBeacon} disabled={savingBeacon}>
    {savingBeacon ? "Saving…" : "Save"}
  </button>
</div>

<!-- Analytics: the operator's own, never ours. Placed under Beacon because the two
     answer the same question — what leaves this install — from opposite directions. -->
<h2 class="text-xl font-semibold mb-2 mt-10">Analytics</h2>
<p class="text-muted mb-3 text-sm">
  Yggdrasil measures nothing about you and never will. This is the other side of that: your panel,
  your choice. Paste a vendor's tag and it goes into every page's <code>&lt;head&gt;</code>. Leave it
  empty — the default — and nothing is added and nothing is sent.
</p>
<div class="card p-4 mb-10 max-w-3xl">
  <label class="label" for="an-snippet">Tag to insert in &lt;head&gt;</label>
  <textarea id="an-snippet" class="input font-mono text-xs" rows="3"
    placeholder={'<script defer data-domain="panel.example.com" src="https://plausible.example.com/js/script.js"></' + 'script>'}
    bind:value={analytics.snippet}></textarea>
  <p class="text-xs text-muted mt-2">
    The panel's Content-Security-Policy is strict, so a third-party script would normally be blocked
    before it loaded. Saving here allows <strong>exactly the origins your tag references</strong> —
    nothing wider. Inline <code>&lt;script&gt;</code> code is refused, because permitting it would
    mean weakening that policy on every page forever; use a tag that loads an external file, which
    Plausible, Umami, Fathom and GoatCounter all do.
  </p>
  {#if analytics.origins?.length}
    <p class="text-xs text-muted mt-2">
      Currently allowed: <code>{analytics.origins.join(", ")}</code>
    </p>
  {/if}
  <p class="text-xs text-muted mt-2">
    Whatever you paste runs in the browser of everyone who signs in to this panel, including
    delegates. Point it somewhere you trust.
  </p>
  <div class="mt-3">
    <button class="btn-primary" onclick={saveAnalytics} disabled={savingAnalytics}>
      {savingAnalytics ? "Saving…" : "Save"}
    </button>
  </div>
</div>

<!-- Host migration: move this panel's configuration to another Yggdrasil host -->
<h2 class="text-xl font-semibold mb-2">Host migration <span class="text-muted font-normal text-base">· move settings to another panel</span></h2>
<p class="text-muted mb-4 text-sm">
  Export the groups you pick as a settings bundle and import it on another running Yggdrasil host — it
  <b>merges</b> (nothing on the target is deleted; existing users/channels/repos are skipped, integrations
  and Kvasir config are applied). Secrets travel decrypted inside the file and are re-encrypted by the
  target, so <b>treat the file like a password</b>. Servers move individually with each server's
  Export/Import buttons — they carry their schedules, watchers and notification routing along. API tokens
  can't move (each panel signs its own); recreate them on the target. For a byte-for-byte whole-panel move
  incl. all server data, use <code>yggdrasil migrate</code> from the terminal.
</p>
<div class="card p-4 mb-10 space-y-4">
  <div class="flex flex-wrap gap-x-5 gap-y-2">
    {#each MIGRATE_GROUPS as g}
      <label class="inline-flex items-center gap-2 text-sm">
        <input type="checkbox" bind:checked={migrateSel[g[0]]} /> {g[1]}
      </label>
    {/each}
  </div>
  {#if watcherServers.length}
    <div>
      <div class="flex items-center gap-3 mb-1">
        <span class="text-sm font-medium">Servers to include</span>
        <button class="btn-ghost text-xs" onclick={toggleAllMigrateServers}>{migrateAllServers ? "None" : "All"}</button>
        <span class="text-[11px] text-muted">none selected = settings-only bundle</span>
      </div>
      <div class="flex flex-wrap gap-x-5 gap-y-1">
        {#each watcherServers as sv}
          <label class="inline-flex items-center gap-2 text-sm">
            <input type="checkbox" bind:checked={migrateSrvSel[sv.id]} /> {sv.name}
          </label>
        {/each}
      </div>
    </div>
  {/if}
  <div class="flex items-center gap-3 flex-wrap">
    <button class="btn-primary text-sm" onclick={exportPanelSettings}
      disabled={migrateExporting || (!Object.values(migrateSel).some(Boolean) && !Object.values(migrateSrvSel).some(Boolean))}>
      {migrateExporting ? `Exporting… ${fmtMB(migrateExportedBytes)}` : "⬇ Export selected"}</button>
    <span class="text-xs text-muted">— or on the receiving panel —</span>
    <label class="btn-ghost text-sm cursor-pointer {migrateImporting ? 'opacity-60 pointer-events-none' : ''}">
      {migrateImporting === "uploading" ? `⬆ Uploading… ${migrateUploadPct}%`
        : migrateImporting === "processing" ? "⏳ Importing on this panel…"
        : "⬆ Import bundle…"}
      <input type="file" accept=".json,.gz,application/json,application/gzip" class="hidden" onchange={importPanelSettings} disabled={!!migrateImporting} />
    </label>
    <label class="inline-flex items-center gap-2 text-xs text-muted">
      <input type="checkbox" bind:checked={migrateSkipExisting} /> skip servers that already exist here
    </label>
  </div>
  {#if migrateResult}
    <div class="text-sm text-muted">
      Settings: {Object.entries(migrateResult).map(([k, v]) => `${k.replaceAll("_", " ")}: ${v}`).join(" · ") || "nothing new"}
    </div>
  {/if}
  {#if migrateServersResult}
    <div class="card divide-y divide-border">
      {#each migrateServersResult as row}
        <div class="flex items-center gap-3 px-3 py-2 text-sm flex-wrap">
          <span class="shrink-0">{row.error ? "❌" : row.skipped ? "⏭️" : "✅"}</span>
          <span class="font-medium">{row.name || row.bundle}</span>
          <span class="text-xs text-muted ml-auto">
            {row.error || (row.skipped ? row.reason : [row.restored?.join(", "), row.ports_changed ? `ports: ${row.ports_changed.join(", ")}` : "", row.subdomain_dropped ? `subdomain dropped: ${row.subdomain_dropped}` : ""].filter(Boolean).join(" · ") || "imported")}
          </span>
        </div>
      {/each}
      {#if !migrateServersResult.length}<div class="px-3 py-2 text-sm text-muted">No servers in the archive.</div>{/if}
    </div>
  {/if}
</div>

<!-- Report a problem. The panel had no door: an issue tracker and a Discord both
     existed, and nothing in the UI pointed at either, so an admin who hit a bug
     had nowhere to look. Everything here is opt-in and visible — the diagnostics
     are rendered on screen before any of it moves. -->
<h2 class="text-xl font-semibold mb-2 mt-10">Report a problem</h2>
<p class="text-muted mb-4 text-sm">
  Something not doing what it says it does? Generate a summary of this install and open a
  bug report with it filled in. It's versions and counts only — no server names, paths,
  addresses or variable values — and you'll see all of it before anything is sent.
</p>

{#if !diag}
  <button class="btn-ghost" onclick={loadDiagnostics} disabled={diagBusy}>
    {diagBusy ? "Collecting…" : "Generate diagnostics"}
  </button>
{:else}
  <pre class="font-mono text-xs bg-panel2 border border-border rounded p-3 overflow-x-auto mb-3">{diag.report}</pre>
  <div class="flex flex-wrap gap-2">
    <a class="btn-primary inline-flex items-center gap-2" href={issueURL()}
       target="_blank" rel="noopener noreferrer">Open a bug report ↗</a>
    <button class="btn-ghost" onclick={copyDiagnostics}>Copy</button>
    <button class="btn-ghost" onclick={() => (diag = null)}>Close</button>
  </div>
  <p class="text-muted text-xs mt-3">
    Prefer to ask first? <a class="text-accent hover:underline" href="https://discord.gg/QM6TmJYvMS"
    target="_blank" rel="noopener noreferrer">Discord</a> is faster for "is this even a bug".
    Found a security flaw? Report it
    <a class="text-accent hover:underline"
       href="https://github.com/kristianwind/yggdrasil/security/advisories/new"
       target="_blank" rel="noopener noreferrer">privately</a>, not in a public issue.
  </p>
{/if}

<!-- Support. A plain link on purpose: Buy Me a Coffee's own button is a script
     from their CDN, which would put a third-party request on the page for every
     admin of every install — the one thing this project promises not to do. An
     anchor costs nothing and asks nothing. -->
<h2 class="text-xl font-semibold mb-2 mt-10">Support Yggdrasil</h2>
<p class="text-muted mb-4 text-sm">
  Yggdrasil is free software under the AGPL, with no paid tier and nothing held back — this
  panel is the whole thing. If it saved you an afternoon, you can buy the maintainer a coffee.
  Entirely optional, and nothing in the panel changes either way.
</p>
<a class="btn-ghost inline-flex items-center gap-2" href="https://buymeacoffee.com/kristianwind"
   target="_blank" rel="noopener noreferrer">
  <!-- Inline, not the ☕ emoji: that is a different drawing on every platform and a
       hollow box on a machine with no emoji font. Inherits the button's colour. -->
  <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"
       stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
    <path d="M4 9h13v6a4 4 0 0 1-4 4H8a4 4 0 0 1-4-4V9Z"/>
    <path d="M17 10h1.5a2.5 2.5 0 0 1 0 5H17"/>
    <path d="M7.5 5.6c0-.9.8-1.1.8-2M11 5.6c0-.9.8-1.1.8-2M14.5 5.6c0-.9.8-1.1.8-2"/>
  </svg>
  Buy me a coffee ↗</a>
</div>

<div data-tab="network" class:hidden={tab !== "network"}>
<!-- Network -->
<h2 class="text-xl font-semibold mb-2">Network</h2>
<p class="text-muted mb-4 text-sm">The public hostname players use to connect. It's shown as the connect address on each server's page.</p>
<div class="card p-4 mb-10 max-w-xl space-y-3">
  <div>
    <label class="label" for="pubhost">Public hostname</label>
    <input id="pubhost" class="input" bind:value={network.public_hostname} placeholder="games.example.com" />
    <p class="text-muted text-xs mt-1">
      Leave empty to auto-detect your external IP{#if network.detected}{" "}(currently <span class="font-mono">{network.detected}</span>){/if}. Servers show
      <span class="font-mono">{network.effective || "your-host"}:&lt;port&gt;</span> as the connect address.
    </p>
    {#if network.internal}
      <p class="text-muted text-xs mt-1">
        This panel's internal (LAN) address: <span class="font-mono">{network.internal}</span> — the address to point NPM / port-forwards at.
      </p>
    {/if}
  </div>
  <div class="border-t border-border pt-3">
    <label class="inline-flex items-center gap-2 text-sm cursor-pointer">
      <input type="checkbox" bind:checked={network.upnp_enabled} />
      Automatic UPnP port forwarding
    </label>
    <p class="text-muted text-xs mt-1">
      When a server starts, ask the router (via UPnP-IGD) to forward its ports, and release them on stop.
      Off by default — many routers (incl. UniFi) ship with UPnP disabled. If unavailable, forward ports manually.
    </p>
    <ExposureNote
      danger
      opens="Every port of every server that starts, forwarded on your router and reachable from the internet."
      reach="A UPnP request carries no password: the router grants it to anything on your network that asks. A phone, a TV or a device somebody else controls can open ports the same way, and this panel will not know it happened."
      undo="Leave it off and add the forwards you need by hand. If you do switch it on, read your router's forwarding list now and then — a mapping can outlive the server that asked for it when the panel stops abruptly." />
    <div class="flex items-center gap-2 mt-2">
      <button class="btn-ghost px-2 py-1 text-xs" onclick={checkUpnp} disabled={checkingUpnp}>
        {checkingUpnp ? "Checking…" : "Check gateway"}
      </button>
      {#if upnpStatus}
        {#if upnpStatus.gateway}
          <span class="text-xs text-accent">✓ Gateway found{#if upnpStatus.external_ip} · WAN {upnpStatus.external_ip}{/if}</span>
        {:else}
          <span class="text-xs text-muted">No UPnP gateway ({upnpStatus.message || "router UPnP off"})</span>
        {/if}
      {/if}
    </div>
  </div>
  <div class="border-t border-border pt-3">
    <label class="label" for="bmtoken">BattleMetrics API token (optional)</label>
    <input
      id="bmtoken"
      class="input"
      type="password"
      bind:value={network.battlemetrics_token}
      placeholder={network.battlemetrics_enabled ? "•••••••• (saved — type to replace)" : "paste a token to raise rate limits"}
    />
    <p class="text-muted text-xs mt-1">
      Optional. Public server status works without a token; a token (battlemetrics.com → Account → API)
      just raises the rate limit. Set a server's BattleMetrics ID on its Settings tab to show a live status badge.
    </p>
  </div>
  <button class="btn-primary" onclick={saveNetwork} disabled={savingNetwork}>
    {savingNetwork ? "Saving…" : "Save"}
  </button>
</div>

<!-- Public status page -->
<h2 class="text-xl font-semibold mb-2">Status page</h2>
<p class="text-muted mb-4 text-sm">
  A public, read-only up/down board at
  <a class="text-accent" href="/status" target="_blank" rel="noopener">/status</a>
  so players can check whether a server is online — no login. Nothing is shown until you enable it here
  <em>and</em> turn on “Show on the public status page” for each server (its Settings tab). Only name, game
  and online/players state are exposed — never addresses, ports or config.
</p>
<div class="card p-4 mb-10 max-w-xl space-y-3">
  <label class="inline-flex items-center gap-2 text-sm cursor-pointer">
    <input type="checkbox" bind:checked={statusPage.enabled} />
    Enable the public status page
  </label>
  <div>
    <label class="label" for="sptitle">Page title</label>
    <input id="sptitle" class="input" bind:value={statusPage.title} placeholder="Server Status" />
  </div>
  <div class="flex items-center gap-3">
    <button class="btn-primary" onclick={saveStatusPage} disabled={savingStatusPage}>
      {savingStatusPage ? "Saving…" : "Save"}
    </button>
    {#if statusPage.enabled}
      <a class="text-sm text-accent" href="/status" target="_blank" rel="noopener">Open status page ↗</a>
    {/if}
  </div>
</div>

<!-- UniFi port forwarding -->
<h2 class="text-xl font-semibold mb-2">UniFi port forwarding</h2>
<p class="text-muted mb-4 text-sm">
  Automatically create/remove WAN port-forward rules on your UniFi gateway when servers start/stop.
  Use a dedicated local admin account. Credentials are encrypted at rest.
</p>
<ExposureNote
  danger
  opens="A WAN port-forward rule on your gateway for each running server, so its port answers from the internet."
  reach="Anyone who finds the address. Safer than UPnP in one way only — the panel signs in with an account you created, so every rule is yours and appears in the UniFi log. What it opens is exactly the same."
  undo="Rules are removed when the server stops. Check the gateway's port-forward list after anything crashes, and keep the account to this one job so a leaked password cannot do more." />
<div class="card p-4 mb-10 max-w-xl space-y-3">
  <div class="grid sm:grid-cols-2 gap-3">
    <div>
      <label class="label" for="uurl">Controller URL</label>
      <input id="uurl" class="input" bind:value={unifi.url} placeholder="https://192.168.1.1" />
    </div>
    <div>
      <label class="label" for="usite">Site</label>
      <input id="usite" class="input" bind:value={unifi.site} placeholder="default" />
    </div>
    <div>
      <label class="label" for="uuser">Username</label>
      <input id="uuser" class="input" bind:value={unifi.username} placeholder="admin" autocomplete="off" />
    </div>
    <div>
      <label class="label" for="upass">Password</label>
      <input id="upass" class="input" type="password" bind:value={unifi.password}
        placeholder={unifi.configured ? "•••••••• (unchanged)" : "password"} autocomplete="new-password" />
    </div>
  </div>
  <label class="inline-flex items-center gap-2 text-sm cursor-pointer">
    <input type="checkbox" bind:checked={unifi.enabled} />
    Enable automatic UniFi port forwarding
  </label>
  <div class="flex gap-2">
    <button class="btn-primary" onclick={saveUnifi} disabled={savingUnifi}>{savingUnifi ? "Saving…" : "Save"}</button>
    <button class="btn-ghost" onclick={testUnifi} disabled={testingUnifi}>{testingUnifi ? "Testing…" : "Test connection"}</button>
    <button class="btn-ghost" onclick={findOrphans} disabled={orphanBusy}>{orphanBusy ? "Looking…" : "Find stray rules"}</button>
  </div>

  {#if orphans}
    <!-- Preview first, delete second, on purpose: the blast radius is a router. -->
    <div class="card p-4 mt-3 text-sm">
      {#if orphans.length === 0}
        <span class="text-muted">No stray rules. Every <code>Yggdrasil:</code> rule pointing at this host belongs to a server it still has.</span>
      {:else}
        <p class="mb-2">
          <b>{orphans.length}</b> rule{orphans.length === 1 ? "" : "s"} point at this host
          (<code>{orphanHost}</code>) and name no server this panel has. Rules for your other
          panels are never listed here.
        </p>
        <ul class="mb-3 space-y-1">
          {#each orphans as o}
            <li class="font-mono text-xs">
              {o.name} — {o.proto} {o.dst_port} → {o.fwd}:{o.fwd_port}
              {#if o.untagged}<span class="text-warn"> (no tag — the panel can never remove this one itself)</span>{/if}
            </li>
          {/each}
        </ul>
        <button class="btn-danger" onclick={cleanupOrphans} disabled={orphanBusy}>Delete these {orphans.length}</button>
      {/if}
    </div>
  {/if}
</div>

</div>

<div data-tab="domains" class:hidden={tab !== "domains"}>
<!-- NPM subdomain routing -->
<h2 class="text-xl font-semibold mb-2">Nginx Proxy Manager (subdomains)</h2>
<p class="text-muted mb-4 text-sm">
  Give HTTP app servers their own subdomain. Yggdrasil creates/removes a proxy host in your
  Nginx Proxy Manager when those servers start/stop, routing <code>sub.your-domain</code> →
  the server's web port. Requires a wildcard DNS record (<code>*.domain → your public IP</code>)
  and ports 80/443 forwarded to NPM. Games (raw UDP) are unaffected. Credentials encrypted at rest.
</p>
<ExposureNote
  opens="Each app on its own subdomain, served to the internet through your proxy."
  reach="Anyone who knows the name. The proxy terminates TLS and can sit in front with a password, but it does not hide the machine behind it: your public IP still answers on 80 and 443, so anything reachable there is reachable directly — the subdomain is not the only way in."
  undo="The proxy host is removed when the server stops. The wildcard DNS record and the 80/443 forward stay until you remove them yourself." />
<div class="card p-4 mb-10 max-w-xl space-y-3">
  <div class="grid sm:grid-cols-2 gap-3">
    <div>
      <label class="label" for="npmurl">NPM URL</label>
      <input id="npmurl" class="input" bind:value={npm.url} placeholder="http://192.168.1.50:81" />
    </div>
    <div>
      <label class="label" for="npmbase">Base domain</label>
      <input id="npmbase" class="input" bind:value={npm.base_domain} placeholder="yggdrasilpanel.com" />
    </div>
    <div>
      <label class="label" for="npmemail">Admin email</label>
      <input id="npmemail" class="input" bind:value={npm.email} placeholder="admin@example.com" autocomplete="off" />
    </div>
    <div>
      <label class="label" for="npmpass">Admin password</label>
      <input id="npmpass" class="input" type="password" bind:value={npm.password}
        placeholder={npm.configured ? "•••••••• (unchanged)" : "password"} autocomplete="new-password" />
    </div>
    <div>
      <label class="label" for="npminternal">Internal host</label>
      <input id="npminternal" class="input" bind:value={npm.internal_host} placeholder="(auto: this VM's LAN IP)" />
    </div>
    <div>
      <label class="label" for="npmle">Let's Encrypt email</label>
      <input id="npmle" class="input" bind:value={npm.le_email} placeholder="certs@example.com" autocomplete="off" />
    </div>
  </div>
  <label class="inline-flex items-center gap-2 text-sm cursor-pointer">
    <input type="checkbox" bind:checked={npm.enabled} />
    Enable subdomain routing via NPM
  </label>
  <div class="flex gap-2">
    <button class="btn-primary" onclick={saveNpm} disabled={savingNpm}>{savingNpm ? "Saving…" : "Save"}</button>
    <button class="btn-ghost" onclick={testNpm} disabled={testingNpm}>{testingNpm ? "Testing…" : "Test connection"}</button>
  </div>
</div>

<!-- Cloudflare Tunnel subdomain routing -->
<h2 class="text-xl font-semibold mb-2">Cloudflare Tunnel (subdomains)</h2>
<p class="text-muted mb-4 text-sm">
  Expose HTTP app servers on a subdomain through a Cloudflare Tunnel — no port forwarding,
  no public IP needed (the tunnel is outbound). Yggdrasil adds/removes a tunnel ingress rule
  and a proxied <code>CNAME</code> when those servers start/stop. Prereqs: a tunnel created in
  the Cloudflare dashboard with the <code>cloudflared</code> connector running (you can launch it
  from the <b>cloudflared</b> rune), and an API token with <b>Account → Cloudflare Tunnel: Edit</b>
  and <b>Zone → DNS: Edit</b>. Add <b>Zone → Firewall Services: Edit</b> as well if you want to block
  IPs at Cloudflare's edge — the tunnel and DNS permissions do not cover it, and a token without it
  fails only at the moment you try to block something. Token encrypted at rest. Uses the same
  per-server Subdomain field as NPM.
</p>
<ExposureNote
  safe
  opens="Each app on its own subdomain, reached through Cloudflare."
  reach="Anyone who knows the name — but the connection is made OUTWARD from this machine, so there is no port forward, no rule on your router and nothing listening for the internet to find. Of the three ways to publish an app here, this is the one to prefer."
  undo="The ingress rule and the DNS record go when the server stops. Put Cloudflare Access in front if the app itself should not be open to everyone." />
<div class="card p-4 mb-10 max-w-xl space-y-3">
  <div class="grid sm:grid-cols-2 gap-3">
    <div>
      <label class="label" for="cftoken">API token</label>
      <input id="cftoken" class="input" type="password" bind:value={cf.token}
        placeholder={cf.configured ? "•••••••• (unchanged)" : "token"} autocomplete="new-password" />
    </div>
    <div>
      <label class="label" for="cfbase">Base domain</label>
      <input id="cfbase" class="input" bind:value={cf.base_domain} placeholder="example.com" />
    </div>
    <div>
      <label class="label" for="cfacct">Account ID</label>
      <input id="cfacct" class="input" bind:value={cf.account_id} placeholder="32-char account id" autocomplete="off" />
    </div>
    <div>
      <label class="label" for="cftunnel">Tunnel ID</label>
      <input id="cftunnel" class="input" bind:value={cf.tunnel_id} placeholder="tunnel uuid" autocomplete="off" />
    </div>
    <div>
      <label class="label" for="cfzone">Zone ID (optional)</label>
      <input id="cfzone" class="input" bind:value={cf.zone_id} placeholder="(auto-resolved from base domain)" autocomplete="off" />
    </div>
    <div>
      <label class="label" for="cfinternal">Internal host</label>
      <input id="cfinternal" class="input" bind:value={cf.internal_host} placeholder="(auto: this VM's LAN IP)" />
    </div>
  </div>
  <label class="inline-flex items-center gap-2 text-sm cursor-pointer">
    <input type="checkbox" bind:checked={cf.enabled} />
    Enable subdomain routing via Cloudflare Tunnel
  </label>
  <div class="flex gap-2">
    <button class="btn-primary" onclick={saveCf} disabled={savingCf}>{savingCf ? "Saving…" : "Save"}</button>
    <button class="btn-ghost" onclick={testCf} disabled={testingCf}>{testingCf ? "Testing…" : "Test connection"}</button>
  </div>
</div>

</div>

<div data-tab="security" class:hidden={tab !== "security"}>
<!-- Two-factor auth -->
<h2 class="text-xl font-semibold mb-2">Two-factor authentication</h2>
<p class="text-muted mb-4 text-sm">Protect your account with a TOTP authenticator app.</p>
<div class="card p-4 mb-10">
  {#if twofa.enabled}
    <div class="flex items-center gap-3">
      <span class="badge bg-accent2/20 text-accent">enabled</span>
      <span class="flex-1 text-sm text-muted">A code from your authenticator is required at login.</span>
      <button class="btn-danger" onclick={disable2fa}>Disable</button>
    </div>
  {:else if twofaSetup}
    <p class="text-sm mb-3">Scan this with your authenticator app, then enter a code to confirm:</p>
    {#if twofaSetup.qr}
      <!-- On white, always: a QR on a dark card is a QR that does not scan. The
           padding is the quiet zone the format requires. -->
      <img src={twofaSetup.qr} alt="QR code for setting up two-factor authentication"
        class="bg-white p-3 rounded mb-3 w-44 h-44" />
    {/if}
    <details class="mb-3">
      <summary class="text-xs text-muted cursor-pointer">Can&rsquo;t scan it? Type this in instead</summary>
      <code class="block break-all text-xs bg-black/40 p-2 rounded mt-2">{twofaSetup.secret}</code>
    </details>
    <div class="flex gap-2">
      <input class="input font-mono tracking-widest" bind:value={twofaCode} placeholder="123456" inputmode="numeric" />
      <button class="btn-primary" onclick={enable2fa}>Confirm & enable</button>
      <button class="btn-ghost" onclick={() => (twofaSetup = null)}>Cancel</button>
    </div>
  {:else}
    <div class="flex items-center gap-3">
      <span class="badge bg-border text-muted">disabled</span>
      <span class="flex-1 text-sm text-muted">Add a second factor to your login.</span>
      <button class="btn-primary" onclick={start2fa}
        title="Set up time-based one-time codes (TOTP). You'll scan a secret into an authenticator app and confirm a code.">Enable 2FA</button>
    </div>
  {/if}
</div>

<!-- Passkeys (WebAuthn) -->
<h2 class="text-xl font-semibold mb-2">Passkeys</h2>
<p class="text-muted mb-4 text-sm">
  Sign in without a password using Touch ID, Windows Hello, a phone, or a security key — a passkey is
  itself two-factor (your device + biometrics/PIN).
  {#if !canPasskey}<span class="text-danger">Only available when the panel is opened over HTTPS on a domain (not plain HTTP/LAN).</span>{/if}
</p>
<div class="card p-4 mb-10">
  {#if passkeys.length}
    <div class="divide-y divide-border mb-3">
      {#each passkeys as pk}
        <div class="flex items-center gap-3 py-2">
          <span>🔑</span>
          <div class="flex-1">
            <div class="text-sm">{pk.name}</div>
            <div class="text-xs text-muted">
              added {pk.created_at?.slice(0, 10)}{pk.last_used ? ` · last used ${pk.last_used.slice(0, 10)}` : ""}
            </div>
          </div>
          <button class="btn-ghost px-2 py-1" onclick={() => renamePasskey(pk)}>Rename</button>
          <button class="btn-danger px-2 py-1" onclick={() => delPasskey(pk)}>Remove</button>
        </div>
      {/each}
    </div>
  {:else}
    <p class="text-sm text-muted mb-3">No passkeys registered yet.</p>
  {/if}
  <button class="btn-primary" disabled={!canPasskey || pkBusy} onclick={addPasskey}
    title="Register a passkey (fingerprint, face, security key or device PIN) so you can sign in without a password.">
    {pkBusy ? "Waiting for passkey…" : "Add a passkey"}
  </button>
</div>

<!-- Email (SMTP) — powers "forgot password" self-service -->
<h2 class="text-xl font-semibold mb-2">Email (SMTP)</h2>
<p class="text-muted mb-4 text-sm">
  Outbound email for <b>password-reset links</b>. Point this at your own mail provider — a Gmail
  app password, Fastmail, Postmark, Amazon SES, or your NAS relay. Yggdrasil never runs a mail
  server for you. A user can only reset their own password if they have an email on their account.
  Locked out with no email set up? Run <code class="text-xs bg-black/30 px-1 rounded">yggdrasil reset-password &lt;user&gt;</code> on the host.
</p>
<div class="card p-4 mb-10 max-w-xl space-y-3">
  <div class="grid grid-cols-3 gap-3">
    <div class="col-span-2">
      <label class="label" for="smtp-host">SMTP host</label>
      <input id="smtp-host" class="input" bind:value={email.host} placeholder="smtp.example.com" autocomplete="off" />
    </div>
    <div>
      <label class="label" for="smtp-port">Port</label>
      <input id="smtp-port" class="input" bind:value={email.port} placeholder="587" inputmode="numeric" />
    </div>
  </div>
  <div>
    <label class="label" for="smtp-from">From address</label>
    <input id="smtp-from" class="input" type="email" bind:value={email.from} placeholder="yggdrasil@example.com" autocomplete="off" />
  </div>
  <div>
    <label class="label" for="smtp-user">Username <span class="text-muted font-normal">(optional)</span></label>
    <input id="smtp-user" class="input" bind:value={email.username} placeholder="often the same as the From address" autocomplete="off" />
  </div>
  <div>
    <label class="label" for="smtp-pass">Password <span class="text-muted font-normal">(optional)</span></label>
    <input id="smtp-pass" class="input" type="password" bind:value={emailPw} autocomplete="new-password"
      placeholder={email.has_password ? "•••••••• — leave blank to keep current" : ""} />
  </div>
  <div class="pt-1">
    <button class="btn-primary" onclick={saveEmail} disabled={savingEmail}>{savingEmail ? "Saving…" : "Save"}</button>
  </div>
  <div class="border-t border-border pt-3">
    <label class="label" for="smtp-test">Send a test email</label>
    <div class="flex gap-2">
      <input id="smtp-test" class="input flex-1" type="email" bind:value={testEmailTo} placeholder="recipient (defaults to the From address)" />
      <button class="btn-ghost shrink-0" onclick={sendTestEmail} disabled={testingEmail || !email.configured}>
        {testingEmail ? "Sending…" : "Send test"}
      </button>
    </div>
    {#if !email.configured}
      <p class="text-xs text-muted mt-1">Save an SMTP host and From address first.</p>
    {/if}
  </div>
</div>

<!-- IP blocking (attack mitigation) -->
<h2 class="text-xl font-semibold mb-2">Attack mitigation — IP blocking</h2>
<p class="text-muted mb-4 text-sm">
  Block an abusive client IP (brute-force logins, xmlrpc floods, vulnerability scans). For a site
  behind Cloudflare the block is added at Cloudflare's edge, so the attacker never reaches your origin.
  For a directly-exposed site it's dropped in the host firewall (nftables, ports 80/443 only — never SSH).
  Kvasir can suggest blocks from what its watchers detect; you decide whether it applies them.
</p>
<div class="card p-4 mb-6 max-w-xl space-y-4">
  <label class="inline-flex items-center gap-2 text-sm cursor-pointer">
    <input type="checkbox" bind:checked={blockCfg.enabled} />
    Enable IP blocking
  </label>

  <div>
    <label class="label" for="block-mode">When Kvasir suggests a block</label>
    <select id="block-mode" class="input" bind:value={blockCfg.mode} disabled={!blockCfg.enabled}>
      <option value="off">Off — don't suggest blocks</option>
      <option value="propose">Propose — record it and notify me; I apply it here</option>
      <option value="auto">Auto — block immediately (reversible; a wrong block drops a real visitor)</option>
    </select>
  </div>

  <div>
    <label class="inline-flex items-center gap-2 text-sm cursor-pointer {blockCfg.nft_available ? '' : 'opacity-60'}">
      <input type="checkbox" bind:checked={blockCfg.nft_enabled} disabled={!blockCfg.nft_available} />
      Allow host-firewall (nftables) blocks for directly-exposed sites
    </label>
    {#if !blockCfg.nft_available}
      <p class="text-xs text-muted mt-1">
        Host firewall isn't available — the panel needs the <code class="bg-black/30 px-1 rounded">CAP_NET_ADMIN</code>
        capability (add <code class="bg-black/30 px-1 rounded">AmbientCapabilities=CAP_NET_ADMIN</code> to the service) and the
        <code class="bg-black/30 px-1 rounded">nft</code> binary. Cloudflare blocks work without it.
      </p>
    {/if}
    {#if !blockCfg.cf_configured}
      <p class="text-xs text-muted mt-1">Cloudflare isn't configured — set it up under Domains to block proxied sites at the edge.</p>
    {/if}
  </div>

  <!-- The built-in protected ranges only cover what somebody thought of in advance.
       This is where the addresses only this install knows about go. The one that
       catches people out is their own monitoring: it polls every site here, from a
       single address, forever — which is a traffic shape a detector can misread. -->
  <div>
    <label class="label" for="block-allowlist">Never block these (one per line)</label>
    <textarea id="block-allowlist" class="input font-mono text-xs" rows="3"
              bind:value={blockCfg.allowlist}
              placeholder="57.129.89.117&#10;203.0.113.0/24"></textarea>
    <p class="text-xs text-muted mt-1">
      Your uptime monitor, the office, a webhook source. Cloudflare's edge, private ranges and
      addresses an admin recently signed in from are already protected.
    </p>
  </div>

  <button class="btn-primary" onclick={saveBlocking}>Save blocking settings</button>
</div>

<div class="card p-4 mb-10 max-w-xl space-y-3">
  <h3 class="font-semibold">Blocked IPs</h3>
  <div class="flex flex-col sm:flex-row gap-2">
    <input class="input flex-1" bind:value={newBlock.ip} placeholder="IP to block (e.g. 149.36.51.138)" />
    <input class="input flex-1" bind:value={newBlock.host} placeholder="site host (optional)" />
  </div>
  <div class="flex gap-2">
    <input class="input flex-1" bind:value={newBlock.reason} placeholder="reason (optional)" />
    <button class="btn-primary shrink-0" onclick={addBlock} disabled={blockBusy || !blockCfg.enabled}>
      {blockBusy ? "Blocking…" : "Block IP"}
    </button>
  </div>
  {#if !blockCfg.enabled}
    <p class="text-xs text-muted">Enable IP blocking above first.</p>
  {/if}

  {#if blocks.length}
    <div class="divide-y divide-border">
      {#each blocks as b}
        <div class="flex items-center gap-3 py-2">
          <span class="badge {b.backend === 'cloudflare' ? 'bg-accent2/20 text-accent' : 'bg-border text-muted'}">
            {b.backend === "cloudflare" ? "Cloudflare" : "host FW"}
          </span>
          <div class="flex-1 min-w-0">
            <div class="text-sm font-mono">{b.ip}</div>
            <div class="text-xs text-muted truncate">
              {b.source}{b.reason ? ` · ${b.reason}` : ""}{b.created_at ? ` · ${b.created_at.slice(0, 16).replace('T', ' ')}` : ""}
            </div>
            {#if b.expires_at}
              <!-- Only Kvasir's own blocks carry this. Saying so is half the point:
                   an automatic block you can see will lift itself is one you don't
                   have to remember to check. -->
              <div class="text-xs text-muted">lifts itself {b.expires_at.slice(0, 16).replace('T', ' ')}</div>
            {/if}
          </div>
          <button class="btn-ghost px-2 py-1 shrink-0" onclick={() => removeBlock(b)}>Unblock</button>
        </div>
      {/each}
    </div>
  {:else}
    <p class="text-sm text-muted">No IPs blocked.</p>
  {/if}
</div>

</div>

<div data-tab="realms" class:hidden={tab !== "realms"}>
<RealmManager />
</div>

<div data-tab="integrations" class:hidden={tab !== "integrations"}>
<!-- Discord status board -->
<h2 class="text-xl font-semibold mb-2">Discord status board</h2>
<p class="text-muted mb-4 text-sm">
  Keep a live, auto-updating status embed in a Discord channel — up/down and player counts for the same
  servers you share on the <a class="text-accent" href="/status" target="_blank" rel="noopener">public status page</a>.
  No bot to host: it uses an <b>incoming webhook</b> and edits the same message in place (never spams the channel).
  In Discord: Server Settings → Integrations → Webhooks → New Webhook → pick a channel → Copy URL.
</p>
<div class="card p-4 mb-10 max-w-xl space-y-3">
  <div>
    <label class="label" for="discord-wh">Webhook URL</label>
    <input
      id="discord-wh"
      class="input"
      type="password"
      bind:value={discordWebhook}
      placeholder={discord.configured ? "•••••••• (saved — paste to replace)" : "https://discord.com/api/webhooks/…"}
      autocomplete="off"
    />
  </div>
  <label class="inline-flex items-center gap-2 text-sm cursor-pointer">
    <input type="checkbox" bind:checked={discord.enabled} />
    Keep the status board updated (every few minutes)
  </label>
  <div class="flex items-center gap-3">
    <button class="btn-primary" onclick={saveDiscord} disabled={savingDiscord}>
      {savingDiscord ? "Saving…" : "Save"}
    </button>
    {#if discord.configured}
      <button class="btn-ghost" onclick={postDiscord} disabled={postingDiscord}>
        {postingDiscord ? "Posting…" : "Post now"}
      </button>
    {/if}
  </div>
</div>

<!-- Discord control bot -->
<h2 class="text-xl font-semibold mb-2">Discord control bot</h2>
<p class="text-muted mb-4 text-sm">
  A two-way bot with slash commands: <code>/status</code>, <code>/servers</code> and <code>/players</code>
  (read-only, anywhere the bot can see) plus <code>/start</code>, <code>/stop</code>, <code>/restart</code>
  — which only work in the <b>control channel</b> below. Create a bot at
  <a class="text-accent" href="https://discord.com/developers/applications" target="_blank" rel="noopener">discord.com/developers/applications</a>
  (Bot → Reset Token), invite it with the <code>bot</code> + <code>applications.commands</code> scopes, then paste its token here.
  It connects outbound — no port-forward needed.
</p>
<div class="card p-4 mb-10 max-w-xl space-y-3">
  <div>
    <label class="label" for="bot-token">Bot token</label>
    <input
      id="bot-token"
      class="input"
      type="password"
      bind:value={botToken}
      placeholder={bot.configured ? "•••••••• (saved — paste to replace)" : "paste the bot token"}
      autocomplete="off"
    />
  </div>
  <div>
    <label class="label" for="bot-channel">Control channel ID</label>
    <input id="bot-channel" class="input font-mono" bind:value={bot.control_channel} placeholder="e.g. 1527678395423391957" />
    <p class="text-muted text-xs mt-1">
      In Discord, enable Developer Mode (Settings → Advanced), then right-click your control channel → Copy Channel ID.
      Leave empty to allow <b>read-only commands only</b> — start/stop/restart stay disabled until a channel is set.
    </p>
  </div>
  <div class="flex items-center gap-3">
    <button class="btn-primary" onclick={saveBot} disabled={savingBot}>
      {savingBot ? "Saving…" : "Save"}
    </button>
    {#if bot.configured}
      <span class="text-xs text-accent">● Bot configured</span>
    {/if}
  </div>
</div>

<!-- Kvasir — AI assistant (advisory) -->
<h2 class="text-xl font-semibold mb-2">Kvasir <span class="text-muted font-normal text-base">· AI assistant</span></h2>
<p class="text-muted mb-4 text-sm">
  Kvasir is the panel's optional AI helper (named after the wisest being in Norse myth) — it powers the
  “what happened while I was away” digest, the log explainer, the ops health briefing, and (opt-in)
  proactive monitoring that can explain, propose, or safely fix problems as they happen. Bring your own
  provider and key — nothing is sent anywhere you don't configure here. By default Kvasir is advisory and
  <b>never acts on a server by itself</b>; it only takes safe, reversible actions if you turn on Active
  help below, and never deletes, wipes or reconfigures autonomously. Log data (player names, events) is
  sent to the endpoint below only when Kvasir needs it.
</p>
<div class="card p-4 mb-10 space-y-3">
  <div class="grid sm:grid-cols-2 gap-3">
    <div>
      <label class="label" for="ai-prov">Provider</label>
      <select id="ai-prov" class="input" bind:value={ai.provider}
        title="Which API dialect to speak. Anthropic uses the Messages API; everything else uses the OpenAI /chat/completions shape (OpenRouter, DeepSeek, Mistral, Ollama, or any compatible gateway via 'custom').">
        {#each aiProviders as p}<option value={p}>{p}</option>{/each}
      </select>
    </div>
    <div>
      <label class="label" for="ai-model">Model</label>
      <input id="ai-model" class="input" bind:value={ai.model} autocomplete="off"
        placeholder="e.g. gpt-4o-mini, claude-…, deepseek-chat"
        title="The exact model id for your provider." />
    </div>
  </div>
  <div>
    <label class="label" for="ai-base">Base URL <span class="text-muted">(optional — required for “custom”)</span></label>
    <input id="ai-base" class="input" bind:value={ai.base_url} autocomplete="off"
      placeholder="(uses the provider default; e.g. http://192.168.1.x:11434/v1 for Ollama)"
      title="Override the API base. Leave blank to use the provider's default endpoint. For a LAN Ollama, use the host's LAN IP, not localhost." />
  </div>
  <div>
    <label class="label" for="ai-key">API key</label>
    <input id="ai-key" class="input" type="password" bind:value={ai.api_key} autocomplete="new-password"
      placeholder={ai.configured ? "•••••••• (unchanged)" : "your provider API key (not needed for local Ollama)"}
      title="Stored encrypted; never shown again. Leave blank to keep the existing key." />
  </div>
  <div class="text-xs text-muted uppercase tracking-wide pt-1">AI levels (turn off in tiers)</div>
  <label class="inline-flex items-center gap-2 text-sm cursor-pointer"
    title="Master switch. When off, all AI features are hidden and no data is sent anywhere.">
    <input type="checkbox" bind:checked={ai.enabled} />
    <span><b>Advisory</b> — digests, error explainer, config review (read-only)</span>
  </label>
  <label class="inline-flex items-center gap-2 text-sm cursor-pointer"
    title="Higher tier: let the AI PROPOSE server actions (restart / safe-restart / stop / start) from a natural-language request. You always review and confirm before anything runs; the AI can never wipe, delete or reconfigure. Off by default.">
    <input type="checkbox" bind:checked={ai.actions_enabled} disabled={!ai.enabled} />
    <span><b>Actions</b> — let AI propose restart/stop/start (you always confirm) <span class="text-warn">·  opt-in</span></span>
  </label>
  <div class="flex flex-wrap items-center gap-2 text-sm">
    <label class="inline-flex items-center gap-2 cursor-pointer"
      title="Send a daily 'anything need attention?' ops digest to your notification channels (Telegram/Discord/webhook/email).">
      <input type="checkbox" bind:checked={ai.digest_enabled} disabled={!ai.enabled} />
      Daily ops digest to notifications
    </label>
    {#if ai.digest_enabled}
      <span class="text-muted">at</span>
      <select class="input w-auto" bind:value={ai.digest_hour}>
        {#each Array(24) as _, h}<option value={h}>{String(h).padStart(2, "0")}:00</option>{/each}
      </select>
      <span class="text-muted">server time</span>
    {/if}
  </div>

  <!-- Proactive monitoring -->
  <div class="border-t border-border pt-3 mt-1">
    <div class="flex flex-wrap items-center gap-2 text-sm">
      <span class="font-medium">Proactive monitoring</span>
      <select class="input w-auto" bind:value={ai.proactive_level} disabled={!ai.enabled}>
        <option value={0}>Off</option>
        <option value={1}>Passive — explain events</option>
        <option value={2}>Active observe — explain + propose a fix</option>
        <option value={3}>Active help — apply safe fixes itself</option>
      </select>
    </div>
    <p class="text-muted text-xs mt-1">
      Kvasir watches for problems and, at your chosen level, explains them, proposes a fix, or applies a
      <b>safe</b> one itself. At <b>Active help</b> it will restart a stuck server and — after an out-of-memory
      kill — <b>raise its memory limit and restart it</b> (bounded: never below the current limit, at most 2×,
      and never above 80% of host RAM). Hard limits at every level: it <b>never</b> deletes, wipes, changes
      environment variables or other config on its own (those are only ever proposed), auto-fixes are
      rate-limited, and everything it does is audited and announced. <span class="text-warn">Active help is opt-in.</span>
    </p>
    {#if ai.proactive_level > 0}
      <div class="flex flex-wrap gap-3 mt-2 text-sm">
        <span class="text-muted">Watch:</span>
        {#each PROACTIVE_TRIGGERS as [key, label]}
          <label class="inline-flex items-center gap-1.5 cursor-pointer">
            <input type="checkbox" checked={hasTrigger(key)} onchange={() => toggleTrigger(key)} disabled={!ai.enabled} />
            {label}
          </label>
        {/each}
      </div>
    {/if}
  </div>

  <!-- Chat data access — how much of the panel's own data Kvasir's chat may read -->
  <div class="border-t border-border pt-3 mt-1">
    <div class="flex flex-wrap items-center gap-2 text-sm">
      <span class="font-medium">Chat data access</span>
      <select class="input w-auto" bind:value={ai.chat_data_level} disabled={!ai.enabled}>
        <option value={0}>Snapshot only — server names, status, live player/load summary</option>
        <option value={1}>Panel data — + look up player history, resources, backups, who's online</option>
        <option value={2}>+ Server logs — also search a server's live log (player names, errors)</option>
      </select>
    </div>
    <p class="text-muted text-xs mt-1">
      What Kvasir's chat may read to answer you — all read-only, and only for servers you control. Higher tiers
      let it answer questions the summary can't (e.g. “were there players overnight?”, “who joined?”, “find the crash”).
    </p>
    {#if ai.chat_data_level >= 2}
      {#if ai.llm_local}
        <p class="text-xs mt-1 rounded bg-accent2/15 text-accent px-2 py-1">
          🔒 Your LLM is on your network ({ai.llm_host || "local"}) — log contents stay local, nothing leaves the box.
        </p>
      {:else}
        <p class="text-xs mt-1 rounded bg-warn/15 text-warn px-2 py-1">
          ⚠️ Your LLM is a third-party/cloud endpoint{ai.llm_host ? ` (${ai.llm_host})` : ""}. Enabling log search means
          server logs — which can contain <b>player chat, IP addresses and occasionally secrets</b> — get sent there.
          Prefer a local model for this tier.
        </p>
      {/if}
    {/if}
  </div>

  <div class="flex gap-2">
    <button class="btn-primary" onclick={saveAi} disabled={savingAi}>{savingAi ? "Saving…" : "Save"}</button>
    <button class="btn-ghost" onclick={testAi} disabled={testingAi}
      title="Send a tiny test prompt using the saved config to verify the key and endpoint. Save first.">{testingAi ? "Testing…" : "Test connection"}</button>
  </div>
</div>

<!-- Kvasir Watchers -->
<h2 class="text-xl font-semibold mb-2">Kvasir Watchers <span class="text-muted font-normal text-base">· proactive log rules</span></h2>
<p class="text-muted mb-4 text-sm">
  Watch any server's log for a pattern — a burst of failed logins, an HTTP 5xx spike, a database error, an
  out-of-memory line — and act when it appears too often in a window. A watcher <b>notifies</b>, and with
  action <b>Kvasir</b> it also hands the matched lines to the AI to explain what's happening and propose a
  fix. Reads the container's own log, so it works for apps and games alike. Scanned every ~30s.
</p>
<div class="card p-4 mb-10 space-y-4">
  <div class="flex items-center gap-2 flex-wrap">
    <button class="btn-primary text-sm" onclick={() => newWatcher()}>+ New watcher</button>
    <span class="text-xs text-muted">Presets:</span>
    {#each WATCHER_PRESETS as p}
      <button class="btn-ghost text-xs" onclick={() => newWatcher(p)}>{p.name}</button>
    {/each}
  </div>

  <!-- Kvasir suggestions: pick a server, the AI reads its rune type + recent log
       and proposes tailored rules. Nothing is added without a click. -->
  <div class="flex items-center gap-2 flex-wrap">
    <span class="text-sm">✨ Let Kvasir suggest rules for</span>
    <select class="input w-auto text-sm" bind:value={suggestServerId}>
      <option value="">choose a server…</option>
      {#each watcherServers as sv}<option value={sv.id}>{sv.name}</option>{/each}
    </select>
    <button class="btn-ghost text-sm" onclick={suggestWatchers} disabled={suggestBusy || !suggestServerId}
      title="Kvasir reads the server's app type and a sample of its recent log, and proposes watcher rules. Needs the AI configured above.">
      {suggestBusy ? "Reading the log…" : "Suggest"}</button>
  </div>
  {#if watcherSuggestions !== null && suggestedFor}
    {#if watcherSuggestions.length}
      <div class="text-sm font-medium">Kvasir's suggestions for <span class="text-accent">{suggestedFor.name}</span>:</div>
      <div class="card divide-y divide-border">
        {#each watcherSuggestions as sg}
          <div class="flex items-center gap-3 px-3 py-2 flex-wrap">
            <div class="min-w-0 flex-1">
              <div class="text-sm font-medium flex items-center gap-2">
                {sg.name}
                {#if sg.action === "kvasir"}<span class="badge bg-accent/20 text-accent">🧠 Kvasir</span>{/if}
              </div>
              <div class="text-xs text-muted font-mono truncate">{sg.pattern}</div>
              <div class="text-[11px] text-muted">{sg.threshold}× in {sg.window_secs}s · {sg.reason}</div>
            </div>
            <button class="btn-primary text-xs" onclick={() => addSuggestion(sg)} title="Add this watcher to {suggestedFor.name}">+ Add to {suggestedFor.name}</button>
          </div>
        {/each}
      </div>
      <p class="text-[11px] text-muted">Suggestions are validated (the pattern must be a working regex) but AI-written — skim before adding.</p>
    {:else}
      <div class="text-sm text-muted">Kvasir had nothing to add for <b>{suggestedFor.name}</b> — its existing rules may already cover the log (duplicates are dropped). Trying again can turn up different ideas.</div>
    {/if}
  {/if}

  {#if watcherForm}
    <div class="card p-3 border-l-4 border-accent space-y-3 bg-panel2/40">
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <label class="text-sm">Name
          <input class="input mt-1" bind:value={watcherForm.name} placeholder="Failed logins" />
        </label>
        <label class="text-sm">Applies to
          <select class="input mt-1" bind:value={watcherForm.server_id}>
            <option value="">Every server</option>
            {#each watcherServers as sv}<option value={sv.id}>{sv.name}</option>{/each}
          </select>
        </label>
      </div>
      <label class="text-sm block">Pattern <span class="text-muted">(regular expression, matched per log line)</span>
        <input class="input mt-1 font-mono text-xs" bind:value={watcherForm.pattern} placeholder="(?i)failed login|authentication failure" />
      </label>
      <div class="grid grid-cols-2 sm:grid-cols-4 gap-3 items-end">
        <label class="text-sm">Threshold
          <input class="input mt-1" type="number" min="1" bind:value={watcherForm.threshold} />
        </label>
        <label class="text-sm">Window (s)
          <input class="input mt-1" type="number" min="1" bind:value={watcherForm.window_secs} />
        </label>
        <label class="text-sm">Action
          <select class="input mt-1" bind:value={watcherForm.action}>
            <option value="notify">Notify</option>
            <option value="kvasir">Notify + Kvasir</option>
          </select>
        </label>
        <label class="inline-flex items-center gap-2 text-sm pb-2">
          <input type="checkbox" bind:checked={watcherForm.enabled} /> Enabled
        </label>
      </div>
      <div class="flex gap-2">
        <button class="btn-primary text-sm" onclick={saveWatcher} disabled={watcherBusy}>{watcherBusy ? "Saving…" : "Save watcher"}</button>
        <button class="btn-ghost text-sm" onclick={() => (watcherForm = null)}>Cancel</button>
      </div>
      <p class="text-[11px] text-muted">Fires at most once per 10 min per watcher. "Notify + Kvasir" needs the AI configured above and proactive monitoring on.</p>
    </div>
  {/if}

  {#if watchers.length}
    <div class="divide-y divide-border">
      {#each watchers as w}
        <div class="flex items-center gap-3 py-2 flex-wrap">
          <div class="min-w-0 flex-1">
            <div class="text-sm font-medium flex items-center gap-2">
              {w.name}
              {#if !w.enabled}<span class="badge bg-border text-muted">off</span>{/if}
              {#if w.action === "kvasir"}<span class="badge bg-accent/20 text-accent">🧠 Kvasir</span>{/if}
              {#if w.source === "rune"}<span class="badge bg-panel2 border border-border text-muted" title="Shipped by this server's rune — edit or disable freely; a reinstall only restores it if deleted.">ᚱ rune</span>{/if}
            </div>
            <div class="text-xs text-muted font-mono truncate">{w.pattern}</div>
            <div class="text-[11px] text-muted">
              {w.threshold}× in {w.window_secs}s · {w.server_id ? (watcherServers.find((s) => s.id === w.server_id)?.name || "one server") : "every server"}
              {#if w.last_fired}· last fired {w.last_fired}{/if}
            </div>
          </div>
          <button class="btn-ghost text-xs" onclick={() => editWatcher(w)}>Edit</button>
          <button class="btn-ghost text-xs text-danger" onclick={() => deleteWatcher(w)}>Delete</button>
        </div>
      {/each}
    </div>
  {:else}
    <div class="text-sm text-muted">No watchers yet — add one, or start from a preset.</div>
  {/if}
</div>

<!-- Steam: game servers only, so not on an apps panel (Settings → Panel profile). -->
{#if $showGaming}
<!-- Steam authorization -->
<h2 class="text-xl font-semibold mb-2">Steam account</h2>
<p class="text-muted mb-4 text-sm">
  Most dedicated servers download anonymously. A few (e.g. <b>DayZ</b>) need a Steam account that
  owns the game. Authorize one <b>once</b> here — the login is cached so Steam Guard isn't asked
  again. Tip: use a dedicated account for the host and <b>email-based</b> Steam Guard (the mobile
  authenticator asks for a new code every login and breaks unattended updates). Your password and
  code are never stored or logged.
</p>
<div class="card p-4 mb-10">
  {#if steam?.configured}
    <div class="flex items-center gap-3">
      <div class="flex-1">
        <div class="font-medium">{steam.username}
          <span class="badge {steam.authorized ? 'bg-accent2/20 text-accent' : 'bg-warn/20 text-warn'} ml-1">
            {steam.authorized ? "authorized" : "not authorized"}
          </span>
        </div>
        {#if steam.authorized_at}<div class="text-xs text-muted">since {steam.authorized_at}</div>{/if}
      </div>
      <button class="btn-danger" onclick={forgetSteam}
        title="Remove the stored Steam authorization + credential cache. Games that need a Steam login (e.g. DayZ) won't be able to install or update until you re-authorize.">Forget</button>
    </div>
  {:else if steamStep === 1}
    <div class="text-xs text-muted mb-2">
      Step 1 of 2 — enter your credentials. Steam will email a Guard code to the account.
    </div>
    <div class="grid sm:grid-cols-2 gap-3">
      <div>
        <label class="label" for="st-user">Username</label>
        <input id="st-user" class="input" bind:value={steamForm.username} autocomplete="off" />
      </div>
      <div>
        <label class="label" for="st-pass">Password</label>
        <input id="st-pass" class="input" type="password" bind:value={steamForm.password} autocomplete="off" />
      </div>
    </div>
    <button class="btn-primary mt-3" onclick={sendSteamCode} disabled={steamBusy}>
      {steamBusy ? "Contacting Steam… (can take a minute)" : "Send Steam Guard code"}
    </button>
  {:else}
    <div class="text-xs text-muted mb-2">
      Step 2 of 2 — enter the Steam Guard code from <b>{steamForm.username}</b>'s email.
    </div>
    <div class="max-w-xs">
      <label class="label" for="st-guard">Steam Guard code</label>
      <input id="st-guard" class="input font-mono tracking-widest" bind:value={steamForm.guard_code}
        autocomplete="off" placeholder="XXXXX" />
    </div>
    <div class="flex gap-2 mt-3">
      <button class="btn-primary" onclick={authorizeSteam} disabled={steamBusy}>
        {steamBusy ? "Authorizing…" : "Authorize"}
      </button>
      <button class="btn-ghost" onclick={() => { steamStep = 1; steamForm.guard_code = ''; }}>Back</button>
    </div>
  {/if}
</div>

<h2 class="text-xl font-semibold mb-2">Steam Web API key</h2>
<p class="text-muted mb-4 text-sm">
  Optional. Lets the <b>DayZ Mods</b> tab search the Steam Workshop by name. Get a free key at
  <a class="text-accent hover:underline" href="https://steamcommunity.com/dev/apikey" target="_blank" rel="noopener">steamcommunity.com/dev/apikey</a>.
  Without it you can still add mods by pasting their Workshop id. Separate from the SteamCMD login above
  (which downloads mods). Stored encrypted, write-only.
</p>
<div class="card p-4 mb-10 max-w-xl space-y-3">
  <div class="text-sm">
    Status: {#if steamKey.configured}<span class="text-accent">a key is configured</span>{:else}<span class="text-muted">no key set</span>{/if}
  </div>
  <div class="flex gap-2">
    <input class="input flex-1 font-mono" type="password" placeholder={steamKey.configured ? "Enter a new key to replace it" : "Paste your Steam Web API key"} bind:value={steamKeyInput} autocomplete="off" />
    <button class="btn-primary shrink-0" onclick={saveSteamKey} disabled={steamKeyBusy || !steamKeyInput.trim()}>Save</button>
    {#if steamKey.configured}
      <button class="btn-ghost shrink-0" onclick={() => { steamKeyInput = ''; saveSteamKey(); }} disabled={steamKeyBusy}>Clear</button>
    {/if}
  </div>
</div>
{/if}

<h2 class="text-xl font-semibold mb-2">GitHub token</h2>
<p class="text-muted mb-4 text-sm">
  Optional. Lets <b>Runes → Browse GitHub</b> read <b>private</b> repositories, and lifts GitHub's
  60-requests-per-hour limit for anonymous calls. A classic token needs the <code class="text-xs bg-black/30 px-1 rounded">repo</code>
  scope; a fine-grained token needs <b>Repository permissions → Contents: Read-only</b> on the repos you
  want. Create one at
  <a class="text-accent hover:underline" href="https://github.com/settings/tokens" target="_blank" rel="noopener">github.com/settings/tokens</a>.
  Stored encrypted, write-only — it's never sent back to the browser.
</p>
<div class="card p-4 mb-10 max-w-xl space-y-3">
  <div class="text-sm">
    Status: {#if gh.configured}<span class="text-accent">a token is configured</span>{:else}<span class="text-muted">no token set — only public repos are reachable</span>{/if}
  </div>
  <div class="flex gap-2">
    <input class="input flex-1 font-mono" type="password" autocomplete="off"
      placeholder={gh.configured ? "Enter a new token to replace it" : "ghp_… or github_pat_…"}
      bind:value={ghInput} />
    <button class="btn-primary shrink-0" onclick={saveGithub} disabled={ghBusy || !ghInput.trim()}>Save</button>
    {#if gh.configured}
      <button class="btn-ghost shrink-0" onclick={testGithub} disabled={ghTesting}>
        {ghTesting ? "Testing…" : "Test"}
      </button>
      <button class="btn-ghost shrink-0" onclick={() => { ghInput = ''; saveGithub(); }} disabled={ghBusy}>Clear</button>
    {/if}
  </div>
</div>

<h2 class="text-xl font-semibold mb-2">Container registries</h2>
<p class="text-muted mb-4 text-sm">
  Optional. Lets a rune run a <b>private</b> image — a package on your own Gitea or Forgejo, a private
  GHCR image. A login is used only when an image names that registry
  (<code class="text-xs bg-black/30 px-1 rounded">gitea.example.com/owner/app</code> uses the login for
  <code class="text-xs bg-black/30 px-1 rounded">gitea.example.com</code>), and is handed to Docker for
  that pull alone. On Gitea, use your user name and an access token with the
  <code class="text-xs bg-black/30 px-1 rounded">read:package</code> scope. Stored encrypted, write-only.
</p>
<div class="card p-4 mb-10 max-w-xl space-y-3">
  {#if regLogins.length}
    <div class="divide-y divide-border">
      {#each regLogins as l (l.id)}
        <div class="flex items-center gap-2 py-2">
          <div class="min-w-0 flex-1">
            <div class="font-mono text-sm truncate">{l.registry}</div>
            <div class="text-xs text-muted">as {l.username}</div>
          </div>
          <button class="btn-ghost shrink-0" onclick={() => testRegistry(l)} disabled={regTesting === l.id}>
            {regTesting === l.id ? "Testing…" : "Test"}
          </button>
          <button class="btn-ghost shrink-0" onclick={() => removeRegistry(l)}>Remove</button>
        </div>
      {/each}
    </div>
  {:else}
    <div class="text-sm text-muted">No logins — every image is pulled anonymously.</div>
  {/if}
  <div class="grid gap-2 sm:grid-cols-3">
    <input class="input" placeholder="gitea.example.com" bind:value={regForm.registry} aria-label="Registry" />
    <input class="input" placeholder="User name" bind:value={regForm.username} autocomplete="off" aria-label="User name" />
    <input class="input font-mono" type="password" placeholder="Access token" bind:value={regForm.secret} autocomplete="new-password" aria-label="Password or access token" />
  </div>
  <div class="flex justify-end">
    <button class="btn-primary" onclick={saveRegistry}
      disabled={regBusy || !regForm.registry.trim() || !regForm.username.trim() || !regForm.secret.trim()}>
      {regBusy ? "Saving…" : "Save login"}</button>
  </div>
  <p class="text-xs text-muted">Saving a login for a registry that already has one replaces it.</p>
</div>

<div class="flex items-center justify-between mb-2">
  <h2 class="text-xl font-semibold">Storage &amp; Backup</h2>
  <button class="btn-primary" onclick={newTarget}>+ New target</button>
</div>
<p class="text-muted mb-4 text-sm">
  Where backups are stored. <b>Local</b> also covers an NFS or CIFS share already mounted on the
  host — just point the path at the mountpoint. <b>SFTP</b> and <b>SMB</b> connect directly.
  Credentials are encrypted at rest.
</p>

<div class="card divide-y divide-border">
  {#if targets.length === 0}
    <div class="p-4 text-muted text-sm">No backup targets yet.</div>
  {/if}
  {#each targets as t}
    <div class="flex items-center gap-3 px-4 py-3">
      <div class="flex-1">
        <div class="font-medium">{t.name} <span class="badge bg-border text-muted ml-1">{t.type === "rclone" ? rcloneService(t.provider).label : t.type}</span></div>
        <div class="text-xs text-muted">
          {t.host ? t.host + " · " : ""}{t.bucket ? t.bucket + (t.path ? "/" : "") : ""}{t.path || (t.bucket ? "" : "(default)")}
          {#if t.keep_n || t.keep_days}
            · retention: {t.keep_n ? `keep ${t.keep_n}` : ""}{t.keep_n && t.keep_days ? " / " : ""}{t.keep_days
              ? `${t.keep_days}d`
              : ""}
          {/if}
        </div>
      </div>
      <button class="btn-ghost" onclick={() => startEdit(t)}>Edit</button>
      <button class="btn-ghost" onclick={() => test(t)}>Test</button>
      <button class="btn-danger" onclick={() => del(t)}>Delete</button>
    </div>
  {/each}
</div>

<!-- Panel-wide nightly backup policy -->
<h2 class="text-xl font-semibold mb-2 mt-10">Backup policy</h2>
<p class="text-muted mb-4 text-sm">
  Back up <b>every server</b> once a night to one target — no per-server setup. This is a shortcut for a
  single global backup schedule; for different times, targets or excluded servers, use
  <a href="#/schedules" class="underline">Schedules</a> directly. Retention follows the target's own settings.
</p>
<div class="card p-4 space-y-3">
  <label class="flex items-center gap-2 text-sm cursor-pointer">
    <input type="checkbox" bind:checked={backupPolicy.enabled} />
    Back up all servers nightly
  </label>
  {#if backupPolicy.enabled}
    <div class="flex flex-wrap gap-4">
      <div>
        <label class="label" for="bp-hour">At (hour)</label>
        <select id="bp-hour" class="input w-auto" bind:value={backupPolicy.hour}>
          {#each Array(24) as _, h}
            <option value={h}>{String(h).padStart(2, "0")}:00</option>
          {/each}
        </select>
      </div>
      <div>
        <label class="label" for="bp-target">Target</label>
        <select id="bp-target" class="input w-auto" bind:value={backupPolicy.target_id}>
          <option value="">Select a target…</option>
          {#each targets as t}
            <option value={t.id}>{t.name} ({t.type})</option>
          {/each}
        </select>
      </div>
    </div>
    {#if targets.length === 0}
      <p class="text-xs text-warn">Add a backup target above first.</p>
    {/if}
  {/if}
  <button class="btn-primary" onclick={saveBackupPolicy} disabled={savingBackupPolicy}>
    {savingBackupPolicy ? "Saving…" : "Save policy"}</button>
</div>

<!-- The panel's own backup -->
<h2 class="text-xl font-semibold mb-2 mt-10">Panel backup</h2>
<p class="text-muted mb-4 text-sm">
  Every server has backups. This backs up <b>the panel</b>: which servers exist, their settings and ports,
  users, domains, backup targets, schedules and runes — everything you would otherwise rebuild from memory.
  About 13 MB. Server data is not included; it has its own backups.
</p>
<div class="card p-4 space-y-3">
  <!-- Said before the switch, not after. The archive has to carry the panel's
       encryption key or it cannot be restored, which makes the file itself a
       master key to every credential the panel holds. -->
  <p class="text-xs text-warn">
    The archive contains the key that decrypts every stored credential, so it is encrypted with a passphrase
    you set. <b>Keep that passphrase somewhere other than this panel</b> — restoring happens on a host that
    cannot read it from here, and without it the backup is unrecoverable.
  </p>
  <div>
    <label class="label" for="pb-pass">Passphrase</label>
    <input id="pb-pass" class="input" type="password" bind:value={panelPass}
      placeholder={panelBackup.passphrase_set ? "Set — type to replace" : "Choose a passphrase"} />
  </div>
  <label class="flex items-center gap-2 text-sm cursor-pointer">
    <input type="checkbox" bind:checked={panelBackup.enabled} />
    Back up the panel daily
  </label>
  {#if panelBackup.enabled}
    <div class="flex flex-wrap gap-4">
      <div>
        <label class="label" for="pb-hour">At (hour)</label>
        <select id="pb-hour" class="input w-auto" bind:value={panelBackup.hour}>
          {#each Array(24) as _, h}
            <option value={h}>{String(h).padStart(2, "0")}:00</option>
          {/each}
        </select>
      </div>
      <div>
        <label class="label" for="pb-target">Target</label>
        <select id="pb-target" class="input w-auto" bind:value={panelBackup.target_id}>
          <option value="">Select a target…</option>
          {#each targets.filter((t) => t.type !== "pbs") as t}
            <option value={t.id}>{t.name} ({t.type})</option>
          {/each}
        </select>
      </div>
      <div>
        <label class="label" for="pb-keep">Keep</label>
        <input id="pb-keep" class="input w-auto" type="number" min="0" bind:value={panelBackup.keep} />
      </div>
    </div>
    {#if targets.filter((t) => t.type !== "pbs").length === 0}
      <!-- A Proxmox target stores deduplicated chunks of a directory, not a
           named blob, so it cannot hold this archive and is left out of the list
           rather than accepted and failed later. -->
      <p class="text-xs text-warn">Add a file backup target above first (local, NFS, SMB or SFTP).</p>
    {/if}
  {/if}
  <div class="flex items-center gap-2">
    <button class="btn-primary" onclick={savePanelBackup} disabled={savingPanelBackup}>
      {savingPanelBackup ? "Saving…" : "Save"}</button>
    <button class="btn-ghost" onclick={runPanelBackupNow} disabled={runningPanelBackup}>
      {runningPanelBackup ? "Backing up…" : "Back up now"}</button>
  </div>
  {#if panelBackupHistory.length}
    <div class="text-xs text-muted">
      {#each panelBackupHistory.slice(0, 5) as b}
        <div class="font-mono">
          {b.created_at} — {b.status}{b.size_bytes ? ` (${Math.round(b.size_bytes / 1024)} kB)` : ""}{b.error_msg ? `: ${b.error_msg}` : ""}
        </div>
      {/each}
    </div>
  {/if}
  <p class="text-xs text-muted">
    Restore on the new host with <code>yggdrasil panel-restore -i &lt;file&gt;</code> — it shows what is in the
    archive first and only writes with <code>--apply</code>.
  </p>
</div>

<!-- Nightly backup verification -->
<h2 class="text-xl font-semibold mb-2 mt-10">Backup verification</h2>
<p class="text-muted mb-4 text-sm">
  Once a day, check each server's most recent backup actually decompresses — so a corrupt backup is caught
  proactively and you get a notification, instead of finding out mid-restore. Off by default: it downloads
  each latest archive from its target (bandwidth on remote SFTP/SMB stores).
</p>
<div class="card p-4 mb-4 max-w-xl">
  <label class="inline-flex items-center gap-2 text-sm cursor-pointer">
    <input type="checkbox" bind:checked={backupVerify.enabled} onchange={saveBackupVerify} disabled={savingBackupVerify} />
    Verify the latest backup of each server nightly
  </label>
  {#if backupVerify.last_run}
    <p class="text-xs text-muted mt-2">Last run: {backupVerify.last_run}</p>
  {/if}
</div>

<!-- Notifications -->
<div class="flex items-center justify-between mt-10 mb-2">
  <h2 class="text-xl font-semibold">Notifications</h2>
  <button class="btn-primary" onclick={() => (showNotify = true)}>+ Add channel</button>
</div>
<p class="text-muted mb-4 text-sm">
  Get notified on backups (done/failed) and servers starting/stopping, via Telegram, Discord, or a
  generic webhook. Tokens are encrypted at rest.
</p>
<div class="card divide-y divide-border">
  {#if channels.length === 0}
    <div class="p-4 text-muted text-sm">No notification channels.</div>
  {/if}
  {#each channels as c}
    <div class="flex items-center gap-3 px-4 py-3">
      <div class="flex-1 min-w-0">
        <span class="font-medium capitalize">{c.type}</span>
        {#if c.server_id}
          <span class="badge bg-panel2 border border-border text-muted ml-2">{c.server_name || "one server"}</span>
        {:else}
          <span class="badge bg-panel2 border border-border text-muted ml-2">Global</span>
        {/if}
      </div>
      <button class="btn-ghost" onclick={() => testChannel(c)}>Test</button>
      <button class="btn-danger" onclick={() => deleteChannel(c)}>Delete</button>
    </div>
  {/each}
</div>

{#if showNotify}
  <div class="fixed inset-0 z-50 bg-black/60 grid place-items-center p-4">
    <div class="card w-full max-w-md p-5 space-y-3">
      <h2 class="text-lg font-semibold">Add notification channel</h2>
      <div>
        <label class="label" for="n-type">Type</label>
        <select id="n-type" class="input" bind:value={notifyForm.type}>
          <option value="telegram">Telegram</option>
          <option value="discord">Discord webhook</option>
          <option value="webhook">Generic webhook</option>
          <option value="email">Email (SMTP)</option>
        </select>
      </div>
      <div>
        <label class="label" for="n-scope">Scope</label>
        <select id="n-scope" class="input" bind:value={notifyForm.server_id}>
          <option value="">Global — every notification</option>
          {#each notifyServers as srv}<option value={srv.id}>Only {srv.name}</option>{/each}
        </select>
        <p class="text-muted text-xs mt-1">A server-scoped channel only receives that server's events (start/stop, crashes, watchdog, backups, alarms). Global channels still see everything.</p>
      </div>
      {#if notifyForm.type === "telegram"}
        <div>
          <label class="label" for="n-token">Bot token</label>
          <input id="n-token" class="input" bind:value={notifyForm.token} />
        </div>
        <div>
          <label class="label" for="n-chat">Chat ID</label>
          <input id="n-chat" class="input" bind:value={notifyForm.chat_id} />
        </div>
      {:else if notifyForm.type === "email"}
        <div class="grid grid-cols-2 gap-3">
          <div>
            <label class="label" for="n-host">SMTP host</label>
            <input id="n-host" class="input" bind:value={notifyForm.host} />
          </div>
          <div>
            <label class="label" for="n-port">Port</label>
            <input id="n-port" class="input" type="number" bind:value={notifyForm.port} />
          </div>
        </div>
        <div class="grid grid-cols-2 gap-3">
          <div>
            <label class="label" for="n-user">Username</label>
            <input id="n-user" class="input" bind:value={notifyForm.username} autocomplete="off" />
          </div>
          <div>
            <label class="label" for="n-pass">Password</label>
            <input id="n-pass" class="input" type="password" bind:value={notifyForm.password} autocomplete="off" />
          </div>
        </div>
        <div class="grid grid-cols-2 gap-3">
          <div>
            <label class="label" for="n-from">From</label>
            <input id="n-from" class="input" bind:value={notifyForm.from} placeholder="ygg@example.com" />
          </div>
          <div>
            <label class="label" for="n-to">To</label>
            <input id="n-to" class="input" bind:value={notifyForm.to} placeholder="you@example.com" />
          </div>
        </div>
      {:else}
        <div>
          <label class="label" for="n-url">Webhook URL</label>
          <input id="n-url" class="input" bind:value={notifyForm.url} />
        </div>
      {/if}
      <div class="flex gap-2 pt-2">
        <button class="btn-ghost flex-1" onclick={() => (showNotify = false)}>Cancel</button>
        <button class="btn-primary flex-1" onclick={createChannel}>Add</button>
      </div>
    </div>
  </div>
{/if}

<!-- API tokens -->
<div class="flex items-center justify-between mt-10 mb-2">
  <h2 class="text-xl font-semibold">API tokens</h2>
</div>
<p class="text-muted mb-4 text-sm">
  Drive Yggdrasil from automation (scripts, a home AI). A token acts as you and is shown only once.
</p>
{#if createdToken}
  <div class="card border-accent2/40 bg-accent2/10 p-4 mb-3">
    <div class="text-sm text-accent mb-1">New token — copy it now, it won't be shown again:</div>
    <code class="block break-all text-xs bg-black/40 p-2 rounded">{createdToken}</code>
    <button class="btn-ghost mt-2" onclick={() => (createdToken = null)}>Dismiss</button>
  </div>
{/if}
<div class="flex gap-2 mb-1">
  <input class="input" bind:value={newTokenName} placeholder="Token name (e.g. home-ai)" />
  <select class="input max-w-[16rem]" bind:value={newTokenScope}>
    <option value="">Full access (this account&rsquo;s)</option>
    <option value="transfer">Transfer only</option>
    <option value="link">Link (show &amp; operate)</option>
  </select>
  <button class="btn-primary" onclick={createToken}>Create</button>
</div>
<p class="text-xs text-muted mb-3">
  A token normally does everything the account that made it can do. <b>Transfer only</b> narrows it to
  listing servers and downloading a server bundle &mdash; what another panel needs to pull a server
  across, and nothing else. Use it for the token you paste into another panel: a bundle still contains
  that server&rsquo;s secrets, but the token cannot start, stop, delete or reconfigure anything.
</p>
<div class="card divide-y divide-border">
  {#if tokens.length === 0}
    <div class="p-4 text-muted text-sm">No API tokens.</div>
  {/if}
  {#each tokens as t}
    <div class="flex items-center gap-3 px-4 py-3">
      <div class="flex-1">
        <div class="font-medium">{t.name}</div>
        <div class="text-xs text-muted">
          created {formatTime(t.created_at)}{t.last_used_at ? ` · last used ${formatTime(t.last_used_at)}` : " · never used"}
        </div>
        {#if t.scope === "transfer"}
          <span class="badge bg-panel2 border border-border text-muted text-[11px] mt-1"
            title="Can list servers and download a server bundle. Cannot start, stop, delete or reconfigure anything.">
            transfer only
          </span>
        {:else if t.scope === "link"}
          <span class="badge bg-panel2 border border-border text-muted text-[11px] mt-1"
            title="Can list servers and start/stop/restart them. Cannot export, delete, reconfigure or read files.">
            link
          </span>
        {/if}
      </div>
      <button class="btn-danger" onclick={() => deleteToken(t)}>Delete</button>
    </div>
  {/each}
</div>

<!-- Message templates: in-game, so not on an apps panel. -->
{#if $showGaming}
<div class="flex items-center justify-between mt-10 mb-2">
  <h2 class="text-xl font-semibold">In-game message templates</h2>
  <button class="btn-primary" onclick={() => (editing = { name: "", body: "" })}>+ New template</button>
</div>
<p class="text-muted mb-4 text-sm">
  Used by scheduled "in-game message" tasks. Variables like <code>{"{{minutes}}"}</code> and
  <code>{"{{server_name}}"}</code> are substituted at send time. The body is the full console/RCON
  command (e.g. <code>say …</code>).
</p>

<div class="card divide-y divide-border">
  {#each templates as t}
    <div class="flex items-center gap-3 px-4 py-3">
      <div class="flex-1 min-w-0">
        <div class="font-medium">{t.name} {#if t.builtin}<span class="badge bg-border text-muted ml-1">built-in</span>{/if}</div>
        <div class="text-xs text-muted font-mono truncate">{t.body}</div>
      </div>
      <button class="btn-ghost" onclick={() => (editing = { id: t.id, name: t.name, body: t.body })}>Edit</button>
      {#if !t.builtin}
        <button class="btn-danger" onclick={() => deleteTemplate(t)}>Delete</button>
      {/if}
    </div>
  {/each}
</div>
{/if}

{#if editing}
  <div class="fixed inset-0 z-50 bg-black/60 grid place-items-center p-4">
    <div class="card w-full max-w-lg p-5 space-y-3">
      <h2 class="text-lg font-semibold">{editing.id ? "Edit" : "New"} template</h2>
      <div>
        <label class="label" for="m-name">Name</label>
        <input id="m-name" class="input" bind:value={editing.name} />
      </div>
      <div>
        <label class="label" for="m-body">Body (console/RCON command)</label>
        <input id="m-body" class="input font-mono" bind:value={editing.body} placeholder="say Restarting in {{minutes}} min" />
      </div>
      <div class="flex gap-2 pt-2">
        <button class="btn-ghost flex-1" onclick={() => (editing = null)}>Cancel</button>
        <button class="btn-primary flex-1" onclick={saveTemplate}>Save</button>
      </div>
    </div>
  </div>
{/if}

{#if showCreate}
  <div class="fixed inset-0 z-50 bg-black/60 grid place-items-center p-4">
    <div class="card w-full max-w-lg max-h-[90vh] overflow-auto p-5 space-y-3">
      <h2 class="text-lg font-semibold">{editingId ? "Edit" : "New"} backup target</h2>
      <div>
        <label class="label" for="t-name">Name</label>
        <input id="t-name" class="input" bind:value={form.name} />
      </div>
      <div>
        <label class="label" for="t-type">Type</label>
        <select id="t-type" class="input" bind:value={form.type}>
          <option value="local">Local / NFS / CIFS mount</option>
          <option value="sftp">SFTP</option>
          <option value="smb">SMB / CIFS (direct)</option>
          <option value="pbs">Proxmox Backup Server</option>
          <option value="s3">Amazon S3 / S3-compatible (R2, B2, Wasabi, MinIO…)</option>
          <option value="gcs">Google Cloud Storage</option>
          <option value="azure">Azure Blob Storage</option>
          <option value="rclone">Cloud drive (Jottacloud, Dropbox, OneDrive, Google Drive, Box, …)</option>
        </select>
      </div>

      {#if form.type === "pbs"}
        <div class="rounded border border-border bg-panel2 p-3 text-sm text-muted space-y-1">
          <div>Backs the server's data directory up as a deduplicated snapshot, so
            each run only transfers what changed. Restores come back through the panel.</div>
          <div>On your PBS: create an API token, then give <strong>both the user and the
            token</strong> the <code>DatastorePowerUser</code> role on the datastore.
            Granting it to only one of them fails — a token's permissions are the
            intersection of the two. <code>DatastoreBackup</code> is not enough: it
            cannot prune, so retention would never run.</div>
          <div>Requires an amd64 panel host — Proxmox does not publish an arm64 client.</div>
        </div>
      {/if}

      {#if form.type === "s3"}
        <div class="rounded border border-border bg-panel2 p-3 text-sm text-muted space-y-1">
          <div>Works with Amazon S3 and any storage that speaks its API. Leave the
            endpoint empty for AWS; for others it is, for example:</div>
          <ul class="list-disc pl-5 font-mono text-xs">
            <li>&lt;account-id&gt;.r2.cloudflarestorage.com <span class="font-sans">(Cloudflare R2, region <code>auto</code>)</span></li>
            <li>s3.&lt;region&gt;.backblazeb2.com <span class="font-sans">(Backblaze B2)</span></li>
            <li>s3.&lt;region&gt;.wasabisys.com <span class="font-sans">(Wasabi)</span></li>
            <li>&lt;region&gt;.digitaloceanspaces.com <span class="font-sans">(DigitalOcean Spaces)</span></li>
            <li>&lt;region&gt;.your-objectstorage.com <span class="font-sans">(Hetzner)</span></li>
            <li>http://192.168.1.10:9000 <span class="font-sans">(MinIO on your network)</span></li>
          </ul>
          <div>The key needs to list, read, write and delete objects in the bucket.
            Create the bucket first — the panel does not create it.</div>
        </div>
        <div class="grid grid-cols-2 gap-3">
          <div>
            <label class="label" for="t-host">Endpoint (optional)</label>
            <input id="t-host" class="input" bind:value={form.host} placeholder="empty = Amazon S3" />
          </div>
          <div>
            <label class="label" for="t-region">Region</label>
            <input id="t-region" class="input" bind:value={form.region} placeholder="eu-central-1" />
          </div>
        </div>
        <div>
          <label class="label" for="t-bucket">Bucket</label>
          <input id="t-bucket" class="input" bind:value={form.bucket} />
        </div>
        <div class="grid grid-cols-2 gap-3">
          <div>
            <label class="label" for="t-user">Access key ID</label>
            <input id="t-user" class="input" bind:value={form.username} autocomplete="off" />
          </div>
          <div>
            <label class="label" for="t-pass">Secret access key</label>
            <input id="t-pass" class="input" type="password" bind:value={form.password} autocomplete="off" placeholder={editingId && form.has_password ? "leave blank to keep current" : ""} />
          </div>
        </div>
      {/if}

      {#if form.type === "gcs"}
        <div class="rounded border border-border bg-panel2 p-3 text-sm text-muted space-y-1">
          <div>In Google Cloud: create a service account, give it the
            <strong>Storage Object Admin</strong> role on the bucket, then
            <strong>Keys → Add key → JSON</strong> and paste the whole file below.</div>
          <div>Create the bucket first — the panel does not create it.</div>
        </div>
        <div>
          <label class="label" for="t-bucket">Bucket</label>
          <input id="t-bucket" class="input" bind:value={form.bucket} />
        </div>
        <div>
          <label class="label" for="t-pass">Service account key (JSON)</label>
          <textarea id="t-pass" class="input font-mono text-xs h-28" bind:value={form.password} autocomplete="off" spellcheck="false"
            placeholder={editingId && form.has_password ? "leave blank to keep current" : '{ "type": "service_account", … }'}></textarea>
        </div>
      {/if}

      {#if form.type === "azure"}
        <div class="rounded border border-border bg-panel2 p-3 text-sm text-muted space-y-1">
          <div>Use the storage account's access key (<strong>Security + networking →
            Access keys</strong>), or a SAS token with read, write, delete and list
            permission on the container. Create the container first — the panel does
            not create it.</div>
        </div>
        <div class="grid grid-cols-2 gap-3">
          <div>
            <label class="label" for="t-user">Storage account</label>
            <input id="t-user" class="input" bind:value={form.username} autocomplete="off" />
          </div>
          <div>
            <label class="label" for="t-bucket">Container</label>
            <input id="t-bucket" class="input" bind:value={form.bucket} />
          </div>
        </div>
        <div>
          <label class="label" for="t-pass">Access key or SAS token</label>
          <input id="t-pass" class="input" type="password" bind:value={form.password} autocomplete="off" placeholder={editingId && form.has_password ? "leave blank to keep current" : ""} />
        </div>
        <div>
          <label class="label" for="t-host">Endpoint (optional)</label>
          <input id="t-host" class="input" bind:value={form.host} placeholder="empty = https://<account>.blob.core.windows.net" />
        </div>
      {/if}

      {#if form.type === "rclone"}
        <div>
          <label class="label" for="t-provider">Service</label>
          <select id="t-provider" class="input" bind:value={form.provider}>
            {#each rcloneServices as svc}
              <option value={svc.id}>{svc.label}</option>
            {/each}
          </select>
        </div>
        <div class="rounded border border-border bg-panel2 p-3 text-sm text-muted space-y-1">
          {#if form.provider === "jottacloud"}
            <div>In Jottacloud, open <strong>Settings → Security</strong> and choose
              <strong>Generate</strong> under <em>Personal login token</em>. Paste it below.
              The token works once: the panel trades it for a login of its own when you
              save, so a failed save needs a fresh token.</div>
          {:else if rcloneService(form.provider).oauth}
            <div>{rcloneService(form.provider).label} logs in through a browser, so the login
              happens on your own computer: install <a class="underline" href="https://rclone.org/install/" target="_blank" rel="noopener">rclone</a>,
              run <code>rclone authorize "{form.provider}"</code>, sign in, and paste the
              token it prints — the part starting with <code>{"{"}"access_token"</code>.</div>
          {:else if form.provider === "mega"}
            <div>The account's e-mail address and password. An account with two-step
              login turned on cannot be used this way.</div>
          {:else if form.provider === "webdav"}
            <div>The WebDAV address and a login. For Nextcloud it is
              <code>https://&lt;host&gt;/remote.php/dav/files/&lt;user&gt;</code>; use an
              app password rather than the account's own.</div>
          {:else}
            <div>Paste one remote's section as <code>rclone config show &lt;name&gt;</code>
              prints it. Any service rclone supports works this way.</div>
          {/if}
          {#if form.provider !== "dropbox" && form.provider !== "box"}
            <div>{form.provider === "custom" ? "Most services want" : rcloneService(form.provider).label + " wants"} the whole file before accepting it,
              so each archive is written to a temporary file on this host while it uploads:
              the disk needs room for the largest backup.</div>
          {/if}
          <div>The login is stored encrypted, and refreshed tokens are saved as rclone
            renews them.</div>
        </div>
        {#if form.provider === "webdav"}
          <div class="grid grid-cols-2 gap-3">
            <div>
              <label class="label" for="t-host">Address</label>
              <input id="t-host" class="input" bind:value={form.host} placeholder="https://cloud.example.com/remote.php/dav/files/me" />
            </div>
            <div>
              <label class="label" for="t-vendor">Server</label>
              <select id="t-vendor" class="input" bind:value={form.region}>
                <option value="nextcloud">Nextcloud</option>
                <option value="owncloud">ownCloud</option>
                <option value="sharepoint">SharePoint</option>
                <option value="">Other</option>
              </select>
            </div>
          </div>
        {/if}
        {#if form.provider === "webdav" || form.provider === "mega"}
          <div class="grid grid-cols-2 gap-3">
            <div>
              <label class="label" for="t-user">{form.provider === "mega" ? "E-mail" : "Username"}</label>
              <input id="t-user" class="input" bind:value={form.username} autocomplete="off" />
            </div>
            <div>
              <label class="label" for="t-pass">Password</label>
              <input id="t-pass" class="input" type="password" bind:value={form.password} autocomplete="off" placeholder={editingId && form.has_password ? "leave blank to keep current" : ""} />
            </div>
          </div>
        {:else if form.provider === "jottacloud"}
          <div>
            <label class="label" for="t-pass">Personal login token</label>
            <input id="t-pass" class="input font-mono text-xs" type="password" bind:value={form.password} autocomplete="off" placeholder={editingId && form.has_password ? "leave blank to keep the current login" : ""} />
          </div>
        {:else}
          <div>
            <label class="label" for="t-pass">{form.provider === "custom" ? "rclone config section" : "Token"}</label>
            <textarea id="t-pass" class="input font-mono text-xs h-24" bind:value={form.password} autocomplete="off" spellcheck="false"
              placeholder={editingId && form.has_password ? "leave blank to keep the current login" : form.provider === "custom" ? "[myremote]\ntype = …" : '{"access_token":"…","token_type":"bearer",…}'}></textarea>
          </div>
        {/if}
      {/if}

      {#if form.type !== "local" && !isCloud(form.type) && form.type !== "rclone"}
        <div class="grid grid-cols-2 gap-3">
          <div>
            <label class="label" for="t-host">Host</label>
            <input id="t-host" class="input" bind:value={form.host} placeholder={form.type === "pbs" ? "pbs.lan or 100.x.y.z" : ""} />
            {#if form.type === "pbs"}
              <p class="text-xs text-muted mt-1">
                Must resolve from this panel's host. On a Tailscale network without
                MagicDNS a <code>*.ts.net</code> name will not resolve — use the
                Tailscale IP instead.
              </p>
            {/if}
          </div>
          <div>
            <label class="label" for="t-port">Port (optional)</label>
            <input id="t-port" class="input" type="number" bind:value={form.port} placeholder={form.type === "pbs" ? "8007" : ""} />
          </div>
        </div>
        <div class="grid grid-cols-2 gap-3">
          <div>
            <label class="label" for="t-user">{form.type === "pbs" ? "Auth ID" : "Username"}</label>
            <input id="t-user" class="input" bind:value={form.username} placeholder={form.type === "pbs" ? "ygg@pbs!panel" : ""} />
            {#if form.type === "pbs"}
              <p class="text-xs text-muted mt-1">The full token id, including the <code>!name</code> part.</p>
            {/if}
          </div>
          <div>
            <label class="label" for="t-pass">{form.type === "pbs" ? "API token secret" : "Password"}</label>
            <input id="t-pass" class="input" type="password" bind:value={form.password} autocomplete="off" placeholder={editingId && form.has_password ? "leave blank to keep current" : ""} />
          </div>
        </div>
      {/if}

      {#if form.type === "pbs"}
        <div class="grid grid-cols-2 gap-3">
          <div>
            <label class="label" for="t-datastore">Datastore</label>
            <input id="t-datastore" class="input" bind:value={form.datastore} placeholder="backups" />
          </div>
          <div>
            <label class="label" for="t-ns">Namespace (optional)</label>
            <input id="t-ns" class="input" bind:value={form.namespace} placeholder="leave empty for the datastore root" />
          </div>
        </div>
        <div>
          <label class="label" for="t-fp">Certificate fingerprint</label>
          <input id="t-fp" class="input font-mono text-xs" bind:value={form.fingerprint} placeholder="aa:bb:cc:… (sha256)" />
          <p class="text-xs text-muted mt-1">
            Needed when PBS uses its own self-signed certificate, which is the default.
            Find it under <strong>Administration → Certificates</strong>, or with
            <code>proxmox-backup-manager cert info</code>. Leave empty only if the
            certificate comes from a real CA.
          </p>
        </div>
      {/if}

      {#if form.type === "smb"}
        <div>
          <label class="label" for="t-share">Share name</label>
          <input id="t-share" class="input" bind:value={form.share} />
        </div>
      {/if}

      {#if form.type !== "pbs"}
      <div>
        <label class="label" for="t-path">{form.type === "local" ? "Directory path" : form.type === "rclone" ? "Folder (optional)" : isCloud(form.type) ? `Folder in the ${form.type === "azure" ? "container" : "bucket"} (optional)` : "Remote path"}</label>
        <div class="flex gap-2">
          <input id="t-path" class="input flex-1" bind:value={form.path} placeholder={form.type === "local" ? "/mnt/backups" : isCloud(form.type) || form.type === "rclone" ? "yggdrasil" : "backups"} />
          {#if form.type === "local"}
            <button class="btn-ghost shrink-0" type="button" onclick={() => (browseOpen ? (browseOpen = false) : openBrowse())}>
              {browseOpen ? "Close" : "Browse…"}
            </button>
          {/if}
        </div>
        {#if form.type === "local" && browseOpen}
          <div class="card mt-2 p-2 text-sm">
            <div class="flex items-center gap-2 mb-2">
              <button class="btn-ghost px-2 py-0.5 shrink-0" type="button" onclick={() => browseLoad(browseParent)} title="Up one level" disabled={browsePath === "/"}>↑</button>
              <span class="font-mono text-xs text-muted truncate flex-1" title={browsePath}>{browsePath}</span>
              <button class="btn-primary px-2 py-0.5 shrink-0" type="button" onclick={pickBrowse}>Use this folder</button>
            </div>
            <div class="max-h-48 overflow-auto rounded border border-border divide-y divide-border">
              {#if browseLoading}
                <div class="p-2 text-muted">Loading…</div>
              {:else if browseDirs.length === 0}
                <div class="p-2 text-muted">No subfolders here.</div>
              {:else}
                {#each browseDirs as d}
                  <button class="block w-full text-left px-2 py-1 hover:bg-panel2" type="button"
                    onclick={() => browseLoad((browsePath === "/" ? "" : browsePath) + "/" + d)}>📁 {d}</button>
                {/each}
              {/if}
            </div>
          </div>
        {/if}
      </div>
      {/if}

      <div class="grid grid-cols-2 gap-3">
        <div>
          <label class="label" for="t-keepn">Keep latest N (0 = ∞)</label>
          <input id="t-keepn" class="input" type="number" bind:value={form.keep_n} />
        </div>
        <div>
          <label class="label" for="t-keepd">Keep days (0 = ∞)</label>
          <input id="t-keepd" class="input" type="number" bind:value={form.keep_days} />
        </div>
      </div>
      {#if form.type === "pbs"}
        <p class="text-xs text-muted -mt-1">
          Retention runs on the PBS server. “Keep latest N” maps to
          <code>--keep-last</code> exactly; “keep days” maps to
          <code>--keep-daily</code>, which keeps the newest snapshot of each of
          that many days that have one — not a rolling window of calendar days.
        </p>
      {/if}

      <div class="flex gap-2 pt-2">
        <button class="btn-ghost flex-1" onclick={() => { showCreate = false; editingId = null; }}>Cancel</button>
        <button class="btn-primary flex-1" onclick={saveTarget} disabled={savingTarget}>{savingTarget ? (form.type === "rclone" ? "Logging in…" : "Saving…") : editingId ? "Save changes" : "Create target"}</button>
      </div>
    </div>
  </div>
{/if}
</div>

  </div>

  <SectionNav container={settingsContent} rescan={tab} />
</div>

<style>
  /* Jumping to a heading in a page full of headings leaves people hunting for
     what moved. This fades out on its own so it never becomes permanent noise. */
  :global(.ygg-search-hit) {
    animation: ygg-search-flash 1.6s ease-out;
    border-radius: 0.25rem;
  }
  @keyframes ygg-search-flash {
    0%, 30% { background: rgb(var(--accent-rgb, 99 102 241) / 0.18); }
    100% { background: transparent; }
  }
</style>
