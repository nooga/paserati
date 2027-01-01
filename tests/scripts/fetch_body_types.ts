// expect_compile_error: Type 'string' is not assignable to type 'number'.
async function load(res: Response) {
  const n: number = await res.text();
}
