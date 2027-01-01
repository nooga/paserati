// Parenthesized readonly types in a type, beside parameters called readonly.
type M = readonly (readonly number[])[];
type R1 = readonly (string | number)[];
type R2 = {
	a: readonly (readonly string[])[];
};
const mul = (a: M, b: readonly (readonly number[])[]): M => a;
class H {
	constructor(private readonly x: number) { }
	f(readonly: number) { return readonly; }
}
