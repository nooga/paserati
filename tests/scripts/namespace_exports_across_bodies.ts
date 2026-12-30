// expect: 4,2.0,1

// What one body of a namespace exports is in scope in its other bodies, in an
// extends clause, a constraint and a default as much as in a function body.
namespace M {
  export class Base {
    x = 1;
  }
  export interface Sized {
    size: number;
  }
  export var v = 3;
  export function version(): string {
    return sys.version;
  }
}
namespace M {
  export class Derived extends Base {}
  export class Third extends Derived {}
  export class Box<T extends Sized> {
    constructor(public item: T, public extra = v) {}
  }
  export let sys: { version: string } = { version: "2.0" };
}

const box = new M.Box({ size: 1 });
box.item.size + box.extra + "," + M.version() + "," + new M.Third().x;
