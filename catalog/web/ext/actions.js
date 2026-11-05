// Actions extensions add to the entity's ⋮ menu (kigumi.actions.register):
// an item with the extension's title that calls it back when chosen. An
// action lasts while its extension is on the page; each extension may add a
// few.

const ID = /^[a-z0-9][a-z0-9-]{0,62}$/;
const MAX_TITLE = 40;
const PER_OWNER = 5;

const owned = new Map(); // owner -> Map(id -> button)

// actionOptions checks an action an extension adds: {id, title, tone},
// tone "danger" for one that destroys or cannot be undone.
export function actionOptions(a) {
  const id = String(a?.id ?? "");
  if (!ID.test(id)) throw new TypeError("actions: id must be lower-case letters, digits and hyphens");
  const title = String(a?.title ?? "").trim();
  if (!title || title.length > MAX_TITLE) throw new TypeError(`actions: title must be 1 to ${MAX_TITLE} characters`);
  const tone = a?.tone;
  if (tone !== undefined && tone !== "danger") throw new TypeError("actions: tone must be danger or left out");
  return { id, title, tone };
}

// setAction adds action a for the extension owner (its box or frame), run
// when the user chooses it, and returns the function that removes it. An
// action with the id of one owner already has replaces it.
export function setAction(owner, a, run) {
  const o = actionOptions(a);
  const marker = document.querySelector("[data-k-actions]");
  if (!marker) throw new Error("actions: this page has no entity menu");
  let mine = owned.get(owner);
  if (!mine) owned.set(owner, (mine = new Map()));
  const old = mine.get(o.id);
  if (!old && mine.size >= PER_OWNER) throw new TypeError(`actions: at most ${PER_OWNER} for an extension`);
  const b = document.createElement("button");
  b.type = "button";
  b.dataset.kAction = "";
  if (o.tone) b.className = `ext-action-${o.tone}`;
  b.textContent = o.title;
  b.addEventListener("click", () => {
    b.closest("details")?.removeAttribute("open");
    run();
  });
  if (old) old.replaceWith(b);
  else marker.parentElement.append(b);
  marker.hidden = false;
  mine.set(o.id, b);
  return () => {
    if (mine.get(o.id) !== b) return;
    b.remove();
    mine.delete(o.id);
    if (!mine.size) owned.delete(owner);
    marker.hidden = !document.querySelector("[data-k-action]");
  };
}
