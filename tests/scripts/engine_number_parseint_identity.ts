// skip-typecheck
// expect: 12,true,true,1.5
[Number.parseInt("12.5"), Number.parseInt === parseInt, Number.parseFloat === parseFloat, Number.parseFloat("1.5x")].join();
