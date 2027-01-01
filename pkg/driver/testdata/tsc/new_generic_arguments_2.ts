// Arguments of a generic class's constructor beside inferred ones.
class X1<T> {
	constructor(v: T, k: number) { }
}
new X1(1, "r");
new X1(1);
class X2<T> {
	constructor(v: T) { }
}
new X2(1, 2);
new X2();
class X3<T extends string> {
	constructor(v: T) { }
}
new X3(1);
declare const Y: {
	new <T>(v: T, k: number): T[];
};
new Y(1, "r");
