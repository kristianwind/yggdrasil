import { writable } from "svelte/store";

// Only the profile is visible to the UI. The session itself lives in the
// panel's HttpOnly cookie. Remove the copy left by older versions on upgrade.
try {
  localStorage.removeItem("ygg_token");
} catch {
  // Storage can be disabled independently of cookies.
}

export const user = writable(null);

export function clearSession() {
  user.set(null);
  location.hash = "#/login";
}
