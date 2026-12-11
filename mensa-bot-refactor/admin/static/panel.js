// Keeps the dashboard live by re-fetching its body. Stops when the session ends.
(function () {
  const root = document.querySelector("[data-src]");
  const live = document.getElementById("live");
  if (!root) return;
  async function refresh() {
    if (document.hidden) return;
    try {
      const res = await fetch(root.dataset.src, { credentials: "same-origin" });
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
