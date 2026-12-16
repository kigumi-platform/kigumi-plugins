// What URLs the kit mode's copy of an extension keeps (./kit.js): the
// page draws them, so they must not lead it anywhere unsafe.

// SPRITE is the shell's icon sprite, which a <use> may draw from: a fixed
// file of this site, so an extension can show the shell's icons.
const SPRITE = /^\/_kigumi\/ui\/icons\.svg#i-[a-z0-9-]+$/;

// safeURL is value when it may stand in an URL attribute of tag, else null:
// a relative URL, http(s), mailto or tel; a raster image as data for src;
// for <use>, a fragment or one of the shell's icons.
export function safeURL(name, value, tag) {
  const v = String(value).trim();
  if (tag === "use") return v.startsWith("#") || SPRITE.test(v) ? v : null;
  if (/^[a-z][a-z0-9+.-]*:/i.test(v)) {
    if (/^(https?|mailto|tel):/i.test(v)) return v;
    if (name === "src" && /^data:image\/(png|gif|jpeg|webp|avif)[;,]/i.test(v)) return v;
    return null;
  }
  return v.startsWith("//") || v.startsWith("\\") ? null : v;
}
