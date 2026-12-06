// The entity tabs' badge.v1 badges (a tab's data-badge, plugin/id), about
// the entity (the tabs' data-entity): the shell's badges.js asks each
// provider once and again after the entity's live events. Without the
// shell, tabs show no badges.

const tabs = document.querySelector("nav.k-tabs[data-entity]");
const shell = document.querySelector("kigumi-shell");
if (tabs?.querySelector("[data-badge]") && shell) {
  await customElements.whenDefined("kigumi-shell");
  try {
    const { Badges } = await import("/_kigumi/ui/badges.js");
    new Badges(shell.events).show(tabs, tabs.dataset.entity, true);
  } catch {
    // an older shell, without badges.js
  }
}
