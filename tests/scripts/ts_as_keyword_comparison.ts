// expect: true false true 8
// A keyword type takes no type arguments, so what follows `as number` compares.
const v: unknown = 1;
const less = v as number < 2;
const more = v as number > 2;
const checked = 1 satisfies number < 2;
`${less} ${more} ${checked} ${v as number << 3}`;
