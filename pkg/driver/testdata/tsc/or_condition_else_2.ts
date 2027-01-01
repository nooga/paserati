type R = { s?: boolean; g: number; t: boolean; u: string | null }; declare const q: R | undefined;
function a1() { if (!q || q.s) return; q.g.toFixed(); }
function a2() { if (!q || q.t) return; q.g.toFixed(); }
function a3() { if (!q || !q.t) return; q.g.toFixed(); }
function a4() { if (!q || q.u) return; q.g.toFixed(); }
function a5() { if (!q || !q.s) return; q.g.toFixed(); }
function a6(q?: R) { if (!q || q.s) return; q.g.toFixed(); }
function a7(q?: R) { if (!q || q.t) return; q.g.toFixed(); }
function a8(q?: R) { if (!q || q.s) { return; } else { q.g.toFixed(); } }
function a9(q?: R) { if (q && !q.s) q.g.toFixed(); const z = !q || q.s ? 0 : q.g.toFixed(); const w = !q || q.s || q.g.toFixed(); }
