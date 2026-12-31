// Modules declared as Node's typings declare theirs.
declare module "events" {
    class Emitter<T = string> { on(t: T): this; static limit: number }
    import internal = require("node:events");
    namespace Emitter {
        export { internal as Emitter };
        export interface Abortable { signal?: string }
    }
    export = Emitter;
}
declare module "node:events" { import events = require("events"); export = events; }
declare module "node:runner" {
    function test(name?: string, fn?: (t: test.TestContext) => void): void;
    namespace test { export { test }; }
    namespace test {
        interface TestContext { name: string }
        interface RunOptions { files?: string[] }
    }
    export = test;
}
declare module "node:web" {
    interface Stream<W = any> { get(): W }
    const Stream: { prototype: number };
}
