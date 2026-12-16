// skip-typecheck
// expect: own,st,fp,op
Object.prototype.op = 1;
Function.prototype.fp = 1;
class A {}
A.st = 1;
class B extends A {}
B.own = 1;
const ks = [];
for (const k in B) ks.push(k);
delete Object.prototype.op;
delete Function.prototype.fp;
ks.join();
