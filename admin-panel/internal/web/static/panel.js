// Keeps live sections fresh by re-fetching their HTML (any element with data-src).
// Reloads when the session ends (the server answers 401 to these requests).
(function () {
  const roots = document.querySelectorAll("[data-src]");
  if (!roots.length) return;
  async function refresh() {
    if (document.hidden) return;
    for (const root of roots) {
      try {
        const res = await fetch(root.dataset.src, { credentials: "same-origin", headers: { "X-Requested-With": "panel" } });
        if (res.status === 401) { location.reload(); return; }
        if (!res.ok) throw new Error(res.status);
        root.innerHTML = await res.text();
        root.classList.remove("stale");
      } catch (e) {
        root.classList.add("stale");
      }
    }
  }
  const period = Number(document.body.dataset.refresh || 0) || (document.getElementById("progress") ? 2000 : 15000);
  setInterval(refresh, period);
  document.addEventListener("visibilitychange", refresh);
})();
