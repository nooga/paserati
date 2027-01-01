type R = { s?: boolean; g: number }; declare const q: R | undefined; declare const qs: (R | undefined)[];
function a1() { if (!q || q.s) return; q.g.toFixed(); }
function a2() { for (const st of qs) { if (!st || st.s) continue; st.g.toFixed(); } }
function a3() { for (const st of qs) { if (!st || st.s) return; st.g.toFixed(); } }
function a4() { const st = qs[0]; if (!st || st.s) return; st.g.toFixed(); }
function a5() { for (const x of qs) { const st = x; if (!st || st.s) continue; st.g.toFixed(); } }
for (const st of qs) { if (!st || st.s) continue; st.g.toFixed(); }
for (const st of qs) { if (!st || st.s) { continue; } st.g.toFixed(); }
while (true) { const st = qs[0]; if (!st || st.s) continue; st.g.toFixed(); }
