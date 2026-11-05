// Notices extensions show with kigumi.notify: the shell's toasts, in plain
// text. Each extension may show a few at a time, so that one cannot bury
// the page in them.

const TONES = new Set(["info", "ok", "warning", "danger"]);
const MAX_MESSAGE = 300;
const PER_WINDOW = 5;
const WINDOW = 10000;

// notifyOptions checks what an extension asks to show: a message and
// {tone}, info by default.
export function notifyOptions(message, o) {
  const text = String(message ?? "").trim().slice(0, MAX_MESSAGE);
  if (!text) throw new TypeError("notify: the message is empty");
  const tone = o?.tone ?? "info";
  if (!TONES.has(tone)) throw new TypeError("notify: tone must be info, ok, warning or danger");
  return { message: text, tone };
}

// notifier is one extension's notify: it shows at most PER_WINDOW notices
// in any WINDOW ms and drops the rest.
export function notifier() {
  let shown = [];
  return (message, o) => {
    const n = notifyOptions(message, o);
    const now = performance.now();
    shown = shown.filter((t) => now - t < WINDOW);
    if (shown.length >= PER_WINDOW) {
      console.warn("notify: too many notices, dropped:", n.message);
      return;
    }
    shown.push(now);
    const shell = document.querySelector("kigumi-shell");
    if (typeof shell?.notify === "function") shell.notify(n.message, n.tone);
    else console.info(n.message);
  };
}
