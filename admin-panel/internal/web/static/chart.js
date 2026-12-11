// Crosshair + tooltip for the server-rendered line charts. The whole plot is the hit target
// and the crosshair snaps to the nearest day; labels go in with textContent only.
(function () {
  for (const fig of document.querySelectorAll("figure[data-points]")) {
    const pts = JSON.parse(fig.dataset.points || "[]");
    const svg = fig.querySelector("svg");
    if (!svg || pts.length < 2) continue;
    const hit = svg.querySelector(".hit");
    const cross = svg.querySelector(".crosshair");
    const dot = svg.querySelector(".hoverdot");
    const tip = fig.querySelector(".tooltip");
    const unit = fig.dataset.unit || "";

    function show(clientX) {
      const box = svg.getBoundingClientRect();
      const vx = (clientX - box.left) * (svg.viewBox.baseVal.width / box.width);
      let best = pts[0];
      for (const p of pts) if (Math.abs(p[0] - vx) < Math.abs(best[0] - vx)) best = p;
      cross.setAttribute("x1", best[0]); cross.setAttribute("x2", best[0]);
      dot.setAttribute("cx", best[0]); dot.setAttribute("cy", best[1]);
      cross.setAttribute("visibility", "visible"); dot.setAttribute("visibility", "visible");
      tip.querySelector(".tv").textContent = best[3].toLocaleString();
      tip.querySelector(".tu").textContent = unit;
      tip.querySelector(".td").textContent = best[2];
      tip.hidden = false;
      const scale = box.width / svg.viewBox.baseVal.width;
      const left = best[0] * scale;
      tip.style.left = Math.min(Math.max(left - tip.offsetWidth / 2, 0), box.width - tip.offsetWidth) + "px";
    }
    function hide() {
      cross.setAttribute("visibility", "hidden"); dot.setAttribute("visibility", "hidden");
      tip.hidden = true;
    }
    hit.addEventListener("pointermove", (e) => show(e.clientX));
    hit.addEventListener("pointerleave", hide);
    // Keyboard: focus the chart and step through days with the arrow keys.
    svg.setAttribute("tabindex", "0");
    let i = pts.length - 1;
    svg.addEventListener("keydown", (e) => {
      if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
      i = Math.max(0, Math.min(pts.length - 1, i + (e.key === "ArrowRight" ? 1 : -1)));
      const box = svg.getBoundingClientRect();
      show(box.left + pts[i][0] * box.width / svg.viewBox.baseVal.width);
      e.preventDefault();
    });
    svg.addEventListener("blur", hide);
  }
})();
