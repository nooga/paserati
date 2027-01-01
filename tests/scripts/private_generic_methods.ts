class P { #a<T>(x: T): T { return x; } static #e<T>(x: T) { return [x]; } #o(x: string): string; #o(x: number): number; #o(x: any) { return x; } #p({ a }: { a: number }, ...r: number[]) { return a + r.length; } async #q<T>(x: T) { return x; } t() { return [this.#a("x"), P.#e(1)[0], this.#o(2), this.#p({ a: 1 }, 1, 2), (this.#a as any).name].join(); } }
new P().t();
// expect: x,1,2,3,#a
