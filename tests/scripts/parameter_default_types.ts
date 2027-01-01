// expect: 7:ab:3
function scaled(n = 1, by = n + 1, label = "a") {
  return n * by + label.length;
}
class Counter {
  constructor(private start = 1, readonly step = start) {}
  after(times = this.step) {
    return this.start + this.step * times;
  }
}
const join = ({ left = "a", right = "b" } = {}) => left + right;
[scaled(2), join(), new Counter().after(2)].join(":");
