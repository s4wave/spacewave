package plugin_host_web

import (
	"context"
	"maps"
	"strconv"
	"strings"

	web_worker "github.com/s4wave/spacewave/bldr/web/worker"
	"github.com/sirupsen/logrus"
)

// workerListingDoc is the part of a WebDocument that lists workers.
type workerListingDoc interface {
	// GetWebDocumentUuid returns the web document identifier.
	GetWebDocumentUuid() string
	// GetWebWorkers returns the current snapshot of active WebWorkers.
	GetWebWorkers(ctx context.Context) (map[string]web_worker.WebWorker, error)
}

// workerAttemptGeneration names one worker creation attempt of a plugin
// execution. Every CreateWebWorker call gets its own generation so the
// document status of one attempt, including the deletion record a removed
// attempt leaves behind, never reads as the status of a later attempt.
func workerAttemptGeneration(executionID string, attempt int) string {
	return executionID + "/" + strconv.Itoa(attempt)
}

// ownsWorkerGeneration reports whether generation names a creation attempt of
// the execution executionID. Execution IDs are alphanumeric, so the separator
// keeps one execution's prefix from matching another's.
func ownsWorkerGeneration(executionID, generation string) bool {
	return strings.HasPrefix(generation, executionID+"/")
}

// removeWebWorkerInstances removes web workers matching the plugin worker ID
// for which shouldRemove returns true, and returns the workers that matched.
// The caller decides which generations are stale: tracking startup keeps the
// ready worker of the current execution, while execution cleanup removes only
// its own generation.
func removeWebWorkerInstances(
	ctx context.Context,
	doc workerListingDoc,
	le *logrus.Entry,
	webRuntimeID string,
	pluginWebWorkerID string,
	shouldRemove func(generation string) bool,
) (map[string]web_worker.WebWorker, error) {
	// Read the current web worker snapshot from the document.
	docWebWorkers, err := doc.GetWebWorkers(ctx)
	if err != nil {
		return nil, err
	}

	// Clone the snapshot and remove every worker outside the plugin ID or the removal filter.
	docWebWorkers = maps.Clone(docWebWorkers)
	for id, worker := range docWebWorkers {
		if worker.GetId() != pluginWebWorkerID || !shouldRemove(worker.GetGeneration()) {
			delete(docWebWorkers, id)
			continue
		}

		// Remove the matching worker, tolerating removal errors as warnings.
		le.
			WithFields(logrus.Fields{
				"web-document": doc.GetWebDocumentUuid(),
				"web-runtime":  webRuntimeID,
				"web-worker":   pluginWebWorkerID,
				"generation":   worker.GetGeneration(),
			}).
			Debug("removing old instance of web worker")
		_, err := worker.Remove(ctx)
		if err != nil {
			le.WithError(err).Warn("unable to remove old web worker instance")
		}
	}

	return docWebWorkers, nil
}

// removeStaleWebWorkerInstances removes workers left by previous executions of
// the plugin. Workers whose generation executionID owns belong to this
// execution and are never removed. Every other generation is a stale predecessor under the
// scheduler's single-execution-per-plugin contract, including workers left
// behind when a previous execution crashed without cleanup.
func removeStaleWebWorkerInstances(
	ctx context.Context,
	doc workerListingDoc,
	le *logrus.Entry,
	webRuntimeID string,
	pluginWebWorkerID string,
	executionID string,
) (map[string]web_worker.WebWorker, error) {
	return removeWebWorkerInstances(
		ctx, doc, le, webRuntimeID, pluginWebWorkerID,
		func(generation string) bool { return !ownsWorkerGeneration(executionID, generation) },
	)
}

// removeOwnWebWorkerInstances removes only the workers this execution created,
// across all of its creation attempts.
// It runs when the execution exits so no instance of its generation survives.
func removeOwnWebWorkerInstances(
	ctx context.Context,
	doc workerListingDoc,
	le *logrus.Entry,
	webRuntimeID string,
	pluginWebWorkerID string,
	executionID string,
) (map[string]web_worker.WebWorker, error) {
	return removeWebWorkerInstances(
		ctx, doc, le, webRuntimeID, pluginWebWorkerID,
		func(generation string) bool { return ownsWorkerGeneration(executionID, generation) },
	)
}
