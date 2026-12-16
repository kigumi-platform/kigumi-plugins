// The kit's code highlighting for what pages show as data: JSON and YAML.
// Tokens go in spans of the kit's highlight groups (.k-hl-*), which kit.css
// colours in both themes; text is always set as text, never as markup, so
// it is safe for any content, and the spans are plain markup that an entity
// page's sandboxed extension may draw.
//
//   import { highlight } from "/_kigumi/ui/highlight.js";
//   code.replaceChildren(highlight(JSON.stringify(value, null, 2), "json"));
//
// shell.js highlights every <code data-k-highlight="json|yaml"> of a page
// once it loads, for server-rendered pages.

// MAX is the most code highlighted at once; more is shown plain.
export const MAX = 128 * 1024;

export const LANGUAGES = ["json", "yaml"];

const JSON_TOKEN = /("(?:[^"\\\n]|\\.)*")(\s*:)?|(-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?)\b|\b(true|false|null)\b/g;

// tokens splits code into [group, text] pairs, group "" for plain text.
// Code of another language, or longer than MAX, is one plain token.
export function tokens(code, lang) {
  if (typeof code !== "string") return [];
  if (!LANGUAGES.includes(lang) || code.length > MAX) return [["", code]];
  return lang === "json" ? jsonTokens(code) : yamlTokens(code);
}

function jsonTokens(code) {
  const out = [];
  let at = 0;
  for (const m of code.matchAll(JSON_TOKEN)) {
    if (m.index > at) out.push(["", code.slice(at, m.index)]);
    if (m[1] !== undefined) {
      out.push([m[2] ? "attribute" : "string", m[1]]);
      if (m[2]) out.push(["", m[2]]);
    } else if (m[3] !== undefined) {
      out.push(["number", m[3]]);
    } else {
      out.push(["constant", m[4]]);
    }
    at = m.index + m[0].length;
  }
  if (at < code.length) out.push(["", code.slice(at)]);
  return merge(out);
}

// A YAML line: indent, a list dash, a key, then a value and a comment. It is
// a reading for colour, not a parser: what it does not know stays plain.
const YAML_KEY = /^(\s*(?:-\s+)*)((?:"(?:[^"\\]|\\.)*"|'[^']*'|[^\s#:"'][^:#]*?))(:)(?=\s|$)/;
const YAML_SCALAR = /^(\s*)("(?:[^"\\]|\\.)*"|'(?:[^']|'')*'|-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?|true|false|null|~)(\s*)$/;

function yamlTokens(code) {
  const out = [];
  const lines = code.split(/(?<=\n)/);
  for (const full of lines) {
    const nl = full.endsWith("\n") ? "\n" : "";
    let line = nl ? full.slice(0, -1) : full;
    // A comment: # at the start or after a space, outside quotes.
    let comment = "";
    const c = commentAt(line);
    if (c >= 0) {
      comment = line.slice(c);
      line = line.slice(0, c);
    }
    if (/^\s*(---|\.\.\.)\s*$/.test(line)) {
      out.push(["keyword", line]);
    } else {
      const k = YAML_KEY.exec(line);
      let rest = line;
      if (k) {
        out.push(["", k[1]], ["attribute", k[2]], ["", k[3]]);
        rest = line.slice(k[0].length);
      } else {
        const dash = /^(\s*(?:-\s+)*)/.exec(line)[0];
        out.push(["", dash]);
        rest = line.slice(dash.length);
      }
      out.push(...scalar(rest));
    }
    if (comment) out.push(["comment", comment]);
    if (nl) out.push(["", nl]);
  }
  return merge(out);
}

// A plain value, such as kigumi/v1, is a string too; flow collections, block
// markers, anchors, aliases and tags stay plain.
const YAML_PLAIN = /^(\s*)([^\s{[|>&*!%@`][^]*?)(\s*)$/;

function scalar(text) {
  const m = YAML_SCALAR.exec(text);
  if (!m) {
    const p = YAML_PLAIN.exec(text);
    return p ? [["", p[1]], ["string", p[2]], ["", p[3]]] : [["", text]];
  }
  const v = m[2];
  const group = v.startsWith('"') || v.startsWith("'") ? "string" : /^-?\d/.test(v) ? "number" : "constant";
  return [["", m[1]], [group, v], ["", m[3]]];
}

function commentAt(line) {
  let quote = "";
  for (let i = 0; i < line.length; i++) {
    const ch = line[i];
    if (quote) {
      if (ch === "\\" && quote === '"') i++;
      else if (ch === quote) quote = "";
    } else if (ch === '"' || ch === "'") {
      quote = ch;
    } else if (ch === "#" && (i === 0 || /\s/.test(line[i - 1]))) {
      return i;
    }
  }
  return -1;
}

// merge joins neighbours of one group and drops empty tokens.
function merge(list) {
  const out = [];
  for (const [g, t] of list) {
    if (!t) continue;
    const last = out.at(-1);
    if (last && last[0] === g) last[1] += t;
    else out.push([g, t]);
  }
  return out;
}

// highlight answers code as a DocumentFragment of text and spans.
export function highlight(code, lang) {
  const frag = document.createDocumentFragment();
  for (const [group, text] of tokens(code, lang)) {
    if (!group) {
      frag.append(text);
      continue;
    }
    const span = document.createElement("span");
    span.className = `k-hl-${group}`;
    span.textContent = text;
    frag.append(span);
  }
  return frag;
}

// highlightAll highlights each <code data-k-highlight="json|yaml"> in root
// that is not highlighted yet.
export function highlightAll(root = document) {
  for (const code of root.querySelectorAll("code[data-k-highlight]:not([data-k-highlighted])")) {
    code.replaceChildren(highlight(code.textContent, code.dataset.kHighlight));
    code.setAttribute("data-k-highlighted", "");
  }
}
