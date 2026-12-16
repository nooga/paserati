// Atomics validation order, waiter lists and waitAsync, single agent.
const sab = new SharedArrayBuffer(16);
const i32 = new Int32Array(sab);
const out: any[] = [];
out.push(Object.is(Atomics.store(i32, 0, -0), 0));
out.push(Atomics.store(new BigInt64Array(sab), 1, { valueOf() { return 7n; } } as any));
out.push(Atomics.notify(new Int32Array(4), 0));
try { Atomics.wait(new Int32Array(4), 0, 0, 0); } catch (e) { out.push((e as any).constructor.name); }
try { Atomics.load(i32, Symbol() as any); } catch (e) { out.push((e as any).constructor.name); }
try { Atomics.load(i32, 4); } catch (e) { out.push((e as any).constructor.name); }
out.push(Atomics.wait(i32, 0, 1));
out.push(Atomics.wait(i32, 0, 0, 0));
const r1: any = (Atomics as any).waitAsync(i32, 0, 0, 0);
out.push(r1.async + ":" + r1.value);
const r2: any = (Atomics as any).waitAsync(i32, 0, 0);
out.push(r2.async, r2.value instanceof Promise);
out.push(Atomics.notify(i32, 0, 1));
out.push(Atomics.add(new Uint8Array(sab), 0, 300), Atomics.load(new Uint8Array(sab), 0));
out.join(",");
// expect: true,7,0,TypeError,TypeError,RangeError,not-equal,timed-out,false:timed-out,true,true,1,0,44
