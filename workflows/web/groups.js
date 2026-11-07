// How a list of workflows is split into sections, for the Workflows page and
// the entity tab.

// sections is the list's sections, each a title and its items. With
// categories only they are sections, in their order; without, every type is,
// by name. The rest come last under Other, and alone have no title.
export function sections(items, categories) {
  const titles = new Map(categories.map((c) => [c.type, c.title]));
  const groups = Map.groupBy(items, (w) => (categories.length && !titles.has(w.type) ? "" : w.type ?? ""));
  const types = categories.length
    ? categories.map((c) => c.type).filter((t) => groups.has(t))
    : [...groups.keys()].filter(Boolean).sort();
  const out = types.map((t) => ({ title: titles.get(t) ?? heading(t), items: groups.get(t) }));
  if (groups.has("")) out.push({ title: types.length ? "Other" : null, items: groups.get("") });
  return out;
}

// heading is how a type reads without categories: "day-two" is "Day two".
function heading(type) {
  const words = type.replace(/[-_]+/g, " ");
  return `${words[0].toUpperCase()}${words.slice(1)}`;
}
