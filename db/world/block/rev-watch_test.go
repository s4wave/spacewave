package world_block

import "testing"

// TestRevWatchDeletesAbandonedKeys checks a key's entry lives only while a
// waiter holds it: the last waiter to leave deletes it, so waiters that give
// up on keys that never change leave nothing behind.
func TestRevWatchDeletesAbandonedKeys(t *testing.T) {
	// Abandon waits on many keys that never change.
	var w revWatch
	for i := range 1000 {
		w.wait(string(rune('a' + i%26))).Leave()
	}
	if n := w.keyCount(); n != 0 {
		t.Fatalf("%d keys remain after every waiter left, want 0", n)
	}

	// Two waiters share a key's entry: it stays until both leave.
	first, second := w.wait("k"), w.wait("k")
	if first.Woken != second.Woken {
		t.Fatal("waiters of one key do not share a wake")
	}
	first.Leave()
	if n := w.keyCount(); n != 1 {
		t.Fatalf("%d keys after one of two waiters left, want 1", n)
	}
	second.Leave()
	if n := w.keyCount(); n != 0 {
		t.Fatalf("%d keys after both waiters left, want 0", n)
	}

	// Leaving twice does not underflow another waiter's count.
	again, other := w.wait("k"), w.wait("k")
	again.Leave()
	again.Leave()
	if n := w.keyCount(); n != 1 {
		t.Fatalf("%d keys after a double leave beside a waiter, want 1", n)
	}
	other.Leave()
}

// TestRevWatchWakeBeforeLeave checks a waiter that leaves after its key
// changed does not delete the entry a newer waiter opened for the key.
func TestRevWatchWakeBeforeLeave(t *testing.T) {
	// Wake the key while the first waiter still holds its wait.
	var w revWatch
	old := w.wait("k")
	w.wake("k")
	select {
	case <-old.Woken:
	default:
		t.Fatal("a change did not wake the waiter")
	}

	// A new waiter opens a fresh entry that the old waiter's leave keeps.
	fresh := w.wait("k")
	old.Leave()
	if n := w.keyCount(); n != 1 {
		t.Fatalf("%d keys after the woken waiter left, want the newer waiter's entry", n)
	}
	fresh.Leave()
	if n := w.keyCount(); n != 0 {
		t.Fatalf("%d keys after every waiter left, want 0", n)
	}
}

// TestRevWatchClosedAndRebuilt checks waits on a closed watch return at once
// and leave nothing, and a rebuild wakes the waiters without stranding them.
func TestRevWatchClosedAndRebuilt(t *testing.T) {
	// Rebuild the state: every waiter wakes and the map empties.
	var w revWatch
	a, b := w.wait("a"), w.wait("b")
	w.wakeAll()
	for _, wait := range []*revWait{a, b} {
		select {
		case <-wait.Woken:
		default:
			t.Fatal("a rebuild did not wake a waiter")
		}
		wait.Leave()
	}
	if n := w.keyCount(); n != 0 {
		t.Fatalf("%d keys after a rebuild, want 0", n)
	}

	// Close the watch: later waits return woken and hold nothing.
	w.close()
	late := w.wait("c")
	select {
	case <-late.Woken:
	default:
		t.Fatal("a wait on a closed watch did not return woken")
	}
	late.Leave()
	if n := w.keyCount(); n != 0 {
		t.Fatalf("%d keys on a closed watch, want 0", n)
	}
}
