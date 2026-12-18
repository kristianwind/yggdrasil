import { describe, expect, it } from "vitest";
import { visibleNav, termsFor, groupByKind, defaultKindFilter, matchesKindFilter, normalizeProfile } from "./profile.js";

const nav = [
  { path: "/", label: "Dashboard" },
  { path: "/bans", label: "Bans", admin: true, gaming: true },
  { path: "/users", label: "Users", admin: true },
];

describe("panel profile", () => {
  it("treats an unset or unknown profile as hybrid, so an update changes nothing", () => {
    expect(normalizeProfile(undefined)).toBe("hybrid");
    expect(normalizeProfile("website")).toBe("hybrid");
  });

  it("drops game-only menu items on an apps panel and keeps them elsewhere", () => {
    const labels = (p) => visibleNav(nav, { role: "admin", profile: p }).map((i) => i.label);
    expect(labels("apps")).toEqual(["Dashboard", "Users"]);
    expect(labels("gaming")).toEqual(["Dashboard", "Bans", "Users"]);
    expect(labels("hybrid")).toEqual(["Dashboard", "Bans", "Users"]);
    expect(labels(undefined)).toEqual(["Dashboard", "Bans", "Users"]);
  });

  it("still hides admin items from non-admins", () => {
    expect(visibleNav(nav, { role: "user", profile: "gaming" }).map((i) => i.label)).toEqual(["Dashboard"]);
  });

  it("calls servers applications on an apps panel only", () => {
    expect(termsFor("apps").Servers).toBe("Applications");
    expect(termsFor("gaming").Servers).toBe("Servers");
    expect(termsFor("hybrid").newServer).toBe("New server");
  });

  it("groups runes with the panel's own kind first and removes none", () => {
    const runes = [
      { id: "mc", kind: "game" },
      { id: "wp", kind: "app" },
      { id: "pg", kind: "database" },
      { id: "old" }, // no kind from an older API: an app, never dropped
    ];
    const apps = groupByKind(runes, "apps");
    expect(apps.map((g) => g.kind)).toEqual(["app", "database", "game"]);
    expect(apps.flatMap((g) => g.runes).length).toBe(4);
    expect(groupByKind(runes, "gaming")[0].kind).toBe("game");
  });

  it("starts the catalog on the profile's own kind", () => {
    expect(defaultKindFilter("apps")).toBe("apps");
    expect(defaultKindFilter("gaming")).toBe("games");
    expect(defaultKindFilter("hybrid")).toBe("all");
    expect(matchesKindFilter("database", "apps")).toBe(true);
    expect(matchesKindFilter("game", "apps")).toBe(false);
    expect(matchesKindFilter("game", "all")).toBe(true);
  });
});
