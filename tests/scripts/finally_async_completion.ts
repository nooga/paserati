// @ts-nocheck
// finally in async functions and async generators, across awaits.
// expect: ok
const got=[];
const L=(...a)=>{got.push(a.join(' '))};
const it=(l,name,n=3,ret)=>({[Symbol.iterator](){let i=0;return{next(){return{value:++i,done:i>n}},return(){l('close'+name);if(ret)return ret();return{}}}}});
const all=async()=>{
 const A=async(n,f)=>{const o=[];let r;try{r=await f((...s)=>o.push(s.join('')))}catch(e){r='threw '+(e&&e.message||e)}L(n,o.join(','),JSON.stringify(r))};
 const ait=(l,name,n=3,ret)=>({[Symbol.asyncIterator](){let i=0;return{async next(){return{value:++i,done:i>n}},async return(){l('close'+name);if(ret)return ret();return{}}}}});
 await A('a1',async l=>{try{return 1}finally{await 1;try{l('a')}finally{await 2;l('b')}l('c')}});
 await A('a2',async l=>{try{throw new Error('E')}finally{await 1;try{l('a')}finally{await 2;l('b')}l('c')}});
 await A('a3',async l=>{for await(const x of ait(l,'1')){try{return x}finally{await 1;l('F')}}});
 await A('a4',async l=>{o:for(const q of it(l,'0')){for await(const x of ait(l,'1')){try{break o}finally{await 1;l('F')}}}return 'e'});
 await A('a5',async l=>{for await(const x of ait(l,'1',3,()=>{throw new Error('ct')})){try{break}catch(e){l('BAD')}finally{l('F')}}});
 await A('a6',async l=>{for await(const x of ait(l,'1',3,()=>{throw new Error('ct')})){try{return 1}catch(e){l('BAD')}finally{l('F')}}});
 await A('a7',async l=>{async function*g(){try{yield 1;yield 2}finally{try{await 1;l('x')}finally{yield 'f';l('y')}l('z')}}const i=g();return [await i.next(),await i.return(9),await i.next(),await i.next()]});
 await A('a8',async l=>{async function*g(){try{yield 1;yield 2}finally{yield 'f';l('z')}}const i=g();await i.next();const r=[await i.throw(new Error('T'))];try{await i.next()}catch(e){r.push(e.message)}return r});
 await A('a9',async l=>{const g=async()=>{try{await Promise.reject(new Error('r'))}finally{l('f')}};try{await g()}finally{l('o');await 0;await g().catch(()=>l('c'))}});
};
const done=all();

await done;
const want = [
  "a1 a,b,c 1",
  "a2 a,b,c \"threw E\"",
  "a3 F,close1 1",
  "a4 F,close1,close0 \"e\"",
  "a5 F,close1 \"threw ct\"",
  "a6 F,close1 \"threw ct\"",
  "a7 x,y,z [{\"value\":1,\"done\":false},{\"value\":\"f\",\"done\":false},{\"value\":9,\"done\":true},{\"done\":true}]",
  "a8 z [{\"value\":\"f\",\"done\":false},\"T\"]",
  "a9 f,o,f,c \"threw r\"",
];
const bad = [];
for (let i = 0; i < Math.max(got.length, want.length); i++) {
  if (got[i] !== want[i]) bad.push(`got ${got[i]}, want ${want[i]}`);
}
bad.length ? bad.join(' | ') : 'ok';
