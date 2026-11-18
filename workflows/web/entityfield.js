// An entity field's control: the entities it holds as chips, and a box
// that suggests more from the field's options as one types. A hidden input
// named for the field holds the refs, comma-separated, for the form to
// read. A typed ref that no suggestion names is taken as it is: the server
// checks every ref, as the user.

let ids = 0;

// entityInput draws f's control holding value (refs, comma-separated) with o:
// - options(q), the field's options for q: [{ref, title, description?}];
// - titles, a Map of ref to title, which it adds to as entities are picked;
// - locked, whether the value is not the user's to change.
export function entityInput(f, value, o) {
  const { el } = o;
  const max = f.entity.multiple ? f.entity.maxItems : 1;
  let refs = String(value ?? "").split(",").map((s) => s.trim()).filter(Boolean);
  const listId = `wf-entity-${++ids}`;
  const hidden = el("input", { type: "hidden", name: f.name });
  const chips = el("ul", { className: "wf-chips", "aria-label": `Chosen for ${f.title || f.name}` });
  const box = el("input", {
    id: `f-${f.name}`, type: "text", autocomplete: "off", role: "combobox",
    "aria-autocomplete": "list", "aria-expanded": "false", "aria-controls": listId,
  });
  const list = el("ul", { id: listId, role: "listbox", className: "k-picker-list", hidden: true });
  const status = el("p", { className: "wf-sr", role: "status" });
  let items = [];
  let offered = []; // the last options fetched, chosen ones included
  let active = -1;
  let timer;
  let asked = 0;

  function draw() {
    hidden.value = refs.join(",");
    chips.replaceChildren(...refs.map((ref) => {
      const title = o.titles.get(ref);
      const remove = o.locked ? null : el("button", {
        type: "button", className: "wf-chip-remove", "aria-label": `Remove ${title || ref}`,
        onclick: () => {
          refs = refs.filter((r) => r !== ref);
          removed();
          box.focus();
        },
      }, "×");
      return el("li", { className: "wf-chip", title: ref }, el("span", {}, title || ref), remove);
    }));
    chips.hidden = refs.length === 0;
    const full = refs.length >= max && f.entity.multiple;
    box.disabled = o.locked || full;
    box.placeholder = o.locked ? "" : full ? `At most ${max}` : refs.length && !f.entity.multiple ? "Find another to replace it" : "Find an entity";
    // A required field needs an entity, which the hidden input cannot say.
    box.setCustomValidity(f.required && refs.length === 0 ? "Choose an entity." : "");
  }

  function close() {
    list.hidden = true;
    box.setAttribute("aria-expanded", "false");
    box.removeAttribute("aria-activedescendant");
    active = -1;
  }

  function mark(i) {
    active = i;
    for (const [j, li] of [...list.children].entries()) li.setAttribute("aria-selected", String(j === i));
    if (i >= 0) {
      box.setAttribute("aria-activedescendant", `${listId}-${i}`);
      list.children[i].scrollIntoView({ block: "nearest" });
    } else box.removeAttribute("aria-activedescendant");
  }

  async function suggest() {
    const n = ++asked;
    let got;
    try {
      got = await o.options(box.value.trim());
    } catch {
      got = [];
    }
    if (n !== asked || document.activeElement !== box) return;
    offered = got;
    show(got);
  }

  // removed redraws after an entity is taken out, offering it again in an
  // open list, where the last options had it.
  function removed() {
    draw();
    if (!list.hidden) show(offered);
  }

  // show lists the options not chosen yet, keeping the one marked if it
  // is still there.
  function show(options) {
    const was = items[active]?.ref;
    items = options.filter((it) => !refs.includes(it.ref));
    list.replaceChildren(...items.map((it, i) => el("li", { id: `${listId}-${i}`, role: "option", "aria-selected": "false", "data-i": i },
      el("span", { className: "k-picker-label" }, it.title),
      el("span", { className: "k-picker-ref" }, it.description ? `${it.ref} · ${it.description}` : it.ref))));
    list.hidden = items.length === 0;
    box.setAttribute("aria-expanded", String(items.length > 0));
    status.textContent = items.length ? `${items.length} suggestions` : "No suggestions";
    active = -1;
    const keep = items.findIndex((it) => it.ref === was);
    if (keep >= 0) mark(keep);
  }

  function pick(ref, title) {
    ref = ref.trim();
    if (!ref) return;
    if (title) o.titles.set(ref, title);
    if (!f.entity.multiple) refs = [ref];
    else if (!refs.includes(ref) && refs.length < max) refs.push(ref);
    const typed = box.value !== "";
    box.value = "";
    draw();
    if (!f.entity.multiple || box.disabled) {
      close();
      return;
    }
    // The focus never left: keep offering the rest, without the one just
    // picked, then refresh them in place for what is now typed (nothing),
    // rather than closing and opening again.
    // Picking the last one a search offered leaves the list as it is until
    // the refresh replaces it, so it never closes in between.
    if (!typed || items.some((it) => !refs.includes(it.ref))) show(offered);
    if (typed) suggest();
  }

  box.addEventListener("input", () => {
    clearTimeout(timer);
    timer = setTimeout(suggest, 200);
  });
  box.addEventListener("focus", suggest);
  // Clicked again while it has the focus, such as after Escape.
  box.addEventListener("click", () => {
    if (list.hidden) suggest();
  });
  box.addEventListener("blur", () => {
    clearTimeout(timer);
    asked++;
    close();
  });
  box.addEventListener("keydown", (e) => {
    const open = !list.hidden && items.length > 0;
    switch (e.key) {
      case "ArrowDown":
      case "ArrowUp":
        if (!open) {
          if (e.key === "ArrowDown") {
            e.preventDefault();
            suggest();
          }
          return;
        }
        e.preventDefault();
        if (e.key === "ArrowDown") mark((active + 1) % items.length);
        else mark(active <= 0 ? items.length - 1 : active - 1);
        return;
      case "Escape":
        if (open) {
          e.preventDefault();
          e.stopPropagation();
          close();
        }
        return;
      case "Enter":
      case ",":
        // Picks, or takes what is typed, rather than going to the next page.
        if (active >= 0 && open) {
          e.preventDefault();
          e.stopPropagation();
          pick(items[active].ref, items[active].title);
        } else if (box.value.trim()) {
          e.preventDefault();
          e.stopPropagation();
          pick(box.value);
        }
        return;
      case "Backspace":
        if (box.value === "" && refs.length && f.entity.multiple) {
          refs.pop();
          removed();
        }
    }
  });
  // Keep the focus in the box while an option is clicked.
  list.addEventListener("pointerdown", (e) => e.preventDefault());
  list.addEventListener("click", (e) => {
    const li = e.target.closest("li[data-i]");
    if (li) pick(items[li.dataset.i].ref, items[li.dataset.i].title);
  });

  draw();
  return { box, node: el("div", { className: "wf-entity" }, chips, el("div", { className: "wf-entity-box" }, box, list), hidden, status) };
}
