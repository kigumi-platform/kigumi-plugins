// What a sandboxed frame that runs <kigumi-picker> (frame mode and dialogs;
// see ../sandbox/sandbox.js) may ask of the page: GETs of the picker.v1
// calls and of the named pickers list, as the user, who the user is, and
// the picker's recent values. Nothing else: a frame is not allowed to
// reach the rest of the site. bridge.js hands it the "picker" messages.

const NAMED = "/_kigumi/pickers";
const PICKER_PATH = /^\/api\/_cap\/picker\.v1@[a-z0-9]([a-z0-9-]*[a-z0-9])?\/pickers\/[A-Za-z0-9._-]{1,128}(\/values)?$/;
const MAX_QUERY = 4096;
const MAX_BODY = 1 << 20;
const MAX_KEY = 2048;
const MAX_RECENTS = 8;
const MAX_RECENT = 512;

// pickerPath is path, normalized, when it is a GET the frame may make: the
// named pickers list (no query) or a picker.v1 suggest or lookup call with
// its query. Anything that names another host, climbs out of the path or
// hides a slash is not.
export function pickerPath(path) {
  if (typeof path !== "string" || path.includes("\\") || path.includes("#")) return null;
  let u;
  try {
    u = new URL(path, "https://x.invalid");
  } catch {
    return null;
  }
  // A scheme or a host (also "//host") makes the origin another one, and
  // the path must be the one given, not what the parser made of it.
  if (u.origin !== "https://x.invalid" || !path.startsWith("/") || path.startsWith("//")) return null;
  const p = u.pathname;
  if (p.includes("//") || p.split("/").includes("..") || /%2f|%5c/i.test(p)) return null;
  if (path.split("?")[0] !== p) return null;
  if (p === NAMED) return path.includes("?") ? null : p;
  if (!PICKER_PATH.test(p) || new TextEncoder().encode(u.search).length > MAX_QUERY) return null;
  return p + u.search;
}

// recentsKeyOK reports whether key is one the picker keeps recent values
// under for the user sub: the frame may touch no other key of the page's
// storage, nor another user's.
export function recentsKeyOK(key, sub) {
  return typeof key === "string" && key.length <= MAX_KEY && typeof sub === "string" && sub !== "" && key.startsWith(`kigumi.picker.recent:${sub}:`);
}

// recentsList is list when it is a list of recent values, at most 8 short
// non-empty strings, else null.
export function recentsList(list) {
  if (!Array.isArray(list) || list.length > MAX_RECENTS) return null;
  return list.every((v) => typeof v === "string" && v !== "" && v.length <= MAX_RECENT) ? list : null;
}

// subOf is the signed-in user's ref, or "" when there is none to tell.
async function subOf() {
  try {
    const user = await document.querySelector("kigumi-shell")?.user;
    return user && !user.guest && typeof user.sub === "string" ? user.sub : "";
  } catch {
    return "";
  }
}

// handlePicker answers one request of the frame, m, as a promise of plain
// data; a request that is not allowed rejects with an Error that says why.
//
//   {op: "get", path}                -> {status, body}: the answer's status
//                                       and text, never its headers; a body
//                                       over 1 MiB is refused as a 502 with
//                                       none
//   {op: "sub"}                      -> {sub}
//   {op: "recents-read", key}        -> {list}
//   {op: "recents-write", key, list} -> {}
export async function handlePicker(m) {
  switch (m?.op) {
    case "get": {
      const path = pickerPath(m.path);
      if (path == null) throw new TypeError("picker: that path is not allowed");
      const res = await fetch(path, { credentials: "same-origin", headers: { Accept: "application/json" }, redirect: "error" });
      const text = await res.text();
      return text.length > MAX_BODY ? { status: 502, body: "" } : { status: res.status, body: text };
    }
    case "sub":
      return { sub: await subOf() };
    case "recents-read": {
      if (!recentsKeyOK(m.key, await subOf())) throw new TypeError("picker: that recents key is not allowed");
      try {
        return { list: recentsList(JSON.parse(localStorage.getItem(m.key) ?? "[]")) ?? [] };
      } catch {
        return { list: [] };
      }
    }
    case "recents-write": {
      if (!recentsKeyOK(m.key, await subOf())) throw new TypeError("picker: that recents key is not allowed");
      const list = recentsList(m.list);
      if (list == null) throw new TypeError("picker: that recents list is not allowed");
      try {
        localStorage.setItem(m.key, JSON.stringify(list));
      } catch {
        // Storage blocked or full: recents are a convenience.
      }
      return {};
    }
    default:
      throw new TypeError("picker: unknown request");
  }
}
