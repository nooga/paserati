type R = { g: number; t: boolean; f: false; tt: true; n: number; w: 0 | 1 }; declare const q: R | undefined; declare const b: boolean;
function a1() { if (!q || q.t) return; q.g.toFixed(); }
function a2() { if (!q || b) return; q.g.toFixed(); }
function a3() { if (!q || q.n) return; q.g.toFixed(); }
function a4() { if (!q || q.w) return; q.g.toFixed(); }
function a5() { if (q === undefined || q.t) return; q.g.toFixed(); }
function a6() { if (b || !q) return; q.g.toFixed(); }
function a7() { if (!q) return; if (q.t) return; q.g.toFixed(); }
