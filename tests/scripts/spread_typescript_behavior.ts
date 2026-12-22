// Test how spread syntax works in function calls (JavaScript behavior)
// expect: 6

function sum(a: number, b: number, c: number): number {
  return a + b + c;
}

// A tuple can be spread into fixed parameters
let numbers: [number, number, number] = [1, 2, 3];
sum(...numbers);