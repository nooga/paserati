// expect: 3

// An interface may extend the class that implements it: an implemented
// interface is no base of the class, so this is no cycle.
interface Shape extends Square {
  tag?: string;
}
class Square implements Shape {
  side = 3;
}
const s: Shape = new Square();

s.side;
