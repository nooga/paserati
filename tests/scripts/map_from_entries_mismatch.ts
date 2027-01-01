// expect_compile_error: Type 'number | undefined' is not assignable to type 'string | undefined'.
const stock: Record<string, number> = { apples: 1, pears: 2 };
const byName = new Map(Object.entries(stock));
const count: string | undefined = byName.get("apples");
