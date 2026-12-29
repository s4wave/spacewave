// Package forge_worker_runtime hosts the Forge Worker execution runtime,
// capacity admission, and sandbox reconciliation for a linked Device peer.
package forge_worker_runtime

import (
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
)

// WorkerType is the ObjectType for forge/worker objects.
// WorkerType uses forgeWorkerFactory, which returns a
// PersistentExecutionService invoker when the session peer ID matches the
// Worker's linked keypair.
var WorkerType = objecttype.NewObjectType(forge_worker.WorkerTypeID, forgeWorkerFactory)
