import { child1 } from './child1';
export class ParentThing implements ParentThing { z = 1 }
export interface Plain { p: number }
child1(ParentThing.prototype);
declare const pl: Plain;
const a: string = pl.p; const b: number = pl.extra;
const c: string = new ParentThing().add(1, 2);
