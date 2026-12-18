<script>
  // Setup guide: what is this panel for? Opens by itself for an admin until a
  // profile is chosen or the guide is hidden for good, and on demand from
  // Settings → Panel profile. Choosing only shapes the UI — no server, rune or
  // setting changes — so it says so, to make the choice cheap.
  import { api } from "../lib/api.js";
  import { loadUser } from "../lib/auth.js";
  import { toast } from "../lib/toast.js";
  import { PROFILES } from "../lib/profile.js";

  let { onclose } = $props();

  let info = $state(null); // GET /settings/panel-profile
  let pick = $state("");
  let busy = $state(false);

  $effect(() => {
    api
      .get("/settings/panel-profile")
      .then((r) => {
        info = r;
        pick = r.chosen ? r.profile : r.suggested || "";
      })
      .catch(() => (info = { profile: "hybrid", chosen: false, suggested: "", counts: {} }));
  });

  const summary = $derived.by(() => {
    const c = info?.counts || {};
    const parts = [];
    if (c.game) parts.push(`${c.game} game server${c.game === 1 ? "" : "s"}`);
    if (c.app) parts.push(`${c.app} app${c.app === 1 ? "" : "s"}`);
    if (c.database) parts.push(`${c.database} database${c.database === 1 ? "" : "s"}`);
    return parts.join(", ");
  });

  async function save(body, msg) {
    busy = true;
    try {
      await api.put("/settings/panel-profile", body);
      await loadUser(); // the profile rides on /auth/me: the whole UI follows at once
      if (msg) toast(msg, "success");
      onclose?.();
    } catch (e) {
      toast(e.message, "error");
    } finally {
      busy = false;
    }
  }

  function choose() {
    if (!pick) return;
    const p = PROFILES.find((x) => x.id === pick);
    save({ profile: pick }, `Panel profile: ${p.label}`);
  }

  function later() {
    // Back on the next visit, but not again in this tab.
    try {
      sessionStorage.setItem("ygg_profile_guide_later", "1");
    } catch {
      /* ignore */
    }
    onclose?.();
  }

  function hideForGood() {
    save({ guide_dismissed: true }, "Guide hidden — open it again from Settings → Panel profile");
  }

  function onKey(e) {
    if (e.key === "Escape") later();
  }
</script>

<svelte:window onkeydown={onKey} />

<div class="fixed inset-0 z-[100] bg-black/60 grid place-items-center p-4" role="presentation">
  <div class="card w-full max-w-2xl max-h-[90vh] overflow-auto p-5 sm:p-6 space-y-5" role="dialog" aria-modal="true" aria-labelledby="pg-title">
    <div>
      <h2 id="pg-title" class="text-xl font-semibold">What will this panel run?</h2>
      <p class="text-sm text-muted mt-1">
        The panel shows only what fits. This changes the menu and the dashboard, nothing else: no server, rune
        or setting is touched, and you can switch any time under Settings → Panel profile.
      </p>
    </div>

    <div class="grid gap-3 sm:grid-cols-3" role="radiogroup" aria-label="Panel profile">
      {#each PROFILES as p}
        <button
          type="button"
          role="radio"
          aria-checked={pick === p.id}
          class="text-left rounded-lg border p-4 transition-colors {pick === p.id
            ? 'border-accent bg-accent/10'
            : 'border-border hover:bg-panel2/60'}"
          onclick={() => (pick = p.id)}
        >
          <div class="text-2xl" aria-hidden="true">{p.icon}</div>
          <div class="font-semibold mt-1 flex items-center gap-2">
            {p.label}
            {#if info?.suggested === p.id && !info?.chosen}
              <span class="badge bg-accent/20 text-accent text-[10px]">Suggested</span>
            {/if}
            {#if info?.chosen && info.profile === p.id}
              <span class="badge bg-panel2 text-muted text-[10px]">Current</span>
            {/if}
          </div>
          <div class="text-sm text-muted mt-1">{p.blurb}</div>
          <div class="text-xs text-muted/80 mt-2">{p.hides}</div>
        </button>
      {/each}
    </div>

    {#if info?.suggested && !info?.chosen && summary}
      <p class="text-xs text-muted">Suggested from what this panel runs today: {summary}.</p>
    {/if}

    <div class="flex flex-wrap items-center gap-2 pt-1">
      <button class="btn-primary" disabled={!pick || busy} onclick={choose}>
        {busy ? "Saving…" : "Use this profile"}
      </button>
      <button class="btn-ghost" disabled={busy} onclick={later}>Not now</button>
      {#if !info?.guide_dismissed}
        <button
          class="btn-ghost ml-auto text-muted"
          disabled={busy}
          onclick={hideForGood}
          title="Never open this guide by itself again. Everything stays shown. Settings → Panel profile can always open it."
        >Don't show again</button>
      {/if}
    </div>
  </div>
</div>
