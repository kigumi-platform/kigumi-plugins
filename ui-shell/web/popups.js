// Which new notifications the bell pops up (inbox.v1's popups): the
// unread ones it has not popped before, sent lately, so a notification
// that came while kigumi was closed waits in the bell instead. Nothing
// here touches the page.

// RECENT is how long ago a notification may have been sent and still be
// new: past a poll or two, it is not news.
export const RECENT = 10 * 60_000;
// KEEP is how many popped notifications are remembered.
export const KEEP = 200;
const CHOICES = ["off", "urgent", "all"];

// fresh answers, of the inbox's items, the ids now seen and the items to
// pop up for the user's choice (urgent when it is no choice), given the
// ids already seen and the time now. Every fresh item is seen, so choosing
// more later does not pop up old ones.
export function fresh(items, choice, seen, now) {
  const mode = CHOICES.includes(choice) ? choice : "urgent";
  const old = new Set(seen);
  const news = items.filter((n) => {
    const at = Date.parse(n.at);
    return !n.read && !old.has(n.id) && Number.isFinite(at) && Math.abs(now - at) <= RECENT;
  });
  const show = news.filter((n) => mode === "all" || (mode === "urgent" && n.severity === "danger"));
  return { seen: [...old, ...news.map((n) => n.id)].slice(-KEEP), show };
}

// summary is one pop-up for items: the notification itself when one, else
// how many, in the tone of the most severe.
export function summary(items, choice) {
  const tone = items.some((n) => n.severity === "danger") ? "danger" : items.some((n) => n.severity === "warning") ? "warning" : "info";
  if (items.length === 1) return { text: items[0].title, tone, item: items[0] };
  const what = choice === "all" ? "new notifications" : "new urgent notifications";
  return { text: `${items.length} ${what}`, tone, item: null };
}
