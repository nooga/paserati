// @ts-nocheck
// A generator keeps the completion of a finally it yields from, whatever
// other functions and generators do meanwhile.
// expect: ok
const got=[];
const L=(...a)=>{got.push(a.join(' '))};
const T=(n,f)=>{const o=[];let r;try{r=f((...s)=>o.push(s.join('')))}catch(e){r='threw '+(e&&e.message||e)}L(n,o.join(','),r)};
const it=(l,name,n=3,ret)=>({[Symbol.iterator](){let i=0;return{next(){return{value:++i,done:i>n}},return(){l('close'+name);if(ret)return ret();return{}}}}});
T('genret',l=>{function*g(){try{try{yield 1}finally{l('A')}}finally{l('B')}}const i=g();i.next();return JSON.stringify(i.return(5))});
T('genret2',l=>{function*g(){try{for(const x of it(l,'1')){yield x}}finally{l('B')}}const i=g();i.next();return JSON.stringify(i.return(5))});
T('genret3',l=>{function*g(){for(const x of it(l,'1')){try{yield x}finally{l('B');yield 'y'}}}const i=g();i.next();return JSON.stringify([i.return(5),i.next(),i.next()])});
T('genthr',l=>{function*g(){try{yield 1}finally{yield 2;l('B')}}const i=g();i.next();const r=[i.throw(new Error('q'))];(()=>{try{return 1}finally{}})();try{r.push(i.next())}catch(e){r.push(e.message)}return JSON.stringify(r)});
const J=(...a)=>L(a.map(x=>JSON.stringify(x)).join(' '));
const all=g=>{const o=[];for(let i=0;i<5;i++){let r;try{r=g.next(i)}catch(e){r={thrown:e}}o.push(r);if(r.done)break}return o};
function* a(){try{return 1}finally{yield 'y'}} J('a',all(a()));
function* b(){try{return 1}finally{(()=>{try{return 5}finally{}})();yield 'y'}} J('b',all(b()));
function* c(){try{return 1}finally{[1].map(x=>{try{return x}finally{}});yield 'y'}} J('c',all(c()));
function* d(){try{throw 'E'}finally{(()=>{try{return 5}finally{}})();yield 'y'}} J('d',all(d()));
function* e(){try{return 1}finally{for(const _ of a()){break}yield 'y'}} J('e',all(e()));
function* f(){try{return 1}finally{[...a()];yield 'y'}} J('f',all(f()));
function* g(){try{return 1}finally{(()=>{try{return 5}finally{}})()}} J('g',all(g()));
function h(){try{return 1}finally{(()=>{try{return 5}finally{}})()}} J('h',h());
function i(){try{throw 'E'}finally{(()=>{try{return 5}finally{}})()}} try{J('i',i())}catch(e){J('i!',e)}
function j(){try{return 1}finally{for(const _ of a()){break}}} J('j',j());
function k(){for(const x of [1,2]){try{continue}finally{(()=>{try{return 5}finally{}})()}}return 'k'} J('k',k());
function l(){try{return 1}finally{(function(){for(const _ of a()){return 7}})()}} J('l',l());

const want = [
  "genret A,B {\"value\":5,\"done\":true}",
  "genret2 close1,B {\"value\":5,\"done\":true}",
  "genret3 B,close1 [{\"value\":\"y\",\"done\":false},{\"value\":5,\"done\":true},{\"done\":true}]",
  "genthr B [{\"value\":2,\"done\":false},\"q\"]",
  "\"a\" [{\"value\":\"y\",\"done\":false},{\"value\":1,\"done\":true}]",
  "\"b\" [{\"value\":\"y\",\"done\":false},{\"value\":1,\"done\":true}]",
  "\"c\" [{\"value\":\"y\",\"done\":false},{\"value\":1,\"done\":true}]",
  "\"d\" [{\"value\":\"y\",\"done\":false},{\"thrown\":\"E\"},{\"done\":true}]",
  "\"e\" [{\"value\":\"y\",\"done\":false},{\"value\":1,\"done\":true}]",
  "\"f\" [{\"value\":\"y\",\"done\":false},{\"value\":1,\"done\":true}]",
  "\"g\" [{\"value\":1,\"done\":true}]",
  "\"h\" 1",
  "\"i!\" \"E\"",
  "\"j\" 1",
  "\"k\" \"k\"",
  "\"l\" 1",
];
const bad = [];
for (let i = 0; i < Math.max(got.length, want.length); i++) {
  if (got[i] !== want[i]) bad.push(`got ${got[i]}, want ${want[i]}`);
}
bad.length ? bad.join(' | ') : 'ok';
