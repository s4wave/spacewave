package track

// Packet is one frame the relay delivers, with its group's header on the
// group's opening keyframe.
type Packet struct {
	// Header describes the group on its opening keyframe. Deltas leave it nil.
	Header *GroupHeader
	// Frame is the unit in group order.
	Frame *Frame
}
