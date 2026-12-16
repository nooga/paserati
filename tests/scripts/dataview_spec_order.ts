// DataView follows GetViewValue/SetViewValue: ToIndex(offset), then the
// value conversion (observable), then the detached/bounds checks; values
// wrap modulo 2^n; byteLength/byteOffset throw once the buffer is detached;
// the constructor honours NewTarget's prototype.
const out: any[] = [];
const buf = new ArrayBuffer(8);
const dv = new DataView(buf);
dv.setInt16(0, 2147483648 + 0x1234, true);
out.push(dv.getInt16(0, true), dv.getUint8(0));
dv.setUint32(0, -1);
out.push(dv.getUint32(0), dv.getInt8(0));
try { dv.setInt8(100, { valueOf() { throw new Error("value first"); } } as any); } catch (e: any) { out.push(e.message); }
try { dv.getInt8(-1); } catch (e: any) { out.push(e.name); }
dv.setFloat16(2, 1.5);
out.push(dv.getFloat16(2));
class MyView extends DataView {}
out.push(Object.getPrototypeOf(new MyView(buf)) === MyView.prototype);
const b2 = new ArrayBuffer(4);
const dv2 = new DataView(b2);
(b2 as any).transfer();
try { dv2.byteLength; } catch (e: any) { out.push(e.name); }
out.push(DataView.length);
out.join("|");
// expect: 4660|52|4294967295|-1|value first|RangeError|1.5|true|TypeError|1
