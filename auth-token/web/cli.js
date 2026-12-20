// The page that signs a command-line tool in (cli-login.v1): with
// data-login a loopback login, opened by the tool in this browser; with
// data-device a device login, found by the code the person enters. Either
// way the person sees who asks and for what, and approves or denies.
import { formatter } from "/_kigumi/ui/time.js";

await customElements.whenDefined("kigumi-shell");
const shell = document.querySelector("kigumi-shell");
const app = document.getElementById("app");
const $ = (id) => document.getElementById(id);
const PREFIX = app.dataset.prefix;
const DEVICE = app.dataset.device === "true";
const API = "/api" + PREFIX + "/cli";

const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
const dtf = formatter({ dateStyle: "medium", timeStyle: "short" });
const df = formatter({ dateStyle: "medium" });

function el(tag, attrs = {}, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) if (v != null) n.setAttribute(k, v);
  n.append(...kids.filter((k) => k != null));
  return n;
}

function relative(d) {
  const s = (d.getTime() - Date.now()) / 1000;
  if (Math.abs(s) < 60) return "Just now";
  if (Math.abs(s) < 3600) return rtf.format(Math.round(s / 60), "minute");
  return dtf.format(d);
}

async function api(method, path, body) {
  const init = { method, headers: { Accept: "application/json" }, credentials: "same-origin" };
  if (body !== undefined) {
    init.headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(body);
  }
  const res = await fetch(API + path, init);
  let data = null;
  try { data = await res.json(); } catch { /* not JSON */ }
  return { status: res.status, body: data };
}

const isPath = (p) => typeof p === "string" && p.startsWith("/") && !p.startsWith("//");

// signIn sends someone not signed in to the sign-in page, back here after.
async function signIn(next) {
  try {
    const me = await (await fetch("/_kigumi/me", { headers: { Accept: "application/json" } })).json();
    if (isPath(me.login)) {
      const sep = me.login.includes("?") ? "&" : "?";
      location.assign(me.login + sep + "next=" + encodeURIComponent(next));
      return true;
    }
  } catch { /* fall through to the message */ }
  return false;
}

async function reauth(next) {
  const ok = await shell.confirm({
    title: "Confirm it's you",
    message: "To sign in a command-line tool, sign in again first. You'll come back here afterwards.",
    confirm: "Sign in again",
  });
  if (ok) location.assign("/_kigumi/reauth?next=" + encodeURIComponent(next));
}

// show puts a message in place of the form and the card.
function show(text, tone) {
  $("approval").hidden = true;
  const form = $("code-form");
  if (form && tone !== "error") form.hidden = true;
  const status = $("status");
  status.hidden = !text;
  status.textContent = text;
  status.className = (tone === "error" ? "k-error" : "k-muted") + " cli-lede";
}

// MESSAGES say why a login cannot be answered, by error code: a title
// and what to do now.
const MESSAGES = {
  not_found: ["Sign-in request not found", "It doesn't exist or expired a while ago. Run the command again."],
  expired: ["Sign-in request expired", "It wasn't approved in time. Run the command again."],
  answered: ["Already answered", "This request was already authorized or denied. Run the command again if you need to."],
};

// failed shows why the login cannot go on, in place of the form and card.
function failed(r) {
  const code = r.body?.error?.code;
  const [title, text] = MESSAGES[code] || ["Something went wrong", String(r.body?.error?.message || "The request failed (HTTP " + r.status + ").") + " Try again."];
  result("error", title, text);
}

// RESULTS are what the page says once a login is done, by outcome: the
// ones a loopback tool sends the browser back with as ?result= (Go
// cliResults), and pending, while the browser goes to the tool.
const RESULTS = {
  "signed-in": ["ok", "You're signed in", "You can close this tab and return to your terminal."],
  denied: ["denied", "Request denied", "Nothing was signed in. You can close this tab."],
  failed: ["error", "Sign-in not finished", "Check your terminal for details."],
};
const TONES = { ok: ["k-tone-ok", "check"], denied: ["k-tone-danger", "x"], error: ["k-tone-warning", "alert"], pending: ["k-tone-info", "terminal"] };

const PLUGIN_ALL = "Every plugin", PLUGIN_CORE = "Core API";
const FULL_WARNING = "This token can do everything you can do in kigumi, in every plugin. Authorize only if this tool really needs it.";

// pluginName says which plugin a scope names, in words.
const pluginName = (p) => p === "*" ? PLUGIN_ALL : p === "core" ? PLUGIN_CORE : String(p);

// plugins answers the plugins a token may be limited to, as the New token
// form offers them: those with an API, kigumi's own, and every other.
async function plugins() {
  const apis = await fetch("/_kigumi/apis", { headers: { Accept: "application/json" } }).then((r) => r.ok ? r.json() : null).catch(() => null);
  if (!Array.isArray(apis?.items)) return null;
  const names = new Map();
  for (const d of apis.items) {
    if (typeof d.plugin !== "string" || d.group === "core" || d.base === "/api" + PREFIX) continue;
    if (!names.has(d.plugin) || d.group === "plugin") names.set(d.plugin, String(d.title || d.plugin));
  }
  const rows = [...names].sort((a, b) => a[1].localeCompare(b[1]));
  rows.push(["core", PLUGIN_CORE, "Your sign-in sessions"], ["*", "Everything else", "Plugins not listed here, and any added later"]);
  return rows;
}

// accessForm lets the person narrow what the tool asked for, never widen
// it: untick scopes or turn write into read, narrow full access to read
// only or to chosen plugins, and untick permissions. Its chosen() answers
// the approval's scopes and permissions, or a message when nothing is left.
function accessForm(scopes, perms) {
  const box = el("div", { class: "access" });
  let chooseScopes;
  if (scopes.length) {
    const rows = scopes.map((sc) => {
      const [plugin, level] = String(sc).split(":");
      const tick = el("input", { type: "checkbox", checked: "", "aria-label": "Allow " + pluginName(plugin) });
      const select = level === "write"
        ? el("select", { "aria-label": "Access to " + pluginName(plugin) }, el("option", { value: "write" }, "Read and change"), el("option", { value: "read" }, "Read only"))
        : null;
      const name = el("span", {}, pluginName(plugin));
      return { plugin, tick, select, name, row: el("label", { class: "check" }, tick, " ", name, " ", select || el("span", { class: "k-muted" }, "read only")) };
    });
    box.append(el("p", {}, "It asks to call:"), ...rows.map((r) => r.row));
    // A plugin's title, once known, as New token names it, with its id.
    plugins().then((list) => {
      const titles = new Map((list || []).map(([id, title]) => [id, title]));
      for (const r of rows) {
        const title = titles.get(r.plugin);
        if (title && r.plugin !== "*" && r.plugin !== "core" && title !== r.plugin) r.name.replaceChildren(title + " ", el("code", { class: "k-muted" }, r.plugin));
      }
    });
    chooseScopes = () => {
      const chosen = rows.filter((r) => r.tick.checked).map((r) => r.plugin + ":" + (r.select ? r.select.value : "read"));
      return chosen.length ? chosen : "Leave at least one plugin ticked, or deny.";
    };
  } else {
    const choice = (value, label, note) => el("label", { class: "check" },
      el("input", { type: "radio", name: "access", value, ...(value === "full" ? { checked: "" } : {}) }), " " + label, el("span", { class: "k-muted" }, note));
    const custom = el("table", { class: "k-middle", hidden: "" }, el("tbody", {}, el("tr", {}, el("td", { class: "k-muted" }, "Loading…"))));
    box.append(el("div", { class: "k-banner k-tone-danger cli-warn", role: "note" }, icon("alert"), el("span", {}, el("strong", {}, "Full access. "), FULL_WARNING)),
      choice("full", "Full access", " — as asked"),
      choice("read", "Read only", " — can look things up but not change anything"),
      choice("custom", "Chosen plugins", " — only the plugins you pick"),
      custom);
    let loaded = false;
    box.addEventListener("change", async (e) => {
      if (e.target.name !== "access") return;
      custom.hidden = e.target.value !== "custom";
      if (custom.hidden || loaded) return;
      loaded = true;
      const rows = await plugins();
      if (!rows) { loaded = false; custom.tBodies[0].replaceChildren(el("tr", {}, el("td", { class: "k-muted" }, "Couldn't load the plugins. Pick it again to retry."))); return; }
      custom.tBodies[0].replaceChildren(...rows.map(([name, title, note]) => el("tr", {},
        el("td", {}, title, el("span", { class: "k-meta" }, note || name)),
        el("td", {}, el("select", { "data-plugin": name, "aria-label": "Access to " + title },
          el("option", { value: "" }, "None"), el("option", { value: "read" }, "Read"), el("option", { value: "write" }, "Read and change"))))));
    });
    chooseScopes = () => {
      const v = box.querySelector("input[name=access]:checked")?.value;
      if (v === "read") return ["*:read"];
      if (v !== "custom") return null;
      const chosen = [...custom.querySelectorAll("select[data-plugin]")].filter((s) => s.value).map((s) => s.dataset.plugin + ":" + s.value);
      return chosen.length ? chosen : "Pick at least one plugin, or choose another access.";
    };
  }
  let choosePerms = () => null;
  if (perms.length) {
    const ticks = perms.map((p) => el("input", { type: "checkbox", checked: "", value: String(p) }));
    box.append(el("p", {}, "Only these permissions:"), ...ticks.map((t) => el("label", { class: "check" }, t, " ", el("code", {}, t.value))));
    choosePerms = () => {
      const chosen = ticks.filter((t) => t.checked).map((t) => t.value);
      return chosen.length ? chosen : "Leave at least one permission ticked, or deny. An empty list would allow them all.";
    };
  }
  box.chosen = () => {
    const out = {};
    const sc = chooseScopes(), ps = choosePerms();
    for (const v of [sc, ps]) if (typeof v === "string") return v;
    if (sc) out.scopes = sc;
    if (ps) out.permissions = ps;
    return out;
  };
  return box;
}

// lifetimeField lets the person shorten how long the token lasts, never
// lengthen it.
function lifetimeField(days) {
  const input = el("input", { type: "number", min: "1", max: String(days), value: String(days), "aria-label": "Days the token lasts", class: "k-small" });
  const until = el("span", { class: "k-muted" });
  const update = () => {
    const n = Math.min(days, Math.max(1, Math.floor(Number(input.value)) || days));
    until.textContent = (n === 1 ? " day" : " days") + ", until " + df.format(new Date(Date.now() + n * 86400000));
    return n;
  };
  input.addEventListener("input", update);
  update();
  const box = el("span", {}, input, until);
  box.days = update;
  return box;
}

// CODE_LETTERS are the letters of user codes (cli.go's userCodeLetters),
// CODE_LEN how many a code has.
const CODE_LETTERS = "BCDFGHJKLMNPQRSTVWXZ";
const CODE_LEN = 8;

// cleanCode is s as code letters only, in capitals, at most CODE_LEN.
function cleanCode(s) {
  return [...String(s).toUpperCase()].filter((c) => CODE_LETTERS.includes(c)).join("").slice(0, CODE_LEN);
}

// shownCode is letters as the terminal shows them: XXXX-XXXX.
function shownCode(letters) {
  return letters.length > 4 ? letters.slice(0, 4) + "-" + letters.slice(4) : letters;
}

// codeBoxes draws a code as a box per letter, in two groups of four as the
// terminal shows it: read-only, to compare with the terminal, or editable,
// each box taking one letter and a paste filling them all. onChange gets
// the letters typed so far.
function codeBoxes(letters, editable, onChange) {
  const wrap = el("div", { class: "codebox", role: "group", "aria-label": editable ? "Code, " + CODE_LEN + " letters" : "Code " + shownCode(letters) });
  const boxes = [];
  for (let i = 0; i < CODE_LEN; i++) {
    if (i === 4) wrap.append(el("span", { class: "codebox-dash", "aria-hidden": "true" }, "–"));
    const b = editable
      ? el("input", { class: "codebox-box", maxlength: "1", autocomplete: "off", autocapitalize: "characters", spellcheck: "false", "aria-label": "Letter " + (i + 1) + " of " + CODE_LEN })
      : el("span", { class: "codebox-box", "aria-hidden": "true" }, letters[i] || "");
    if (editable) b.value = letters[i] || "";
    boxes.push(b);
    wrap.append(b);
  }
  if (!editable) return wrap;
  const value = () => boxes.map((b) => b.value).join("");
  // fill spreads the code letters of text over the boxes from box i on.
  const fill = (i, text) => {
    for (const c of cleanCode(text)) {
      if (i >= CODE_LEN) break;
      boxes[i++].value = c;
    }
    boxes[Math.min(i, CODE_LEN - 1)].focus();
    onChange(value());
  };
  boxes.forEach((b, i) => {
    b.addEventListener("focus", () => b.select());
    b.addEventListener("input", () => {
      const typed = b.value;
      b.value = "";
      fill(i, typed);
    });
    // A whole code pasted anywhere fills every box; part of one, from here.
    b.addEventListener("paste", (e) => {
      e.preventDefault();
      const text = e.clipboardData.getData("text");
      fill(cleanCode(text).length === CODE_LEN ? 0 : i, text);
    });
    b.addEventListener("keydown", (e) => {
      if (e.key === "Backspace" && !b.value && i > 0) {
        boxes[i - 1].value = "";
        boxes[i - 1].focus();
        onChange(value());
      } else if (e.key === "ArrowLeft" && i > 0) boxes[i - 1].focus();
      else if (e.key === "ArrowRight" && i < CODE_LEN - 1) boxes[i + 1].focus();
      else return;
      e.preventDefault();
    });
  });
  wrap.focusFirst = () => (boxes.find((b) => !b.value) || boxes[CODE_LEN - 1]).focus();
  return wrap;
}

// codeEntry sets the code form up. A whole code given, such as from the
// link the terminal shows, is shown read-only, to check against the
// terminal, with a button to copy it and one to enter another; else the
// person types it into boxes. Either way the form's code field holds it
// as the terminal shows it, and Continue waits for a whole code.
function codeEntry(form) {
  const lede = $("code-lede"), go = $("code-continue"), copy = $("code-copy"), other = $("code-other");
  const set = (letters) => {
    form.elements.code.value = $("code-text").textContent = shownCode(letters);
    go.disabled = letters.length !== CODE_LEN;
  };
  const edit = (letters) => {
    const boxes = codeBoxes(letters, true, set);
    $("code-boxes").replaceChildren(boxes);
    copy.hidden = other.hidden = true;
    $("code-help").hidden = false;
    lede.textContent = "Enter the code your terminal shows to sign that tool in as you.";
    set(letters);
    boxes.focusFirst();
  };
  const given = cleanCode(form.elements.code.value);
  if (given.length !== CODE_LEN) { edit(given); return; }
  $("code-boxes").replaceChildren(codeBoxes(given, false));
  copy.hidden = other.hidden = false;
  // The code came with the link: how to get one is beside the point.
  $("code-help").hidden = true;
  lede.textContent = "Check that this is the code your terminal shows, then continue.";
  other.addEventListener("click", () => {
    // The link's code is dropped from the address too, so a reload does
    // not bring it back.
    history.replaceState(null, "", location.pathname);
    edit("");
  }, { once: true });
  set(given);
  go.focus();
}

// next is where to come back to after signing in, with the code entered.
function next() {
  if (!DEVICE) return location.pathname + location.search;
  // With continue=1, coming back goes straight on to the request.
  const code = $("code-form").elements.code.value.trim();
  return location.pathname + (code ? "?code=" + encodeURIComponent(code) + "&continue=1" : "");
}

// me is the person signed in, as the shell knows them, once known: the
// page says whom a tool signs in as.
let me = null;
shell.user.then((u) => {
  me = u || null;
  if (!me?.name) return;
  $("as-name").textContent = String(me.name);
  // Not once the page says how it ended, or that it cannot go on.
  $("as").hidden = !$("done").hidden || !!$("no-signin") || !!$("no-device");
}).catch(() => {});

let ticking = 0;

// countdown shows how long is left to answer, by the second; at the end
// the request has expired, and the card says so.
function countdown(end) {
  clearInterval(ticking);
  const text = $("countdown-text");
  const tick = () => {
    const left = Math.max(0, Math.round((end.getTime() - Date.now()) / 1000));
    if (!Number.isFinite(left)) { $("countdown").hidden = true; return; }
    text.textContent = "Expires in " + Math.floor(left / 60) + ":" + String(left % 60).padStart(2, "0");
    $("countdown").className = "k-badge cli-countdown " + (left < 60 ? "k-tone-warning" : "");
    if (left === 0) {
      clearInterval(ticking);
      failed({ status: 410, body: { error: { code: "expired" } } });
    }
  };
  tick();
  ticking = setInterval(tick, 1000);
}

// result shows how the login ended, or that it is ending, in place of
// the form and card: an icon of the kind (TONES), what happened and what
// to do now.
function result(kind, title, text) {
  clearInterval(ticking);
  const done = $("done"), [tone, name] = TONES[kind];
  done.classList.remove(...Object.values(TONES).map((t) => t[0]));
  done.classList.add(tone);
  $("done-icon").replaceChildren(icon(name));
  $("done-title").textContent = title;
  $("done-text").textContent = text;
  show("");
  $("code-form")?.setAttribute("hidden", "");
  for (const id of ["as", "lede", "code-lede"]) if ($(id)) $(id).hidden = true;
  done.hidden = false;
}

// icon is an icon of the shell's sprite.
function icon(name) {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("class", "cli-svg");
  svg.setAttribute("aria-hidden", "true");
  const use = document.createElementNS("http://www.w3.org/2000/svg", "use");
  use.setAttribute("href", "/_kigumi/ui/icons.svg#i-" + name);
  svg.append(use);
  return svg;
}

// card shows a login for the person to authorize or deny.
function card(it) {
  if ($("code-lede")) $("code-lede").textContent = "Check who is asking and for what, then authorize or deny.";
  const flow = it.flow === "device" ? "Device code" : "Browser";
  // As the token will be named: the tool and the machine it runs on.
  $("client").textContent = String(it.client?.name || "A tool") + " on " + String(it.client?.host || "an unknown machine");
  $("flow").textContent = flow;
  // A device login shows its code again, to compare with the terminal.
  const code = DEVICE ? cleanCode($("code-form")?.elements.code.value || "") : "";
  $("code-row").hidden = !code;
  if (code) $("code-dd").replaceChildren(codeBoxes(code, false));
  if (me?.name) $("client-sub").textContent = "wants to sign in as " + String(me.name);
  countdown(new Date(it.expires));
  // The User-Agent is the tool's own say, such as kigumi/1.4.0
  // (linux/amd64): shown as text, never as markup.
  const ua = String(it.from?.userAgent || "").replace(/[\u0000-\u001f\u007f]/g, "").trim().slice(0, 120);
  $("agent").textContent = ua || "Unknown";
  // The address is a hint: a device sign-in from another machine differs.
  const ip = it.from?.ip ? String(it.from.ip) : "";
  let hint = null;
  if (ip && it.sameAddress) hint = el("span", { class: "k-badge k-tone-ok" }, "same address as you");
  else if (ip && it.yourIp) hint = el("span", { class: "k-badge k-tone-warning" }, "different from your address (" + String(it.yourIp) + ")");
  $("from").replaceChildren(ip || "Unknown", hint ? " " : "", hint || "");
  const started = new Date(it.created);
  $("started").replaceChildren(el("time", { datetime: started.toISOString(), title: dtf.format(started) }, relative(started)));
  const form = accessForm(Array.isArray(it.scopes) ? it.scopes : [], Array.isArray(it.permissions) ? it.permissions : []);
  $("access").replaceChildren(form);
  const days = Math.max(1, Math.min(Number(it.expiresInDays) || 1, Number(it.maxLifetimeDays) || Infinity));
  const lifetime = lifetimeField(days);
  $("lifetime").replaceChildren(lifetime);
  const old = it.replaces;
  $("replaces").hidden = !old;
  if (old) {
    $("replaces-text").textContent = "This replaces your sign-in on " + String(it.client?.host || "this machine") + " from " + df.format(new Date(old.created)) + ".";
  }
  show("");
  $("approval").hidden = false;
  $("approve").onclick = () => {
    const chosen = form.chosen();
    if (typeof chosen === "string") { shell.notify(chosen, "error"); return; }
    const n = lifetime.days();
    if (n !== Number(it.expiresInDays)) chosen.expiresInDays = n;
    answer(it, "approve", chosen);
  };
  $("deny").onclick = () => answer(it, "deny");
  // No button has the focus, so a stray Enter or Space decides nothing:
  // the title has it, read first by a screen reader, and the card opens at
  // its top, so the person reads who asks before the buttons.
  $("client").setAttribute("tabindex", "-1");
  $("client").focus({ preventScroll: true });
  window.scrollTo({ top: 0 });
}

// loopback reports whether u is where a loopback login may send the
// browser; the server checked it when the login started.
function loopback(u) {
  try {
    const url = new URL(u);
    return url.protocol === "http:" && ["127.0.0.1", "[::1]", "localhost"].includes(url.hostname) && url.port !== "";
  } catch { return false; }
}

let busy = false;

async function answer(it, action, body) {
  if (busy) return;
  busy = true;
  const r = await api("POST", "/" + encodeURIComponent(it.id) + "/" + action, body && Object.keys(body).length ? body : undefined);
  busy = false;
  if (r.status === 403 && r.body?.error?.code === "recent_sign_in_required") { reauth(next()); return; }
  // What cannot be approved as chosen: the card stays, to choose again.
  if (r.status === 400 || (r.status === 409 && r.body?.error?.code === "too_many_tokens")) {
    shell.notify(String(r.body.error.message), "error");
    return;
  }
  if (r.status !== 200) { failed(r); return; }
  const approved = action === "approve";
  // A loopback tool gets the answer through this browser, then sends it
  // back here with the outcome (?result=), once it holds its token or
  // knows why not.
  if (it.flow !== "device" && loopback(r.body?.redirect)) {
    result("pending", approved ? "Finishing sign-in" : "Telling the tool", "Sending the result to the tool on this computer…");
    location.assign(r.body.redirect);
    return;
  }
  if (approved) result(...RESULTS["signed-in"]);
  else result(...RESULTS.denied);
}

// loadLogin shows the loopback login the tool opened this page for.
async function loadLogin() {
  const id = app.dataset.login;
  if (!id) { result("error", "No sign-in request", "Open this page from the link that kigumi login shows. Run the command again."); return; }
  const r = await api("GET", "/" + encodeURIComponent(id));
  if (r.status === 401 && await signIn(next())) return;
  if (r.status !== 200) { failed(r); return; }
  card(r.body);
}

// lookup finds the device login of the code entered.
async function lookup(e) {
  e?.preventDefault();
  const code = $("code-form").elements.code.value.trim();
  if (!code) return;
  const r = await api("POST", "/lookup", { userCode: code });
  if (r.status === 401 && await signIn(next())) return;
  if (r.status === 404) { show("No sign-in is waiting for that code. Check it and try again.", "error"); return; }
  if (r.status !== 200) { failed(r); return; }
  $("code-form").hidden = true;
  card(r.body);
}

if (RESULTS[app.dataset.result]) {
  // The loopback tool, done, sent the browser back with the outcome.
  result(...RESULTS[app.dataset.result]);
} else if (app.dataset.noSignin === "true" || (DEVICE && !$("code-form"))) {
  // The person may not sign tools in, or device sign-in is turned off:
  // the page says so.
} else if (DEVICE) {
  const form = $("code-form");
  form.addEventListener("submit", lookup);
  codeEntry(form);
  // Back from signing in (again) with the code: on to the request, as
  // before leaving. It only shows the request; authorizing is a click.
  const params = new URLSearchParams(location.search);
  if (params.get("continue") === "1") {
    params.delete("continue");
    history.replaceState(null, "", location.pathname + (params.size ? "?" + params : ""));
    if (!$("code-continue").disabled) lookup();
  }
} else {
  loadLogin();
}
