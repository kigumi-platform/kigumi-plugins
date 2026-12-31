// The dialogs extensions open with kigumi.dialog.open, and the questions
// they ask with kigumi.confirm. A dialog is a modal box the page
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

// folds says whether click e, the keyboard's too, folds or unfolds a part.
const folds = (e) => e.composedPath().some((n) => n.localName === "summary");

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
// {element, title, size, form, data}. The title is the extension's by default.
export function dialogOptions(d, o) {
  const plugin = d.plugin;
  const element = String(o?.element ?? "");
  if (!ELEMENT.test(element) || !element.startsWith(`${plugin}-`)) {
    throw new TypeError(`dialog element must be a custom element name starting with ${plugin}-`);
  }
  const size = o?.size ?? "medium";
  if (!SIZES.has(size)) throw new TypeError("dialog size must be small, medium, large or full");
  const title = String(o?.title || d.title || "").slice(0, MAX_TITLE);
  return { element, title, size, form: o?.form === true, data: plain(o?.data, "data") ?? null };
}

// openDialog shows the dialog o and resolves with the result it closes with,
// undefined when the user dismisses it. mountBody(body, close, refit) puts
// the element in body and may resolve with a function that undoes it; it
// calls refit when someone folds or unfolds a part that the page can't see.
export function openDialog(o, mountBody) {
  if (current) return Promise.reject(new Error("a dialog is already open"));
  return new Promise((resolve, reject) => {
    const dlg = document.createElement("dialog");
    dlg.className = `ext-dialog ext-dialog-${o.size}`;
    // As tall as its content, up to its size. Once it has grown it stays so,
    // or it would jump about while someone filters a list in it, until they
    // fold a part of it.
    let tallest = 0;
    const refit = () => {
      tallest = 0;
      dlg.style.removeProperty("--grown");
    };
    const grown = new ResizeObserver(() => {
      if (dlg.offsetHeight <= tallest) return;
      tallest = dlg.offsetHeight;
      dlg.style.setProperty("--grown", `${tallest}px`);
    });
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
      grown.disconnect();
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
    dlg.addEventListener("click", (e) => folds(e) && refit(), true);
    // Escape: the dialog is dismissed, not just hidden.
    dlg.addEventListener("cancel", (e) => {
      e.preventDefault();
      close();
    });
    // So does a click beside it, unless what someone entered would be lost.
    // One that began inside, to select text, is no such click.
    let beside = false;
    dlg.addEventListener("pointerdown", (e) => (beside = e.target === dlg));
    dlg.addEventListener("click", (e) => {
      if (beside && e.target === dlg && !o.form) close();
    });
    document.body.append(dlg);
    dlg.showModal();
    grown.observe(dlg);
    Promise.resolve(mountBody(body, close, refit)).then(
      (f) => (done ? f?.() : (undo = f)),
      (err) => {
        if (done) return;
        finish();
        reject(err);
      },
    );
  });
}

// A question an extension asks with kigumi.confirm: plain text and two
// buttons, drawn by the page. It may come over an open dialog (to ask
// before discarding what is in it); one question is asked at a time.
let asking = false;
const MAX_MESSAGE = 1000;
const MAX_LABEL = 40;

// confirmOptions checks what extension d asks: {title, message, confirm,
// tone, checkbox}. The title is the extension's by default, the button
// "OK". checkbox, {label, checked}, is one option asked with the question;
// anything more is a dialog's (dialog.open).
export function confirmOptions(d, o) {
  const message = String(o?.message ?? "").trim();
  if (!message || message.length > MAX_MESSAGE) throw new TypeError(`confirm: message must be 1 to ${MAX_MESSAGE} characters`);
  const confirm = String(o?.confirm || "OK").trim().slice(0, MAX_LABEL);
  const tone = o?.tone;
  if (tone !== undefined && tone !== "danger") throw new TypeError("confirm: tone must be danger or left out");
  let checkbox;
  if (o?.checkbox != null) {
    const label = String(o.checkbox.label ?? "").trim();
    if (!label || label.length > MAX_TITLE) throw new TypeError(`confirm: checkbox label must be 1 to ${MAX_TITLE} characters`);
    checkbox = { label, checked: o.checkbox.checked === true };
  }
  return { title: String(o?.title || d.title || "").slice(0, MAX_TITLE), message, confirm, tone, checkbox };
}

// openConfirm asks question o and resolves with whether the user agreed:
// false for Cancel, the close button or Escape. With a checkbox it resolves
// with {confirmed, checked} instead. A dangerous question starts on Cancel,
// so that Enter does not agree to it.
export function openConfirm(o) {
  if (asking) return Promise.reject(new Error("a question is already asked"));
  asking = true;
  return new Promise((resolve) => {
    const dlg = document.createElement("dialog");
    dlg.className = "ext-dialog ext-dialog-small ext-confirm";
    dlg.setAttribute("role", "alertdialog");
    const bar = document.createElement("header");
    bar.className = "ext-dialog-bar";
    const title = document.createElement("h2");
    title.id = "ext-confirm-title";
    title.textContent = o.title;
    const shut = document.createElement("button");
    shut.type = "button";
    shut.className = "ext-dialog-close";
    shut.setAttribute("aria-label", "Close");
    shut.textContent = "×";
    bar.append(title, shut);
    const text = document.createElement("p");
    text.id = "ext-confirm-message";
    text.className = "ext-confirm-message";
    text.textContent = o.message;
    const no = document.createElement("button");
    no.type = "button";
    no.className = "secondary";
    no.textContent = "Cancel";
    const yes = document.createElement("button");
    yes.type = "button";
    if (o.tone) yes.className = o.tone;
    yes.textContent = o.confirm;
    const buttons = document.createElement("footer");
    buttons.className = "ext-confirm-buttons";
    buttons.append(no, yes);
    let box = null;
    if (o.checkbox) {
      box = document.createElement("input");
      box.type = "checkbox";
      box.checked = o.checkbox.checked;
      const check = document.createElement("label");
      check.className = "ext-confirm-check";
      check.append(box, o.checkbox.label);
      dlg.append(bar, text, check, buttons);
    } else {
      dlg.append(bar, text, buttons);
    }
    dlg.setAttribute("aria-labelledby", title.id);
    dlg.setAttribute("aria-describedby", text.id);

    const answer = (v) => {
      asking = false;
      dlg.close();
      dlg.remove();
      resolve(box ? { confirmed: v, checked: box.checked } : v);
    };
    no.addEventListener("click", () => answer(false));
    shut.addEventListener("click", () => answer(false));
    yes.addEventListener("click", () => answer(true));
    dlg.addEventListener("cancel", (e) => {
      e.preventDefault();
      answer(false);
    });
    document.body.append(dlg);
    dlg.showModal();
    (o.tone === "danger" ? no : yes).focus();
  });
}
