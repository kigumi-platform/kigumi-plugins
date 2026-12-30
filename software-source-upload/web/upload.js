// Upload the SBOM of a catalog entity by hand (catalog-entity-ui.v1): the
// dialog that the entity's menu opens for people who may send one. CI sends
// it with the same request.

import { format, formatDate } from "/_kigumi/ui/time.js";

const MOST = 32 << 20; // unpacked, as the plugin takes

function el(tag, attrs, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs ?? {})) if (v != null && v !== false) e.setAttribute(k, v === true ? "" : v);
  e.append(...children.filter((c) => c != null && c !== ""));
  return e;
}

const pieces = (n) => `${new Intl.NumberFormat().format(n)} ${n === 1 ? "piece" : "pieces"} of software`;
const nameOf = (sub) => sub.slice(sub.indexOf(":") + 1).replace(/^default\//, "");

// WHY tells what to do about the answers people can do something about.
const WHY = {
  unreadable: "Couldn't read this file. Choose an SPDX or CycloneDX SBOM in JSON.",
  empty: "This SBOM is empty. Check the settings of the tool that made it.",
  too_large: "This file is too large. The limit is 32 MB, unpacked. Most tools can leave out the list of files, which makes it smaller.",
  forbidden: "You don't have permission to upload an SBOM here. Ask an administrator.",
  rate_limited: "That's a lot of uploads. Try again in a minute.",
  full: "There's no space left for SBOMs. Ask an administrator.",
};

class Failure extends Error {}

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

class Upload extends HTMLElement {
  #started = false;

  connectedCallback() {
    if (this.#started || !this.kigumi) return;
    this.#started = true;
    this.#load();
  }

  async #call(method, body) {
    const r = await this.kigumi.fetch(`/sboms?entity=${encodeURIComponent(this.kigumi.entityRef)}`,
      { method, headers: { Accept: "application/json", ...(body == null ? {} : { "Content-Type": "application/json" }) }, body });
    const got = r.status === 204 ? {} : await r.json().catch(() => ({}));
    if (!r.ok) throw new Failure(WHY[got?.error?.code] ?? got?.error?.message ?? `HTTP ${r.status}`);
    return got;
  }

  async #load() {
    this.replaceChildren(el("p", { class: "k-muted" }, "Loading…"));
    try {
      this.#draw(await this.#call("GET"));
    } catch (err) {
      const again = el("button", { type: "button", class: "secondary k-small" }, "Try again");
      again.addEventListener("click", () => this.#load());
      this.replaceChildren(el("p", { class: "k-error", role: "alert" }, `Couldn't load this: ${err.message}`), again);
    }
  }

  #draw({ sent }) {
    const file = el("input", { type: "file", required: true, accept: ".json,.gz,application/json,application/gzip" });
    const go = el("button", { type: "submit" }, "Upload");
    const error = el("p", { class: "k-error", role: "alert", hidden: true });
    const fail = (err) => {
      error.textContent = err instanceof Failure ? err.message : `Couldn't do this: ${err.message}`;
      error.hidden = false;
    };
    const form = el("form", { class: "k-form" },
      el("p", {}, `Add a list of the software inside ${nameOf(this.kigumi.entityRef)}. You can get one from your vendor, or make one with a scanner such as Syft.`),
      sent ? this.#sent(sent, fail) : "",
      el("label", {}, "File", file),
      el("p", { class: "k-meta" }, `SPDX or CycloneDX, as .json or .json.gz, up to 32 MB.${sent ? " It replaces the current one." : ""}`),
      error, el("div", { class: "k-toolbar" }, go));
    file.addEventListener("change", () => (error.hidden = true));
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      if (!file.files.length) return;
      error.hidden = true;
      go.disabled = true;
      go.textContent = "Uploading…";
      try {
        const got = await this.#call("POST", await read(file.files[0]));
        this.kigumi.notify(`SBOM uploaded: ${pieces(got.software)} found. Refresh in a few seconds to see it here.${got.truncated ? " The list was very long, so the rest was left out." : ""}`, { tone: got.truncated ? "warning" : "ok" });
        this.kigumi.dialog.close();
      } catch (err) {
        fail(err);
        go.disabled = false;
        go.textContent = "Upload";
      }
    });
    this.replaceChildren(form);
  }

  // sent is what is there now, from whom and until when it counts.
  #sent(sent, fail) {
    const remove = el("button", { type: "button", class: "secondary k-small" }, "Remove");
    remove.addEventListener("click", async () => {
      const yes = await this.kigumi.confirm({ title: "Remove the SBOM?", message: "Support dates that come from it disappear too. You can upload it again any time.", confirm: "Remove", tone: "danger" });
      if (!yes) return;
      remove.disabled = true;
      try {
        await this.#call("DELETE");
        this.kigumi.notify("SBOM removed.", { tone: "ok" });
        this.#load();
      } catch (err) {
        fail(err);
        remove.disabled = false;
      }
    });
    const until = formatDate(sent.countsUntil);
    return el("div", { class: `k-banner${sent.counts ? "" : " k-tone-warning"}` },
      el("div", { class: "k-title" }, el("strong", {}, "Current SBOM"), el("div", { class: "k-toolbar" }, remove)),
      el("div", { class: "k-meta" }, `${pieces(sent.software)} · ${sent.counts ? `Valid until ${until}` : `Expired on ${until}, upload a new one`}`),
      el("div", { class: "k-meta" }, `Uploaded by ${nameOf(sent.sentBy)}, ${format(sent.sentAt)}`));
  }
}

if (!customElements.get("software-source-upload-form")) customElements.define("software-source-upload-form", Upload);
