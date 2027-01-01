// @ts-nocheck
// break, continue and return run the finally blocks and close the iterators
// they leave from the inside out, each once.
// expect: ok
const got=[];
const L=(...a)=>{got.push(a.join(' '))};
const T=(n,f)=>{const o=[];let r;try{r=f((...s)=>o.push(s.join('')))}catch(e){r='threw '+(e&&e.message||e)}L(n,o.join(','),r)};
const it=(l,name,n=3,ret)=>({[Symbol.iterator](){let i=0;return{next(){return{value:++i,done:i>n}},return(){l('close'+name);if(ret)return ret();return{}}}}});
T('ret-order',l=>{for(const x of it(l,'1')){try{return x}finally{l('F')}}});
T('ret-order2',l=>{try{for(const x of it(l,'1')){for(const y of it(l,'2')){try{return x}finally{l('F')}}}}finally{l('G')}});
T('brk-order',l=>{for(const x of it(l,'1')){try{break}finally{l('F')}}return 'e'});
T('lbl-break',l=>{o:for(const x of it(l,'1')){for(const y of it(l,'2')){break o}}return 'e'});
T('lbl-break-f',l=>{o:for(const x of it(l,'1')){try{for(const y of it(l,'2')){try{break o}finally{l('f2')}}}finally{l('f1')}}return 'e'});
T('lbl-cont-f',l=>{o:for(const x of it(l,'1',2)){try{for(const y of it(l,'2')){try{continue o}finally{l('f2')}}}finally{l('f1')}}return 'e'});
T('lbl2',l=>{a:b:for(const x of it(l,'1')){for(const y of it(l,'2')){continue a}}return 'e'});
T('lbl3',l=>{a:{for(const x of it(l,'1')){break a}}return 'e'});
T('lbl4',l=>{a:{try{for(const x of it(l,'1')){break a}}finally{l('F')}l('no')}return 'e'});
T('sw',l=>{for(const x of it(l,'1',2)){switch(x){case 1:try{continue}finally{l('F')}case 2:try{break}finally{l('G')}}l('after')}return 'e'});
T('close-throws',l=>{for(const x of it(l,'1',3,()=>{throw new Error('ct')})){try{break}catch(e){l('BAD')}}return 'e'});
T('close-throws-ret',l=>{for(const x of it(l,'1',3,()=>{throw new Error('ct')})){try{return 1}catch(e){l('BAD')}}return 'e'});
T('close-throws-ret-f',l=>{for(const x of it(l,'1',3,()=>{throw new Error('ct')})){try{return 1}catch(e){l('BAD')}finally{l('F')}}return 'e'});
T('close-throws-brk-f',l=>{for(const x of it(l,'1',3,()=>{throw new Error('ct')})){try{break}catch(e){l('BAD')}finally{l('F')}}return 'e'});
T('close-throws-outer',l=>{try{for(const x of it(l,'1',3,()=>{throw new Error('ct')})){break}}catch(e){l('ok')}finally{l('F')}return 'e'});
T('close-prim',l=>{for(const x of it(l,'1',3,()=>1)){try{return 1}finally{l('F')}}return 'e'});
T('tail-forof',l=>{const g=()=>{l('g');return 7};return (()=>{for(const x of it(l,'1'))return g()})()});
T('destr',l=>{let a;const r=()=>{throw new Error('d')};[a=r()]=it(l,'1')[Symbol.iterator]?{[Symbol.iterator]:()=>({next:()=>({value:undefined,done:false}),return(){l('c');(()=>{try{throw 1}catch{}})();return{}}})}:0});
T('while',l=>{let i=0;while(true){try{i++;if(i<3)continue;break}finally{l(i);for(let j=0;j<2;j++){try{if(j)continue}finally{l('j'+j)}}}}return i});
T('dowhile',l=>{let i=0;do{try{continue}finally{l(i)}}while(++i<3);return i});
T('break in labeled block',l=>{for(const x of it(l,'1')){b:{try{if(x==2)break;if(x)break b}finally{l('F'+x)}}l('after'+x)}return 'e'});
const want = [
  "ret-order F,close1 1",
  "ret-order2 F,close2,close1,G 1",
  "brk-order F,close1 e",
  "lbl-break close2,close1 e",
  "lbl-break-f f2,close2,f1,close1 e",
  "lbl-cont-f f2,close2,f1,f2,close2,f1 e",
  "lbl2 close2,close2,close2 e",
  "lbl3 close1 e",
  "lbl4 close1,F e",
  "sw F,G,after e",
  "close-throws close1 threw ct",
  "close-throws-ret close1 threw ct",
  "close-throws-ret-f F,close1 threw ct",
  "close-throws-brk-f F,close1 threw ct",
  "close-throws-outer close1,ok,F e",
  "close-prim F,close1 threw Iterator result 1 is not an object",
  "tail-forof g,close1 7",
  "destr c threw d",
  "while 1,j0,j1,2,j0,j1,3,j0,j1 3",
  "dowhile 0,1,2 3",
  "break in labeled block F1,after1,F2,close1 e",
];
const bad = [];
for (let i = 0; i < Math.max(got.length, want.length); i++) {
  if (got[i] !== want[i]) bad.push(`got ${got[i]}, want ${want[i]}`);
}
bad.length ? bad.join(' | ') : 'ok';
