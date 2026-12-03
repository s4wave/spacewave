package kvtx_kvtest

import (
	"reflect"
	"testing"
)

// RequireForwards fails t for each interface of exts that wrapped implements
// and wrapper does not: a caller asserting it on wrapper would silently lose
// what wrapped offers. Pass kvtx.StoreExtensions, kvtx.TxExtensions or
// kvtx.IteratorExtensions with a wrapper and the value it wraps.
func RequireForwards(t testing.TB, wrapper, wrapped any, exts []reflect.Type) {
	t.Helper()
	have, want := reflect.TypeOf(wrapper), reflect.TypeOf(wrapped)
	for _, ext := range exts {
		if want.Implements(ext) && !have.Implements(ext) {
			t.Errorf("%v wraps %v and does not implement %v", have, want, ext)
		}
	}
}
