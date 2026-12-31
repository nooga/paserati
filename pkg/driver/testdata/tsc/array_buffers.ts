// ArrayBuffer methods, and number keys for hasOwn.
const b = new ArrayBuffer(8);
b.slice().byteLength;
b.slice(1).slice(0, 2).byteLength.toFixed();
b.resize(4);
b.transfer().foo;
b.detached;
const u = new Uint8Array(b.slice(1));
u.buffer.slice(0);
Object.hasOwn({ a: 1 }, 1);
Object.hasOwn([], 0);
({}).hasOwnProperty(1);
({}).propertyIsEnumerable(1);
const n: null = b.slice(1);
let ab: ArrayBuffer = b.slice(1);
async function r(res: {
	arrayBuffer(): Promise<ArrayBuffer>;
}) { const x = await res.arrayBuffer(); return new Uint8Array(x, 0, 2); }
