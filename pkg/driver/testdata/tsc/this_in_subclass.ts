// What a method makes of this is the subclass's.
class Base {
	k = 1;
	ready = Promise.resolve();
	connect() { return this.ready.then(() => this); }
	both() { return Promise.all([this, 1] as const); }
	pair() { return new Map([[this, 1]]); }
	opt(b: boolean) { return b ? Promise.resolve(this) : null; }
	clone() { return Object.assign(Object.create(null) as this, this); }
	async go() { await this.ready; return this; }
	static make() { return Promise.resolve(new this()); }
	list() { return [1, 2].map(() => this); }
	other() { return [new Base()].map(b => b); }
	wrap() { return { self: this, n: 1 }; }
}
class Sub extends Base {
	extra = "x";
	connect2() { return this.connect().then(s => s.extra); }
}
const s = new Sub();
(await s.connect()).extra.trim();
(await s.go()).extra.trim();
s.list()[0].extra.trim();
(await s.opt(true))?.extra.trim();
[...s.pair().keys()][0].extra.trim();
(await s.both())[0].extra.trim();
(await Base.make()).k.toFixed();
s.other()[0].k;
s.wrap().self.extra;
(await s.connect2()).trim();
s.clone().extra.trim();
(await s.connect()).nope;
(await s.go()).nope;
s.list()[0].nope;
s.pair().get(1);
(await s.connect2()).toFixed();
s.other()[0].extra;
export {};
