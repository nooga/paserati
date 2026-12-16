// Uint8Array base64/hex: maxLength stops on whole chunks, errors keep the
// bytes decoded before them, options must be an object.
const t = new Uint8Array(4);
const r1: any = (t as any).setFromBase64("Zm9vYmFy");
const out: any[] = [r1.read, r1.written, Array.from(t).join(".")];
const t2 = new Uint8Array(5).fill(255);
try { (t2 as any).setFromBase64("MjYyZm.9v"); } catch (e) { out.push((e as any).constructor.name); }
out.push(Array.from(t2).join("."));
const t3 = new Uint8Array(5).fill(255);
try { (t3 as any).setFromHex("aaa "); } catch (e) { out.push((e as any).constructor.name); }
out.push(Array.from(t3).join("."));
try { (Uint8Array as any).fromBase64("Zg==", 1); } catch (e) { out.push((e as any).constructor.name); }
out.push(Array.from((Uint8Array as any).fromBase64("Zm9vYg", { lastChunkHandling: "stop-before-partial" })).join("."));
out.join(",");
// expect: 4,3,102.111.111.0,SyntaxError,50.54.50.255.255,SyntaxError,170.255.255.255.255,TypeError,102.111.111
