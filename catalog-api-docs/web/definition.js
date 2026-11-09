// The Definition tab of catalog API entities (catalog-entity-ui.v1): the
// catalog creates <catalog-api-docs-definition>, gives it its kigumi
// context and the element renders the entity's spec.definition with Scalar
// (scalar.js). In a frame (where it runs unless the operator trusts it as
// native) it cannot reach the page at all.

import { addStyles, keymap, render, setTheme } from "./scalar.js";

const TAG = "catalog-api-docs-definition";

class Definition extends HTMLElement {
  #started = false;

  connectedCallback() {
    if (this.#started || !this.kigumi) return;
    this.#started = true;
    this.addEventListener("kigumi:theme", (e) => setTheme(e.detail.theme));
    keymap(this.kigumi);
    this.#render().catch((err) => {
      console.error(`${TAG}:`, err);
      this.#note(`The definition could not be shown (${err.message}).`);
    });
  }

  #note(text) {
    const p = document.createElement("p");
    p.className = "k-muted";
    p.textContent = text;
    this.replaceChildren(p);
  }

  async #render() {
    const { basePath: base, entity, isolation } = this.kigumi;
    addStyles(base);
    // Scalar's sticky parts keep clear of the shell's bar (native), which a
    // frame does not have above it.
    this.style.setProperty("--scalar-custom-header-height", isolation === "frame" ? "0px" : "var(--k-shell-bar, 0px)");
    let definition = entity?.spec?.definition;
    if (definition && typeof definition === "object") definition = JSON.stringify(definition);
    if (typeof definition !== "string" || definition.trim() === "") {
      this.#note("This API has no definition (spec.definition).");
      return;
    }
    const mount = document.createElement("div");
    this.replaceChildren(mount);
    await render(mount, definition, this.kigumi);
  }
}

if (!customElements.get(TAG)) customElements.define(TAG, Definition);
