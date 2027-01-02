package vm

import (
	"math/rand"
	"runtime"
	"strings"
	"testing"

	"github.com/nooga/paserati/pkg/wtf8"
)

// Strings made by ConcatStrings are compared with copies made the plain way,
// also after others have been appended to the same buffers.
func TestConcatStringsKeepsStringsUnchanged(t *testing.T) {
	pieces := []string{"a", "bc", "é", "\U0001F600", "\xED\xA0\xBD", "\xED\xB8\x80", "", strings.Repeat("x", 300), strings.Repeat("é€", 200)}
	for seed := int64(0); seed < 30; seed++ {
		r := rand.New(rand.NewSource(seed))
		vm := NewVM()
		type pair struct{ got, want string }
		all := []pair{{"", ""}}
		for step := 0; step < 1500; step++ {
			// Mostly append to a recent string, sometimes to an old one.
			left := all[len(all)-1-r.Intn(min(len(all), 1+r.Intn(6)))]
			if r.Intn(40) == 0 {
				left = all[r.Intn(len(all))]
			}
			right := pair{}
			right.got = pieces[r.Intn(len(pieces))]
			right.want = right.got
			if r.Intn(60) == 0 {
				right = all[r.Intn(len(all))]
			}
			if len(left.want)+len(right.want) > 1<<14 {
				left = all[0]
			}
			next := pair{vm.ConcatStrings(left.got, right.got).AsString(), strings.Clone(wtf8.Concat(left.want, right.want))}
			all = append(all, next)
			if r.Intn(3) == 0 {
				if n, want := UTF16Length(next.got), len(stringToUTF16Uncached(next.want)); n != want {
					t.Fatalf("seed %d step %d: length %d, want %d", seed, step, n, want)
				}
			}
			if i := r.Intn(200); i < 2 {
				all = append(all[:1], all[len(all)/2:]...) // let some be collected
				runtime.GC()
			}
		}
		for i, p := range all {
			if p.got != p.want {
				t.Fatalf("seed %d: string %d changed", seed, i)
			}
			if n, want := UTF16Length(p.got), len(stringToUTF16Uncached(p.want)); n != want {
				t.Fatalf("seed %d: string %d has length %d, want %d", seed, i, n, want)
			}
		}
	}
}

func TestConcatStringsAppendsInPlace(t *testing.T) {
	vm := NewVM()
	s := strings.Repeat("a", minAppendBytes)
	const n = 20000
	allocs := testing.AllocsPerRun(1, func() {
		for i := 0; i < n; i++ {
			s = vm.ConcatStrings(s, "bc").AsString()
		}
	})
	if allocs > 200 {
		t.Errorf("%d appends took %v allocations", n, allocs)
	}
}

func TestCountUTF16MatchesDecoder(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	parts := []string{"a", "é", "€", "\U0001F600", "\xED\xA0\xBD", "\x80", "\xC3", "\xE2\x82", "\xF0\x9F", "\xFF"}
	for i := 0; i < 20000; i++ {
		s := ""
		for j := r.Intn(12); j >= 0; j-- {
			s += parts[r.Intn(len(parts))]
		}
		if got, want := countUTF16(s), len(stringToUTF16Uncached(s)); got != want {
			t.Fatalf("%q: %d, want %d", s, got, want)
		}
	}
}
