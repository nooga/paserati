// What a callback is to return may wait for the call's type arguments.
type Returns<S> = S extends { r: infer X } ? X | void : unknown;
interface App {
  one<S = {}>(h: (x: number) => Returns<S>): 1;
  one<S = {}>(o: { p: 1 }, h: (x: number) => Returns<S>): 2;
  two<S = {}>(h: (x: number) => Returns<S> | Promise<Returns<S>>): 1;
}
declare const app: App;
app.one(x => { x.nope; return 1; });
app.one(async x => { x.nope; return 1; });
app.one({ p: 1 }, x => { x.nope; return 1; });
app.two(async x => { return 1; });
app.two(async x => { x.nope; });
app.two<{ r: string }>(async x => 1);
app.two<{ r: string }>(async x => "s");
