/// <reference path="./lib.d.ts" />
import { Emitter } from "node:events";
import { Emitter as Plain } from "events";
import * as runner from "node:runner";
import test, { RunOptions } from "node:runner";
import { Stream } from "node:web";
import * as web from "node:web";

declare const a: Emitter;
a.on("x").nope;
a.on(1);
const limit: string = Emitter.limit;
declare const b: Plain<number>;
b.nope;
b.on(1).on("x");
class Sub extends Emitter<boolean> { m() { this.nope; this.on(true); } }
new Sub().nope;
new Sub().on(1);

declare const c: runner.test.TestContext;
c.name.nope;
declare const d: runner.test.RunOptions;
d.nope;
declare const e: RunOptions;
e.nope;
test("x", t => { t.name; t.nope; });
runner.test("x", t => { t.nope; });
declare const f: runner.test.Nope;

declare const g: Stream;
const g1: { q: 1 } = g;
g.get().anything;
declare const h: web.Stream<string>;
h.get().nope;
Stream.prototype.nope;
