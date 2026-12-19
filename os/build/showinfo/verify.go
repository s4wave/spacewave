package os_build_showinfo

import (
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
)

// ExecutionAudit summarizes whether actual execution matched the preview plan.
type ExecutionAudit struct {
	// Matches reports whether zero mismatches were detected against the preview.
	Matches bool
	// Mismatches lists every divergence observed between preview and actual execution.
	Mismatches []string
	// ReusedCount counts actual executions satisfied from cache without compiling.
	ReusedCount int
	// CompiledCount counts actual executions that ran compilation.
	CompiledCount int
}

// VerifyExecutionAgainstPreview checks actual package executions and assembly inputs against preview.
func VerifyExecutionAgainstPreview(
	preview *PreviewPlan,
	actual []ActualPackageExecution,
	assembledPackages []string,
) (*ExecutionAudit, error) {
	// Require a non-nil preview plan before auditing execution records.
	if preview == nil {
		return nil, ErrEmptyGraph
	}

	// Index actual executions by package name and count reused vs compiled executions.
	audit := &ExecutionAudit{}
	actualByName := make(map[string]ActualPackageExecution, len(actual))
	for _, exec := range actual {
		if _, dup := actualByName[exec.Name]; dup {
			audit.Mismatches = append(audit.Mismatches, "duplicate execution record for package "+exec.Name)
			continue
		}
		actualByName[exec.Name] = exec
		if exec.Cached && !exec.Compiled {
			audit.ReusedCount++
		}
		if exec.Compiled {
			audit.CompiledCount++
		}
	}

	// Verify every planned node against its recorded execution outcome.
	previewByName := make(map[string]*PreviewNode, len(preview.Nodes))
	for _, node := range preview.Nodes {
		previewByName[node.Name] = node
		exec, ok := actualByName[node.Name]
		if !ok {
			audit.Mismatches = append(audit.Mismatches, "missing execution record for package "+node.Name)
			continue
		}
		if exec.ReuseKey != "" && exec.ReuseKey != node.ReuseKey {
			audit.Mismatches = append(
				audit.Mismatches,
				"package "+node.Name+" reuse key mismatch: expected "+node.ReuseKey+", got "+exec.ReuseKey,
			)
		}
		checkNodeExecution(audit, node, exec)
	}

	// Report any unexpected package that ran outside the preview plan in sorted order.
	unexpected := make([]string, 0)
	for _, exec := range actual {
		if _, planned := previewByName[exec.Name]; !planned {
			unexpected = append(unexpected, exec.Name)
		}
	}
	slices.Sort(unexpected)
	for _, name := range slices.Compact(unexpected) {
		audit.Mismatches = append(audit.Mismatches, "unexpected package executed: "+name)
	}

	// Reject any removed package that leaked into the assembled image package list.
	checkRemovedInAssembly(audit, preview.RemovedPackages, assembledPackages)

	// Seal the audit result and return ErrExecutionMismatch if any divergence occurred.
	audit.Matches = len(audit.Mismatches) == 0
	if !audit.Matches {
		return audit, errors.Wrap(ErrExecutionMismatch, strings.Join(audit.Mismatches, "; "))
	}
	return audit, nil
}

// checkRemovedInAssembly records a mismatch for any removed package present in assembledPackages.
func checkRemovedInAssembly(audit *ExecutionAudit, removedPackages, assembledPackages []string) {
	// Skip the check when no packages were removed or assembled.
	if len(removedPackages) == 0 || len(assembledPackages) == 0 {
		return
	}

	// Build a lookup set of removed packages and flag any match in assembledPackages.
	removedSet := make(map[string]struct{}, len(removedPackages))
	for _, name := range removedPackages {
		removedSet[name] = struct{}{}
	}
	for _, name := range assembledPackages {
		if _, removed := removedSet[name]; removed {
			audit.Mismatches = append(audit.Mismatches, "removed package present in assembly: "+name)
		}
	}
}

// checkNodeExecution validates one package's actual execution fields against its planned PreviewAction.
func checkNodeExecution(audit *ExecutionAudit, node *PreviewNode, exec ActualPackageExecution) {
	// Require REUSE nodes to be cached, uncompiled, and have zero compile passes.
	if node.Action == PreviewActionReuse {
		if !exec.Cached {
			audit.Mismatches = append(audit.Mismatches, "reuse package "+node.Name+" was not served from cache")
		}
		if exec.Compiled {
			audit.Mismatches = append(audit.Mismatches, "reuse package "+node.Name+" compiled unexpectedly")
		}
		if exec.Passes != 0 {
			audit.Mismatches = append(
				audit.Mismatches,
				"reuse package "+node.Name+" ran "+strconv.Itoa(exec.Passes)+" compile passes",
			)
		}
		return
	}

	// Require BUILD nodes to actually compile.
	if node.Action == PreviewActionBuild && !exec.Compiled {
		audit.Mismatches = append(audit.Mismatches, "build package "+node.Name+" did not compile")
	}
}
