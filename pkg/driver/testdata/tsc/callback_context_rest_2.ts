declare function reg9<T>(c: T): T;
reg9({ f: x => x });
reg9({ a: 1, f: x => x });
