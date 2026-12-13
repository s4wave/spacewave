package viewcache

import (
	"reflect"
	"strings"
	"sync"
	"unsafe"
)

// Sizer is implemented by a cached value that reports the bytes it holds,
// in place of the reflective walk the byte budget measures other values with.
type Sizer interface {
	// CacheBytes returns the bytes the value holds that the cache would free
	// by dropping it.
	CacheBytes() int64
}

// sizeWalkLimit bounds the values one walk visits. A value reaching more is
// charged for what the walk counted, so it errs low.
const sizeWalkLimit = 1 << 22

// valueBytes approximates the bytes v holds: each allocation it reaches,
// counted once. A slice counts its whole backing array from its first
// element, and slices ending at one address count once from the lowest start,
// so subslices of one decoded block charge the block once, as the garbage
// collector keeps it whole. A parent that embeds a part's value counts it
// again, which errs high. The walk does not follow channels, functions,
// unsafe pointers, or the runtime, reflection, sync, context and protobuf
// runtime types, which a read result shares with the process. It costs time
// in proportion to what v reaches.
func valueBytes(v any) int64 {
	// A nil value holds nothing, and a Sizer reports its own size.
	if v == nil {
		return 0
	}
	if s, ok := v.(Sizer); ok {
		return s.CacheBytes()
	}

	// Walk what v reaches, then add the merged spans.
	w := sizeWalk{seen: make(map[uintptr]struct{}), spans: make(map[uintptr]uintptr)}
	rv := reflect.ValueOf(v)
	w.bytes += bytesOf(rv.Type().Size())
	w.walk(rv)
	for end, start := range w.spans {
		w.bytes += bytesOf(end - start)
	}
	return w.bytes
}

// sizeWalk is one walk of valueBytes.
type sizeWalk struct {
	// bytes is the size counted outside spans.
	bytes int64
	// seen holds the pointers and maps counted and the backing arrays whose
	// elements were walked.
	seen map[uintptr]struct{}
	// spans holds, by end address, the lowest start of the backing arrays
	// and strings counted.
	spans map[uintptr]uintptr
	// visits counts the values walked, up to sizeWalkLimit.
	visits int
}

// walk counts what v points at. The caller counted v's own inline size.
func (w *sizeWalk) walk(v reflect.Value) {
	if w.visits++; w.visits > sizeWalkLimit {
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() || skipType(v.Type().Elem()) || !w.first(v.Pointer()) {
			return
		}
		w.bytes += bytesOf(v.Type().Elem().Size())
		w.walk(v.Elem())
	case reflect.Interface:
		if v.IsNil() {
			return
		}
		e := v.Elem()
		if skipType(e.Type()) {
			return
		}
		if e.Kind() != reflect.Pointer {
			w.bytes += bytesOf(e.Type().Size())
		}
		w.walk(e)
	case reflect.Slice:
		if v.Cap() == 0 {
			return
		}
		data := v.Pointer()
		elem := v.Type().Elem()
		w.span(data, data+uintptr(v.Cap())*elem.Size())
		if !hasPointers(elem) || skipType(elem) || !w.first(data) {
			return
		}
		for i := range v.Len() {
			w.walk(v.Index(i))
		}
	case reflect.String:
		if s := v.String(); len(s) != 0 {
			data := uintptr(unsafe.Pointer(unsafe.StringData(s)))
			w.span(data, data+uintptr(len(s)))
		}
	case reflect.Map:
		if v.IsNil() || !w.first(v.Pointer()) {
			return
		}
		t := v.Type()
		w.bytes += mapHeaderBytes + int64(v.Len())*(bytesOf(t.Key().Size()+t.Elem().Size())+mapSlotBytes)
		keys, elems := hasPointers(t.Key()), hasPointers(t.Elem())
		if !keys && !elems {
			return
		}
		for it := v.MapRange(); it.Next(); {
			if keys {
				w.walk(it.Key())
			}
			if elems {
				w.walk(it.Value())
			}
		}
	case reflect.Struct:
		if skipType(v.Type()) {
			return
		}
		for i := range v.NumField() {
			if hasPointers(v.Type().Field(i).Type) {
				w.walk(v.Field(i))
			}
		}
	case reflect.Array:
		if !hasPointers(v.Type().Elem()) {
			return
		}
		for i := range v.Len() {
			w.walk(v.Index(i))
		}
	}
}

// mapHeaderBytes and mapSlotBytes approximate a map's fixed cost and its
// cost per entry beyond the key and value.
const (
	mapHeaderBytes = 48
	mapSlotBytes   = 8
)

// bytesOf converts a size in memory to a byte count.
func bytesOf(n uintptr) int64 {
	return int64(n) // #nosec G115 -- the process cannot hold more than MaxInt64 bytes.
}

// first reports whether p was not seen before, marking it seen.
func (w *sizeWalk) first(p uintptr) bool {
	if _, ok := w.seen[p]; ok {
		return false
	}
	w.seen[p] = struct{}{}
	return true
}

// span counts the bytes from start to end, merged with the spans ending at
// the same address.
func (w *sizeWalk) span(start, end uintptr) {
	if prev, ok := w.spans[end]; !ok || start < prev {
		w.spans[end] = start
	}
}

// pointerFree caches hasPointers by type.
var pointerFree sync.Map

// hasPointers reports whether a value of type t can reach memory beyond its
// own inline bytes.
func hasPointers(t reflect.Type) bool {
	// Answer from the cache when this type was seen before.
	if free, ok := pointerFree.Load(t); ok {
		return !free.(bool)
	}

	// Look through structs and arrays to the kinds that point.
	var has bool
	switch t.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.String, reflect.Map:
		has = true
	case reflect.Struct:
		for i := range t.NumField() {
			if hasPointers(t.Field(i).Type) {
				has = true
				break
			}
		}
	case reflect.Array:
		has = t.Len() != 0 && hasPointers(t.Elem())
	}
	pointerFree.Store(t, !has)
	return has
}

// skippedPackages are the packages, with the packages under them, whose
// types a value shares with the process rather than owns.
var skippedPackages = []string{
	"context",
	"google.golang.org/protobuf",
	"internal",
	"reflect",
	"runtime",
	"sync",
}

// skipType reports whether the walk leaves values of type t uncounted.
func skipType(t reflect.Type) bool {
	// Skip the kinds the walk cannot follow.
	switch t.Kind() {
	case reflect.Chan, reflect.Func, reflect.UnsafePointer:
		return true
	}

	// Skip the named types of a shared package.
	pkg := t.PkgPath()
	if pkg == "" {
		return false
	}
	for _, skipped := range skippedPackages {
		if pkg == skipped || strings.HasPrefix(pkg, skipped+"/") {
			return true
		}
	}
	return false
}
