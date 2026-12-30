package driver

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The methods of an object literal take `this` from ThisType<T>, from the
// contextual type or from the literal, in that order, and never from an
// enclosing class. Only --noImplicitThis (strict) types it.
func TestCheckLiteralMethodThis(t *testing.T) {
	const src = `interface P { a: number; f(): void }
class Host {
  own = 1;
  p(): P { return { a: 1, f() { this.a; this.own; } }; }
}
type D<X, M> = { data: X; methods: M & ThisType<X & M> };
declare function def<X, M>(o: D<X, M>): X & M;
def({ data: { x: 1 }, methods: { m() { this.x; this.m(); this.y; } } });
declare function loose(o: any): void;
loose({ m() { this.anything; } });
const plain = { a: 1, m() { this.a; this.b; } };
`
	path := filepath.Join(t.TempDir(), "main.ts")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	var got []int
	for _, r := range NewPaserati().CheckFilesWithOptions([]string{path}, DefaultCheckOptions()) {
		for _, d := range r.Diagnostics {
			if d.Code() != "TS2339" {
				t.Errorf("unexpected %s %s", d.Code(), d.Message())
			}
			got = append(got, d.Pos().Line)
		}
	}
	if want := []int{4, 8, 11}; !slices.Equal(got, want) {
		t.Errorf("TS2339 on lines %v, want %v", got, want)
	}
}
