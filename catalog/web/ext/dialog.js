// The dialogs extensions open with kigumi.dialog.open: a modal box the page
// draws over the whole window, as the shell's own dialogs are, so a dialog
// is never cut to the box of the card or frame that opened it. It holds one
// element of the opener's plugin (sandboxed in a frame of its own that fills
// the box, or in the page for a native plugin), which gets the data it was
// opened with and closes with a result for the opener. One dialog is open at
// a time.

const SIZES = new Set(["small", "medium", "large", "full"]);
const ELEMENT = /^[a-z][a-z0-9]*(-[a-z0-9]+)+$/;
const MAX_DATA = 1 << 20;
const MAX_TITLE = 200;

let current = null;

// plain is v as JSON data, so nothing but data crosses between a dialog and
// its opener.
function plain(v, what) {
  if (v === undefined) return undefined;
  const s = JSON.stringify(v);
  if (s === undefined) return undefined;
  if (s.length > MAX_DATA) throw new TypeError(`dialog ${what} is too large`);
  return JSON.parse(s);
}

// dialogOptions checks what extension d asks to open:
// {element, title, size, data}. The title is the extension's by default.
export function dialogOptions(d, o) {
  const plugin = d.plugin;
  const element = String(o?.element ?? "");
  if (!ELEMENT.test(element) || !element.startsWith(`${plugin}-`)) {
    throw new TypeError(`dialog element must be a custom element name starting with ${plugin}-`);
  }
  const size = o?.size ?? "medium";
  if (!SIZES.has(size)) throw new TypeError("dialog size must be small, medium, large or full");
  const title = String(o?.title || d.title || "").slice(0, MAX_TITLE);
  return { element, title, size, data: plain(o?.data, "data") ?? null };
}

// openDialog shows the dialog o and resolves with the result it closes with,
// undefined when the user dismisses it. mountBody(body, close) puts the
// element in body and may resolve with a function that undoes it.
export function openDialog(o, mountBody) {
  if (current) return Promise.reject(new Error("a dialog is already open"));
  return new Promise((resolve, reject) => {
    const dlg = document.createElement("dialog");
    dlg.className = `ext-dialog ext-dialog-${o.size}`;
    const bar = document.createElement("header");
    bar.className = "ext-dialog-bar";
    const title = document.createElement("h2");
    title.id = "ext-dialog-title";
    title.textContent = o.title;
    const shut = document.createElement("button");
    shut.type = "button";
    shut.className = "ext-dialog-close";
    shut.setAttribute("aria-label", "Close");
    shut.textContent = "×";
    bar.append(title, shut);
    const body = document.createElement("div");
    body.className = "ext-dialog-body";
    dlg.append(bar, body);
    dlg.setAttribute("aria-labelledby", title.id);

    let undo = null;
    let done = false;
    const finish = () => {
      done = true;
      current = null;
      try {
        undo?.();
      } finally {
        dlg.close();
        dlg.remove();
      }
    };
    const close = (result) => {
      if (done) return;
      let r;
      try {
        r = plain(result, "result");
      } catch (err) {
        finish();
        reject(err);
        return;
      }
      finish();
      resolve(r);
    };
    current = close;
    shut.addEventListener("click", () => close());
    // Escape: the dialog is dismissed, not just hidden.
    dlg.addEventListener("cancel", (e) => {
      e.preventDefault();
      close();
    });
    document.body.append(dlg);
    dlg.showModal();
    Promise.resolve(mountBody(body, close)).then(
      (f) => (done ? f?.() : (undo = f)),
      (err) => {
        if (done) return;
        finish();
        reject(err);
      },
    );
  });
}
