package provider_local

import "sync"

// rwMap is a typed concurrent map guarded by an RWMutex, avoiding sync.Map's
// interface boxing and type assertions on hot lookup paths. Its zero value is
// ready to use.
type rwMap[K, V comparable] struct {
	// mtx guards entries.
	mtx sync.RWMutex
	// entries maps keys to values; initialized lazily on first Store.
	entries map[K]V
}

// Load returns the value stored for key, or the zero value and false.
func (m *rwMap[K, V]) Load(key K) (V, bool) {
	m.mtx.RLock()
	v, ok := m.entries[key]
	m.mtx.RUnlock()
	return v, ok
}

// Store sets the value for key.
func (m *rwMap[K, V]) Store(key K, val V) {
	m.mtx.Lock()
	if m.entries == nil {
		m.entries = make(map[K]V)
	}
	m.entries[key] = val
	m.mtx.Unlock()
}

// Delete removes key from the map.
func (m *rwMap[K, V]) Delete(key K) {
	m.mtx.Lock()
	delete(m.entries, key)
	m.mtx.Unlock()
}

// CompareAndDelete deletes key only when its stored value equals old.
func (m *rwMap[K, V]) CompareAndDelete(key K, old V) bool {
	// Check and remove under the exclusive lock so remounts cannot race.
	m.mtx.Lock()
	defer m.mtx.Unlock()
	cur, ok := m.entries[key]
	if !ok || cur != old {
		return false
	}
	delete(m.entries, key)
	return true
}
