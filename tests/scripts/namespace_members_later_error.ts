// expect_compile_error: Namespace 'B.Inner' has no exported member 'Nope'
namespace A { export interface Uses { bad: B.Inner.Nope } }
namespace B { export namespace Inner { export interface Deep { n: number } interface Nope2 {} } }
const x: A.Uses | null = null;
x;
