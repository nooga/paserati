// expect: ok

// A program may declare the host globals it uses: they are the host's, not
// ECMAScript's.
declare var console: { log(msg?: any): void };
declare var performance: any;

console.log("hi");
performance.now();
"ok";
