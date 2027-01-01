class Buf extends Uint8Array { foo() { return this.length; } }
new Buf(3).foo().zz; new Buf(3).length.zz;
class AB extends ArrayBuffer { x = 1; } new AB(1).byteLength;
