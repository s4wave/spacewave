package dst

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestDSTSingleSeedDeterminism proves that running the full s4db + block_gc
// fault-injection simulation twice from the same single seed produces bit-for-bit
// identical JSONL traces and fault statistics.
func TestDSTSingleSeedDeterminism(t *testing.T) {
	ctx := t.Context()
	var traceA, traceB bytes.Buffer
	resA, err := RunSimulation(ctx, SimConfig{Seed: 20261208, Steps: 48, Trace: &traceA})
	if err != nil {
		t.Fatalf("run A failed: %v", err)
	}
	resB, err := RunSimulation(ctx, SimConfig{Seed: 20261208, Steps: 48, Trace: &traceB})
	if err != nil {
		t.Fatalf("run B failed: %v", err)
	}

	// Verify exact trace and summary determinism across runs.
	if !bytes.Equal(traceA.Bytes(), traceB.Bytes()) {
		t.Fatalf("traces diverged for identical seed 20261208 (lenA=%d lenB=%d)", traceA.Len(), traceB.Len())
	}
	if resA != resB {
		t.Fatalf("SimResult diverged for identical seed: A=%+v B=%+v", resA, resB)
	}
	if resA.AuditsRun == 0 || resA.TraceStates < 10 {
		t.Fatalf("expected meaningful simulation coverage, got %+v", resA)
	}

	// Validate the exported trace through tla-ts trace-check when configured.
	maybeValidateTrace(t, "determinism-20261208.jsonl", traceA.Bytes(), true)
}

// TestDSTMultiSeedCrashAndGC exercises s4db + block_gc across multiple seeded
// runs covering CrashAfter, ENOSPC with torn prefixes, failed fsync with torn
// prefixes, ordered/durable commits, DAG pinning, and virtual-clock GC sweeps.
func TestDSTMultiSeedCrashAndGC(t *testing.T) {
	// Allow nightly CI to scale seed count and step depth via environment variables.
	seeds := envInt("DST_SEEDS", 8)
	steps := envInt("DST_STEPS", 72)
	traceDir := os.Getenv("DST_TRACE_DIR")
	if traceDir != "" {
		if err := os.MkdirAll(traceDir, 0o755); err != nil {
			t.Fatalf("create DST_TRACE_DIR: %v", err)
		}
	}

	// Run every seed and aggregate fault coverage to prove every fault class actually fired.
	var totalNoSpace, totalFsync, totalCrashes, totalTorn, totalPowerLosses, totalRecoveries, totalReclaimed, totalAudits int
	for i := range seeds {
		seed := uint64(1000 + i)
		var buf bytes.Buffer
		res, err := RunSimulation(t.Context(), SimConfig{
			Seed:  seed,
			Steps: steps,
			Trace: &buf,
		})
		if err != nil {
			t.Fatalf("seed %d failed at step %d (%s): %v", seed, res.FailureStep, res.FailureKind, err)
		}
		totalNoSpace += res.Faults.NoSpaceInjected
		totalFsync += res.Faults.FsyncDropsInjected
		totalCrashes += res.Faults.CrashesInjected
		totalTorn += res.Faults.TornPrefixesWritten
		totalPowerLosses += res.Faults.PowerLosses
		totalRecoveries += res.Recoveries
		totalReclaimed += res.BlocksReclaimed
		totalAudits += res.AuditsRun

		// Persist trace when DST_TRACE_DIR is set and validate via tla-ts if configured.
		name := "dst-seed-" + strconv.FormatUint(seed, 10) + ".jsonl"
		if traceDir != "" {
			if err := os.WriteFile(filepath.Join(traceDir, name), buf.Bytes(), 0o644); err != nil {
				t.Fatalf("write trace %s: %v", name, err)
			}
		}
		maybeValidateTrace(t, name, buf.Bytes(), true)
	}

	// Require every fault class, torn prefix, recovery, GC reclaim, and audit to execute.
	if totalPowerLosses == 0 || totalRecoveries == 0 || totalNoSpace == 0 || totalFsync == 0 ||
		totalCrashes == 0 || totalTorn == 0 || totalReclaimed == 0 || totalAudits == 0 {
		t.Fatalf(
			"insufficient fault/GC coverage across %d seeds: powerLosses=%d recoveries=%d crashes=%d noSpace=%d fsyncDrops=%d torn=%d reclaimed=%d audits=%d",
			seeds, totalPowerLosses, totalRecoveries, totalCrashes, totalNoSpace, totalFsync, totalTorn, totalReclaimed, totalAudits,
		)
	}
}

// TestDSTCatchesInjectedBugFromSeed proves that deliberate retention and
// durability bugs fail deterministically at the exact same step from a single
// seed, trigger -tags=dst_assert panics when enabled, and fail tla-ts trace-check.
func TestDSTCatchesInjectedBugFromSeed(t *testing.T) {
	cases := []struct {
		name      string
		bug       BugInjection
		seed      uint64
		wantKind  string
		wantMatch string
	}{
		{
			name:      "reclaim-pinned",
			bug:       BugReclaimPinned,
			seed:      4242,
			wantKind:  "pinned-not-live",
			wantMatch: "missing from live set",
		},
		{
			name:      "drop-durable-on-crash",
			bug:       BugDropDurableOnCrash,
			seed:      7331,
			wantKind:  "durable-block-lost",
			wantMatch: "lost after crash recovery",
		},
	}

	// Run each injected bug twice from the same seed and verify identical failure capture.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runOnce := func() (SimResult, string, []byte) {
				var trace bytes.Buffer
				var panicMsg string
				var res SimResult
				var err error
				func() {
					defer func() {
						if r := recover(); r != nil {
							s, ok := r.(string)
							if !ok {
								t.Fatalf("unexpected non-string panic: %T %v", r, r)
							}
							panicMsg = s
						}
					}()
					res, err = RunSimulation(t.Context(), SimConfig{
						Seed:      tc.seed,
						Steps:     24,
						Trace:     &trace,
						InjectBug: tc.bug,
					})
				}()
				if AssertEnabled() {
					if !strings.Contains(panicMsg, "dst invariant violation:") || !strings.Contains(panicMsg, tc.wantMatch) {
						t.Fatalf("with -tags=dst_assert expected panic containing %q, got panic=%q err=%v", tc.wantMatch, panicMsg, err)
					}
					return res, panicMsg, trace.Bytes()
				}
				if err == nil {
					t.Fatalf("expected error for injected bug %s, got nil", tc.name)
				}
				if res.FailureKind != tc.wantKind || !strings.Contains(err.Error(), tc.wantMatch) {
					t.Fatalf("failure kind = %q err = %v, want kind=%q match=%q", res.FailureKind, err, tc.wantKind, tc.wantMatch)
				}
				return res, err.Error(), trace.Bytes()
			}

			// Replay the exact same seed and prove identical failure step, message, and trace.
			res1, msg1, trace1 := runOnce()
			res2, msg2, trace2 := runOnce()
			if msg1 != msg2 || res1.FailureStep != res2.FailureStep || !bytes.Equal(trace1, trace2) {
				t.Fatalf("bug replay not deterministic: run1=(step=%d msg=%q) run2=(step=%d msg=%q)", res1.FailureStep, msg1, res2.FailureStep, msg2)
			}

			// Optionally persist the buggy trace and verify tla-ts trace-check rejects it.
			if traceDir := os.Getenv("DST_TRACE_DIR"); traceDir != "" {
				if err := os.MkdirAll(traceDir, 0o755); err != nil {
					t.Fatalf("create DST_TRACE_DIR: %v", err)
				}
				if err := os.WriteFile(filepath.Join(traceDir, "bug-"+tc.name+".jsonl"), trace1, 0o644); err != nil {
					t.Fatalf("write bug trace %s: %v", tc.name, err)
				}
			}
			maybeValidateTrace(t, "bug-"+tc.name+".jsonl", trace1, false)
		})
	}
}

// maybeValidateTrace invokes TLA_TS_CLI (when set in the environment) to stream
// traceBytes through `tla-ts trace-check DSTDurability.tla DSTDurability.tracecfg`.
func maybeValidateTrace(t *testing.T, name string, traceBytes []byte, expectPass bool) {
	t.Helper()
	cli := os.Getenv("TLA_TS_CLI")
	if cli == "" {
		return
	}

	// Stream the trace bytes directly into tla-ts trace-check via stdin.
	cmd := exec.Command("node", cli, "trace-check", "DSTDurability.tla", "DSTDurability.tracecfg", "-")
	cmd.Stdin = bytes.NewReader(traceBytes)
	out, err := cmd.CombinedOutput()
	if expectPass && err != nil {
		t.Fatalf("tla-ts trace-check failed on valid trace %s: %v\n%s", name, err, string(out))
	}
	if !expectPass && err == nil {
		t.Fatalf("tla-ts trace-check unexpectedly accepted buggy trace %s:\n%s", name, string(out))
	}
}

// envInt parses a positive integer environment override or returns fallback.
func envInt(key string, fallback int) int {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}
