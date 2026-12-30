// The badge.v1 badges of an entity's header and tabs (data-badge,
// plugin/id), about the entity (the tabs' data-entity): the shell's badges.js asks each
// provider once and again after the entity's live events. Without the
// shell, none show.

const tabs = document.querySelector("nav.k-tabs[data-entity]");
const shell = document.querySelector("kigumi-shell");
const head = tabs?.parentElement; // the header and the tabs
if (head?.querySelector("[data-badge]") && shell) {
  await customElements.whenDefined("kigumi-shell");
  try {
    const { Badges } = await import("/_kigumi/ui/badges.js");
    new Badges(shell.events).show(head, tabs.dataset.entity, true);
  } catch {
    // an older shell, without badges.js
  }
}
