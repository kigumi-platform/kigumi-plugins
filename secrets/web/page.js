// The Secrets page: the stores the person can see into. A store opens in
// its own page in the catalog, on its Secrets tab.

import { Cursors, pager } from "/_kigumi/ui/pager.js";
import { el, failed, getJSON, refName, storeState, thead } from "./view.js";

const { api, name } = document.querySelector("script[data-api]").dataset;
const box = document.getElementById("stores");
const seen = new Cursors("secret-stores");
const entityPath = (ref) => `/catalog/${ref.replace(":", "/")}`;

function table(items) {
  const body = el("tbody");
  for (const st of items) {
    const title = st.title || refName(st.store);
    const state = el("td", null, storeState(st));
    if (st.message) state.append(el("div", { class: "k-muted k-small" }, st.message));
    body.append(el("tr", null,
      el("td", null, el("a", { href: `${entityPath(st.store)}/-/${name}/store` }, title)),
      el("td", null, st.backend || "—"),
      el("td", null, st.location ? el("code", null, st.location.join(" / ")) : "—"),
      el("td", null, st.owner ? el("kigumi-entity-ref", { ref: st.owner }, el("a", { href: entityPath(st.owner) }, refName(st.owner))) : "—"),
      state));
  }
  return el("table", { class: "k-middle" }, thead("Store", "Kept in", "Path", "Owner", "State"), body);
}

let run = 0;

async function show(page) {
  const mine = ++run;
  try {
    const cursor = seen.cursor(page);
    const q = new URLSearchParams({ limit: "25", ...(cursor ? { cursor } : {}) });
    const ans = await getJSON(fetch, `${api}/stores?${q}`);
    if (mine !== run) return; // another page was asked for meanwhile
    seen.shown(page, ans.items.length, ans.nextCursor);
    if (!ans.items.length && page === 1) {
      box.replaceChildren(el("p", { class: "k-muted" }, "No secret stores yet. Add a SecretStore to the catalog, or ask the owner of one for permission to see into it."));
      return;
    }
    const parts = [table(ans.items)];
    if (page > 1 || ans.nextCursor) {
      parts.push(pager({ page, pages: seen.pages, more: seen.more, start: seen.start(), count: ans.items.length, label: "Pages of stores", on: { page: show } }));
    }
    box.replaceChildren(...parts);
  } catch (err) {
    if (mine !== run) return;
    if (err.code === "bad_cursor" && page > 1) return show(1);
    box.replaceChildren(failed("secret stores", err));
  }
}

show(seen.page);
