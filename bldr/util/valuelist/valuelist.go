package valuelist

import (
	"context"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/sirupsen/logrus"
)

// WatchDirectiveResponse is a response message type.
type WatchDirectiveResponse[T any] interface {
	// GetValueId returns the value ID.
	GetValueId() uint32
	// GetIdle gets the idle field.
	//
	// 0 = no change
	// 1 = not idle
	// 2 = idle
	GetIdle() uint32
	// GetRemoved gets the removed field.
	GetRemoved() bool
	// GetValue gets the value field.
	GetValue() T

	// SetValueId sets the value id field.
	SetValueId(id uint32)
	// SetIdle sets the idle field.
	//
	// 0 = no change
	// 1 = not idle
	// 2 = idle
	SetIdle(idle uint32)
	// SetRemoved sets the removed field.
	SetRemoved(removed bool)
	// SetValue sets the value field.
	SetValue(val T)
}

// WatchDirective adds a directive and watches the list of values, sending
// update messages over the stream.
//
// T is the type of the value and R is the type of the response message.
// errCh is an optional error channel to interrupt the operation.
func WatchDirective[T any, R WatchDirectiveResponse[T]](
	ctx context.Context,
	b bus.Bus,
	dir directive.Directive,
	ctor func() R,
	send func(msg R) error,
	errCh <-chan error,
) error {
	// Create the broadcast and an indexed send queue so coalescing updates by
	// value ID stays O(1) instead of scanning the queue on every write.
	type queuedMsg struct {
		msg   R
		valid bool
	}
	var bcast broadcast.Broadcast
	var sendQueue []queuedMsg
	posByValueID := make(map[uint32]int)

	// Snapshot the initial wait channel under the broadcast lock.
	var waitCh <-chan struct{}
	bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		waitCh = getWaitCh()
	})

	// Queue send messages, tombstoning any queued message with the same value ID
	// and compacting when tombstones dominate so a stalled send cannot grow
	// sendQueue past O(distinct IDs).
	queueSend := func(msg R) {
		bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
			// Invalidate any earlier queued update for this value ID, then append.
			id := msg.GetValueId()
			if prevIdx, ok := posByValueID[id]; ok {
				var zero R
				sendQueue[prevIdx] = queuedMsg{msg: zero, valid: false}
			}
			posByValueID[id] = len(sendQueue)
			sendQueue = append(sendQueue, queuedMsg{msg: msg, valid: true})

			// Compact live entries in place when tombstones exceed live entries.
			if len(sendQueue) >= 64 && len(sendQueue) > 2*len(posByValueID) {
				writeIdx := 0
				for _, entry := range sendQueue {
					if !entry.valid {
						continue
					}
					sendQueue[writeIdx] = entry
					posByValueID[entry.msg.GetValueId()] = writeIdx
					writeIdx++
				}
				clear(sendQueue[writeIdx:])
				sendQueue = sendQueue[:writeIdx]
			}
			broadcast()
		})
	}

	// Add the directive with callbacks that queue added and removed values.
	di, dirRef, err := b.AddDirective(
		ctx,
		dir,
		bus.NewCallbackHandler(
			func(av directive.AttachedValue) {
				v, ok := av.GetValue().(T)
				if ok {
					msg := ctor()
					msg.SetValueId(av.GetValueID())
					msg.SetValue(v)
					msg.SetRemoved(false)
					queueSend(msg)
				}
			}, func(av directive.AttachedValue) {
				_, ok := av.GetValue().(T)
				if ok {
					msg := ctor()
					msg.SetValueId(av.GetValueID())
					msg.SetRemoved(true)
					queueSend(msg)
				}
			},
			nil,
		),
	)
	if err != nil {
		return err
	}
	defer dirRef.Release()

	// Queue an idle-state message whenever the directive idle state changes.
	var wasIdle atomic.Bool
	defer di.AddIdleCallback(func(isIdle bool, _ []error) {
		// Skip repeated idle callbacks and encode the new idle state.
		if wasIdle.Swap(isIdle) == isIdle {
			return
		}
		idleVal := uint32(1)
		if isIdle {
			idleVal = 2
		}
		msg := ctor()
		msg.SetIdle(idleVal)
		queueSend(msg)
	})()

	// Wait for queue updates and forward each queued message to the stream.
	for {
		select {
		case <-ctx.Done():
			return context.Canceled
		case err := <-errCh:
			return err
		case <-waitCh:
		}

		var writeQueue []queuedMsg
		bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
			writeQueue = sendQueue
			sendQueue = nil
			clear(posByValueID)
			waitCh = getWaitCh()
		})
		for _, entry := range writeQueue {
			if !entry.valid {
				continue
			}
			if err := send(entry.msg); err != nil {
				return err
			}
		}
	}
}

// WatchDirectiveViaStream resolves a directive by watching a value stream.
//
// T is the type of the value and R is the type of the response message.
// idle is an optional callback when the result is marked idle.
// the stream will be closed on return.
// returnOnIdle returns nil if the result is marked idle.
func WatchDirectiveViaStream[T any, R WatchDirectiveResponse[T]](
	ctx context.Context,
	strm srpc.StreamRecv[R],
	hnd directive.ValueHandler,
	idle func(isIdle bool),
	returnOnIdle bool,
	le *logrus.Entry,
) (rerr error) {
	defer func() {
		_ = strm.CloseSend()
		if err := strm.Close(); rerr == nil && err != nil {
			rerr = err
		}
	}()

	// localIDs maps remote value IDs to the IDs assigned by hnd.
	localIDs := make(map[uint32]uint32)
	for {
		if ctx.Err() != nil {
			return context.Canceled
		}

		msg, err := strm.Recv()
		if err != nil {
			return err
		}

		valueID := msg.GetValueId()
		if valueID != 0 {
			if localID, ok := localIDs[valueID]; ok {
				delete(localIDs, valueID)
				_, _ = hnd.RemoveValue(localID)
			}
			if !msg.GetRemoved() {
				if localID, accepted := hnd.AddValue(msg.GetValue()); accepted {
					localIDs[valueID] = localID
				}
			}
		}

		idleVal := msg.GetIdle()
		if idleVal != 0 {
			isIdle := idleVal != 1
			if idle != nil {
				idle(isIdle)
			}
			if returnOnIdle && isIdle {
				return nil
			}
		}
	}
}
