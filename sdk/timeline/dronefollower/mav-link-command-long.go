package s4wave_timeline_dronefollower

// MAVLinkCommandLong holds the decoded fields of a MAVLink COMMAND_LONG message.
type MAVLinkCommandLong struct {
	// Command is the MAV_CMD identifier.
	Command uint16
	// TargetSystem is the destination MAVLink system ID.
	TargetSystem uint8
	// TargetComponent is the destination MAVLink component ID.
	TargetComponent uint8
	// Confirmation is the transmission confirmation counter.
	Confirmation uint8
	// Params holds the seven float32 command parameters (param1..param7).
	Params [7]float32
}
