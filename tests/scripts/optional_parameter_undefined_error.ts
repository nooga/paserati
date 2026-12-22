// expect_compile_error: 's' is possibly 'undefined'
function len(s?: string) { return s.length; }
len();
