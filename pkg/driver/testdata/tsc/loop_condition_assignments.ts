// Variables that the condition of a loop assigns.
export {};
declare const prev: Map<string, string>;
declare function take(s: string): string | undefined;
declare function nx(): string | null;
function w1(b: string) { const path = [b]; let cur: string | undefined = b; while ((cur = prev.get(cur)) !== undefined)
	path.unshift(cur); return path; }
function w2(b: string) { let cur: string | undefined = b; while (cur = take(cur)) {
	cur.trim();
} cur.trim(); }
function w3(b: string) { let cur: string | undefined = b; for (; (cur = take(cur)) !== undefined;) {
	cur.trim();
} }
function w4(b: string) { let cur: string | undefined = b; do {
	cur = take(cur);
} while (cur); }
function w5(b: string) { let cur: string | null | undefined = b; while ((cur = take(cur)) !== undefined) {
	cur = nx();
} }
function w6() { let m: RegExpExecArray | null; const re = /a/g; let last = 0; while ((m = re.exec("a")) !== null) {
	last = m.index + m[0].length;
	if (!m[0])
		re.lastIndex++;
} }
