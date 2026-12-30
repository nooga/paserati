// An interface whose base is declared further down is complete before anything
// is computed from it: keyof, mapped types and conditional types see the
// inherited members.
type Keys = keyof Leaf;
type Part = Partial<Leaf>;
type HasX = Leaf extends { x: number } ? 'yes' : 'no';

interface Leaf extends Mid { own: boolean }
interface FromMapped extends Partial<Leaf> { extra: string }
interface Mid extends Base { m: string }
interface Base { x: number }

const keys: Keys[] = ['x', 'm', 'own'];
const part: Part = { x: 1 };
const has: HasX = 'yes';
const mapped: FromMapped = { extra: 'e', x: 2 };

keys.length + part.x! + mapped.x! + (has === 'yes' ? 10 : 0);
// expect: 16
