// ArrayBuffer / SharedArrayBuffer follow the spec: NewTarget's prototype
// is used, ToIndex coercions are observable, getters brand-check (an
// ArrayBuffer getter rejects a SharedArrayBuffer), slice honours
// @@species and validates its result, and ArrayBuffer.isView accepts
// DataViews.
const out: any[] = [];
class MyBuf extends ArrayBuffer {}
out.push(Object.getPrototypeOf(new MyBuf(4)) === MyBuf.prototype);
try { new ArrayBuffer({ valueOf() { throw new Error("len"); } } as any); } catch (e: any) { out.push(e.message); }
try { new ArrayBuffer(Symbol() as any); } catch (e: any) { out.push(e.name); }
const byteLength = Object.getOwnPropertyDescriptor(ArrayBuffer.prototype, "byteLength")!.get!;
try { byteLength.call(new SharedArrayBuffer(1)); } catch (e: any) { out.push(e.name); }
const ab = new ArrayBuffer(8);
(ab as any).constructor = { [Symbol.species]: function (n: number) { return new ArrayBuffer(n - 1); } };
try { ab.slice(0, 4); } catch (e: any) { out.push(e.name); }
out.push(ArrayBuffer.isView(new DataView(new ArrayBuffer(1))));
const t = new ArrayBuffer(4);
const moved = (t as any).transfer(2);
out.push((t as any).detached, moved.byteLength);
const sab = new SharedArrayBuffer(4, { maxByteLength: 8 } as any);
(sab as any).grow(6);
out.push(sab.byteLength, new SharedArrayBuffer(4).slice(1).byteLength);
out.join("|");
// expect: true|len|TypeError|TypeError|TypeError|true|true|2|6|3
