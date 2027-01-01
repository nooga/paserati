type R = { s?: boolean; g: number; t: boolean }; 
function a8(q?: R) { if (!q || q.s) { return; } else { q.g.toFixed(); } }
function a9(q?: R) { const z = !q || q.s ? 0 : q.g.toFixed(); }
function b1(q?: R) { if (!q || !q.t) { const a: null = q; } else if (!q.s) { q.g.toFixed(); } }
function b2(q: string | R) { const z = typeof q === "string" || q.t ? 0 : q.g.toFixed(); if (typeof q === "string" || q.t) { } else { q.g.toFixed(); } }
function b3(q: string | R | null) { return q === null || typeof q === "string" ? 0 : q.g; }
