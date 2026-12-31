// The page's side of a sandboxed extension (the frame and kit modes): a
// frame with an opaque origin runs ../sandbox/sandbox.js, which asks for the
// extension once it listens. Its only way out is the kigumi context bridged
// over a MessageChannel: fetch to its plugin's API, navigate, dialogs,
// questions, notices, actions, keyboard shortcuts, live events about the
// entity (./events.js), the theme, the part in view and, for a tab, the
// page's fragment. A frame that draws
// <kigumi-picker> also makes picker.v1 calls (and asks for the named pickers)
// as the user, through ./pickers.js, which allows no other call.

import { setAction } from "./actions.js";
import { entityEvents } from "./events.js";
import { confirmOptions, dialogOptions, openConfirm, openDialog } from "./dialog.js";
import { setKey } from "./keymap.js";
import { notifier } from "./notify.js";
import { handlePicker } from "./pickers.js";
import { MOUNT_TIMEOUT, navigate, onTheme, request, theme, visiblePart, watchViewport } from "./shared.js";

const MAX_DIALOG = 10000; // pixels; the dialog's size limits it further

// allow-forms lets an extension hear its forms submitted. They send nothing
// themselves: the frame's Content-Security-Policy has form-action 'none'.
const SANDBOX = "allow-scripts allow-forms allow-popups allow-popups-to-escape-sandbox allow-downloads";

// openSandbox puts frame (an iframe not yet in the page) in place, starts
// the extension d in it with the given layout and resolves with the port
// once its element is mounted. viewportBox is the box whose part in view the
// extension is told; onMessage gets what the bridge does not handle itself.
// dialog is {data} when the frame is a dialog's (its element closes it);
// the bridge stops when signal aborts.
export function openSandbox({ frame, place, d, data, layout, viewportBox, onMessage, dialog = null, signal }) {
  return new Promise((resolve, reject) => {
    const tab = d.placement === "tab";
    frame.title = d.title;
    frame.setAttribute("sandbox", SANDBOX);
    // A tab's extension starts at the page's fragment.
    frame.src = new URL("../sandbox/sandbox.html", import.meta.url).href + (tab ? location.hash : "");
    let port;
    const keys = new Map(); // id -> unbind
    const actions = new Map(); // action id -> remove
    const listening = new Map(); // id -> stop
    const live = entityEvents(data.entityRef);
    const notify = notifier();
    const timer = setTimeout(() => fail(new Error("the frame did not start")), MOUNT_TIMEOUT);
    const fail = (err) => {
      clearTimeout(timer);
      removeEventListener("message", onReady);
      port?.close();
      reject(err);
    };
    // The frame has an opaque origin, so it is known by its window only.
    const onReady = (e) => {
      if (e.source !== frame.contentWindow || e.data?.type !== "kigumi:ready") return;
      removeEventListener("message", onReady);
      const ch = new MessageChannel();
      port = ch.port1;
      port.onmessage = (m) => handle(m.data);
      const context = { ...data, theme: theme(), isolation: layout === "kit" ? "kit" : "frame", viewport: visiblePart(viewportBox) };
      // The frame's origin is opaque, so "*" is the only one that reaches it.
      // nosemgrep: javascript.browser.security.wildcard-postmessage-configuration.wildcard-postmessage-configuration
      frame.contentWindow.postMessage(
        { type: "kigumi:init", module: d.module, element: d.element, layout, hash: tab ? location.hash : "", dialog, context },
        "*",
        [ch.port2],
      );
      const offTheme = onTheme((t) => port.postMessage({ type: "theme", theme: t }));
      const unwatch = watchViewport(viewportBox, (v) => port.postMessage({ type: "viewport", viewport: v }));
      // The page's fragment changed (a link, the address bar): a tab follows.
      if (tab) addEventListener("hashchange", () => port.postMessage({ type: "hash", hash: location.hash }), { signal });
      signal?.addEventListener("abort", () => {
        offTheme();
        unwatch();
        for (const unbind of keys.values()) unbind();
        for (const remove of actions.values()) remove();
        for (const stop of listening.values()) stop();
        port.close();
      });
    };
    const handle = (m) => {
      switch (m?.type) {
        case "mounted":
          clearTimeout(timer);
          resolve(port);
          break;
        case "error":
          fail(new Error(String(m.message)));
          break;
        case "hash": {
          const h = m.hash;
          if (!tab || typeof h !== "string" || h.length > 1024 || (h !== "" && !h.startsWith("#"))) break;
          if (h !== location.hash) history.replaceState(history.state, "", location.pathname + location.search + h);
          break;
        }
        case "navigate":
          try {
            navigate(m.path);
          } catch (err) {
            console.warn(err);
          }
          break;
        case "fetch":
          request(d.api, m.request ?? {}).then(
            (answer) => port.postMessage({ type: "fetch", id: m.id, answer }),
            (err) => port.postMessage({ type: "fetch", id: m.id, error: String(err?.message ?? err) }),
          );
          break;
        case "picker":
          handlePicker(m).then(
            (answer) => port.postMessage({ type: "picker", id: m.id, answer }),
            (err) => port.postMessage({ type: "picker", id: m.id, error: String(err?.message ?? err) }),
          );
          break;
        case "keymap-set":
          try {
            keys.get(m.id)?.();
            // The extension's own box holds it: a kit one's is not the frame.
            const page = d.placement === "tab" || d.placement === "dialog";
            keys.set(m.id, setKey(viewportBox, m.keys, (key) => port.postMessage({ type: "key", id: m.id, key }), page));
          } catch (err) {
            port.postMessage({ type: "keymap", id: m.id, error: String(err?.message ?? err) });
          }
          break;
        case "keymap-unset":
          keys.get(m.id)?.();
          keys.delete(m.id);
          break;
        case "notify":
          try {
            notify(m.message, { tone: m.tone });
          } catch (err) {
            console.warn(err);
          }
          break;
        case "confirm":
          (async () => openConfirm(confirmOptions(d, m.options)))().then(
            (result) => port.postMessage({ type: "confirm", id: m.id, result }),
            (err) => port.postMessage({ type: "confirm", id: m.id, error: String(err?.message ?? err) }),
          );
          break;
        case "action-set":
          try {
            if (d.placement === "dialog") throw new TypeError("actions: a dialog has none");
            const id = String(m.action?.id ?? "");
            actions.set(id, setAction(frame, m.action, () => port.postMessage({ type: "action", id })));
          } catch (err) {
            port.postMessage({ type: "actions", error: String(err?.message ?? err) });
          }
          break;
        case "action-unset":
          actions.get(String(m.id))?.();
          actions.delete(String(m.id));
          break;
        case "live-on":
          try {
            if (listening.size >= 32) throw new TypeError("events.on: at most 32 at once");
            listening.get(m.id)?.();
            listening.set(m.id, live.on(String(m.eventType ?? ""), (event) => port.postMessage({ type: "live-event", id: m.id, event, live: live.live })));
            port.postMessage({ type: "live-status", live: live.live });
          } catch (err) {
            port.postMessage({ type: "live", error: String(err?.message ?? err) });
          }
          break;
        case "live-off":
          listening.get(m.id)?.();
          listening.delete(m.id);
          break;
        case "dialog-open":
          openFramedDialog(d, data, m.options).then(
            (result) => port.postMessage({ type: "dialog", id: m.id, result }),
            (err) => port.postMessage({ type: "dialog", id: m.id, error: String(err?.message ?? err) }),
          );
          break;
        default:
          onMessage?.(m, port);
      }
    };
    addEventListener("message", onReady);
    place(frame);
  });
}

// openFramedDialog opens the dialog a sandboxed extension d asks for, its
// element sandboxed in a frame that fills the dialog's box, and resolves
// with its result.
export function openFramedDialog(d, data, options) {
  let o;
  try {
    o = dialogOptions(d, options);
  } catch (err) {
    return Promise.reject(err);
  }
  return openDialog(o, async (body, close, refit) => {
    const stop = new AbortController();
    const frame = document.createElement("iframe");
    frame.className = "ext-dialog-frame";
    try {
      await openSandbox({
        frame,
        d: { ...d, element: o.element, title: o.title, placement: "dialog" },
        data,
        layout: "fill",
        viewportBox: frame,
        dialog: { data: o.data },
        signal: stop.signal,
        place: (f) => body.replaceChildren(f),
        onMessage: (m) => {
          if (m?.type === "dialog-close") close(m.result);
          else if (m?.type === "refit") refit();
          else if (m?.type === "resize") frame.style.height = `${Math.min(Math.max(0, Math.ceil(Number(m.height) || 0)), MAX_DIALOG)}px`;
        },
      });
    } catch (err) {
      stop.abort();
      throw err;
    }
    frame.focus();
    return () => stop.abort();
  });
}
