package spacewave_chat

import "os"

// chainWrites reports whether appends record the prefix chain: the channel's
// head chain and each new page's base. Setting SPACEWAVE_CHAT_CHAIN=off when
// the process starts turns it off. Appends then write channels and pages as
// they were before the chain, and readers fold the chain from the keys, as
// they do for history written before it. With it off, a replay that reorders
// the channel but keeps its message count leaves the channel object as it
// was, so a watcher sees that reorder only at the next append.
//
// Appends run inside World replay, so the setting decides what every replay
// of a send writes. Replicas of one Space that differ in it, or in whether
// their build knows the chain, compute different World states from the same
// operations. Nothing is lost: an installed checkpoint that differs from the
// local replay only makes that replica drop its replay suffix and replay it
// from the checkpoint. Set it alike on every replica of a Space so installs
// keep their suffix.
var chainWrites = os.Getenv("SPACEWAVE_CHAT_CHAIN") != "off"
