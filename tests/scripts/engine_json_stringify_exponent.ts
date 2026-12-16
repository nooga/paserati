// skip-typecheck
// expect: 1.5e-36|1e+21|[1e-7,1.23e+22,0.000001,1.5]
[JSON.stringify(1.5e-36), JSON.stringify(1e21), JSON.stringify([1e-7, 123e20, 0.000001, 1.5])].join("|");
