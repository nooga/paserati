// Where a call that fits no overload is reported, and with what code.
declare function o1(a: string): 1; declare function o1(a: number, b: { x: string; y?: number }): 2;
o1(true); o1(1, { x: 5 }); o1(1, { x: "a", z: 5 }); o1("a", { x: "a" });
declare function o2(a: { x: string }): 1; declare function o2(a: { x: number }): 2;
o2({ x: true }); o2({ x: "a", y: 5 }); o2({}); o2(5);
declare function o3(a: { x: string }): 1; declare function o3(a: { y: number }): 2;
o3({ x: true }); o3({ y: true, z: 1 });
declare const o4: { (a: "a"): 1; (a: "b"): 2; (a: "c"): 3; (a: { k: { m: string } }): 4 };
o4("d"); o4({ k: { m: 5 } }); o4({ k: {} }); o4({ k: { m: "a", n: 5 } });
declare const o5: { m(a: string, b: number): 1; m(a: number, b: string): 2 };
o5.m("a", "b"); o5.m(1, 2); o5.m(true, true); o5.m("a", true); o5["m"](true, 1); (o5.m)(true, 1);
declare function o6(...a: [string]): 1; declare function o6(...a: [number, string?]): 2;
o6(1); o6(1, "a"); o6("a"); o6(true); o6("a", "b"); o6(1, 2); o6(); o6(1, "a", 3);
declare function o7<T extends { a?: string }>(x: string, o: T): T; declare function o7(x: string): void;
o7("a", { a: 5 }); o7("a", 5); o7("a", { b: 1 }); o7("a", { a: "x" });
declare const o8: { on(e: "a", f: (x: string) => void): void; on(e: "b", f: (x: number) => void): void };
o8.on("c", () => {}); o8.on("a", (x: number) => {}); o8.on("a", x => { x.nope; }); o8.on("b", x => x.nope);
