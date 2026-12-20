package vm

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"unsafe"
)

type KeyKind uint8

const (
	KeyKindString KeyKind = iota
	KeyKindSymbol
	KeyKindPrivate // reserved for future private fields
)

// PropertyKey represents a property key which can be a string, symbol, or private key
type PropertyKey struct {
	kind      KeyKind
	name      string // for string keys
	symbolVal Value  // for symbol keys (TypeSymbol)
	// private identity reserved for future use
}

func keyFromString(name string) PropertyKey {
	return PropertyKey{kind: KeyKindString, name: name}
}

func keyFromSymbol(sym Value) PropertyKey {
	return PropertyKey{kind: KeyKindSymbol, symbolVal: sym}
}

// NewStringKey constructs an exported PropertyKey for string-named properties.
func NewStringKey(name string) PropertyKey { return keyFromString(name) }

// NewSymbolKey constructs an exported PropertyKey for symbol-named properties.
func NewSymbolKey(sym Value) PropertyKey { return keyFromSymbol(sym) }

func (k PropertyKey) isString() bool { return k.kind == KeyKindString }
func (k PropertyKey) isSymbol() bool { return k.kind == KeyKindSymbol }

func (k PropertyKey) debugName() string {
	switch k.kind {
	case KeyKindString:
		return k.name
	case KeyKindSymbol:
		return fmt.Sprintf("Symbol(%s)", k.symbolVal.AsSymbol())
	case KeyKindPrivate:
		return "<private>"
	default:
		return "<unknown-key>"
	}
}

func (k PropertyKey) hash() string {
	switch k.kind {
	case KeyKindString:
		return "s:" + k.name
	case KeyKindSymbol:
		return fmt.Sprintf("y:%p", k.symbolVal.obj)
	case KeyKindPrivate:
		return "p:todo" // placeholder until private identities are implemented
	default:
		return "?"
	}
}

type Field struct {
	offset int
	// For string keys, name holds the property name; for symbols, it may be empty (debug-only)
	name         string
	keyKind      KeyKind
	symbolVal    Value // valid when keyKind == KeyKindSymbol
	writable     bool
	enumerable   bool
	configurable bool
	isAccessor   bool
}

// shapeIndexThreshold is the field-count above which a Shape lazily builds a
// name → fields index for O(1) slow-path lookups. Below this, a linear scan is
// faster than a map probe; see object_bench_test.go for the measurements that
// anchor this number.
const shapeIndexThreshold = 8

type Shape struct {
	parent             *Shape
	fields             []Field
	stringTransitions  map[string]*Shape // Fast path: keyed by property name directly (string keys only)
	transitions        map[string]*Shape // Slow path: keyed by PropertyKey.hash() (symbols, etc.)
	nonEnumTransitions map[string]*Shape // SetOwnNonEnumerable's additions, keyed by bare name (no key concatenation)
	mu                 sync.RWMutex      // Protects transitions maps, childExtended, fields mutation
	version            uint32            // Bumped on any layout/flags change

	// Lazily-built string-key name → fields slice index. nil until the first
	// slow-path lookup against a shape with len(fields) > shapeIndexThreshold.
	// Loads are atomic; building happens at most once (idempotent under race),
	// gated by indexBuilt. Once built, fields are append-only via extendFields
	// (new Shape), so this index never goes stale for its owning Shape.
	nameIndex  atomic.Pointer[map[string]int]
	indexBuilt atomic.Bool

	// Shared-backing invariant (protected by mu):
	//   - When a new shape is created by appending a single field to `parent`,
	//     the new shape MAY reuse parent.fields' backing array (slice[:len+1])
	//     if parent has capacity left and hasn't yet given its backing to
	//     another child. This turns O(N^2) total Field storage for a linear
	//     chain of N shapes into O(N).
	//   - childExtended: true once a child has claimed parent's backing; any
	//     subsequent sibling branches must allocate a fresh slice.
	//
	// Field *attributes* (writable/enumerable/configurable/isAccessor) are
	// immutable once a Shape is reachable from more than the object that
	// created it - which, thanks to the transition maps, is every shape in the
	// tree. A Shape is shared by every object that transitioned through the
	// same sequence of property additions, so mutating `fields` in place would
	// retroactively re-attribute properties on unrelated objects (issue #122:
	// Object.freeze(a) making an untouched sibling b's properties read-only).
	// Sites that change an attribute must therefore call forkShape() first and
	// mutate the private copy; sites that change *all* attributes at once
	// (freeze/seal) go through attrTransition, which forks with a cache.
	childExtended bool

	// frozenShape / sealedShape memoize attrTransition's result for this shape.
	// The result depends only on the source field list, so objects that shared
	// a shape before Object.freeze / Object.seal still share one afterwards and
	// inline caches stay monomorphic. Protected by mu.
	frozenShape *Shape
	sealedShape *Shape

	// indexKeys caches whether any string key in fields is an array index
	// (0 unknown, 1 none, 2 some); see hasIndexKey. Field names never change
	// for a given Shape, so the answer never goes stale.
	indexKeys atomic.Uint32

	// owned marks a "dictionary-mode" shape: private to one object, absent from
	// every transition map, and grown in place (see addFieldInPlace). nameIndex
	// is maintained incrementally for it instead of being rebuilt per shape, so
	// adding N keys costs O(N) rather than O(N^2) (#596). version is bumped on
	// every in-place change so inline-cache entries keyed on (shape, version)
	// go stale exactly as they would on a fresh shape.
	owned bool
}

// dictModeFields is the field count at which an object stops walking the
// shared transition tree and switches to an object-owned, in-place-grown shape.
// Objects this wide are maps/dictionaries, not records: they are not expected to
// share a layout, and one new Shape (plus an O(n) index) per added key is what
// made building them quadratic.
const dictModeFields = 128

// hasIndexKey reports whether an object of this shape has an own property
// whose key is an array index ("0", "17", ...).
func (s *Shape) hasIndexKey() bool {
	switch s.indexKeys.Load() {
	case 1:
		return false
	case 2:
		return true
	}
	has := false
	for i := range s.fields {
		if s.fields[i].keyKind == KeyKindString {
			if _, ok := tryParseArrayIndex(s.fields[i].name); ok {
				has = true
				break
			}
		}
	}
	if has {
		s.indexKeys.Store(2)
	} else {
		s.indexKeys.Store(1)
	}
	return has
}

// extendFields returns a new fields slice equal to cur.fields with fld appended.
// Attempts to reuse cur's backing array if available. Caller MUST hold cur.mu.Lock().
func (cur *Shape) extendFields(fld Field) (newFields []Field) {
	n := len(cur.fields)
	if !cur.childExtended && cap(cur.fields) > n {
		// First successor: reuse cur's backing array.
		newFields = cur.fields[:n+1]
		newFields[n] = fld
		cur.childExtended = true
		return newFields
	}
	// Fresh allocation with slack capacity so future transitions from the new
	// shape can extend in-place.
	newCap := n + 1
	switch {
	case newCap < 8:
		newCap = 8
	case newCap < 32:
		newCap = newCap * 2
	default:
		newCap = newCap + newCap/2
	}
	newFields = make([]Field, n+1, newCap)
	copy(newFields, cur.fields)
	newFields[n] = fld
	return newFields
}

// findKey returns the index in s.fields of the field with the given key, or -1.
// String keys use the (lazily built, or for owned shapes incrementally
// maintained) name index once the shape is large; symbols scan, as the index
// covers string keys only. A field's offset equals its index.
func (s *Shape) findKey(key PropertyKey) int {
	if key.isString() {
		return s.lookupStringField(key.name)
	}
	for i := range s.fields {
		f := &s.fields[i]
		if f.keyKind == KeyKindSymbol && f.symbolVal.obj == key.symbolVal.obj {
			return i
		}
	}
	return -1
}

// addFieldInPlace appends fld (whose offset must equal len(o.shape.fields)) to
// o's shape without creating a new Shape, converting o to an object-owned shape
// first if it still shares one. It reports false, leaving o untouched, while the
// shape is small enough that the ordinary transition path should be used.
func (o *PlainObject) addFieldInPlace(fld Field) bool {
	cur := o.shape
	if len(cur.fields) < dictModeFields {
		return false
	}
	if !cur.owned {
		fields := make([]Field, len(cur.fields), len(cur.fields)*2)
		copy(fields, cur.fields)
		idx := make(map[string]int, len(fields)*2)
		for i := range fields {
			if fields[i].keyKind == KeyKindString {
				idx[fields[i].name] = i
			}
		}
		own := &Shape{parent: cur.parent, fields: fields, version: cur.version + 1, owned: true}
		own.nameIndex.Store(&idx)
		own.indexBuilt.Store(true)
		o.shape = own
		cur = own
	}
	cur.fields = append(cur.fields, fld)
	if fld.keyKind == KeyKindString {
		(*cur.nameIndex.Load())[fld.name] = fld.offset
	}
	cur.version++
	// Keep the cached hasIndexKey answer current: "none" flips to "some" when
	// an index-like key arrives; unknown/some stay as they are.
	if fld.keyKind == KeyKindString && cur.indexKeys.Load() == 1 {
		if _, isIdx := tryParseArrayIndex(fld.name); isIdx {
			cur.indexKeys.Store(2)
		}
	}
	return true
}

// dataDefineKeyPrefix[flags] namespaces transitions created by data-property
// defines (flags: 1 writable, 2 enumerable, 4 configurable) away from SetOwn's
// stringTransitions and the accessor keys.
var dataDefineKeyPrefix = [8]string{"d0:", "d1:", "d2:", "d3:", "d4:", "d5:", "d6:", "d7:"}

func dataDefineKey(fld Field, keyHash string) string {
	flags := 0
	if fld.writable {
		flags |= 1
	}
	if fld.enumerable {
		flags |= 2
	}
	if fld.configurable {
		flags |= 4
	}
	return dataDefineKeyPrefix[flags] + keyHash
}

// transitionFor returns the shape reached from cur by adding fld, creating and
// caching it under hashKey on first use. Descriptor-based defines used to build
// a fresh Shape (and copy the field list) every time, so creating a realm's
// prototypes - the same few thousand defines every time - allocated all of it
// again per realm instead of walking the transitions the first realm recorded.
// hashKey must encode everything about fld that distinguishes it (name and
// attributes): field attributes are immutable once a Shape is shared.
func (cur *Shape) transitionFor(hashKey string, fld Field) *Shape {
	cur.mu.RLock()
	next := cur.transitions[hashKey]
	n := len(cur.transitions)
	cur.mu.RUnlock()
	if next != nil {
		return next
	}
	cur.mu.Lock()
	defer cur.mu.Unlock()
	if next = cur.transitions[hashKey]; next != nil {
		return next
	}
	fld.offset = len(cur.fields)
	next = &Shape{parent: cur, fields: cur.extendFields(fld), version: cur.version + 1}
	if n >= maxDefineTransitions {
		return next // wide fan-out: don't pin one-off shapes in the shared tree
	}
	if cur.transitions == nil {
		cur.transitions = make(map[string]*Shape)
	}
	cur.transitions[hashKey] = next
	return next
}

// maxDefineTransitions caps how many descriptor-defined children a shape
// remembers. Realm setup defines the same names in the same order every time,
// so its shapes fit; a program defining unique names does not.
const maxDefineTransitions = 64

// forkShape gives o a private, unshared Shape with the same field list, so the
// caller can mutate a Field in place. Every other object that reached the old
// shape through the transition tree keeps pointing at it, unchanged.
//
// The fork is deliberately left out of any transition map: it is reachable only
// from o (and from shapes o itself transitions to later), which is what makes
// the in-place `o.shape.fields[i] = ...` that follows safe. This mirrors what
// DeleteOwnByKey already does for property removal. Must be called before any
// `o.shape.fields[i] = ...` mutation.
func (o *PlainObject) forkShape() {
	cur := o.shape
	newFields := make([]Field, len(cur.fields))
	copy(newFields, cur.fields)
	o.shape = &Shape{
		parent:  cur.parent,
		fields:  newFields,
		version: cur.version + 1,
	}
}

// attrTransition returns the shape equivalent to cur with every field made
// non-configurable and, when freeze is true, every data field made
// non-writable - i.e. the shape an object takes on under Object.seal /
// Object.freeze. cur is never modified; the result is memoized on cur so that
// freezing many objects that share a shape yields one shared frozen shape
// rather than one per object.
func (cur *Shape) attrTransition(freeze bool) *Shape {
	cur.mu.RLock()
	cached := cur.sealedShape
	if freeze {
		cached = cur.frozenShape
	}
	cur.mu.RUnlock()
	if cached != nil {
		return cached
	}

	newFields := make([]Field, len(cur.fields))
	copy(newFields, cur.fields)
	changed := false
	for i := range newFields {
		if newFields[i].configurable {
			newFields[i].configurable = false
			changed = true
		}
		if freeze && !newFields[i].isAccessor && newFields[i].writable {
			newFields[i].writable = false
			changed = true
		}
	}

	next := cur
	if changed {
		next = &Shape{
			parent:  cur.parent,
			fields:  newFields,
			version: cur.version + 1,
		}
		// Not published yet, so no lock needed. Re-applying the same operation
		// to the result is a no-op; a frozen shape is also already sealed, but
		// a sealed shape is *not* frozen (seal preserves writable).
		next.sealedShape = next
		if freeze {
			next.frozenShape = next
		}
	}

	cur.mu.Lock()
	if freeze {
		if cur.frozenShape != nil {
			next = cur.frozenShape
		} else {
			cur.frozenShape = next
		}
	} else {
		if cur.sealedShape != nil {
			next = cur.sealedShape
		} else {
			cur.sealedShape = next
		}
	}
	cur.mu.Unlock()
	return next
}

type Object struct {
}

type PlainObject struct {
	Object
	shape      *Shape
	prototype  Value
	properties []Value
	// Accessor storage keyed by PropertyKey.hash()
	getters map[string]Value
	setters map[string]Value
	// Private field storage (ECMAScript # fields)
	// Keyed by field name (without the # prefix)
	privateFields map[string]Value
	// Private methods storage (ECMAScript # methods)
	// Keyed by method name (without the # prefix)
	// Methods are not writable - assignment throws TypeError
	privateMethods map[string]Value
	// Private accessor storage (ECMAScript # getters/setters)
	// Keyed by field name (without the # prefix)
	privateGetters map[string]Value
	privateSetters map[string]Value
	// Extensible flag - when false, no new properties can be added
	extensible bool
	// Module namespace exotic object flag - when true, this is a module namespace
	// with special [[Delete]] and [[Set]] behavior per ECMAScript 10.4.6
	isModuleNamespace bool
	// Immutable prototype flag - when true, [[SetPrototypeOf]] only succeeds if
	// the new value is SameValue as current prototype (ECMAScript 9.4.7)
	immutablePrototype bool
	// Internal iterator state for Map/Set iterator objects (spec internal
	// slots [[IteratedMap]]/[[MapNextIndex]]/etc.). Nil for ordinary objects.
	// Kept off the property storage so it is invisible to user code (matching
	// spec internal slots) and reachable in O(1) by both the shared
	// %MapIteratorPrototype%/%SetIteratorPrototype% next natives and the
	// VM's for-of fast path.
	internalIterState *BuiltinIterState
	// Internal disposal state for DisposableStack/AsyncDisposableStack
	// instances (spec internal slots [[DisposableState]]/[[DisposeCapability]]).
	// Nil for ordinary objects; non-nil doubles as the brand check that
	// RequireInternalSlot performs on every DisposableStack.prototype method.
	disposableState *DisposableStackState
	// errorStack holds the frames captured for an error's lazily formatted
	// "stack" accessor (see error_stack.go); nil for ordinary objects.
	errorStack *ErrorStackState
	// Internal state for builtins implemented outside pkg/vm that have no
	// dedicated object type (currently Intl.Segmenter and its Segments /
	// Segment Iterator objects). Nil for ordinary objects; the builtin's own
	// type assertion on the stored value is the spec's internal-slot brand
	// check, so a plain object or another builtin's instance never passes.
	internalSlots any
	// Named internal slots of builtin objects - [[ErrorData]],
	// [[PrimitiveValue]], a Date's time value, iterator-helper and Temporal
	// state, ... (see GetInternal). Nil for ordinary objects.
	internals map[string]Value
}

// GetInternal reads a named internal slot. Internal slots are not
// properties: no property API lists, reads, writes or deletes them, so they
// can neither be observed (Reflect.ownKeys, getOwnPropertyNames, in, hasOwn)
// nor forged by user code - Date.prototype.getTime.call({__timestamp__: 5})
// used to succeed when these were ordinary non-enumerable properties
// (paserati#525).
func (o *PlainObject) GetInternal(name string) (Value, bool) {
	v, ok := o.internals[name]
	return v, ok
}

// SetInternal writes a named internal slot (see GetInternal).
func (o *PlainObject) SetInternal(name string, v Value) {
	if o.internals == nil {
		o.internals = make(map[string]Value, 1)
	}
	o.internals[name] = v
}

// HasInternal reports whether a named internal slot is present.
func (o *PlainObject) HasInternal(name string) bool {
	_, ok := o.internals[name]
	return ok
}

// InternalSlots returns the opaque builtin-specific internal state attached
// with SetInternalSlots, or nil for ordinary objects. Kept off the property
// storage so it is invisible to user code, like spec internal slots.
func (o *PlainObject) InternalSlots() any {
	return o.internalSlots
}

// SetInternalSlots attaches builtin-specific internal state; called once when
// a builtin constructs a new instance.
func (o *PlainObject) SetInternalSlots(state any) {
	o.internalSlots = state
}

// InternalIterState returns the Map/Set iterator internal state, or nil for
// ordinary objects. Non-nil doubles as the spec's internal-slot brand check.
func (o *PlainObject) InternalIterState() *BuiltinIterState {
	return o.internalIterState
}

// DisposableState returns the DisposableStack/AsyncDisposableStack internal
// state, or nil for ordinary objects. Non-nil doubles as the spec's
// internal-slot brand check ([[DisposableState]]).
func (o *PlainObject) DisposableState() *DisposableStackState {
	return o.disposableState
}

// SetDisposableState attaches DisposableStack/AsyncDisposableStack internal
// state; called once when the builtin constructs a new instance.
func (o *PlainObject) SetDisposableState(st *DisposableStackState) {
	o.disposableState = st
}

// SetInternalIterState attaches Map/Set iterator internal state; called by
// the builtins when constructing iterator objects.
func (o *PlainObject) SetInternalIterState(st *BuiltinIterState) {
	o.internalIterState = st
}

// lookupStringField returns the index of the string-keyed field with the given
// name, or -1 if not present.
//
// It builds no index of its own for a mid-sized shape. The callers are the
// "does this property already exist?" checks that run just before a key is
// added, and each add produces a brand-new shape: building a name index per
// shape there costs O(n) allocation per added key, i.e. quadratic work (and
// garbage) to build up a 100-property object or prototype - the checks used to
// be allocation-free linear scans, and still are for shapes up to
// dictModeFields. An already-built index (owned shapes always have one) is used
// when present, and a shape too large to scan cheaply gets one built.
func (s *Shape) lookupStringField(name string) int {
	if idx := s.nameIndex.Load(); idx != nil {
		if i, ok := (*idx)[name]; ok {
			return i
		}
		return -1
	}
	if len(s.fields) > dictModeFields {
		if i, ok := (*s.buildNameIndex())[name]; ok {
			return i
		}
		return -1
	}
	for i := range s.fields {
		f := &s.fields[i]
		if f.keyKind == KeyKindString && f.name == name {
			return i
		}
	}
	return -1
}

// buildNameIndex constructs the name → field-index map for slow-path lookups.
// Safe under concurrent callers: only the first builder wins via indexBuilt,
// later ones drop their map. Returns the published index.
func (s *Shape) buildNameIndex() *map[string]int {
	if !s.indexBuilt.CompareAndSwap(false, true) {
		// Another goroutine is building (or has built) — spin briefly until
		// nameIndex is published. The window is one map allocation wide.
		for {
			if p := s.nameIndex.Load(); p != nil {
				return p
			}
		}
	}
	m := make(map[string]int, len(s.fields))
	for i := range s.fields {
		f := &s.fields[i]
		if f.keyKind == KeyKindString {
			m[f.name] = i
		}
	}
	s.nameIndex.Store(&m)
	return &m
}

// GetOwn looks up a direct (own) property by name. Returns (value, true) if present.
func (o *PlainObject) GetOwn(name string) (Value, bool) {
	s := o.shape
	// Inlined small-shape scan: avoids the function-call hop into
	// lookupStringField for the (very common) tiny-object case.
	if len(s.fields) <= shapeIndexThreshold {
		for i := range s.fields {
			f := &s.fields[i]
			if f.keyKind == KeyKindString && f.name == name {
				if f.offset < len(o.properties) {
					return o.properties[f.offset], true
				}
				return Undefined, true
			}
		}
		return Undefined, false
	}
	idx := s.nameIndex.Load()
	if idx == nil {
		idx = s.buildNameIndex()
	}
	i, ok := (*idx)[name]
	if !ok {
		return Undefined, false
	}
	f := &s.fields[i]
	if f.offset < len(o.properties) {
		return o.properties[f.offset], true
	}
	return Undefined, true
}

// GetOwnByKey looks up a direct (own) property by key. Returns (value, true) if present.
func (o *PlainObject) GetOwnByKey(key PropertyKey) (Value, bool) {
	if key.isString() {
		return o.GetOwn(key.name)
	}
	// Symbol path: linear scan (index covers string keys only).
	for _, f := range o.shape.fields {
		if f.keyKind == KeyKindSymbol && f.symbolVal.obj == key.symbolVal.obj {
			if f.offset < len(o.properties) {
				return o.properties[f.offset], true
			}
			return Undefined, true
		}
	}
	return Undefined, false
}

// GetOwnDescriptor returns the value and attribute flags for an own property.
// Returns (value, writable, enumerable, configurable, exists).
func (o *PlainObject) GetOwnDescriptor(name string) (Value, bool, bool, bool, bool) {
	return o.GetOwnDescriptorByKey(keyFromString(name))
}

// GetOwnDescriptorByKey returns descriptor flags for an own property keyed by PropertyKey.
func (o *PlainObject) GetOwnDescriptorByKey(key PropertyKey) (Value, bool, bool, bool, bool) {
	if i := o.shape.findKey(key); i >= 0 {
		f := o.shape.fields[i]
		if f.isAccessor {
			return Undefined, false, f.enumerable, f.configurable, true
		}
		var v Value = Undefined
		if f.offset < len(o.properties) {
			v = o.properties[f.offset]
		}
		return v, f.writable, f.enumerable, f.configurable, true
	}
	return Undefined, false, false, false, false
}

// GetOwnAccessor returns accessor pair for an own property if it is an accessor.
// Returns (get, set, enumerable, configurable, exists)
func (o *PlainObject) GetOwnAccessor(name string) (Value, Value, bool, bool, bool) {
	if o.getters == nil && o.setters == nil {
		return Undefined, Undefined, false, false, false
	}
	return o.GetOwnAccessorByKey(keyFromString(name))
}

// GetOwnAccessorByKey returns accessor pair for an own property by key.
func (o *PlainObject) GetOwnAccessorByKey(key PropertyKey) (Value, Value, bool, bool, bool) {
	// Fast path: no accessor storage means no accessors defined on this object
	if o.getters == nil && o.setters == nil {
		return Undefined, Undefined, false, false, false
	}
	if i := o.shape.findKey(key); i >= 0 && o.shape.fields[i].isAccessor {
		f := o.shape.fields[i]
		var g, s Value = Undefined, Undefined
		if o.getters != nil {
			if v, ok := o.getters[key.hash()]; ok {
				g = v
			}
		}
		if o.setters != nil {
			if v, ok := o.setters[key.hash()]; ok {
				s = v
			}
		}
		return g, s, f.enumerable, f.configurable, true
	}
	return Undefined, Undefined, false, false, false
}

// DeleteOwn removes an own property if present and configurable.
// Returns true if the property was deleted.
func (o *PlainObject) DeleteOwn(name string) bool {
	return o.DeleteOwnByKey(keyFromString(name))
}

// DeleteOwnByKey removes an own property by key if present and configurable.
func (o *PlainObject) DeleteOwnByKey(key PropertyKey) bool {
	// Find field index
	idx := o.shape.findKey(key)
	var f Field
	if idx >= 0 {
		f = o.shape.fields[idx]
	}
	if idx == -1 {
		// Non-existent own property: delete returns true per spec
		return true
	}
	// If not configurable, cannot delete
	if !f.configurable {
		return false
	}
	// Build new fields slice without idx
	newFields := make([]Field, 0, len(o.shape.fields)-1)
	for i, fld := range o.shape.fields {
		if i == idx {
			continue
		}
		// Adjust offsets and append
		nf := fld
		if fld.offset > f.offset {
			nf.offset = fld.offset - 1
		}
		newFields = append(newFields, nf)
	}
	// Build new properties slice without f.offset
	newProps := make([]Value, 0, len(o.properties)-1)
	for i := range o.properties {
		if i == f.offset {
			continue
		}
		newProps = append(newProps, o.properties[i])
	}
	// Create new shape without transitions for simplicity and bump version.
	// Leave transition maps nil - they'll be lazily allocated if/when another
	// property is added. Fields slice is freshly allocated so it's private.
	o.shape = &Shape{parent: o.shape.parent, fields: newFields, version: o.shape.version + 1}
	o.properties = newProps

	// If the deleted field was an accessor, also remove the getter/setter from the maps
	if f.isAccessor {
		keyHash := key.hash()
		if o.getters != nil {
			delete(o.getters, keyHash)
		}
		if o.setters != nil {
			delete(o.setters, keyHash)
		}
	}
	return true
}

// IsOwnPropertyNonConfigurable returns (exists, nonConfigurable) for an own property.
// exists is true if the property exists on this object.
// nonConfigurable is true if the property exists and is not configurable.
func (o *PlainObject) IsOwnPropertyNonConfigurable(name string) (exists bool, nonConfigurable bool) {
	if i := o.shape.lookupStringField(name); i >= 0 {
		f := o.shape.fields[i]
		return true, !f.configurable
	}
	return false, false
}

// IsOwnPropertyNonConfigurableByKey checks if a property exists and is non-configurable by key
func (o *PlainObject) IsOwnPropertyNonConfigurableByKey(key PropertyKey) (exists bool, nonConfigurable bool) {
	if i := o.shape.findKey(key); i >= 0 {
		f := o.shape.fields[i]
		return true, !f.configurable
	}
	return false, false
}

// SetOwn sets or defines an own property. Creates a new shape on first definition.
// If the property exists and is non-writable, this is a no-op.
func (o *PlainObject) SetOwn(name string, v Value) {
	cur := o.shape

	// Fast path: check if we already have a transition for this string property
	// Uses stringTransitions map directly - no string concatenation!
	cur.mu.RLock()
	next, hasTransition := cur.stringTransitions[name]
	cur.mu.RUnlock()

	if hasTransition {
		// Property doesn't exist yet, use the cached transition
		o.shape = next
		// Optimize: if properties slice is small/nil, pre-allocate with extra capacity
		// to avoid multiple growth allocations for typical objects (2-4 properties)
		if cap(o.properties) < 4 {
			newProps := make([]Value, len(o.properties), 4)
			copy(newProps, o.properties)
			o.properties = append(newProps, v)
		} else {
			o.properties = append(o.properties, v)
		}
		return
	}

	// Check if property already exists (indexed once the shape is large)
	if i := cur.lookupStringField(name); i >= 0 {
		// existing property: honor writable flag
		if f := &cur.fields[i]; f.writable {
			o.properties[f.offset] = v
		}
		return
	}

	// Wide objects (maps used as dictionaries) grow an owned shape in place
	// instead of walking one transition per key (#596).
	if len(cur.fields) >= dictModeFields {
		o.addFieldInPlace(Field{offset: len(cur.fields), name: name, keyKind: KeyKindString, writable: true, enumerable: true, configurable: true})
		o.properties = append(o.properties, v)
		return
	}

	// new property: regular assignment semantics -> writable: true, enumerable: true, configurable: true
	// Check under write lock first to avoid wasteful allocations
	cur.mu.Lock()
	// Double-check: another goroutine might have added this while we were scanning fields
	if existing, exists := cur.stringTransitions[name]; exists {
		cur.mu.Unlock()
		o.shape = existing
		if cap(o.properties) < 4 {
			newProps := make([]Value, len(o.properties), 4)
			copy(newProps, o.properties)
			o.properties = append(newProps, v)
		} else {
			o.properties = append(o.properties, v)
		}
		return
	}
	// Actually need to create new shape - allocate only when necessary
	off := len(cur.fields)
	fld := Field{offset: off, name: name, keyKind: KeyKindString, writable: true, enumerable: true, configurable: true}
	newFields := cur.extendFields(fld)
	next = &Shape{parent: cur, fields: newFields, version: cur.version + 1}
	if cur.stringTransitions == nil {
		cur.stringTransitions = make(map[string]*Shape)
	}
	cur.stringTransitions[name] = next
	cur.mu.Unlock()
	o.shape = next
	if cap(o.properties) < 4 {
		newProps := make([]Value, len(o.properties), 4)
		copy(newProps, o.properties)
		o.properties = append(newProps, v)
	} else {
		o.properties = append(o.properties, v)
	}
}

// SetOwnNonEnumerable sets or defines an own property as non-enumerable (for built-in methods).
// Creates a new shape on first definition with enumerable: false, writable: true, configurable: true.
func (o *PlainObject) SetOwnNonEnumerable(name string, v Value) {
	// Check if property already exists
	if i := o.shape.lookupStringField(name); i >= 0 {
		// existing property: honor writable flag
		if f := &o.shape.fields[i]; f.writable {
			o.properties[f.offset] = v
		}
		return
	}
	// new property: built-in assignment semantics -> writable: true, enumerable: false, configurable: true
	cur := o.shape
	if o.addFieldInPlace(Field{offset: len(cur.fields), name: name, keyKind: KeyKindString, writable: true, enumerable: false, configurable: true}) {
		o.properties = append(o.properties, v)
		return
	}
	cur.mu.RLock()
	next, ok := cur.nonEnumTransitions[name]
	cur.mu.RUnlock()
	if !ok {
		cur.mu.Lock()
		// Double-check: another goroutine might have added this
		if existing, exists := cur.nonEnumTransitions[name]; exists {
			cur.mu.Unlock()
			o.shape = existing
			o.properties = append(o.properties, v)
			return
		}
		// Actually need to create new shape
		off := len(cur.fields)
		fld := Field{offset: off, name: name, keyKind: KeyKindString, writable: true, enumerable: false, configurable: true}
		newFields := cur.extendFields(fld)
		next = &Shape{parent: cur, fields: newFields, version: cur.version + 1}
		if cur.nonEnumTransitions == nil {
			cur.nonEnumTransitions = make(map[string]*Shape)
		}
		cur.nonEnumTransitions[name] = next
		cur.mu.Unlock()
	}
	o.shape = next
	o.properties = append(o.properties, v)
}

// DefineOwnProperty defines or updates an own property with explicit attributes.
// For existing properties, unspecified attributes (nil) will keep previous values.
func (o *PlainObject) DefineOwnProperty(name string, value Value, writable *bool, enumerable *bool, configurable *bool) bool {
	// Update existing
	if i := o.shape.lookupStringField(name); i >= 0 {
		f := o.shape.fields[i]
		// Existing property: enforce non-configurable rules
		newF := f
		convertingFromAccessor := false
		if f.isAccessor {
			// Convert accessor to data property: only if configurable
			if !f.configurable {
				return false
			}
			newF.isAccessor = false
			newF.writable = false // Default for new data property
			convertingFromAccessor = true
			// Clean up getter/setter maps
			keyHash := keyFromString(name).hash()
			if o.getters != nil {
				delete(o.getters, keyHash)
			}
			if o.setters != nil {
				delete(o.setters, keyHash)
			}
		}
		// If current non-configurable, cannot change configurable or enumerable
		if !f.configurable {
			if configurable != nil && *configurable != f.configurable {
				return false
			}
			if enumerable != nil && *enumerable != f.enumerable {
				return false
			}
			// Non-configurable, non-writable properties cannot have writable changed to true
			if !f.writable && writable != nil && *writable {
				return false
			}
		}
		// Update value: if configurable, always allow; otherwise only if writable.
		// A non-configurable, non-writable property may only be "redefined"
		// with the value it already has (SameValue) - anything else is a
		// rejection, not a silent no-op.
		if f.configurable || convertingFromAccessor || f.writable {
			o.properties[f.offset] = value
		} else if !sameValue(o.properties[f.offset], value) {
			return false
		}
		if writable != nil {
			newF.writable = *writable
		}
		if enumerable != nil {
			newF.enumerable = *enumerable
		}
		if configurable != nil {
			newF.configurable = *configurable
		}
		o.forkShape()
		o.shape.fields[i] = newF
		return true
	}
	// New property via descriptor: defaults false unless specified
	cur := o.shape
	off := len(cur.fields)
	fld := Field{offset: off, name: name, keyKind: KeyKindString, writable: false, enumerable: false, configurable: false, isAccessor: false}
	if writable != nil {
		fld.writable = *writable
	}
	if enumerable != nil {
		fld.enumerable = *enumerable
	}
	if configurable != nil {
		fld.configurable = *configurable
	}
	if o.addFieldInPlace(fld) {
		o.properties = append(o.properties, value)
		return true
	}
	o.shape = cur.transitionFor(dataDefineKey(fld, name), fld)
	o.properties = append(o.properties, value)
	return true
}

// accessorRedefineAllowed applies the non-configurable half of
// ValidateAndApplyPropertyDescriptor (ES2025 10.1.6.3) for an accessor
// descriptor. A non-configurable property can still be "redefined" as long as
// nothing actually changes: same getter, same setter, same enumerable. Anything
// else - including turning a non-configurable data property into an accessor -
// is a rejection.
func (o *PlainObject) accessorRedefineAllowed(f Field, key PropertyKey, getter Value, hasGetter bool, setter Value, hasSetter bool, enumerable, configurable *bool) bool {
	if f.configurable {
		return true
	}
	if configurable != nil && *configurable {
		return false
	}
	if enumerable != nil && *enumerable != f.enumerable {
		return false
	}
	if !f.isAccessor {
		// Data -> accessor conversion needs configurable.
		return false
	}
	curGet, curSet, _, _, _ := o.GetOwnAccessorByKey(key)
	if hasGetter && !sameValue(curGet, getter) {
		return false
	}
	if hasSetter && !sameValue(curSet, setter) {
		return false
	}
	return true
}

// sameValue implements the spec's SameValue abstract operation (7.2.11), which
// differs from === on exactly two inputs: NaN is the same value as NaN, and +0
// is not the same value as -0. DefineOwnProperty uses it for the one case where
// redefining a non-configurable, non-writable property is allowed - restating
// the value it already has.
func sameValue(a, b Value) bool {
	aNum := a.Type() == TypeIntegerNumber || a.Type() == TypeFloatNumber
	bNum := b.Type() == TypeIntegerNumber || b.Type() == TypeFloatNumber
	if aNum && bNum {
		x, y := AsNumber(a), AsNumber(b)
		if math.IsNaN(x) && math.IsNaN(y) {
			return true
		}
		if x == 0 && y == 0 {
			return math.Signbit(x) == math.Signbit(y)
		}
		return x == y
	}
	return a.StrictlyEquals(b)
}

// DefineFixedProperty defines name as a data property that is non-writable,
// non-enumerable and non-configurable - the attributes the spec gives a
// built-in constructor's "prototype" (e.g. ES2025 20.1.2.19 for
// Object.prototype). Built-ins used to get these attributes by accident:
// SetOwnNonEnumerable's shape transition was shared, so the first constructor
// that locked its prototype down re-attributed every other constructor's too
// (issue #122). Now that shapes fork on attribute changes, each site has to say
// what it means.
func (o *PlainObject) DefineFixedProperty(name string, v Value) {
	no := false
	o.DefineOwnProperty(name, v, &no, &no, &no)
}

// arrayIndexAccessorSeen latches to true the first time any accessor property is
// defined under a canonical array-index key (e.g. Object.defineProperty(proto,
// "5", {get})). OpSetIndex's inherited-index-setter walk — a strconv.Itoa + string
// concat + Array.prototype chain scan on *every* `arr[i] = v` — is skipped while
// this is false, which is the overwhelmingly common case (integer-indexed
// accessors on the prototype chain essentially never occur). It only ever latches
// true and never resets; that is safe because the walk is a pure correctness guard,
// so a stale-true merely restores the original (slow) behavior. Process-global
// rather than per-realm to keep the accessor-definition choke points VM-free; the
// only cost of the coarser scope is that one realm defining such an accessor also
// disables the fast path for others, which is negligible in practice.
//
// atomic.Bool so concurrent VMs / -race builds don't data-race the latch. A
// plain bool can't tear, and a racing read was already fail-safe (it sees false
// and restores the slow path) — but it is a data race regardless: -race flags
// it, and nothing stops the compiler caching the load across an `arr[i] = v`
// loop. Load/Store order the flag only; the accessor maps it guards stay
// unsynchronized, which is moot because Array.prototype is per-realm.
var arrayIndexAccessorSeen atomic.Bool

// isCanonicalArrayIndexKey reports whether name is a canonical array-index string
// ("0", or a digit-string with no leading zero, within the 0..2^32-2 index range) —
// the only keys the OpSetIndex setter walk can ever match.
func isCanonicalArrayIndexKey(name string) bool {
	if len(name) == 0 || len(name) > 10 {
		return false
	}
	if name == "0" {
		return true
	}
	if name[0] < '1' || name[0] > '9' { // reject leading zero and non-digits
		return false
	}
	for i := 1; i < len(name); i++ {
		if name[i] < '0' || name[i] > '9' {
			return false
		}
	}
	n, err := strconv.ParseUint(name, 10, 64)
	return err == nil && n <= 0xFFFFFFFE
}

// noteAccessorKey latches arrayIndexAccessorSeen when a string key is a canonical
// array index. Called from every accessor-definition choke point.
func noteAccessorKey(name string) {
	if !arrayIndexAccessorSeen.Load() && isCanonicalArrayIndexKey(name) {
		arrayIndexAccessorSeen.Store(true)
	}
}

// DefineAccessorProperty defines or updates an accessor own property.
func (o *PlainObject) DefineAccessorProperty(name string, getter Value, hasGetter bool, setter Value, hasSetter bool, enumerable *bool, configurable *bool) bool {
	noteAccessorKey(name)
	// Wrapper using string name
	// Find existing field
	if i := o.shape.lookupStringField(name); i >= 0 {
		f := o.shape.fields[i]
		if !o.accessorRedefineAllowed(f, keyFromString(name), getter, hasGetter, setter, hasSetter, enumerable, configurable) {
			return false
		}
		// Update to accessor kind
		newF := f
		newF.isAccessor = true
		// writable is meaningless for accessor
		if enumerable != nil {
			newF.enumerable = *enumerable
		}
		if configurable != nil {
			newF.configurable = *configurable
		}
		o.forkShape()
		o.shape.fields[i] = newF
		if o.getters == nil {
			o.getters = make(map[string]Value)
		}
		if o.setters == nil {
			o.setters = make(map[string]Value)
		}
		if hasGetter {
			o.getters[keyFromString(name).hash()] = getter
		}
		if hasSetter {
			o.setters[keyFromString(name).hash()] = setter
		}
		return true
	}
	// New field - for accessors, always create a new shape (don't use transitions)
	// because accessor properties have different semantics than data properties
	cur := o.shape
	off := len(cur.fields)
	fld := Field{offset: off, name: name, keyKind: KeyKindString, writable: false, enumerable: false, configurable: false, isAccessor: true}
	if enumerable != nil {
		fld.enumerable = *enumerable
	}
	if configurable != nil {
		fld.configurable = *configurable
	}
	if !o.addFieldInPlace(fld) {
		o.shape = cur.transitionFor(accessorTransitionKey(keyFromString(name), fld.enumerable, fld.configurable), fld)
	}
	// Ensure maps
	if o.getters == nil {
		o.getters = make(map[string]Value)
	}
	if o.setters == nil {
		o.setters = make(map[string]Value)
	}
	if hasGetter {
		o.getters[keyFromString(name).hash()] = getter
	}
	if hasSetter {
		o.setters[keyFromString(name).hash()] = setter
	}
	// Keep properties slice length consistent
	o.properties = append(o.properties, Undefined)
	return true
}

// DefineOwnPropertyByKey defines or updates an own property for arbitrary key kinds.
func (o *PlainObject) DefineOwnPropertyByKey(key PropertyKey, value Value, writable *bool, enumerable *bool, configurable *bool) bool {
	if i := o.shape.findKey(key); i >= 0 {
		f := o.shape.fields[i]
		newF := f
		if f.isAccessor {
			// Only allow conversion if configurable
			if !f.configurable {
				return false
			}
			newF.isAccessor = false
			newF.writable = false
		}
		if !f.configurable {
			if configurable != nil && *configurable != f.configurable {
				return false
			}
			if enumerable != nil && *enumerable != f.enumerable {
				return false
			}
		}
		if !f.configurable && !f.writable && writable != nil && *writable {
			return false
		}
		// Update value: if configurable, always allow; otherwise only if
		// writable. See DefineOwnProperty for the SameValue rule.
		if f.configurable || f.writable {
			o.properties[f.offset] = value
		} else if !sameValue(o.properties[f.offset], value) {
			return false
		}
		if writable != nil {
			newF.writable = *writable
		}
		if enumerable != nil {
			newF.enumerable = *enumerable
		}
		if configurable != nil {
			newF.configurable = *configurable
		}
		o.forkShape()
		o.shape.fields[i] = newF
		return true
	}
	// New
	cur := o.shape
	off := len(cur.fields)
	fld := Field{offset: off, name: key.debugName(), keyKind: key.kind, writable: false, enumerable: false, configurable: false, isAccessor: false}
	if key.isSymbol() {
		fld.symbolVal = key.symbolVal
	}
	if writable != nil {
		fld.writable = *writable
	}
	if enumerable != nil {
		fld.enumerable = *enumerable
	}
	if configurable != nil {
		fld.configurable = *configurable
	}
	if o.addFieldInPlace(fld) {
		o.properties = append(o.properties, value)
		return true
	}
	o.shape = cur.transitionFor(dataDefineKey(fld, key.hash()), fld)
	o.properties = append(o.properties, value)
	return true
}

// accessorTransitionKey builds the transitions-map key for adding an accessor
// property. It folds the enumerable/configurable attributes into the key so a
// cached transition is only reused for a define with the same attributes
// (writable is always false on an accessor field, so it can't differ); the "a"
// prefix keeps it disjoint from the data-define keys.
func accessorTransitionKey(key PropertyKey, enumerable, configurable bool) string {
	prefix := "a00:"
	switch {
	case enumerable && configurable:
		prefix = "a11:"
	case enumerable:
		prefix = "a10:"
	case configurable:
		prefix = "a01:"
	}
	return prefix + key.hash()
}

// DefineAccessorPropertyByKey defines or updates an accessor property for arbitrary key kinds.
func (o *PlainObject) DefineAccessorPropertyByKey(key PropertyKey, getter Value, hasGetter bool, setter Value, hasSetter bool, enumerable *bool, configurable *bool) bool {
	if key.isString() {
		noteAccessorKey(key.name)
	}
	// Find existing field
	if i := o.shape.findKey(key); i >= 0 {
		f := o.shape.fields[i]
		if !o.accessorRedefineAllowed(f, key, getter, hasGetter, setter, hasSetter, enumerable, configurable) {
			return false
		}
		newF := f
		newF.isAccessor = true
		if enumerable != nil {
			newF.enumerable = *enumerable
		}
		if configurable != nil {
			newF.configurable = *configurable
		}
		o.forkShape()
		o.shape.fields[i] = newF
		if o.getters == nil {
			o.getters = make(map[string]Value)
		}
		if o.setters == nil {
			o.setters = make(map[string]Value)
		}
		if hasGetter {
			o.getters[key.hash()] = getter
		}
		if hasSetter {
			o.setters[key.hash()] = setter
		}
		return true
	}
	// New field. The cached transition must be keyed by the attributes as well
	// as the key: two defineProperty calls for the same key but different
	// enumerable/configurable produce different shapes, and reusing the first
	// one would silently give the second object the first one's attributes.
	fld := Field{offset: 0, name: key.debugName(), keyKind: key.kind, writable: false, enumerable: false, configurable: false, isAccessor: true}
	if key.isSymbol() {
		fld.symbolVal = key.symbolVal
	}
	if enumerable != nil {
		fld.enumerable = *enumerable
	}
	if configurable != nil {
		fld.configurable = *configurable
	}
	cur := o.shape
	hashKey := accessorTransitionKey(key, fld.enumerable, fld.configurable)
	cur.mu.RLock()
	next, ok := cur.transitions[hashKey]
	cur.mu.RUnlock()
	fld.offset = len(cur.fields)
	if o.addFieldInPlace(fld) {
		ok = true
		next = o.shape
	}
	if !ok {
		cur.mu.Lock()
		// Re-check under write lock: another goroutine might have added this
		if existing, exists := cur.transitions[hashKey]; exists {
			next = existing
			cur.mu.Unlock()
		} else {
			fld.offset = len(cur.fields)
			newFields := cur.extendFields(fld)
			next = &Shape{parent: cur, fields: newFields, version: cur.version + 1}
			if cur.transitions == nil {
				cur.transitions = make(map[string]*Shape)
			}
			cur.transitions[hashKey] = next
			cur.mu.Unlock()
		}
	}
	o.shape = next
	if o.getters == nil {
		o.getters = make(map[string]Value)
	}
	if o.setters == nil {
		o.setters = make(map[string]Value)
	}
	if hasGetter {
		o.getters[key.hash()] = getter
	}
	if hasSetter {
		o.setters[key.hash()] = setter
	}
	o.properties = append(o.properties, Undefined)
	return true
}

// HasOwn reports whether an own property with the given name exists.
func (o *PlainObject) HasOwn(name string) bool {
	return o.HasOwnByKey(keyFromString(name))
}

func (o *PlainObject) HasOwnByKey(key PropertyKey) bool {
	// Check regular property slots in shape
	if o.shape.findKey(key) >= 0 {
		return true
	}
	// Also check accessor properties (getters/setters are stored separately).
	// Most objects have none, and hashing a symbol key is a fmt.Sprintf, so
	// skip it when there is nothing to look up.
	if o.getters == nil && o.setters == nil {
		return false
	}
	keyHash := key.hash()
	if o.getters != nil {
		if _, hasGetter := o.getters[keyHash]; hasGetter {
			return true
		}
	}
	if o.setters != nil {
		if _, hasSetter := o.setters[keyHash]; hasSetter {
			return true
		}
	}
	return false
}

// DeleteOwn deletes an own property. Not supported for PlainObject; always returns false.
// (removed old stub DeleteOwn; implemented above)

// OwnKeys returns the list of own enumerable string property names.
// Per ECMAScript spec, integer indices come first (in ascending numeric order),
// then string keys in insertion order.
func (o *PlainObject) OwnKeys() []string {
	// Separate integer indices from string keys
	var integerIndices []int
	var stringKeys []string

	for _, f := range o.shape.fields {
		if f.keyKind == KeyKindString && f.enumerable {
			// Check if this is an integer index (non-negative integer string)
			if idx, isInt := tryParseArrayIndex(f.name); isInt {
				integerIndices = append(integerIndices, idx)
			} else {
				stringKeys = append(stringKeys, f.name)
			}
		}
	}

	// Sort integer indices in ascending order
	sortInts(integerIndices)

	// Build result: integer indices first, then string keys in insertion order
	result := make([]string, 0, len(integerIndices)+len(stringKeys))
	for _, idx := range integerIndices {
		result = append(result, intToString(idx))
	}
	result = append(result, stringKeys...)

	return result
}

// OwnPropertyNames returns the list of all own string property names (including non-enumerable).
// Per ECMAScript spec, integer indices come first (in ascending numeric order), then string keys
// in insertion order.
func (o *PlainObject) OwnPropertyNames() []string {
	// Separate integer indices from string keys
	var integerIndices []int
	var stringKeys []string

	for _, f := range o.shape.fields {
		if f.keyKind == KeyKindString {
			// Check if this is an integer index (non-negative integer string)
			if idx, isInt := tryParseArrayIndex(f.name); isInt {
				integerIndices = append(integerIndices, idx)
			} else {
				stringKeys = append(stringKeys, f.name)
			}
		}
	}

	// Sort integer indices in ascending order
	sortInts(integerIndices)

	// Build result: integer indices first, then string keys in insertion order
	result := make([]string, 0, len(integerIndices)+len(stringKeys))
	for _, idx := range integerIndices {
		result = append(result, intToString(idx))
	}
	result = append(result, stringKeys...)

	return result
}

// tryParseArrayIndex checks if a string represents a valid array index.
// Returns (index, true) if valid, (0, false) otherwise.
// Valid array indices are non-negative integers in range [0, 2^32-1) without leading zeros.
func tryParseArrayIndex(key string) (int, bool) {
	if key == "" {
		return 0, false
	}
	// Leading zeros not allowed (except "0" itself)
	if len(key) > 1 && key[0] == '0' {
		return 0, false
	}
	idx := 0
	for _, ch := range key {
		if ch < '0' || ch > '9' {
			return 0, false
		}
		idx = idx*10 + int(ch-'0')
		// Check for overflow (max array index is 2^32 - 2)
		if idx > 4294967294 {
			return 0, false
		}
	}
	return idx, true
}

// ParseArrayIndex is the exported wrapper around tryParseArrayIndex, for
// callers outside package vm (e.g. builtins' Object.defineProperty) that
// need to tell a canonical array-index key ("0", "17", ...) apart from an
// arbitrary named property key ("foo", "01", "-1", ...).
func ParseArrayIndex(key string) (int, bool) { return tryParseArrayIndex(key) }

// intToString converts an int to string without importing strconv
func intToString(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

// sortInts sorts a slice of ints in ascending order (simple insertion sort for small slices)
func sortInts(a []int) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j-1] > a[j]; j-- {
			a[j-1], a[j] = a[j], a[j-1]
		}
	}
}

// OwnSymbolKeys returns the list of own symbol keys in insertion order.
func (o *PlainObject) OwnSymbolKeys() []Value {
	symbols := make([]Value, 0)
	for _, f := range o.shape.fields {
		if f.keyKind == KeyKindSymbol {
			symbols = append(symbols, f.symbolVal)
		}
	}
	return symbols
}

// Get looks up a property by name, walking the prototype chain if necessary.
func (o *PlainObject) Get(name string) (Value, bool) {
	// Check own properties first
	if value, exists := o.GetOwn(name); exists {
		return value, true
	}

	// Walk prototype chain
	current := o.prototype
	for current.typ != TypeNull && current.typ != TypeUndefined {
		if current.Type() == TypeObject {
			proto := current.AsPlainObject()
			if value, exists := proto.GetOwn(name); exists {
				return value, true
			}
			current = proto.prototype
		} else if current.Type() == TypeDictObject {
			dict := current.AsDictObject()
			if value, exists := dict.GetOwn(name); exists {
				return value, true
			}
			current = dict.prototype
		} else if current.Type() == TypeClosure {
			// Functions can be prototypes in JavaScript
			closure := current.AsClosure()
			// Check closure's own properties
			if closure.Properties != nil {
				if value, exists := closure.Properties.GetOwn(name); exists {
					return value, true
				}
			}
			// Check underlying function's properties
			if closure.Fn.Properties != nil {
				if value, exists := closure.Fn.Properties.GetOwn(name); exists {
					return value, true
				}
			}
			// Continue to Function.prototype (closures inherit from Function.prototype)
			break
		} else if current.Type() == TypeFunction {
			// FunctionObject can also be a prototype
			fn := current.AsFunction()
			if fn.Properties != nil {
				if value, exists := fn.Properties.GetOwn(name); exists {
					return value, true
				}
			}
			break
		} else if current.Type() == TypeNativeFunction || current.Type() == TypeNativeFunctionWithProps {
			// Native functions can have properties too
			if current.Type() == TypeNativeFunctionWithProps {
				nfp := current.AsNativeFunctionWithProps()
				if value, exists := nfp.Properties.GetOwn(name); exists {
					return value, true
				}
			}
			break
		} else {
			break
		}
	}

	return Undefined, false
}

// Has reports whether a property with the given name exists (own or inherited).
func (o *PlainObject) Has(name string) bool {
	_, exists := o.Get(name)
	return exists
}

// GetPrototype returns the object's prototype.
func (o *PlainObject) GetPrototype() Value {
	return o.prototype
}

// SetPrototype sets the object's prototype.
// Returns true if successful, false if the operation failed (e.g. object is non-extensible)
func (o *PlainObject) SetPrototype(proto Value) bool {
	// ECMAScript 9.4.7.1: Immutable Prototype Exotic Objects [[SetPrototypeOf]](V)
	// If immutablePrototype, only succeed if V is SameValue as current
	if o.immutablePrototype {
		return proto.Is(o.prototype)
	}
	// ECMAScript 10.1.2 OrdinarySetPrototypeOf(O, V)
	// Step 1-2: If SameValue(V, current), return true
	current := o.prototype
	if proto.Is(current) {
		return true
	}
	// Step 3-4: If not extensible, return false
	if !o.extensible {
		return false
	}
	// Steps 5-7: Cycle detection - walk V's prototype chain to ensure O is not in it
	p := proto
	for i := 0; i < 1000; i++ { // safety limit
		if p.Type() == TypeNull || p.IsUndefined() || p.Type() == 0 {
			break // Step 7a: p is null, done
		}
		// Step 7b: If SameValue(p, O), return false (cycle detected)
		if p.Type() == TypeObject {
			if p.AsPlainObject() == o {
				return false
			}
			// Step 7d: Set p to p.[[Prototype]]
			p = p.AsPlainObject().prototype
		} else {
			// Step 7c: If p's [[GetPrototypeOf]] is not ordinary, stop checking
			break
		}
	}
	// Step 8: Set O.[[Prototype]] to V
	notePlainPrototype(proto)
	o.prototype = proto
	return true
}

// GetPrivateField retrieves a private field value (ECMAScript # fields)
// Returns (value, true) if the field exists, (Undefined, false) otherwise
func (o *PlainObject) GetPrivateField(name string) (Value, bool) {
	if o.privateFields == nil {
		return Undefined, false
	}
	v, ok := o.privateFields[name]
	if !ok {
		return Undefined, false
	}
	return v, true
}

// SetPrivateField sets a private field value (ECMAScript # fields)
// Creates the privateFields map if it doesn't exist
func (o *PlainObject) SetPrivateField(name string, value Value) {
	if o.privateFields == nil {
		o.privateFields = make(map[string]Value)
	}
	o.privateFields[name] = value
}

// HasPrivateField checks if a private field exists
func (o *PlainObject) HasPrivateField(name string) bool {
	if o.privateFields == nil {
		return false
	}
	_, ok := o.privateFields[name]
	return ok
}

// GetPrivateMethod retrieves a private method value (ECMAScript # methods)
func (o *PlainObject) GetPrivateMethod(name string) (Value, bool) {
	if o.privateMethods == nil {
		return Undefined, false
	}
	v, ok := o.privateMethods[name]
	if !ok {
		return Undefined, false
	}
	return v, true
}

// SetPrivateMethod sets a private method value (ECMAScript # methods)
// Methods are not writable - any subsequent assignment throws TypeError
func (o *PlainObject) SetPrivateMethod(name string, value Value) {
	if o.privateMethods == nil {
		o.privateMethods = make(map[string]Value)
	}
	o.privateMethods[name] = value
}

// IsPrivateMethod checks if a private method exists
func (o *PlainObject) IsPrivateMethod(name string) bool {
	if o.privateMethods == nil {
		return false
	}
	_, ok := o.privateMethods[name]
	return ok
}

// SetPrivateAccessor sets a private getter/setter pair (ECMAScript # accessor properties)
// Pass Undefined for getter or setter if not defined
func (o *PlainObject) SetPrivateAccessor(name string, getter Value, setter Value) {
	if !getter.IsUndefined() {
		if o.privateGetters == nil {
			o.privateGetters = make(map[string]Value)
		}
		o.privateGetters[name] = getter
	}
	if !setter.IsUndefined() {
		if o.privateSetters == nil {
			o.privateSetters = make(map[string]Value)
		}
		o.privateSetters[name] = setter
	}
}

// GetPrivateAccessor retrieves a private getter/setter pair
// Returns (getter, setter, exists)
func (o *PlainObject) GetPrivateAccessor(name string) (Value, Value, bool) {
	var hasGetter, hasSetter bool
	var getter, setter Value = Undefined, Undefined

	if o.privateGetters != nil {
		getter, hasGetter = o.privateGetters[name]
	}
	if o.privateSetters != nil {
		setter, hasSetter = o.privateSetters[name]
	}

	if !hasGetter && !hasSetter {
		return Undefined, Undefined, false
	}

	return getter, setter, true
}

// IsPrivateAccessor checks if a private field is an accessor (has getter or setter)
func (o *PlainObject) IsPrivateAccessor(name string) bool {
	if o.privateGetters != nil {
		if _, hasGetter := o.privateGetters[name]; hasGetter {
			return true
		}
	}
	if o.privateSetters != nil {
		if _, hasSetter := o.privateSetters[name]; hasSetter {
			return true
		}
	}
	return false
}

// FreezeAllProperties makes all own properties (including non-enumerable and symbol-keyed)
// non-configurable. Data properties also become non-writable. Accessor properties keep
// their getter/setter but become non-configurable.
func (o *PlainObject) FreezeAllProperties() {
	o.shape = o.shape.attrTransition(true)
}

// SealAllProperties makes all own properties (including non-enumerable and symbol-keyed)
// non-configurable, but preserves the writable attribute of data properties.
func (o *PlainObject) SealAllProperties() {
	o.shape = o.shape.attrTransition(false)
}

// IsFrozenProperty checks if all own properties are non-configurable and
// (for data properties) non-writable.
func (o *PlainObject) IsFrozenProperties() bool {
	for _, f := range o.shape.fields {
		if f.configurable {
			return false
		}
		if !f.isAccessor && f.writable {
			return false
		}
	}
	return true
}

// IsSealedProperties checks if all own properties are non-configurable.
func (o *PlainObject) IsSealedProperties() bool {
	for _, f := range o.shape.fields {
		if f.configurable {
			return false
		}
	}
	return true
}

// IsExtensible returns whether new properties can be added to this object
func (o *PlainObject) IsExtensible() bool {
	return o.extensible
}

// SetExtensible sets the extensible flag for this object
// Per ECMAScript spec, once set to false, it cannot be set back to true
func (o *PlainObject) SetExtensible(extensible bool) {
	if !extensible {
		o.extensible = false
	}
	// Silently ignore attempts to set extensible back to true
}

// SetModuleNamespace marks this object as a module namespace exotic object
// which has special [[Delete]] and [[Set]] behavior per ECMAScript 10.4.6
func (o *PlainObject) SetModuleNamespace(isNamespace bool) {
	o.isModuleNamespace = isNamespace
}

// IsModuleNamespace returns true if this is a module namespace exotic object
func (o *PlainObject) IsModuleNamespace() bool {
	return o.isModuleNamespace
}

// SetImmutablePrototype marks this object's prototype as immutable (ECMAScript 9.4.7).
func (o *PlainObject) SetImmutablePrototype() {
	o.immutablePrototype = true
}

type DictObject struct {
	Object
	prototype  Value
	properties map[string]Value
	// Extensible flag - when false, no new properties can be added
	extensible bool
}

// GetOwn looks up a direct property by name. Returns (value, true) if present.
func (d *DictObject) GetOwn(name string) (Value, bool) {
	v, ok := d.properties[name]
	if !ok {
		return Undefined, false
	}
	return v, true
}

// GetOwnDescriptor for DictObject returns default data property attributes (true, true, true) if present.
func (d *DictObject) GetOwnDescriptor(name string) (Value, bool, bool, bool, bool) {
	if v, ok := d.properties[name]; ok {
		return v, true, true, true, true
	}
	return Undefined, false, false, false, false
}

// SetOwn sets or defines an own property.
func (d *DictObject) SetOwn(name string, v Value) {
	d.properties[name] = v
}

// HasOwn reports whether an own property with the given name exists.
func (d *DictObject) HasOwn(name string) bool {
	_, ok := d.properties[name]
	return ok
}

// DeleteOwn deletes an own property. Returns true if deleted.
func (d *DictObject) DeleteOwn(name string) bool {
	if _, ok := d.properties[name]; ok {
		delete(d.properties, name)
		return true
	}
	return false
}

// IsOwnPropertyNonConfigurable returns (exists, nonConfigurable) for an own property.
// DictObject properties are always configurable, so nonConfigurable is always false.
func (d *DictObject) IsOwnPropertyNonConfigurable(name string) (exists bool, nonConfigurable bool) {
	_, exists = d.properties[name]
	return exists, false // DictObject properties are always configurable
}

// OwnKeys returns the list of own property names.
// Per ECMAScript spec, integer indices come first (in ascending numeric order),
// then string keys in their lexicographic order (DictObject doesn't preserve insertion order).
func (d *DictObject) OwnKeys() []string {
	// Separate integer indices from string keys
	var integerIndices []int
	var stringKeys []string

	for k := range d.properties {
		// Check if this is an integer index (non-negative integer string)
		if idx, isInt := tryParseArrayIndex(k); isInt {
			integerIndices = append(integerIndices, idx)
		} else {
			stringKeys = append(stringKeys, k)
		}
	}

	// Sort integer indices in ascending order
	sortInts(integerIndices)
	// Sort string keys lexicographically (since DictObject doesn't preserve insertion order)
	sort.Strings(stringKeys)

	// Build result: integer indices first, then string keys
	result := make([]string, 0, len(integerIndices)+len(stringKeys))
	for _, idx := range integerIndices {
		result = append(result, intToString(idx))
	}
	result = append(result, stringKeys...)

	return result
}

// OwnPropertyNames returns the sorted list of own property names (alias for OwnKeys as DictObject has no non-enumerable props).
func (d *DictObject) OwnPropertyNames() []string {
	return d.OwnKeys()
}

// IsExtensible returns whether new properties can be added to this object
func (d *DictObject) IsExtensible() bool {
	return d.extensible
}

// SetExtensible sets the extensible flag for this object
func (d *DictObject) SetExtensible(extensible bool) {
	if !extensible {
		d.extensible = false
	}
}

// GetPrototype returns the object's prototype.
func (d *DictObject) GetPrototype() Value {
	return d.prototype
}

// SetPrototype sets the object's prototype.
func (d *DictObject) SetPrototype(proto Value) bool {
	current := d.prototype
	if proto.Is(current) {
		return true
	}
	if !d.extensible {
		return false
	}
	d.prototype = proto
	// TODO: Invalidate related caches
	return true
}

// Get looks up a property by name, walking the prototype chain if necessary.
func (d *DictObject) Get(name string) (Value, bool) {
	// Check own properties first
	if value, exists := d.GetOwn(name); exists {
		return value, true
	}

	// Walk prototype chain
	current := d.prototype
	for current.typ != TypeNull && current.typ != TypeUndefined {
		if current.IsObject() {
			if current.Type() == TypeObject {
				proto := current.AsPlainObject()
				if value, exists := proto.GetOwn(name); exists {
					return value, true
				}
				current = proto.prototype
			} else if current.Type() == TypeDictObject {
				dict := current.AsDictObject()
				if value, exists := dict.GetOwn(name); exists {
					return value, true
				}
				current = dict.prototype
			} else {
				break
			}
		} else {
			break
		}
	}

	return Undefined, false
}

// Has reports whether a property with the given name exists (own or inherited).
func (d *DictObject) Has(name string) bool {
	_, exists := d.Get(name)
	return exists
}

// Define the shared default prototype for plain objects
var DefaultObjectPrototype Value
var RootShape *Shape

// Initialize the DefaultObjectPrototype once at package initialization
func init() {
	// Initialize RootShape first
	RootShape = &Shape{
		fields:            []Field{},
		stringTransitions: make(map[string]*Shape),
		transitions:       make(map[string]*Shape),
	}
	// The default prototype is an object whose own prototype is Null.
	protoObj := &PlainObject{prototype: Null, shape: RootShape}
	DefaultObjectPrototype = Value{typ: TypeObject, obj: unsafe.Pointer(protoObj)}
}

// ClearShapeCache clears the global RootShape transition maps to prevent memory bloat
// This should be called periodically in test runners that create many short-lived VM instances
func ClearShapeCache() {
	if RootShape != nil {
		RootShape.mu.Lock()
		// Clear all transitions to allow GC to free the shape tree
		RootShape.stringTransitions = make(map[string]*Shape)
		RootShape.transitions = make(map[string]*Shape)
		RootShape.mu.Unlock()
	}
}

func NewObject(proto Value) Value {
	// Create a new PlainObject and set its prototype to the shared DefaultObjectPrototype
	// In ECMAScript, the prototype can be any object, including functions (which are objects)
	prototype := DefaultObjectPrototype
	if proto.Type() == TypeNull {
		// Explicitly null prototype (for Object.create(null), Object.groupBy, etc.)
		prototype = Null
	} else if proto.IsObject() || proto.IsCallable() {
		// Functions are valid prototypes in JavaScript since they are objects
		prototype = proto
	}
	notePlainPrototype(prototype)
	plainObj := &PlainObject{prototype: prototype, shape: RootShape, extensible: true}
	return Value{typ: TypeObject, obj: unsafe.Pointer(plainObj)}
}

func NewDictObject(proto Value) Value {
	prototype := DefaultObjectPrototype
	if proto.Type() == TypeNull {
		// Explicitly null prototype
		prototype = Null
	} else if proto.IsObject() || proto.IsCallable() {
		// Functions are valid prototypes in JavaScript since they are objects
		prototype = proto
	}
	dictObj := &DictObject{prototype: prototype, properties: make(map[string]Value), extensible: true}
	return Value{typ: TypeDictObject, obj: unsafe.Pointer(dictObj)}
}

// HasAccessorProperty reports whether o has any own accessor property, so
// a caller can tell when enumerating o's properties can run user code.
func (o *PlainObject) HasAccessorProperty() bool {
	for _, f := range o.shape.fields {
		if f.isAccessor {
			return true
		}
	}
	return false
}
