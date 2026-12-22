// expect_compile_error: Property 'nope' does not exist
declare let options: { color: string } | undefined;
(options || {}).nope;
