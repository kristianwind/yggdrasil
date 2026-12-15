import { get } from "svelte/store";
import { user, clearSession } from "./session.js";

// JSON, uploads and streamed responses all use the same HttpOnly cookie.
async function raw(path, init, opts = {}) {
  const current = get(user);
  const res = await fetch(`/api${path}`, { ...init, credentials: "same-origin", mode: "same-origin" });
  if (res.status === 401 && !opts.allow401) {
    // A slow response from an old session must not sign out a new one.
    if (current === get(user)) clearSession();
    throw new Error("unauthorized");
  }
  return res;
}

async function request(method, path, body, opts) {
  const headers = {};
  // Ask new panels to omit the API bearer token from browser login responses.
  if (opts?.cookieSession) headers["X-Yggdrasil-Session"] = "cookie";
  let fetchBody;
  if (body instanceof FormData) {
    fetchBody = body;
  } else if (body !== undefined) {
    headers["Content-Type"] = "application/json";
    fetchBody = JSON.stringify(body);
  }

  const res = await raw(path, { method, headers, body: fetchBody }, opts);
  const text = await res.text();
  let data = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    data = text;
  }
  if (!res.ok) {
    // Carry the status on the error. Callers that need to tell one failure from
    // another — "not there yet" vs "went wrong" — should branch on this rather
    // than pattern-match the message, which changes whenever the wording does.
    //
    // The message must never come out empty: `res.statusText` is "" on HTTP/2,
    // and a proxy in front of the panel can replace our JSON body with its own
    // error page (so `data` is a string, with no `.error`). That combination
    // produced Error("") — callers fell back to a generic "something failed"
    // and the real reason was lost. Fall through to a plain-text body when there
    // is one, and finally to the status code, which is always something.
    const plain =
      typeof data === "string" && data.trim() && !/^\s*</.test(data)
        ? data.trim().slice(0, 300)
        : "";
    const err = new Error(
      (data && data.error) || plain || res.statusText || `HTTP ${res.status}`,
    );
    err.status = res.status;
    throw err;
  }
  return data;
}

export const api = {
  raw,
  get: (p, opts) => request("GET", p, undefined, opts),
  post: (p, b, opts) => request("POST", p, b, opts),
  put: (p, b, opts) => request("PUT", p, b, opts),
  del: (p, opts) => request("DELETE", p, undefined, opts),
};

// Browsers send the same cookie on the WebSocket handshake.
export function wsURL(path) {
  const proto = location.protocol === "https:" ? "wss" : "ws";
  return `${proto}://${location.host}/api${path}`;
}
