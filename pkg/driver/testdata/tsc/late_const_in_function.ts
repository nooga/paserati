// A nested function may read a const declared below it; its result is asked for above.
function f() { a(); console.log(blah.prop); return; function a() { console.log(blah.prop); } const blah = { prop: 1 }; }
function g() { a(); return; function a() { console.log(blah.prop); } const blah = { prop: 1 }; }
function h() { a(); function a() { console.log(blah.prop); } const blah = { prop: 1 }; a(); }
