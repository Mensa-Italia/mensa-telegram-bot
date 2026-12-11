// Keeps the dashboard live by re-fetching its body. Reloads (to the sign-in page) when the
// session ends.
(function () {
  const root = document.querySelector("[data-src]");
  const live = document.getElementById("live");
  if (!root) return;
  async function refresh() {
    if (document.hidden) return;
    try {
      const res = await fetch(root.dataset.src, { credentials: "same-origin", headers: { "X-Requested-With": "panel" } });
      if (res.status === 401) { location.reload(); return; }
      if (!res.ok) throw new Error(res.status);
      root.innerHTML = await res.text();
      live.classList.remove("stale");
    } catch (e) {
      live.classList.add("stale");
    }
  }
  setInterval(refresh, 15000);
  document.addEventListener("visibilitychange", refresh);
})();
