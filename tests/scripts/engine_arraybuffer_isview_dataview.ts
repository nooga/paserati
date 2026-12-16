// skip-typecheck
// expect: true,true,false
const buf = new ArrayBuffer(1);
[ArrayBuffer.isView(new DataView(buf)), ArrayBuffer.isView(new Uint8Array(buf)), ArrayBuffer.isView(buf)].join();
