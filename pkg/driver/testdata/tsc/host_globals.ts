// Host globals that server runtimes share with lib.dom.
export class Bus extends EventTarget {
	emit(name: string, detail: unknown) { return this.dispatchEvent(new CustomEvent(name, { detail })); }
}
const bus = new Bus();
bus.addEventListener("x", (e) => { console.log(e.type); });
export const id: string = crypto.randomUUID();
export async function getJson<T>(input: RequestInfo | URL, init?: RequestInit): Promise<T> { const res = await fetch(input, init); if (!res.ok)
	throw new Error(`HTTP ${res.status}`); return (await res.json()) as T; }
export function isAbort(e: unknown): boolean { return e instanceof DOMException && e.name === "AbortError"; }
export function merge(a: HeadersInit, b?: HeadersInit): Headers { const h = new Headers(a); new Headers(b).forEach((v, k) => h.set(k, v)); return h; }
export const post = (u: string, body: BodyInit) => fetch(u, { method: "POST", body });
const missing = cryptoo;
