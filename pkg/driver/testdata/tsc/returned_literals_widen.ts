// A variable set from such a function is a string.
export {};
function lv(n: number) { if (n > 1)
	return "high"; return "low"; }
let b = lv(1);
b = "low";
b = "zzz";
const c = lv(2);
let d = c;
d = "zzz";
