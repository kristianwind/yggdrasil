import { get } from "svelte/store";
import { api } from "./api.js";
import { user, clearSession } from "./session.js";
import { toast } from "./toast.js";

export { user };

export async function loadUser(expectedUsername) {
  const current = get(user);
  try {
    const me = await api.get("/auth/me", { allow401: true });
    // A profile refresh that began before logout must not reopen the panel.
    if (get(user) !== current) return null;
    if (!me?.id || !me.username || (expectedUsername && me.username !== expectedUsername)) {
      throw new Error("invalid session");
    }
    user.set(me);
    return me;
  } catch {
    if (get(user) === current) user.set(null);
    return null;
  }
}

// Both login methods set the cookie. Check that the browser accepted it before
// leaving the form. Never store or return the bearer token issued to API clients.
export async function finishLogin(result) {
  if (!result?.username) throw new Error("Sign-in failed");
  const me = await loadUser(result.username);
  if (!me) throw new Error("Could not verify your session. Check that cookies are enabled and try again.");
  return me;
}

export async function login(username, password, code) {
  const res = await api.post("/auth/login", { username, password, code }, {
    allow401: true,
    cookieSession: true,
  });
  return finishLogin(res);
}

export async function logout() {
  try {
    await api.post("/auth/logout", undefined, { allow401: true });
  } catch (err) {
    // Only the server can expire an HttpOnly cookie. A 401 means it already has.
    if (err.status !== 401) {
      toast("Sign-out could not be confirmed. Your session may still be active. Reload and try again.", "error", 10000);
    }
  }
  clearSession();
}
