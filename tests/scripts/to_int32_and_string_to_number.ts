// expect: 1661992960,-1661992960,0,1661992960,-1661992961,4096,0,0|10,16,0,12,1000|NaN,NaN,NaN,NaN,1,Infinity,1.2089258196146292e+24

const big = 1e20;
const a = [big | 0, -big | 0, 2 ** 63 | 0, big >>> 0, ~big, (2 ** 64 + 4096) | 0, Infinity | 0, NaN | 0];
const s = (x: any) => x | 0;
const b = ["010", "0x10", "1_0", " 12\n", "1e3"].map(s);
const n = (x: any) => +x;
const c = ["1_0", "inf", "0x-1", "+0x1p3", "\u00a01\ufeff", "1e1000", "0xffffffffffffffffffff"].map(n);
[a, b, c].map((x) => x.join()).join("|");
