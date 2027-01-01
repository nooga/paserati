package driver

import (
	"regexp"
	"testing"

	"github.com/nooga/paserati/pkg/vm"
)

// Scripts that assign to the globals of earlier scripts (#810): each row is run
// script by script in one realm, whose consts refuse the assignment and whose
// missing globals strict code cannot create, whatever was mentioned before.
// The values are those of Node's vm.runInContext.
var laterScriptAssignments = [][][2]string{
	{{"const k = 1;", "undefined"}, {"k = 2", "! TypeError: Assignment to constant variable."}, {"k", "1"}},
	{{"const k = 1;", "undefined"}, {"'use strict'; k += 2", "! TypeError: Assignment to constant variable."}, {"k", "1"}},
	{{"const k = 1;", "undefined"}, {"k++", "! TypeError: Assignment to constant variable."}, {"k", "1"}},
	{{"const k = 1;", "undefined"}, {"(function(){ k = 3 })()", "! TypeError: Assignment to constant variable."}, {"k", "1"}},
	{{"const k = 1;", "undefined"}, {"k ||= 3; k", "1"}, {"k &&= 3", "! TypeError: Assignment to constant variable."}, {"k", "1"}},
	{{"const k = 1;", "undefined"}, {"[k] = [4]", "! TypeError: Assignment to constant variable."}, {"({k} = {k: 5})", "! TypeError: Assignment to constant variable."}, {"for (k of [1]);", "! TypeError: Assignment to constant variable."}, {"for (k in {a:1});", "! TypeError: Assignment to constant variable."}, {"k", "1"}},
	{{"const k = 1;", "undefined"}, {"with ({}) { k = 2 }", "! TypeError: Assignment to constant variable."}, {"(0,eval)('k = 2')", "! TypeError: Assignment to constant variable."}, {"eval('k = 2')", "! TypeError: Assignment to constant variable."}, {"k", "1"}},
	{{"class C {}", "undefined"}, {"C = 1; C", "1"}, {"let l = 1", "undefined"}, {"l = 2; l", "2"}},
	{{"function f(){ k = 9 }; var g = () => { k = 9 }", "undefined"}, {"const k = 1", "undefined"}, {"f()", "! TypeError: Assignment to constant variable."}, {"g()", "! TypeError: Assignment to constant variable."}, {"k", "1"}},
	{{"nowhere", "! ReferenceError: nowhere is not defined"}, {"'use strict'; nowhere = 1", "! ReferenceError: nowhere is not defined"}, {"typeof nowhere", "undefined"}},
	{{"typeof nowhere", "undefined"}, {"'use strict'; nowhere = 1", "! ReferenceError: nowhere is not defined"}, {"typeof nowhere", "undefined"}},
	{{"function r(){ return nowhere }", "undefined"}, {"'use strict'; nowhere = 1", "! ReferenceError: nowhere is not defined"}, {"typeof nowhere", "undefined"}},
	{{"nowhere", "! ReferenceError: nowhere is not defined"}, {"nowhere = 1", "1"}, {"nowhere", "1"}, {"'use strict'; nowhere = 2; nowhere", "2"}},
	{{"'use strict'; try { nowhere = 1 } catch (e) { String(e) }", "ReferenceError: nowhere is not defined"}},
	{{"nowhere = 1; delete globalThis.nowhere", "true"}, {"'use strict'; nowhere = 1", "! ReferenceError: nowhere is not defined"}, {"typeof nowhere", "undefined"}},
	{{"globalThis.nowhere", "undefined"}, {"'use strict'; globalThis.nowhere = 1; nowhere = 2; nowhere", "2"}},
	{{"nowhere", "! ReferenceError: nowhere is not defined"}, {"(function(){'use strict'; with_ = 1})()", "! ReferenceError: with_ is not defined"}, {"'use strict'; nowhere++", "! ReferenceError: nowhere is not defined"}, {"'use strict'; nowhere += 1", "! ReferenceError: nowhere is not defined"}, {"'use strict'; [nowhere] = [1]", "! ReferenceError: nowhere is not defined"}, {"typeof nowhere", "undefined"}},
	{{"'use strict'; var v = 1; v = 2; function f(){}; f = 3; v + f", "5"}, {"'use strict'; v = 3; f = 4; v + f", "7"}},
	{{"try { let t = (() => { k2 = 1 })(); } catch (e) {}", "undefined"}, {"const k2 = 7", "undefined"}, {"k2 = 8", "! TypeError: Assignment to constant variable."}, {"k2", "7"}},
	{{"let a = 1; const b = 2; var c = 3; function d(){}", "undefined"}, {"a = 4; c = 4; d = 4; a + c + d", "12"}, {"b = 3", "! TypeError: Assignment to constant variable."}},
	{{"const o = {x: 1}", "undefined"}, {"o.x = 2; delete o.x; o.y = 3; JSON.stringify(o)", "{\"y\":3}"}},
	{{"const {p, q: [r]} = {p: 1, q: [2]}", "undefined"}, {"p = 3", "! TypeError: Assignment to constant variable."}, {"r = 3", "! TypeError: Assignment to constant variable."}, {"p + r", "3"}},
	{{"const k = 1", "undefined"}, {"try { k = 2 } catch (e) { e.constructor === TypeError }", "true"}, {"try { k = 2 } finally { 1 }", "! TypeError: Assignment to constant variable."}, {"typeof k", "number"}},
	{{"'use strict'; for (zz in {a: 1});", "! ReferenceError: zz is not defined"}, {"'use strict'; for (zz of [1]);", "! ReferenceError: zz is not defined"}, {"typeof zz", "undefined"}},
	{{"for (zz in {a: 1}); zz", "a"}, {"for (zy of [5]); zy", "5"}},
	{{"(function(){ 'use strict'; return function(v){ late = v } })()", ""}, {"var h = (function(){ 'use strict'; return function(v){ late = v } })()", "undefined"}, {"h(1)", "! ReferenceError: late is not defined"}, {"let late = 0", "undefined"}, {"h(2); late", "2"}, {"var late2; h(3); late", "3"}},
}

func TestAssignToGlobalOfEarlierScript(t *testing.T) {
	thrown := regexp.MustCompile(`\w+Error: .*`)
	for _, follow := range []bool{false, true} {
		for _, scripts := range laterScriptAssignments {
			p := NewPaserati()
			p.SetSkipTypeCheck(true)
			if follow {
				m := p.GetVM()
				m.CurrentRealm().FollowGlobalObject(vm.NewObject(m.ObjectPrototype).AsPlainObject())
			}
			for i, script := range scripts {
				v, errs := p.RunScript(script[0], "s.js")
				got := v.ToString()
				if len(errs) > 0 {
					got = "! " + thrown.FindString(errs[0].Error())
				}
				if got != script[1] && script[1] != "" {
					t.Errorf("follow=%v, script %d of %q: got %q, Node gives %q", follow, i+1, scripts, got, script[1])
				}
			}
			p.Cleanup()
		}
	}
}
