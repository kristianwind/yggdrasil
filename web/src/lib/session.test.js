import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { get } from "svelte/store";
import { api, wsURL } from "./api.js";
import { loadUser, login, logout, user } from "./auth.js";
import { loginWithPasskey } from "./webauthn.js";
import { toasts } from "./toast.js";

// session.js removes the old local copy as soon as the application starts.
const storage = vi.hoisted(() => {
  const local = { removeItem: vi.fn(), getItem: vi.fn(), setItem: vi.fn() };
  vi.stubGlobal("localStorage", local);
  return local;
});

const profile = { id: "1", username: "test", role: "admin" };
const loginResponse = { username: profile.username, role: profile.role };
const respond = (data, status = 200) => fetch.mockResolvedValueOnce(Response.json(data, { status }));

beforeEach(() => {
  vi.stubGlobal("localStorage", storage);
  vi.stubGlobal("location", { hash: "#/login", host: "panel.test:8443", protocol: "https:" });
  vi.stubGlobal("fetch", vi.fn());
  user.set(null);
  toasts.set([]);
});

afterEach(() => {
  for (const [url, options] of fetch.mock.calls) {
    expect(url).not.toContain("api-only");
    expect(options.credentials).toBe("same-origin");
    expect(options.mode).toBe("same-origin");
    const headers = new Headers(options.headers);
    expect(headers.has("Authorization")).toBe(false);
    const login = url === "/api/auth/login" || url.startsWith("/api/auth/passkey/login/finish?");
    expect(headers.get("X-Yggdrasil-Session")).toBe(login ? "cookie" : null);
  }
  expect(storage.getItem).not.toHaveBeenCalled();
  expect(storage.setItem).not.toHaveBeenCalled();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

it("removes the old JWT and verifies the cookie after password and 2FA login", async () => {
  expect(storage.removeItem).toHaveBeenCalledWith("ygg_token");
  respond({ error: "2fa_required" }, 401);
  await expect(login("test", "example")).rejects.toThrow("2fa_required");
  expect(get(user)).toBeNull();
  respond(loginResponse);
  respond(profile);
  await expect(login("test", "example", "123456")).resolves.toEqual(profile);
  expect(fetch.mock.calls.map(([url]) => url)).toEqual(["/api/auth/login", "/api/auth/login", "/api/auth/me"]);
  expect(get(user)).toEqual(profile);
});

it("discards the bearer token returned by older panels", async () => {
  respond({ ...loginResponse, token: "api-only" });
  respond(profile);
  await expect(login("test", "example")).resolves.toEqual(profile);
  expect(get(user)).toEqual(profile);
});

it("verifies the same cookie after passkey sign-in", async () => {
  const bytes = new Uint8Array([0]).buffer;
  vi.stubGlobal("navigator", { credentials: { get: async () => ({
    id: "credential", rawId: bytes, type: "public-key",
    response: { authenticatorData: bytes, clientDataJSON: bytes, signature: bytes },
  }) } });
  respond({ publicKey: { challenge: "AA" }, session: "challenge" });
  respond(loginResponse);
  respond(profile);
  await expect(loginWithPasskey()).resolves.toEqual(profile);
  expect(get(user)).toEqual(profile);
});

it("keeps the login form visible when the cookie was rejected or belongs to another account", async () => {
  for (const [reply, status] of [[{}, 401], [{ ...profile, username: "other" }, 200]]) {
    respond(loginResponse);
    respond(reply, status);
    await expect(login("test", "example")).rejects.toThrow("Could not verify");
    expect(get(user)).toBeNull();
  }
});

it("keeps anonymous password reset links intact", async () => {
  location.hash = "#/reset?token=reset-link";
  respond({}, 401);
  await expect(loadUser()).resolves.toBeNull();
  expect(location.hash).toBe("#/reset?token=reset-link");
});

it("clears the visible profile on expiration, including during downloads", async () => {
  user.set(profile);
  location.hash = "#/audit";
  respond({}, 401);
  await expect(api.raw("/audit/export")).rejects.toThrow("unauthorized");
  expect(get(user)).toBeNull();
  expect(location.hash).toBe("#/login");
});

it("ignores an old session's late 401 after another sign-in", async () => {
  respond({}, 401);
  const old = api.get("/servers");
  user.set(profile);
  await expect(old).rejects.toThrow("unauthorized");
  expect(get(user)).toEqual(profile);
});

it("ignores an in-flight profile refresh that completes after logout", async () => {
  user.set(profile);
  let resolveProfile;
  fetch.mockReturnValueOnce(new Promise((resolve) => { resolveProfile = resolve; }));
  const reload = loadUser();
  respond({ status: "ok" });
  await logout();
  resolveProfile(Response.json(profile));
  await reload;
  expect(get(user)).toBeNull();
});

it("posts logout and clears the profile", async () => {
  user.set(profile);
  location.hash = "#/servers";
  respond({ status: "ok" });
  await logout();
  expect(fetch).toHaveBeenCalledWith("/api/auth/logout", expect.objectContaining({ method: "POST" }));
  expect(get(user)).toBeNull();
  expect(location.hash).toBe("#/login");
});

it("warns when the server could not confirm logout", async () => {
  vi.useFakeTimers();
  user.set(profile);
  fetch.mockRejectedValueOnce(new Error("offline"));
  await logout();
  expect(get(user)).toBeNull();
  expect(get(toasts)[0].message).toContain("may still be active");
});

it("keeps session credentials out of stream URLs", () => {
  expect(wsURL("/servers/1/console")).toBe("wss://panel.test:8443/api/servers/1/console");
  location.protocol = "http:";
  expect(wsURL("/servers/1/install/log")).toBe("ws://panel.test:8443/api/servers/1/install/log");
});
