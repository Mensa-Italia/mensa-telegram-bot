// Live bot logs: filters, follow-scroll, and a Server-Sent Events stream of new lines.
// Log text is untrusted: it only ever goes in through textContent.
(function () {
  const body = document.getElementById("log");
  const box = document.getElementById("logbox");
  const level = document.getElementById("level");
  const q = document.getElementById("q");
  const follow = document.getElementById("follow");
  const state = document.getElementById("state");
  const count = document.getElementById("count");
  if (!body) return;
  const rank = { DEBUG: 0, INFO: 1, WARN: 2, WARNING: 2, ERROR: 3, FATAL: 3, RAW: 3 };
  const MAX = 3000;

  function visible(tr) {
    const r = rank[tr.dataset.level] ?? 1;
    if (r < Number(level.value)) return false;
    const needle = q.value.trim().toLowerCase();
    return !needle || tr.textContent.toLowerCase().includes(needle);
  }
  function apply() {
    let n = 0;
    for (const tr of body.rows) { const v = visible(tr); tr.hidden = !v; if (v) n++; }
    count.textContent = n + " shown";
    if (follow.checked) box.scrollTop = box.scrollHeight;
  }
  function add(e) {
    const tr = document.createElement("tr");
    tr.dataset.level = e.level;
    const t = new Date(e.time);
    const td0 = tr.insertCell(); td0.className = "lt";
    td0.textContent = isNaN(t) ? "" : t.toUTCString().slice(8, 25);
    const td1 = tr.insertCell(); td1.className = "ll";
    const lv = document.createElement("span"); lv.className = "lv " + e.level; lv.textContent = e.level; td1.appendChild(lv);
    const td2 = tr.insertCell(); td2.className = "lm"; td2.textContent = e.message;
    if (e.fields) { const f = document.createElement("span"); f.className = "lf"; f.textContent = " " + e.fields; td2.appendChild(f); }
    tr.hidden = !visible(tr);
    body.appendChild(tr);
    while (body.rows.length > MAX) body.deleteRow(0);
  }

  level.addEventListener("change", apply);
  q.addEventListener("input", apply);
  follow.addEventListener("change", apply);
  box.addEventListener("scroll", () => {
    const atBottom = box.scrollHeight - box.scrollTop - box.clientHeight < 30;
    if (!atBottom && follow.checked) follow.checked = false;
  });
  apply();

  const es = new EventSource("/admin/logs/stream");
  es.onopen = () => { state.className = "live"; state.textContent = "live"; };
  es.onmessage = (m) => {
    add(JSON.parse(m.data));
    count.textContent = [...body.rows].filter((r) => !r.hidden).length + " shown";
    if (follow.checked) box.scrollTop = box.scrollHeight;
  };
  es.addEventListener("signedout", () => { es.close(); location.reload(); });
  es.addEventListener("gone", () => { state.className = "muted"; state.textContent = "stream ended, reconnecting…"; });
  es.onerror = () => { state.className = "muted"; state.textContent = "reconnecting…"; };
})();
