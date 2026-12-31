// The receiver given to bind and call, and that of a plain call.
function greet(this: {
	name: string;
}, g: string) { return g + this.name; }
greet.bind({ nam: "a" });
greet.call({ nam: "a" }, "x");
greet.bind({});
greet.bind({ name: "b", other: 1 });
greet.call({ name: "b", o: 1 }, "x");
const ob = { nam: "a" };
greet.bind(ob);
greet.bind({ name: 1 });
const w = { name: "q", greet };
w.greet("a");
greet("a");
(greet)("a");
const z = { greet };
z.greet("a");
declare function ov(a: {
	name: string;
}): void;
declare function ov(a: {
	name: string;
}, b?: number): void;
ov({ nam: "a" });
ov({ name: 1 });
ov({});
ov(ob);
