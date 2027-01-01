// Upload a file about a catalog entity by hand (catalog-entity-ui.v1): an
// SBOM, or what a scanner found. The entity's menu opens this dialog for
// people who may send one. CI sends them with the same requests.

import { format, formatDate } from "/_kigumi/ui/time.js";

const MOST = 32 << 20; // unpacked, as the plugin takes

function el(tag, attrs, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs ?? {})) if (v != null && v !== false) e.setAttribute(k, v === true ? "" : v);
  e.append(...children.filter((c) => c != null && c !== ""));
  return e;
}

const pieces = (n) => `${new Intl.NumberFormat().format(n)} ${n === 1 ? "piece" : "pieces"} of software`;
const problems = (n) => (n === 0 ? "No problems" : `${new Intl.NumberFormat().format(n)} ${n === 1 ? "problem" : "problems"}`);
const nameOf = (sub) => sub.slice(sub.indexOf(":") + 1).replace(/^default\//, "");

// KINDS are what a scanner can look for.
const KINDS = { vulnerability: "Known vulnerabilities", code: "Weak code", secret: "Secrets", configuration: "Unsafe settings" };

// WHY tells what to do about the answers people can do something about.
const WHY = {
  unreadable: "Couldn't read this file. Choose an SBOM (SPDX or CycloneDX) or a scan (CycloneDX or SARIF) in JSON.",
  empty: "This SBOM is empty. Check the settings of the tool that made it.",
  no_tool: "This file doesn't name the scanner that made it. Export it again from the scanner.",
  too_large: "This file is too large. The limit is 32 MB, unpacked. Most tools can leave out the list of files, which makes it smaller.",
  forbidden: "You don't have permission to upload this here. Ask an administrator.",
  rate_limited: "That's a lot of uploads. Try again in a minute.",
  full: "There's no space left for files. Ask an administrator.",
};

class Failure extends Error {
  constructor(message, code) {
    super(message);
    this.code = code;
  }
}

// read is the text of file, unpacked when it is gzipped. It stops at MOST,
// so that a small file that unpacks to a huge one can't fill the memory.
async function read(file) {
  if (file.size > MOST) throw new Failure(WHY.too_large);
  const head = new Uint8Array(await file.slice(0, 2).arrayBuffer());
  const packed = head[0] === 0x1f && head[1] === 0x8b;
  const from = (packed ? file.stream().pipeThrough(new DecompressionStream("gzip")) : file.stream()).getReader();
  const text = new TextDecoder("utf-8", { fatal: true });
  let out = "";
  let size = 0;
  try {
    for (;;) {
      const { done, value } = await from.read();
      if (done) return out + text.decode();
      size += value.byteLength;
      if (size > MOST) throw new Failure(WHY.too_large);
      out += text.decode(value, { stream: true });
    }
  } catch (err) {
    from.cancel().catch(() => {});
    throw err instanceof Failure ? err : new Failure(WHY.unreadable);
  }
}

// isScan says whether text is what a scanner found, and not only a list of
// software. The plugin checks the file itself; this is to send it to the
// right place.
function isScan(text) {
  try {
    let doc = JSON.parse(text);
    for (let i = 0; i < 4 && doc; i++) {
      const signed = doc.dsseEnvelope?.payload ?? doc.payload;
      if (typeof signed === "string") doc = JSON.parse(atob(signed));
      else if (doc.predicate) doc = doc.predicate;
      else break;
    }
    return Array.isArray(doc?.runs) || Array.isArray(doc?.vulnerabilities);
  } catch {
    return false;
  }
}

class Upload extends HTMLElement {
  #started = false;

  connectedCallback() {
    if (this.#started || !this.kigumi) return;
    this.#started = true;
    this.#load();
  }

  get #code() {
    return this.kigumi.entityRef.startsWith("repository:");
  }

  async #call(method, path, query = {}, body) {
    const r = await this.kigumi.fetch(`${path}?${new URLSearchParams({ entity: this.kigumi.entityRef, ...query })}`,
      { method, headers: { Accept: "application/json", ...(body == null ? {} : { "Content-Type": "application/json" }) }, body });
    const got = r.status === 204 ? {} : await r.json().catch(() => ({}));
    const code = got?.error?.code;
    if (!r.ok) throw new Failure(WHY[code] ?? got?.error?.message ?? `HTTP ${r.status}`, code);
    return got;
  }

  // #have is what was sent before, null when the person may not send it.
  async #have(path) {
    try {
      return await this.#call("GET", path);
    } catch (err) {
      if (err.code === "forbidden") return null;
      throw err;
    }
  }

  async #load() {
    this.replaceChildren(el("p", { class: "k-muted" }, "Loading…"));
    try {
      const [sbom, scans] = await Promise.all([this.#code ? null : this.#have("/sboms"), this.#have("/scans")]);
      this.#draw(sbom, scans);
    } catch (err) {
      const again = el("button", { type: "button", class: "secondary k-small" }, "Try again");
      again.addEventListener("click", () => this.#load());
      this.replaceChildren(el("p", { class: "k-error", role: "alert" }, `Couldn't load this: ${err.message}`), again);
    }
  }

  #draw(sbom, scans) {
    const file = el("input", { type: "file", required: true, accept: ".json,.sarif,.gz,application/json,application/gzip" });
    const go = el("button", { type: "submit" }, "Upload");
    const error = el("p", { class: "k-error", role: "alert", hidden: true });
    const fail = (err) => {
      error.textContent = err instanceof Failure ? err.message : `Couldn't do this: ${err.message}`;
      error.hidden = false;
    };
    // Asked only when the file doesn't tell.
    const kinds = Object.entries(KINDS).map(([k, title]) => [k, title, el("input", { type: "checkbox", value: k })]);
    const ask = el("fieldset", { hidden: true }, el("legend", {}, "What did the scanner look for?"),
      el("p", { class: "k-meta" }, "It found no problems, but the file doesn't say what was checked. Choose it here, then upload again."),
      ...kinds.map(([, title, box]) => el("label", { class: "k-check" }, box, title)));
    const what = nameOf(this.kigumi.entityRef);
    const about = !scans ? `Add a list of the software inside ${what} (SBOM).`
      : !sbom ? `Add what a security scanner found in ${what}.`
        : `Add what a security scanner found in ${what}, or a list of the software inside it (SBOM).`;
    const formats = !scans ? "SPDX or CycloneDX" : !sbom ? "SARIF or CycloneDX" : "SARIF, CycloneDX or SPDX";
    const now = [...(scans?.scans ?? []).map((s) => this.#scan(s, fail)), ...(sbom?.sent ? [this.#sbom(sbom.sent, fail)] : [])];
    const form = el("form", { class: "k-form" },
      el("p", {}, about),
      ...now,
      el("label", {}, "File", file),
      el("p", { class: "k-meta" }, `${formats}, gzipped or not, up to 32 MB.${now.length ? " It replaces the last one of the same tool." : ""}`),
      ask, error, el("div", { class: "k-toolbar" }, go));
    file.addEventListener("change", () => {
      error.hidden = ask.hidden = true;
      for (const [, , box] of kinds) box.checked = false;
    });
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      if (!file.files.length) return;
      error.hidden = true;
      go.disabled = true;
      go.textContent = "Uploading…";
      try {
        const text = await read(file.files[0]);
        if (isScan(text) || !sbom) {
          const looked = kinds.filter(([, , box]) => box.checked).map(([k]) => k).join(",");
          const got = await this.#call("POST", "/scans", looked ? { kinds: looked } : {}, text);
          const found = got.scans.reduce((n, s) => n + s.findings, 0);
          this.kigumi.notify([`Scan uploaded: ${problems(found).toLowerCase()} found.`, ...(got.notes ?? []).map((n) => `${n}.`)].join(" "), { tone: got.notes ? "warning" : "ok" });
        } else {
          const got = await this.#call("POST", "/sboms", {}, text);
          this.kigumi.notify(`SBOM uploaded: ${pieces(got.software)} found. Refresh in a few seconds to see it here.${got.truncated ? " The list was very long, so the rest was left out." : ""}`, { tone: got.truncated ? "warning" : "ok" });
        }
        this.kigumi.dialog.close();
      } catch (err) {
        if (err.code === "kinds_unknown") {
          ask.hidden = false;
          kinds[0][2].focus();
        } else fail(err);
        go.disabled = false;
        go.textContent = "Upload";
      }
    });
    this.replaceChildren(form);
  }

  // #sbom is the list of software there is now, from whom and until when it
  // counts.
  #sbom(sent, fail) {
    return this.#current("SBOM", sent, pieces(sent.software), fail,
      { title: "Remove the SBOM?", message: "Support dates that come from it disappear too. You can upload it again any time." }, "SBOM removed.",
      () => this.#call("DELETE", "/sboms"));
  }

  #scan(s, fail) {
    const part = [s.category, s.path].filter(Boolean).join(", ");
    const title = part ? `${s.tool} (${part})` : s.tool;
    return this.#current(title, s, `${problems(s.findings)} · Checked for ${s.kinds.map((k) => (KINDS[k] ?? k).toLowerCase()).join(", ")}`, fail,
      { title: `Remove the scan by ${title}?`, message: "The problems it found disappear too. You can upload it again any time." }, "Scan removed.",
      () => this.#call("DELETE", "/scans", { tool: s.tool, ...(s.category ? { category: s.category } : {}), ...(s.path ? { path: s.path } : {}) }));
  }

  #current(title, sent, has, fail, ask, done, drop) {
    const remove = el("button", { type: "button", class: "secondary k-small", "aria-label": `Remove ${title}` }, "Remove");
    remove.addEventListener("click", async () => {
      const yes = await this.kigumi.confirm({ ...ask, confirm: "Remove", tone: "danger" });
      if (!yes) return;
      remove.disabled = true;
      try {
        await drop();
        this.kigumi.notify(done, { tone: "ok" });
        this.#load();
      } catch (err) {
        fail(err);
        remove.disabled = false;
      }
    });
    const until = formatDate(sent.countsUntil);
    return el("div", { class: `k-banner${sent.counts ? "" : " k-tone-warning"}` },
      el("div", { class: "k-title" }, el("strong", {}, title), el("div", { class: "k-toolbar" }, remove)),
      el("div", { class: "k-meta" }, has),
      el("div", { class: "k-meta" }, sent.counts ? `Valid until ${until}` : `Expired on ${until}, upload a new one`),
      el("div", { class: "k-meta" }, `Uploaded by ${nameOf(sent.sentBy)}, ${format(sent.sentAt)}`));
  }
}

if (!customElements.get("scan-upload-form")) customElements.define("scan-upload-form", Upload);
