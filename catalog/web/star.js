// The entity page's Star button stars and unstars the entity for the user
// (the plugin's API, /api<mount>/stars/...): aria-pressed and its label say
// which it is. The page draws it as it was when served; a change the API
// refuses leaves it so and says why.

const TITLES = {
  true: "Starred: click to unstar",
  false: "Star to show it first in pickers and under Starred",
};

// set draws button as starred, or not.
function set(button, starred) {
  button.setAttribute("aria-pressed", String(starred));
  button.title = TITLES[starred];
  button.querySelector("span").textContent = starred ? "Starred" : "Star";
}

async function toggle(button) {
  const starred = button.getAttribute("aria-pressed") !== "true";
  button.disabled = true;
  try {
    const res = await fetch(button.dataset.kStar, { method: starred ? "PUT" : "DELETE", credentials: "same-origin", headers: { Accept: "application/json" } });
    if (!res.ok) {
      const body = await res.json().catch(() => null);
      throw new Error(body?.error?.message || `status ${res.status}`);
    }
    set(button, starred);
  } catch (err) {
    document.querySelector("kigumi-shell")?.notify?.(`Couldn't ${starred ? "star" : "unstar"}: ${err.message}`, "error");
  } finally {
    button.disabled = false;
    button.focus();
  }
}

for (const button of document.querySelectorAll("button[data-k-star]")) {
  button.addEventListener("click", () => toggle(button));
}
