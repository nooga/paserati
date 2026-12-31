// DOMException, as a value and as a type.
function f(e: unknown) { if (e instanceof DOMException) {
	e.code.toFixed();
	e.nme;
	const err: Error = e;
	return e.name;
} if (e instanceof Error) {
	return e.message;
} return ""; }
const d = new DOMException("x", "AbortError");
d.name.trim();
new DOMException(1);
const m: string = DOMException.ABORT_ERR;
class My extends DOMException {
	constructor() { super("m", { name: "n" }); }
}
new My().code.trim();
