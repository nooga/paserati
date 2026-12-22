// expect_compile_error: Conversion of type
interface Shape { id: number; name: string }
const shapes = [{ other: 1 }] as Shape[];
shapes.length;
