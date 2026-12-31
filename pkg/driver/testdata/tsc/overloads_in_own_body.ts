// An overloaded function's own body sees its overloads.
function walk(n: number): number;
function walk(n: string): string;
function walk(n: any): any { const r: string = walk("a"); const q: string = walk(1); walk(true); return n; }
{
	function w2(n: number): number;
	function w2(n: string): string;
	function w2(n: any): any { const r: string = w2("a"); const q: string = w2(1); w2(true); return n; }
	w2(1);
}
export function w3(n: number): number;
export function w3(n: string): string;
export function w3(n: any, extra?: number): any { w3(1, 2); return n; }
