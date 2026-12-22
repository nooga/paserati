// expect: RangeError: x,after

// An exception thrown by for-in's key enumeration unwinds to a handler in a
// calling function.
const log: string[] = [];
function attempt(fn: () => void) {
  try {
    fn();
  } catch (e) {
    log.push(String(e));
  }
  log.push("after");
}
attempt(() => {
  const target: any = new Proxy({}, { ownKeys() { throw new RangeError("x"); } });
  for (const k in target) log.push(k);
});
log.join();
