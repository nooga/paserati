// @ts-nocheck
// A finally block keeps the completion it interrupted (return, throw, break,
// continue) in its own frame: nested finallys, calls made from it and
// abandoned completions must not touch it.
// expect: ok
const got=[];
const L=(...a)=>{got.push(a.join(' '))};
const T=(n,f)=>{const o=[];let r;try{r=f((...s)=>o.push(s.join('')))}catch(e){r='threw '+(e&&e.message||e)}L(n,o.join(','),r)};
const it=(l,name,n=3,ret)=>({[Symbol.iterator](){let i=0;return{next(){return{value:++i,done:i>n}},return(){l('close'+name);if(ret)return ret();return{}}}}});
T(1,l=>{try{throw new Error('E')}finally{try{l('A')}finally{l('B')}l('C')}});
T(2,l=>{try{return 1}finally{try{l('A')}finally{l('B')}l('C')}});
T(3,l=>{for(const i of [1,2]){try{continue}finally{try{l('A')}finally{l('B')}l('C'+i)}}return 'end'});
T(4,l=>{try{return 1}finally{const h=()=>{try{return 5}finally{}};h();l('C')}});
T(5,l=>{try{throw new Error('E')}finally{const h=()=>{try{return 5}finally{}};h();l('C')}});
T(6,l=>{try{return 1}finally{const h=()=>{try{l('q')}finally{}};h();l('C')}});
T(7,l=>{try{throw new Error('E')}finally{const h=()=>{try{l('q')}finally{}};h();l('C')}});
T(8,l=>{try{return 1}finally{try{throw 2}catch(e){l('c')}l('C')}});
T(9,l=>{try{throw new Error('E')}finally{try{throw 2}catch(e){l('c')}finally{l('f')}l('C')}});
T(10,l=>{const close=()=>{try{l('close')}finally{l('closed')}};const run=()=>{try{throw new Error('boom')}finally{close()}};run();return 'swallowed'});
T('nestbreak',l=>{for(const i of [1,2]){try{try{break}finally{l('A')}}finally{l('B')}}return 'end'});
T('nestcont',l=>{for(const i of [1,2]){try{try{continue}finally{l('A'+i)}}finally{l('B')}}return 'end'});
T('finbreak',l=>{for(const i of [1,2]){try{try{l('t')}finally{break}}finally{l('B')}}return 'end'});
T('finbreak2',l=>{for(const i of [1,2]){try{throw 1}finally{try{break}finally{l('B')}}}return 'end'});
T('ret-before-try',l=>{const f=x=>{if(x)return 1;try{l('t')}finally{l('F')}};return f(1)});
T('two-try',l=>{const f=x=>{try{return 1}finally{l('a')}try{l('t')}finally{l('BAD')}};return f(1)});
T('tail-catch',l=>{const g=()=>{l('g');return 7};try{throw 1}catch(e){return g()}finally{l('F')}});
T('tail-catch2',l=>{const g=()=>{l('g');return 7};return (()=>{try{throw 1}catch(e){return g()}finally{l('F')}})()});
T('tail-fin',l=>{const g=()=>{l('g');return 7};return (()=>{try{try{throw 1}finally{return g()}}finally{l('F')}})()});
T('ctor',l=>{class A{constructor(){this.x=1}}class B extends A{constructor(){super();try{return}finally{l('F')}}}return new B().x});
T('ctor2',l=>{class A{}class B extends A{constructor(){try{return 1}finally{super();l('F')}}}return new B().x});
T('deep',l=>{const f=n=>{try{if(n)return f(n-1)+1;return 0}finally{l(n);try{l('i')}finally{l('j')}}};return f(3)});
T('capt',l=>{const fs=[];for(let i=0;i<3;i++){try{let k=i;fs.push(()=>k++);if(i==1)continue}finally{let q=i*10;fs.push(()=>q++)}}return fs.map(f=>f()).join()+'|'+fs.map(f=>f()).join()});
T('fin-throw',l=>{try{try{throw new Error('a')}finally{throw new Error('b')}}catch(e){return e.message}});
T('fin-over',l=>{for(;;){try{return 1}finally{break}}return 'over'});
T('fin-over2',l=>{for(const i of [1,2]){try{throw 1}finally{continue}}return 'over'});
function abandoned(){for(let i=0;i<2;i++){try{break}finally{throw new Error('a')}}}
function later(){let f=()=>'L';let u=1;try{u=2}finally{u=3}return f()+u}
T('abandoned',l=>{try{abandoned()}catch(e){l(e.message)}return later()});
const want = [
  "1 A,B,C threw E",
  "2 A,B,C 1",
  "3 A,B,C1,A,B,C2 end",
  "4 C 1",
  "5 C threw E",
  "6 q,C 1",
  "7 q,C threw E",
  "8 c,C 1",
  "9 c,f,C threw E",
  "10 close,closed threw boom",
  "nestbreak A,B end",
  "nestcont A1,B,A2,B end",
  "finbreak t,B end",
  "finbreak2 B end",
  "ret-before-try  1",
  "two-try a 1",
  "tail-catch g,F 7",
  "tail-catch2 g,F 7",
  "tail-fin g,F 7",
  "ctor F 1",
  "ctor2 F threw Derived constructors may only return object or undefined",
  "deep 0,i,j,1,i,j,2,i,j,3,i,j 3",
  "capt  0,0,1,10,2,20|1,1,2,11,3,21",
  "fin-throw  b",
  "fin-over  over",
  "fin-over2  over",
  "abandoned a L3",
];
const bad = [];
for (let i = 0; i < Math.max(got.length, want.length); i++) {
  if (got[i] !== want[i]) bad.push(`got ${got[i]}, want ${want[i]}`);
}
bad.length ? bad.join(' | ') : 'ok';
