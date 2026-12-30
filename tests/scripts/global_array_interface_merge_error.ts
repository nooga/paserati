// expect_compile_error: Property 'lastItem' does not exist on type 'readonly string[]'.
interface Array<T> {
  lastItem(): T;
}
declare const words: string[];
const ok: string = words.lastItem();
declare const frozen: readonly string[];
frozen.lastItem();
