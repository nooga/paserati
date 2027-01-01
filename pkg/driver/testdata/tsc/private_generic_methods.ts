// Private methods with type parameters and overloads.
class P {
	#a<T>(x: T): T { return x; }
	async #b<T>(x: T): Promise<T> { return x; }
	*#c<T>(x: T): Generator<T> { yield x; }
	async *#d<T>(x: T) { yield x; }
	static #e<T>(x: T) { return [x]; }
	#o(x: string): string;
	#o(x: number): number;
	#o(x: string | number) { return x; }
	#f?: number;
	#g = <T,>(x: T) => x;
	static async #h<T extends string>(x: T) { return x; }
	get #i() { return 1; }
	set #i(v: number) { }
	t() { const z1: 0 = this.#a("x"); const z2: 0 = this.#b(1); const z3: 0 = this.#c(1); const z4: 0 = P.#e(1); const z5: 0 = this.#o("x"); const z6: 0 = this.#o(1); this.#o(true); const z7: 0 = this.#g(1); this.#a<string>(1); P.#h(1); const z8: 0 = this.#i; for (const x of this.#c("a"))
		x.trim(); }
}
