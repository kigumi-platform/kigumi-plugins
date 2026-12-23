// A run's waits: the steps it waits at for a person, such as an approval
// gate, as its engine has them (workflow.v1's Wait). The engine keeps the
// wait; deciding one hands the decision to the engine, which checks the
// user again, records it in the audit trail and approves or rejects it.
// Used by the run's dialog and the Runs tab's rows.

import { el } from "./form.js";

const maxReason = 500;

// decideWait approves or rejects run r's wait at step, as the user, for
// the entity the run is seen through, and answers the run as it is now.
export async function decideWait(k, r, step, body) {
  const res = await k.fetch(`/runs/${encodeURIComponent(r.engine)}/${encodeURIComponent(r.id)}/waits/${encodeURIComponent(step)}`, {
    method: "POST",
    headers: { "Content-Type": "application/json", Accept: "application/json" },
    body: JSON.stringify({ entity: k.entityRef, ...body }),
  });
  const ans = await res.json().catch(() => null);
  if (!res.ok) throw new Error(ans?.error?.message ?? `HTTP ${res.status}`);
  return ans;
}

// decidable is the first of run r's waits the user can decide, if any.
export const decidable = (r) => (r.waits ?? []).find((w) => w.canDecide);

// waitPanel shows wait w of run r: what is asked, what to review, and for
// who can decide, the values approving asks for, a reason and Approve and
// Reject. done(run) follows a decision, with the run as it is now.
export function waitPanel(k, r, w, done) {
  const error = el("p", { className: "k-error", role: "alert", hidden: true });
  const fail = (text) => { error.textContent = text; error.hidden = !text; };
  const inputs = (w.inputs ?? []).map((i) => ({
    name: i.name,
    required: Boolean(i.required),
    box: el("input", { type: "text", required: Boolean(i.required), "aria-label": i.name, maxLength: 1000 }),
  }));
  const reason = el("input", { type: "text", maxLength: maxReason, placeholder: "Reason (optional)", "aria-label": "Reason" });
  const decisions = new Set(w.decisions ?? []);
  async function decide(decision) {
    fail("");
    const body = { decision };
    if (decision === "approve" && inputs.length) {
      const missing = inputs.filter((i) => i.required && !i.box.value.trim());
      if (missing.length) {
        fail(`Fill in ${missing.map((i) => i.name).join(", ")} to approve.`);
        missing[0].box.focus();
        return;
      }
      body.inputs = Object.fromEntries(inputs.filter((i) => i.box.value.trim()).map((i) => [i.name, i.box.value.trim()]));
    }
    if (reason.value.trim()) body.reason = reason.value.trim();
    for (const b of buttons) b.disabled = true;
    try {
      done(await decideWait(k, r, w.step, body));
      k.notify?.(decision === "approve" ? `Approved: ${r.title}` : `Rejected: ${r.title}`, { tone: "ok" });
    } catch (err) {
      fail(`Couldn't ${decision} it: ${err.message}.`);
      for (const b of buttons) b.disabled = false;
    }
  }
  const buttons = [];
  if (w.canDecide) {
    if (decisions.has("approve")) {
      const b = el("button", { type: "button", className: "k-small" }, "Approve");
      b.addEventListener("click", () => decide("approve"));
      buttons.push(b);
    }
    if (decisions.has("reject")) {
      const b = el("button", { type: "button", className: "k-small secondary" }, "Reject");
      b.addEventListener("click", () => decide("reject"));
      buttons.push(b);
    }
  }
  const review = w.review
    ? el("details", { open: true }, el("summary", {}, w.review.name ? `Review ${w.review.name}` : "Review"),
      el("pre", { className: "wf-review" }, w.review.value), w.review.truncated ? el("p", { className: "k-muted" }, "Cut short: read the rest in the step's logs.") : null)
    : null;
  return el("section", { className: "k-banner k-tone-warning wf-wait", "aria-label": `Waiting at ${w.title || w.step}` },
    el("p", {}, el("strong", {}, `Waiting for approval at ${w.title || w.step}`), w.prompt ? `: ${w.prompt}` : null),
    review,
    w.canDecide && inputs.length ? el("div", { className: "k-form" }, ...inputs.map((i) => el("label", {}, i.required ? `${i.name} (required)` : i.name, i.box))) : null,
    w.canDecide
      ? el("div", { className: "k-toolbar" }, reason, ...buttons)
      : el("p", { className: "k-muted" }, "You don't have permission to approve or reject it."),
    error);
}
