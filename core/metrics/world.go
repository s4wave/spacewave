//go:build !js

package metrics

import (
	"strconv"

	"github.com/aperturerobotics/go-prometheus-client-lite/prometheus"
	world_block "github.com/s4wave/spacewave/db/world/block"
)

// worldStoredPagesDesc and the following variables describe World metrics.
var (
	worldStoredPagesDesc = prometheus.NewDesc(
		"spacewave_world_stored_pages_total",
		"World pages the process's Spaces stored, by the part of the World that holds them and their level below the World block, since it started.",
		[]string{"tree", "level"}, nil,
	)
	worldStoredPageBytesDesc = prometheus.NewDesc(
		"spacewave_world_stored_page_bytes_total",
		"Stored length of those pages, by tree and level, since the process started.",
		[]string{"tree", "level"}, nil,
	)
	worldForkedWritesDesc = prometheus.NewDesc(
		"spacewave_world_forked_writes_total",
		"Remote writes of each Space that forks them, by outcome, since the process started. "+
			"committed: committed from a fork. touched: refused, since another commit changed a read. "+
			"unlisted: refused, since the changes after the fork were not kept. held: held the writer from open.",
		[]string{"space", "outcome"}, nil,
	)
)

// worldCollector reports the World pages the process stored and the outcomes of
// its forked writes.
type worldCollector struct{}

// Describe sends the World metric descriptors.
func (worldCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- worldStoredPagesDesc
	ch <- worldStoredPageBytesDesc
	ch <- worldForkedWritesDesc
}

// Collect sends the counts as of now.
func (worldCollector) Collect(ch chan<- prometheus.Metric) {
	// Send the stored pages.
	for key, n := range world_block.StoredPages.Snapshot() {
		tree, level := key.Tree.String(), strconv.Itoa(key.Level)
		ch <- prometheus.MustNewConstMetric(worldStoredPagesDesc, prometheus.CounterValue, float64(n.Pages), tree, level)
		ch <- prometheus.MustNewConstMetric(worldStoredPageBytesDesc, prometheus.CounterValue, float64(n.Bytes), tree, level)
	}

	// Send each Space's forked write outcomes.
	world_block.EachForkedWriteStats(func(space string, stats *world_block.ForkedWriteStats) {
		for outcome, n := range map[string]uint64{
			"committed": stats.Committed.Load(),
			"touched":   stats.Touched.Load(),
			"unlisted":  stats.Unlisted.Load(),
			"held":      stats.Held.Load(),
		} {
			ch <- prometheus.MustNewConstMetric(worldForkedWritesDesc, prometheus.CounterValue, float64(n), space, outcome)
		}
	})
}
