const x: { n: number } | undefined = {};
function f({ n }: { n: number } | undefined = {}) {}
function g(a: { n: number } | undefined = {}) {}
declare function on(f: (a?: { n: number }) => void): void;
on((a = {}) => { });
on(({ n } = {}) => { });
on((a?) => { a = {}; });
