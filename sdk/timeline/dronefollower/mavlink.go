package s4wave_timeline_dronefollower

import (
	"context"
	"encoding/binary"
	"io"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// MAVLink v2 framing constants and PX4 offboard message identifiers.
const (
	// MAVLinkV2STX is the MAVLink v2 start-of-frame marker byte (0xFD).
	MAVLinkV2STX uint8 = 0xFD
	// MAVLinkV2HeaderLen is the fixed MAVLink v2 header length (10 bytes).
	MAVLinkV2HeaderLen = 10
	// MAVLinkV2CRCLen is the trailing X.25 CRC-16 checksum length (2 bytes).
	MAVLinkV2CRCLen = 2
	// MAVLinkV2MaxPayloadLen is the maximum MAVLink v2 payload size (255 bytes).
	MAVLinkV2MaxPayloadLen = 255

	// MAVLinkMsgIDCommandLong is the MAVLink COMMAND_LONG message ID (76).
	MAVLinkMsgIDCommandLong uint32 = 76
	// MAVLinkCRCExtraCommandLong is the MAVLink CRC_EXTRA seed for COMMAND_LONG.
	MAVLinkCRCExtraCommandLong uint8 = 152

	// MAVLinkMsgIDSetPositionTargetLocalNED is SET_POSITION_TARGET_LOCAL_NED (84).
	MAVLinkMsgIDSetPositionTargetLocalNED uint32 = 84
	// MAVLinkCRCExtraSetPositionTargetLocalNED is the CRC_EXTRA seed for msg 84.
	MAVLinkCRCExtraSetPositionTargetLocalNED uint8 = 143

	// MAVFrameLocalNED selects the MAV_FRAME_LOCAL_NED coordinate frame (1).
	MAVFrameLocalNED uint8 = 1
	// MAVPositionTargetTypeMaskPosYaw enables only X/Y/Z position and yaw fields
	// (ignoring velocity, acceleration, and yaw_rate bits).
	MAVPositionTargetTypeMaskPosYaw uint16 = 0x0DF8

	// MAVCmdNavLand is MAV_CMD_NAV_LAND (21).
	MAVCmdNavLand uint16 = 21
	// MAVCmdComponentArmDisarm is MAV_CMD_COMPONENT_ARM_DISARM (400).
	MAVCmdComponentArmDisarm uint16 = 400

	// MAVLinkCommandLongPayloadLen is the wire payload size of COMMAND_LONG.
	MAVLinkCommandLongPayloadLen = 33
	// MAVLinkSetPositionTargetPayloadLen is the wire payload size of
	// SET_POSITION_TARGET_LOCAL_NED.
	MAVLinkSetPositionTargetPayloadLen = 53
)

// MAVLinkV2Frame represents one decoded MAVLink v2 packet.
type MAVLinkV2Frame struct {
	// Seq is the wrapping 8-bit packet sequence number.
	Seq uint8
	// SystemID identifies the sending MAVLink system.
	SystemID uint8
	// ComponentID identifies the sending MAVLink component.
	ComponentID uint8
	// MsgID is the 24-bit MAVLink message identifier.
	MsgID uint32
	// Payload holds the raw little-endian message payload bytes.
	Payload []byte
}

// mavlinkCRCAccumulate folds one byte into a MAVLink X.25 CRC-16/MCRF4XX
// accumulator.
func mavlinkCRCAccumulate(crc uint16, b uint8) uint16 {
	// Apply the standard MAVLink X.25 nibble-folded CRC step.
	tmp := b ^ uint8(crc&0xFF)
	tmp ^= tmp << 4
	return (crc >> 8) ^ (uint16(tmp) << 8) ^ (uint16(tmp) << 3) ^ (uint16(tmp) >> 4)
}

// mavlinkComputeCRC computes the MAVLink v2 X.25 CRC-16 over headerAndPayload
// followed by crcExtra.
func mavlinkComputeCRC(headerAndPayload []byte, crcExtra uint8) uint16 {
	// Seed with 0xFFFF, fold every header/payload byte, then fold crcExtra.
	crc := uint16(0xFFFF)
	for _, b := range headerAndPayload {
		crc = mavlinkCRCAccumulate(crc, b)
	}
	return mavlinkCRCAccumulate(crc, crcExtra)
}

// EncodeMAVLinkV2 serializes frame into a MAVLink v2 wire packet with its
// trailing X.25 CRC-16 seeded by crcExtra.
func EncodeMAVLinkV2(frame MAVLinkV2Frame, crcExtra uint8) ([]byte, error) {
	// Validate message ID and payload length limits.
	if frame.MsgID > 0xFFFFFF {
		return nil, errors.Errorf("MAVLink v2 msg ID %d exceeds 24-bit limit", frame.MsgID)
	}
	if len(frame.Payload) > MAVLinkV2MaxPayloadLen {
		return nil, errors.Errorf("MAVLink v2 payload length %d exceeds %d bytes", len(frame.Payload), MAVLinkV2MaxPayloadLen)
	}

	// Write the MAVLink v2 frame header prefix and addressing bytes.
	buf := make([]byte, MAVLinkV2HeaderLen+len(frame.Payload)+MAVLinkV2CRCLen)
	buf[0] = MAVLinkV2STX
	buf[1] = uint8(len(frame.Payload) & 0xFF)
	buf[2] = 0 // incompat_flags
	buf[3] = 0 // compat_flags
	buf[4] = frame.Seq
	buf[5] = frame.SystemID
	buf[6] = frame.ComponentID

	// Write the 24-bit message ID and copy payload bytes.
	buf[7] = uint8(frame.MsgID & 0xFF)
	buf[8] = uint8((frame.MsgID >> 8) & 0xFF)
	buf[9] = uint8((frame.MsgID >> 16) & 0xFF)
	copy(buf[MAVLinkV2HeaderLen:], frame.Payload)

	// Compute and append the little-endian X.25 CRC-16 checksum.
	crc := mavlinkComputeCRC(buf[1:MAVLinkV2HeaderLen+len(frame.Payload)], crcExtra)
	binary.LittleEndian.PutUint16(buf[MAVLinkV2HeaderLen+len(frame.Payload):], crc)
	return buf, nil
}

// DecodeMAVLinkV2 validates the STX marker, length, and X.25 CRC-16 (seeded by
// crcExtra) of raw and returns the decoded MAVLinkV2Frame.
func DecodeMAVLinkV2(raw []byte, crcExtra uint8) (MAVLinkV2Frame, error) {
	// Verify minimum length, STX marker, and exact frame length.
	if len(raw) < MAVLinkV2HeaderLen+MAVLinkV2CRCLen {
		return MAVLinkV2Frame{}, errors.Errorf("MAVLink v2 frame too short (%d bytes)", len(raw))
	}
	if raw[0] != MAVLinkV2STX {
		return MAVLinkV2Frame{}, errors.Errorf("invalid MAVLink v2 STX 0x%02X", raw[0])
	}
	payloadLen := int(raw[1])
	wantLen := MAVLinkV2HeaderLen + payloadLen + MAVLinkV2CRCLen
	if len(raw) != wantLen {
		return MAVLinkV2Frame{}, errors.Errorf("MAVLink v2 frame length %d != expected %d", len(raw), wantLen)
	}

	// Verify X.25 CRC-16 checksum against crcExtra.
	wantCRC := mavlinkComputeCRC(raw[1:MAVLinkV2HeaderLen+payloadLen], crcExtra)
	gotCRC := binary.LittleEndian.Uint16(raw[MAVLinkV2HeaderLen+payloadLen:])
	if gotCRC != wantCRC {
		return MAVLinkV2Frame{}, errors.Errorf("MAVLink v2 CRC mismatch: got 0x%04X, want 0x%04X", gotCRC, wantCRC)
	}

	// Unpack the header fields and copy the payload.
	msgID := uint32(raw[7]) | (uint32(raw[8]) << 8) | (uint32(raw[9]) << 16)
	payload := make([]byte, payloadLen)
	copy(payload, raw[MAVLinkV2HeaderLen:MAVLinkV2HeaderLen+payloadLen])
	return MAVLinkV2Frame{
		Seq:         raw[4],
		SystemID:    raw[5],
		ComponentID: raw[6],
		MsgID:       msgID,
		Payload:     payload,
	}, nil
}

// EncodeSetPositionTargetLocalNED encodes sp (Spacewave +Y-up) into a PX4
// MAVLink v2 SET_POSITION_TARGET_LOCAL_NED (msg 84) wire frame in Local NED.
func EncodeSetPositionTargetLocalNED(
	seq uint8,
	sysID uint8,
	compID uint8,
	targetSys uint8,
	targetComp uint8,
	timeBootMs uint32,
	sp PositionYawSetpoint,
) ([]byte, error) {
	// Convert Spacewave (+X east/right, +Y up, +Z south) to Local NED (N=-Z, E=X, D=-Y).
	nedN := float32(-sp.Position.Z)
	nedE := float32(sp.Position.X)
	nedD := float32(-sp.Position.Y)
	nedYaw := float32(-sp.YawRad)

	// Pack the Local NED timestamp, position, and yaw fields into payload.
	payload := make([]byte, MAVLinkSetPositionTargetPayloadLen)
	binary.LittleEndian.PutUint32(payload[0:4], timeBootMs)
	binary.LittleEndian.PutUint32(payload[4:8], math.Float32bits(nedN))
	binary.LittleEndian.PutUint32(payload[8:12], math.Float32bits(nedE))
	binary.LittleEndian.PutUint32(payload[12:16], math.Float32bits(nedD))
	binary.LittleEndian.PutUint32(payload[40:44], math.Float32bits(nedYaw))

	// Pack type mask, target IDs, and coordinate frame, then encode MAVLink v2.
	binary.LittleEndian.PutUint16(payload[48:50], MAVPositionTargetTypeMaskPosYaw)
	payload[50] = targetSys
	payload[51] = targetComp
	payload[52] = MAVFrameLocalNED
	return EncodeMAVLinkV2(MAVLinkV2Frame{
		Seq:         seq,
		SystemID:    sysID,
		ComponentID: compID,
		MsgID:       MAVLinkMsgIDSetPositionTargetLocalNED,
		Payload:     payload,
	}, MAVLinkCRCExtraSetPositionTargetLocalNED)
}

// DecodeSetPositionTargetLocalNED parses a MAVLink v2
// SET_POSITION_TARGET_LOCAL_NED wire frame back into a Spacewave +Y-up
// PositionYawSetpoint and its MAVLinkV2Frame header.
func DecodeSetPositionTargetLocalNED(raw []byte) (MAVLinkV2Frame, PositionYawSetpoint, error) {
	// Validate MAVLink v2 framing, CRC, message ID, and payload length.
	frame, err := DecodeMAVLinkV2(raw, MAVLinkCRCExtraSetPositionTargetLocalNED)
	if err != nil {
		return MAVLinkV2Frame{}, PositionYawSetpoint{}, err
	}
	if frame.MsgID != MAVLinkMsgIDSetPositionTargetLocalNED {
		return MAVLinkV2Frame{}, PositionYawSetpoint{}, errors.Errorf("unexpected MAVLink msg ID %d, want %d", frame.MsgID, MAVLinkMsgIDSetPositionTargetLocalNED)
	}
	if len(frame.Payload) != MAVLinkSetPositionTargetPayloadLen {
		return MAVLinkV2Frame{}, PositionYawSetpoint{}, errors.Errorf("invalid SET_POSITION_TARGET_LOCAL_NED payload len %d", len(frame.Payload))
	}

	// Unpack Local NED floats and convert back to Spacewave +Y-up coordinates.
	nedN := math.Float32frombits(binary.LittleEndian.Uint32(frame.Payload[4:8]))
	nedE := math.Float32frombits(binary.LittleEndian.Uint32(frame.Payload[8:12]))
	nedD := math.Float32frombits(binary.LittleEndian.Uint32(frame.Payload[12:16]))
	nedYaw := math.Float32frombits(binary.LittleEndian.Uint32(frame.Payload[40:44]))
	sp := PositionYawSetpoint{
		Position: s4wave_timeline_safety.Vec3{
			X: float64(nedE),
			Y: -float64(nedD),
			Z: -float64(nedN),
		},
		YawRad: -float64(nedYaw),
	}
	return frame, sp, nil
}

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

// EncodeCommandLong encodes cmd into a MAVLink v2 COMMAND_LONG (msg 76) frame.
func EncodeCommandLong(seq uint8, sysID uint8, compID uint8, cmd MAVLinkCommandLong) ([]byte, error) {
	// Pack params 1..7, command ID, target system/component, and confirmation.
	payload := make([]byte, MAVLinkCommandLongPayloadLen)
	for i := range 7 {
		binary.LittleEndian.PutUint32(payload[i*4:(i+1)*4], math.Float32bits(cmd.Params[i]))
	}
	binary.LittleEndian.PutUint16(payload[28:30], cmd.Command)
	payload[30] = cmd.TargetSystem
	payload[31] = cmd.TargetComponent
	payload[32] = cmd.Confirmation
	return EncodeMAVLinkV2(MAVLinkV2Frame{
		Seq:         seq,
		SystemID:    sysID,
		ComponentID: compID,
		MsgID:       MAVLinkMsgIDCommandLong,
		Payload:     payload,
	}, MAVLinkCRCExtraCommandLong)
}

// DecodeCommandLong parses a MAVLink v2 COMMAND_LONG wire frame.
func DecodeCommandLong(raw []byte) (MAVLinkV2Frame, MAVLinkCommandLong, error) {
	// Validate MAVLink v2 framing, CRC, message ID, and payload length.
	frame, err := DecodeMAVLinkV2(raw, MAVLinkCRCExtraCommandLong)
	if err != nil {
		return MAVLinkV2Frame{}, MAVLinkCommandLong{}, err
	}
	if frame.MsgID != MAVLinkMsgIDCommandLong {
		return MAVLinkV2Frame{}, MAVLinkCommandLong{}, errors.Errorf("unexpected MAVLink msg ID %d, want %d", frame.MsgID, MAVLinkMsgIDCommandLong)
	}
	if len(frame.Payload) != MAVLinkCommandLongPayloadLen {
		return MAVLinkV2Frame{}, MAVLinkCommandLong{}, errors.Errorf("invalid COMMAND_LONG payload len %d", len(frame.Payload))
	}

	// Unpack the 7 parameters and command header fields.
	var cmd MAVLinkCommandLong
	for i := range 7 {
		cmd.Params[i] = math.Float32frombits(binary.LittleEndian.Uint32(frame.Payload[i*4 : (i+1)*4]))
	}
	cmd.Command = binary.LittleEndian.Uint16(frame.Payload[28:30])
	cmd.TargetSystem = frame.Payload[30]
	cmd.TargetComponent = frame.Payload[31]
	cmd.Confirmation = frame.Payload[32]
	return frame, cmd, nil
}

// MAVLinkTransport delivers encoded MAVLink v2 wire frames to a PX4 autopilot.
type MAVLinkTransport interface {
	// SendFrame transmits a complete MAVLink v2 packet frame.
	SendFrame(ctx context.Context, frame []byte) error
}

// StreamMAVLinkTransport writes MAVLink v2 wire frames to an io.Writer.
type StreamMAVLinkTransport struct {
	mu sync.Mutex
	w  io.Writer
}

// NewStreamMAVLinkTransport constructs a StreamMAVLinkTransport targeting w.
func NewStreamMAVLinkTransport(w io.Writer) *StreamMAVLinkTransport {
	return &StreamMAVLinkTransport{w: w}
}

// SendFrame writes a complete MAVLink v2 wire frame to the underlying writer.
func (t *StreamMAVLinkTransport) SendFrame(ctx context.Context, frame []byte) error {
	// Check context cancellation and write the complete frame under mutex.
	if err := ctx.Err(); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	_, err := t.w.Write(frame)
	return err
}

// PX4Config configures a PX4Controller's MAVLink system/component addressing.
type PX4Config struct {
	// Transport delivers encoded MAVLink v2 frames to PX4.
	Transport MAVLinkTransport
	// SystemID is the ground-station/companion MAVLink system ID (default 255).
	SystemID uint8
	// ComponentID is the companion MAVLink component ID (default 190).
	ComponentID uint8
	// TargetSystem is the PX4 vehicle MAVLink system ID (default 1).
	TargetSystem uint8
	// TargetComponent is the PX4 autopilot MAVLink component ID (default 1).
	TargetComponent uint8
	// NowFunc optionally overrides the local clock (nanoseconds).
	NowFunc func() int64
}

// PX4Controller implements FlightController using PX4 MAVLink v2 offboard
// messages (SET_POSITION_TARGET_LOCAL_NED and COMMAND_LONG).
type PX4Controller struct {
	transport  MAVLinkTransport
	sysID      uint8
	compID     uint8
	targetSys  uint8
	targetComp uint8
	bootNs     int64
	nowFunc    func() int64
	seq        atomic.Uint32

	mu    sync.Mutex
	state TelemetryState
}

// NewPX4Controller constructs a PX4Controller from cfg.
func NewPX4Controller(cfg PX4Config) (*PX4Controller, error) {
	// Validate required transport and apply sender/target MAVLink ID defaults.
	if cfg.Transport == nil {
		return nil, errors.New("MAVLink transport is required")
	}
	sysID, compID := cfg.SystemID, cfg.ComponentID
	if sysID == 0 {
		sysID = 255
	}
	if compID == 0 {
		compID = 190
	}
	targetSys, targetComp := cfg.TargetSystem, cfg.TargetComponent
	if targetSys == 0 {
		targetSys = 1
	}
	if targetComp == 0 {
		targetComp = 1
	}

	// Resolve clock and initialize the controller in a landed idle state.
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = func() int64 { return time.Now().UnixNano() }
	}
	now := nowFn()
	return &PX4Controller{
		transport:  cfg.Transport,
		sysID:      sysID,
		compID:     compID,
		targetSys:  targetSys,
		targetComp: targetComp,
		bootNs:     now,
		nowFunc:    nowFn,
		state: TelemetryState{
			Landed:      true,
			UpdatedAtNs: now,
		},
	}, nil
}

// nextSeq returns the next wrapping 8-bit MAVLink packet sequence number.
func (p *PX4Controller) nextSeq() uint8 {
	return uint8((p.seq.Add(1) - 1) & 0xFF)
}

// timeBootMs returns milliseconds elapsed since bootNs as a wrapping uint32.
func (p *PX4Controller) timeBootMs() uint32 {
	elapsed := p.nowFunc() - p.bootNs
	if elapsed <= 0 {
		return 0
	}
	return uint32((elapsed / int64(time.Millisecond)) & 0xFFFFFFFF)
}

// Arm sends MAV_CMD_COMPONENT_ARM_DISARM (param1=1) via MAVLink COMMAND_LONG.
func (p *PX4Controller) Arm(ctx context.Context) error {
	// Encode and transmit the MAVLink arm command.
	frame, err := EncodeCommandLong(p.nextSeq(), p.sysID, p.compID, MAVLinkCommandLong{
		Command:         MAVCmdComponentArmDisarm,
		TargetSystem:    p.targetSys,
		TargetComponent: p.targetComp,
		Params:          [7]float32{1},
	})
	if err != nil {
		return err
	}
	if err := p.transport.SendFrame(ctx, frame); err != nil {
		return errors.Wrap(err, "send MAVLink arm command")
	}

	// Update local armed state.
	p.mu.Lock()
	p.state.Armed = true
	p.state.EmergencyLanding = false
	p.state.UpdatedAtNs = p.nowFunc()
	p.mu.Unlock()
	return nil
}

// Disarm sends MAV_CMD_COMPONENT_ARM_DISARM (param1=0) via MAVLink COMMAND_LONG.
func (p *PX4Controller) Disarm(ctx context.Context) error {
	// Encode and transmit the MAVLink disarm command.
	frame, err := EncodeCommandLong(p.nextSeq(), p.sysID, p.compID, MAVLinkCommandLong{
		Command:         MAVCmdComponentArmDisarm,
		TargetSystem:    p.targetSys,
		TargetComponent: p.targetComp,
		Params:          [7]float32{0},
	})
	if err != nil {
		return err
	}
	if err := p.transport.SendFrame(ctx, frame); err != nil {
		return errors.Wrap(err, "send MAVLink disarm command")
	}

	// Update local disarmed state.
	p.mu.Lock()
	p.state.Armed = false
	p.state.SpeedMps = 0
	p.state.UpdatedAtNs = p.nowFunc()
	p.mu.Unlock()
	return nil
}

// SendPositionYawSetpoint encodes sp as SET_POSITION_TARGET_LOCAL_NED and
// transmits it over the MAVLink transport.
func (p *PX4Controller) SendPositionYawSetpoint(ctx context.Context, sp PositionYawSetpoint) error {
	// Refuse offboard setpoints while disarmed or emergency landing.
	p.mu.Lock()
	armed := p.state.Armed
	landing := p.state.EmergencyLanding
	p.mu.Unlock()
	if landing {
		return ErrControllerEmergencyLanding
	}
	if !armed {
		return ErrControllerNotArmed
	}

	// Encode and transmit the Local NED setpoint frame.
	frame, err := EncodeSetPositionTargetLocalNED(
		p.nextSeq(), p.sysID, p.compID, p.targetSys, p.targetComp, p.timeBootMs(), sp,
	)
	if err != nil {
		return err
	}
	if err := p.transport.SendFrame(ctx, frame); err != nil {
		return errors.Wrap(err, "send MAVLink position setpoint")
	}
	return nil
}

// EmergencyLand sends MAV_CMD_NAV_LAND targeting floorAltitudeM over MAVLink.
func (p *PX4Controller) EmergencyLand(ctx context.Context, floorAltitudeM float64, _ float64) error {
	// Latch local emergency landing state before transmitting MAV_CMD_NAV_LAND.
	p.mu.Lock()
	p.state.EmergencyLanding = true
	p.state.UpdatedAtNs = p.nowFunc()
	p.mu.Unlock()

	// Encode and transmit MAV_CMD_NAV_LAND with target altitude in param7.
	frame, err := EncodeCommandLong(p.nextSeq(), p.sysID, p.compID, MAVLinkCommandLong{
		Command:         MAVCmdNavLand,
		TargetSystem:    p.targetSys,
		TargetComponent: p.targetComp,
		Params:          [7]float32{0, 0, 0, 0, 0, 0, float32(floorAltitudeM)},
	})
	if err != nil {
		return err
	}
	if err := p.transport.SendFrame(ctx, frame); err != nil {
		return errors.Wrap(err, "send MAVLink emergency land")
	}
	return nil
}

// UpdateObservedPose records external localization telemetry on the controller.
func (p *PX4Controller) UpdateObservedPose(pos s4wave_timeline_safety.Vec3, yawRad float64, speedMps float64, floorAltM float64) {
	// Store the observed pose and update the landed predicate.
	p.mu.Lock()
	p.state.Position = pos
	p.state.YawRad = yawRad
	p.state.SpeedMps = speedMps
	p.state.Landed = pos.Y <= floorAltM+s4wave_timeline_safety.DefaultLandedToleranceM && math.Abs(speedMps) <= 0.1
	p.state.UpdatedAtNs = p.nowFunc()
	p.mu.Unlock()
}

// Telemetry returns a copy of the controller's latest TelemetryState.
func (p *PX4Controller) Telemetry() TelemetryState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state
}

// _ is a type assertion.
var _ FlightController = (*PX4Controller)(nil)
