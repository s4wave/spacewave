package s4wave_timeline_controllane

import (
	"bytes"
	"context"
	"io"
	"sync"

	"github.com/pkg/errors"
	s4wave_timeline_sacn "github.com/s4wave/spacewave/sdk/timeline/sacn"
)

// Player emits evaluated lane Frames to device outputs: every DMX universe
// on each frame, as sACN refreshes require, and each MIDI or OSC message only
// when its encoded bytes change. It is safe for concurrent use.
type Player struct {
	// dmx sends DMX universes, or nil to drop them.
	dmx *s4wave_timeline_sacn.Sender
	// midi receives raw MIDI bytes, or nil to drop them.
	midi io.Writer
	// osc receives one OSC message per Write, as a connected UDP socket does,
	// or nil to drop them.
	osc io.Writer

	// mtx guards last and serializes writes.
	mtx sync.Mutex
	// last is the newest message sent per lane key.
	last map[string][]byte
}

// NewPlayer builds a Player on the given outputs. Any output may be nil.
func NewPlayer(dmx *s4wave_timeline_sacn.Sender, midi io.Writer, osc io.Writer) *Player {
	return &Player{dmx: dmx, midi: midi, osc: osc, last: make(map[string][]byte)}
}

// Emit sends frame to the outputs.
func (p *Player) Emit(ctx context.Context, frame *Frame) error {
	// Send every DMX universe in ascending order.
	if p.dmx != nil {
		for _, univ := range frame.Universes() {
			if err := p.dmx.Send(ctx, univ, frame.DMX[univ], 0); err != nil {
				return errors.Wrapf(err, "send dmx universe %d", univ)
			}
		}
	}

	// Send changed MIDI and OSC messages under the player lock.
	p.mtx.Lock()
	defer p.mtx.Unlock()
	if err := p.emitChanged("midi", p.midi, frame.MIDI); err != nil {
		return errors.Wrap(err, "send midi")
	}
	return errors.Wrap(p.emitChanged("osc", p.osc, frame.OSC), "send osc")
}

// emitChanged writes each message in msgs whose bytes differ from the last
// message sent for its lane.
func (p *Player) emitChanged(kind string, w io.Writer, msgs []LaneMessage) error {
	// Drop messages without an output.
	if w == nil {
		return nil
	}

	// Write and remember each changed lane message.
	for _, msg := range msgs {
		key := kind + "/" + msg.TrackID + "/" + msg.ClipID
		if bytes.Equal(p.last[key], msg.Data) {
			continue
		}
		if _, err := w.Write(msg.Data); err != nil {
			return err
		}
		p.last[key] = msg.Data
	}
	return nil
}
