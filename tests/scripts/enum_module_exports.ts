// A module's enums and namespaces can be used in its functions and imported.
// expect: 1,1,z1,z,q,2 | 1 On 9 1 1 | z1 z 2 | other | 1
import { all, Shared, Fixed, Listed, Renamed, Space, Typed } from "./enum_module_exports_helper";
import * as Everything from "./enum_module_exports_helper";
enum Local { B = "other" } // not the helper's
const own = () => Local.B;
[all(), [Shared.On, Shared[1], Fixed.Nine, Listed.One, Renamed.One].join(" "), [Space.get(), Space.Inner.Z, Typed.size({ n: 2 })].join(" "), own(), Everything.Shared.On].join(" | ");
