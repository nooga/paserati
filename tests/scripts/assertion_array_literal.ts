// expect: 2
// An asserted array literal is compared as a whole: its elements are not
// checked against the element type one by one.
interface Shape { id: number; name: string }
const shapes = [{ id: 1 }, { id: 2 }] as Shape[];
shapes[1].id;
