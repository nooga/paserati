import { A } from './x1';
export class X extends A { c = 3 }
declare const x: X;
const q1: string = x.next!;
const q2: string = x.next!.c;
const q3: string = x.next?.c;
const q4: string = x.arr[0];
const q5: string = x.arr[0].c;
const q6: string = x.one;
const q7: string = x.one.c;
if (typeof x.un !== 'string') { const q8: string = x.un.c; const q9: string = x.un; }
if (x.next) { const q10: string = x.next.c; }
const { next } = x; const q11: string = next!.c;
const q12: string = (x.next ?? x.one).c;
const q13: string = x.arr.map(v => v.c)[0];
