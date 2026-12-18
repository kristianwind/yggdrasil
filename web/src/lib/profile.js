import { derived, writable } from "svelte/store";
import { user } from "./session.js";

// What the panel is for, chosen by an admin in the setup guide (Settings →
// Panel profile). It shapes the UI only: an apps panel drops what only a game
// server has a use for. Nothing about a server or a setting depends on it.
//
// Separate from it is each rune's own kind ("game" | "app" | "database"), sent
// by the API. That one decides per server, so a WordPress site never shows a
// player count, not even on a hybrid panel.
export const PROFILES = [
  {
    id: "apps",
    icon: "🌐",
    label: "Apps & Web",
    blurb: "Websites, databases, Docker apps and self-hosting.",
    hides: "Player counts, bans, Steam and in-game messages are hidden.",
  },
  {
    id: "gaming",
    icon: "🎮",
    label: "Gaming",
    blurb: "Game servers, players, bans and mods.",
    hides: "Everything is shown. Game runes come first when you browse and create.",
  },
  {
    id: "hybrid",
    icon: "🌳",
    label: "Hybrid",
    blurb: "Games and apps on the same machine.",
    hides: "Everything is shown. Each server still only shows what its rune supports.",
  },
];

export const profile = derived(user, (u) => normalizeProfile(u?.panel_profile));

// Whether the game-only parts of the panel (players, bans, Steam) are shown.
export const showGaming = derived(profile, (p) => p !== "apps");

// Words that follow the profile. On an apps panel "server" reads as a game
// server; "application" is what the thing is.
export const terms = derived(profile, (p) => termsFor(p));

// Open the guide on demand (Settings → "Open the setup guide"), whatever the
// panel decided about showing it by itself.
export const guideRequested = writable(false);

export function normalizeProfile(p) {
  return p === "apps" || p === "gaming" || p === "hybrid" ? p : "hybrid";
}

export function termsFor(p) {
  if (normalizeProfile(p) === "apps") {
    return {
      server: "application",
      Server: "Application",
      servers: "applications",
      Servers: "Applications",
      newServer: "New application",
    };
  }
  return { server: "server", Server: "Server", servers: "servers", Servers: "Servers", newServer: "New server" };
}

// Menu items marked `gaming` are left out on an apps panel; `admin` ones for
// everybody but admins.
export function visibleNav(items, { role, profile: p }) {
  const gaming = normalizeProfile(p) !== "apps";
  return items.filter((it) => (!it.admin || role === "admin") && (!it.gaming || gaming));
}

// Order runes for a picker: the kinds this panel is for first. Nothing is
// removed -- an apps panel can still run a game server, it just isn't the
// first thing offered.
export function kindOrder(p) {
  switch (normalizeProfile(p)) {
    case "apps":
      return ["app", "database", "game"];
    case "gaming":
      return ["game", "app", "database"];
    default:
      return ["game", "app", "database"];
  }
}

export const KIND_LABEL = { game: "Games", app: "Apps", database: "Databases" };

// Group runes by kind in the profile's order, dropping empty groups.
export function groupByKind(runes, p) {
  const groups = kindOrder(p).map((kind) => ({ kind, label: KIND_LABEL[kind], runes: [] }));
  const at = Object.fromEntries(groups.map((g) => [g.kind, g]));
  for (const r of runes || []) (at[r.kind] || at.app).runes.push(r);
  return groups.filter((g) => g.runes.length);
}

// The catalog filter a profile starts on when browsing runes.
export function defaultKindFilter(p) {
  const n = normalizeProfile(p);
  return n === "apps" ? "apps" : n === "gaming" ? "games" : "all";
}

export function matchesKindFilter(kind, filter) {
  if (filter === "games") return kind === "game";
  if (filter === "apps") return kind === "app" || kind === "database";
  return true;
}
