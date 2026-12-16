// expect: 1
let value = new Date() as string | number | Date;

if (value instanceof Object) {
    value.getFullYear();
} else if (typeof value === "string") {
    value.length;
} else {
    value.toPrecision(3);
}

1;
