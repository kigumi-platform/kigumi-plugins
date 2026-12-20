// The time zone pages show times in, and formatters that use it: the zone
// the person chose (the user menu's Time zone, kept by core), else the
// browser's. Pages format every time with it, never with a bare
// Intl.DateTimeFormat, so one page never mixes zones:
//
//   import { formatter, format } from "/_kigumi/ui/time.js";
//   const dtf = formatter({ dateStyle: "medium", timeStyle: "short" });
//   dtf.format(new Date(run.startedAt));
//   format(run.startedAt);   // "Jan 19, 2027, 9:00 AM GMT+1": with the zone
//
// The shell keeps the choice in sync with core and reloads the page when it
// changes, so a formatter made when a module loads stays right.

const KEY = "kigumi.timezone";

const browserZone = () => {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  } catch {
    return "UTC";
  }
};

/** Whether z is a zone this browser knows, such as Asia/Tokyo. */
export const isZone = (z) => {
  if (typeof z !== "string" || !z || /^[+-]/.test(z)) return false;
  try {
    new Intl.DateTimeFormat("en", { timeZone: z });
    return true;
  } catch {
    return false;
  }
};

function stored() {
  try {
    const z = localStorage.getItem(KEY);
    return isZone(z) ? z : "";
  } catch {
    return "";
  }
}

/** The zone the person chose, "" for automatic (the browser's). */
export const chosen = stored();
/** The browser's own zone. */
export const browser = browserZone();
/** The zone pages show times in: chosen, else the browser's. */
export const timeZone = chosen || browser;

const cache = new Map();

/** An Intl.DateTimeFormat for opts in timeZone; the same one for the same opts. */
export function formatter(opts = {}) {
  const key = JSON.stringify(opts);
  let f = cache.get(key);
  if (!f) cache.set(key, (f = new Intl.DateTimeFormat(undefined, { ...opts, timeZone })));
  return f;
}

/** An Intl.DateTimeFormat for opts in zone, such as a schedule's own zone;
 * null when this browser doesn't know the zone. */
export function formatterIn(zone, opts = {}) {
  if (zone === timeZone) return formatter(opts);
  try {
    return new Intl.DateTimeFormat(undefined, { ...opts, timeZone: zone });
  } catch {
    return null;
  }
}

const exact = { year: "numeric", month: "short", day: "numeric", hour: "numeric", minute: "2-digit", timeZoneName: "short" };

/** d (a Date, or what Date reads) as date, time and zone, or opts; "" for no date. */
export function format(d, opts = exact) {
  const t = d instanceof Date ? d : d == null || d === "" ? null : new Date(d);
  return t && !Number.isNaN(t.getTime()) ? formatter(opts).format(t) : "";
}

/** d's date alone, such as "Jan 19, 2027". */
export const formatDate = (d) => format(d, { dateStyle: "medium" });

/** zone's short name at d, such as JST or GMT+1; timeZone's by default. */
export function zoneName(d = new Date(), zone = timeZone) {
  const f = formatterIn(zone, { timeZoneName: "short" });
  return f?.formatToParts(d).find((p) => p.type === "timeZoneName")?.value ?? zone;
}

// parts answers d's wall clock in zone: year, month (1-12), day, hour, minute.
function parts(d, zone) {
  const o = {};
  for (const p of new Intl.DateTimeFormat("en-US", { timeZone: zone, hourCycle: "h23", year: "numeric", month: "numeric", day: "numeric", hour: "numeric", minute: "numeric", second: "numeric" }).formatToParts(d)) {
    if (p.type !== "literal") o[p.type] = +p.value;
  }
  return o;
}

/** d's wall clock in zone (timeZone by default) as a Date whose UTC
 * fields are that clock: for calendar-day math that no summer time moves. */
export function wall(d, zone = timeZone) {
  const p = parts(d, zone);
  return new Date(Date.UTC(p.year, p.month - 1, p.day, p.hour, p.minute, p.second));
}

/** The moment a wall clock (a Date whose UTC fields are it, as wall
 * answers) is in zone. A clock that summer time skips is the moment after
 * the jump; one it repeats, the first. */
export function unwall(w, zone = timeZone) {
  // The zone's offsets a day either side; a change between them is the
  // only one near.
  const off = (t) => wall(new Date(t), zone).getTime() - t;
  const day = 86_400_000;
  const before = off(w.getTime() - day);
  const fits = [before, off(w.getTime() + day)].map((o) => w.getTime() - o).filter((t) => wall(new Date(t), zone).getTime() === w.getTime());
  return new Date(fits.length ? Math.min(...fits) : w.getTime() - before);
}

const pad = (n) => String(n).padStart(2, "0");

/** d as an <input type="datetime-local"> value in timeZone. */
export function toInput(d) {
  const w = wall(d);
  return `${w.getUTCFullYear()}-${pad(w.getUTCMonth() + 1)}-${pad(w.getUTCDate())}T${pad(w.getUTCHours())}:${pad(w.getUTCMinutes())}`;
}

/** An <input type="datetime-local"> value, read in timeZone, as a Date; null when it is not one. */
export function fromInput(v) {
  const m = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})/.exec(v ?? "");
  return m ? unwall(new Date(Date.UTC(+m[1], +m[2] - 1, +m[3], +m[4], +m[5]))) : null;
}

/** Saves the person's choice for this browser: called by the shell, with
 * what core keeps; answers whether the zone pages use changes. */
export function remember(z) {
  const next = isZone(z) ? z : "";
  try {
    if (next) localStorage.setItem(KEY, next);
    else localStorage.removeItem(KEY);
  } catch {}
  return (next || browser) !== timeZone;
}
