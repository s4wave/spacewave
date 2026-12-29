package backup_gitscan

import (
	"cmp"
	"context"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

// DefaultRepoTimeout bounds each individual Git repository inspection so a
// large or stalled worktree never blocks the backup pass.
const DefaultRepoTimeout = 10 * time.Second

// DefaultWorkerLimit returns the default bounded Git scanner concurrency:
// capped at half the available CPU cores while leaving at least two cores free
// for foreground work, with a floor of one worker.
func DefaultWorkerLimit() int {
	cpus := runtime.NumCPU()
	limit := min(cpus/2, cpus-2)
	return max(1, limit)
}

// Scanner inspects Git checkouts, worktrees, and .gitmodules submodules
// with bounded worker concurrency and per-repository timeouts.
type Scanner struct {
	// runner invokes git commands for each inspected checkout.
	runner GitRunner
}

// NewScanner constructs a Scanner using runner, defaulting to ExecGitRunner.
func NewScanner(runner GitRunner) *Scanner {
	if runner == nil {
		runner = NewExecGitRunner()
	}
	return &Scanner{runner: runner}
}

// Scan expands targets with initialized .gitmodules submodules (keyed by path)
// and inspects every checkout using a fixed bounded worker pool.
func (s *Scanner) Scan(ctx context.Context, homeDir string, targets []ScanTarget, opts ScanOptions) (*ScanResult, error) {
	// Expand submodules recursively with cycle protection and index every
	// scanned checkout's canonical path for linked-worktree branch deduplication.
	expanded := expandSubmoduleTargets(homeDir, targets)
	if len(expanded) == 0 {
		return &ScanResult{}, nil
	}
	scannedDirs := canonicalTargetDirSet(expanded)

	// Determine the bounded worker count and per-repository timeout.
	limit := opts.MaxConcurrency
	if limit <= 0 {
		limit = DefaultWorkerLimit()
	}
	workers := min(limit, len(expanded))
	timeout := opts.RepoTimeout
	if timeout <= 0 {
		timeout = DefaultRepoTimeout
	}

	// Fan out inspections across a fixed worker pool without unbounded goroutines.
	type outcome struct {
		delegated *s4wave_backup.DelegatedFolder
		checkout  *s4wave_backup.GitCheckoutRecord
		warning   *s4wave_backup.GitWorkWarning
	}
	outcomes := make([]outcome, len(expanded))
	jobs := make(chan int, len(expanded))
	for i := range expanded {
		jobs <- i
	}
	close(jobs)

	// Wait for all bounded workers to finish inspecting queued checkouts.
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if ctx.Err() != nil {
					continue
				}
				d, c, w := s.inspectOne(ctx, expanded[idx], timeout, opts.PersonalSpaceID, scannedDirs)
				outcomes[idx] = outcome{delegated: d, checkout: c, warning: w}
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Assemble sorted outputs with warnings ordered oldest first.
	res := &ScanResult{}
	for _, out := range outcomes {
		if out.delegated != nil {
			res.Delegated = append(res.Delegated, out.delegated)
		}
		if out.checkout != nil {
			res.Checkouts = append(res.Checkouts, out.checkout)
		}
		if out.warning != nil {
			res.Warnings = append(res.Warnings, out.warning)
		}
	}
	slices.SortFunc(res.Delegated, func(a, b *s4wave_backup.DelegatedFolder) int {
		return cmp.Compare(a.GetPath(), b.GetPath())
	})
	slices.SortFunc(res.Checkouts, func(a, b *s4wave_backup.GitCheckoutRecord) int {
		return cmp.Compare(a.GetPath(), b.GetPath())
	})
	SortGitWarningsOldestFirst(res.Warnings)
	return res, nil
}

// SortGitWarningsOldestFirst sorts warnings by OldestDirtyUnixMs ascending
// (oldest unpushed work first), placing zero timestamps after real timestamps
// and tie-breaking by checkout path.
func SortGitWarningsOldestFirst(warnings []*s4wave_backup.GitWorkWarning) {
	slices.SortFunc(warnings, func(a, b *s4wave_backup.GitWorkWarning) int {
		at, bt := a.GetOldestDirtyUnixMs(), b.GetOldestDirtyUnixMs()
		switch {
		case at > 0 && bt > 0 && at != bt:
			return cmp.Compare(at, bt)
		case at > 0 && bt == 0:
			return -1
		case at == 0 && bt > 0:
			return 1
		default:
			return cmp.Compare(a.GetPath(), b.GetPath())
		}
	})
}

// inspectOne inspects one Git checkout under a per-repo timeout.
func (s *Scanner) inspectOne(
	parentCtx context.Context,
	target ScanTarget,
	timeout time.Duration,
	personalSpaceID string,
	scannedDirs map[string]struct{},
) (*s4wave_backup.DelegatedFolder, *s4wave_backup.GitCheckoutRecord, *s4wave_backup.GitWorkWarning) {
	// Scope all git subprocesses for this repository to a per-repo timeout.
	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	// Discover remotes from .git/config first so Spacewave delegation works
	// even if a subprocess times out later.
	remotes, _, _ := ReadGitConfigRemotes(target.AbsPath)
	remoteName, remoteURL, crossRef := SelectPrimaryRemote(remotes)
	if crossRef == nil && target.KnownSpaceRef != nil {
		crossRef = target.KnownSpaceRef.CloneVT()
	}
	if crossRef != nil && crossRef.GetSpaceId() == personalSpaceID {
		crossRef = nil
	}

	// Read current branch and HEAD commit; an unborn repository has no HEAD commit yet.
	branchOut, branchErr := s.runner.Run(ctx, target.AbsPath, "rev-parse", "--abbrev-ref", "HEAD")
	branch := strings.TrimSpace(string(branchOut))
	if branchErr != nil && ctx.Err() != nil {
		return buildCheckoutResult(target, remoteName, remoteURL, crossRef, "", "", ""),
			buildRecordResult(target, remoteName, remoteURL, crossRef, "", "", ""),
			&s4wave_backup.GitWorkWarning{
				Path:      target.RelPath,
				ScanError: ctx.Err().Error(),
			}
	}
	headOut, headErr := s.runner.Run(ctx, target.AbsPath, "rev-parse", "HEAD")
	headCommit := ""
	if headErr == nil {
		headCommit = strings.TrimSpace(string(headOut))
	} else if ctx.Err() != nil {
		return buildCheckoutResult(target, remoteName, remoteURL, crossRef, branch, "", ""),
			buildRecordResult(target, remoteName, remoteURL, crossRef, branch, "", ""),
			&s4wave_backup.GitWorkWarning{
				Path:      target.RelPath,
				Branch:    branch,
				ScanError: ctx.Err().Error(),
			}
	}

	// Inspect uncommitted and untracked files via NUL-delimited porcelain status.
	statusOut, statusErr := s.runner.Run(ctx, target.AbsPath, "status", "--porcelain=v1", "-z")
	if statusErr != nil {
		return buildCheckoutResult(target, remoteName, remoteURL, crossRef, branch, headCommit, ""),
			buildRecordResult(target, remoteName, remoteURL, crossRef, branch, headCommit, ""),
			&s4wave_backup.GitWorkWarning{
				Path:      target.RelPath,
				Branch:    branch,
				ScanError: statusErr.Error(),
			}
	}
	uncommitted, untracked, oldestDirtyMs := parsePorcelainStatusZ(target.AbsPath, statusOut)

	// Count unpushed commits and find the oldest unpushed commit timestamp.
	var unpushed uint32
	var oldestCommitMs int64
	pushedCommit := ""
	isWorktree := !target.IsSubmodule && IsLinkedWorktree(target.AbsPath)
	if headCommit != "" {
		var logErr error
		unpushed, oldestCommitMs, logErr = s.scanUnpushedCommits(ctx, target.AbsPath, isWorktree, scannedDirs)
		if logErr != nil {
			return buildCheckoutResult(target, remoteName, remoteURL, crossRef, branch, headCommit, ""),
				buildRecordResult(target, remoteName, remoteURL, crossRef, branch, headCommit, ""),
				&s4wave_backup.GitWorkWarning{
					Path:              target.RelPath,
					Branch:            branch,
					UncommittedFiles:  uncommitted,
					UntrackedFiles:    untracked,
					OldestDirtyUnixMs: oldestDirtyMs,
					ScanError:         logErr.Error(),
				}
		}
		pushedCommit = s.resolvePushedCommit(ctx, target.AbsPath, headCommit, unpushed)
	}

	// Merge oldest dirty file timestamp with oldest unpushed commit timestamp.
	oldestMs := minPositiveInt64(oldestDirtyMs, oldestCommitMs)
	var warning *s4wave_backup.GitWorkWarning
	if uncommitted > 0 || untracked > 0 || unpushed > 0 {
		warning = &s4wave_backup.GitWorkWarning{
			Path:              target.RelPath,
			Branch:            cmp.Or(branch, "HEAD"),
			UncommittedFiles:  uncommitted,
			UntrackedFiles:    untracked,
			UnpushedCommits:   unpushed,
			OldestDirtyUnixMs: oldestMs,
		}
	}
	return buildCheckoutResult(target, remoteName, remoteURL, crossRef, branch, headCommit, pushedCommit),
		buildRecordResult(target, remoteName, remoteURL, crossRef, branch, headCommit, pushedCommit),
		warning
}

// scanUnpushedCommits counts local commits not reachable from any remote
// tracking ref, along with the oldest unpushed commit timestamp. Linked
// worktrees inspect only their checked-out HEAD, while primary repositories
// inspect HEAD plus local branches not checked out in linked worktrees.
func (s *Scanner) scanUnpushedCommits(ctx context.Context, dir string, isWorktree bool, scannedDirs map[string]struct{}) (uint32, int64, error) {
	// Build the revision range, avoiding double-counting linked worktree branches
	// only when those worktrees are themselves part of this scan.
	args := []string{"log", "--format=%H\t%ct"}
	if isWorktree {
		args = append(args, "HEAD", "--not", "--remotes")
	} else {
		for _, ref := range linkedWorktreeBranchRefs(dir, scannedDirs) {
			args = append(args, "--exclude="+ref)
		}
		args = append(args, "--branches", "HEAD", "--not", "--remotes")
	}
	out, err := s.runner.Run(ctx, dir, args...)
	if err != nil {
		return 0, 0, err
	}

	// Count commits and retain the minimum positive commit timestamp.
	var count uint32
	var oldestMs int64
	for line := range strings.Lines(string(out)) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		hashPart, tsPart, ok := strings.Cut(trimmed, "\t")
		if !ok || hashPart == "" {
			continue
		}
		count++
		if sec, err := strconv.ParseInt(strings.TrimSpace(tsPart), 10, 64); err == nil && sec > 0 {
			oldestMs = minPositiveInt64(oldestMs, sec*1000)
		}
	}
	return count, oldestMs, nil
}

// resolvePushedCommit determines the newest commit on HEAD known to exist on a
// remote tracking ref, or empty when no remote ref holds an ancestor of HEAD.
func (s *Scanner) resolvePushedCommit(ctx context.Context, dir, headCommit string, unpushed uint32) string {
	// If zero commits are unpushed and at least one remote ref exists, HEAD is pushed.
	if unpushed == 0 {
		if refs, err := s.runner.Run(ctx, dir, "for-each-ref", "--count=1", "refs/remotes"); err == nil && strings.TrimSpace(string(refs)) != "" {
			return headCommit
		}
	}

	// Otherwise use the merge base with the configured upstream when present.
	if mb, err := s.runner.Run(ctx, dir, "merge-base", "HEAD", "@{upstream}"); err == nil {
		return strings.TrimSpace(string(mb))
	}
	return ""
}

// parsePorcelainStatusZ parses NUL-delimited git status --porcelain=v1 -z
// output into uncommitted tracked count, untracked count, and oldest mtime.
func parsePorcelainStatusZ(repoDir string, raw []byte) (uint32, uint32, int64) {
	// Return zeros when git status reports a clean working tree.
	if len(raw) == 0 {
		return 0, 0, 0
	}

	// Split records on NUL and skip the extra source-path token after renames/copies.
	parts := strings.Split(string(raw), "\x00")
	var uncommitted uint32
	var untracked uint32
	var oldestMs int64
	for i := 0; i < len(parts); i++ {
		entry := parts[i]
		if len(entry) < 4 {
			continue
		}
		xy := entry[:2]
		relFile := entry[3:]
		if xy == "??" {
			untracked++
		} else {
			uncommitted++
			if xy[0] == 'R' || xy[0] == 'C' || xy[1] == 'R' || xy[1] == 'C' {
				i++
			}
		}
		if info, err := os.Lstat(filepath.Join(repoDir, filepath.FromSlash(relFile))); err == nil {
			if ms := info.ModTime().UnixMilli(); ms > 0 {
				oldestMs = minPositiveInt64(oldestMs, ms)
			}
		}
	}
	return uncommitted, untracked, oldestMs
}

// expandSubmoduleTargets walks .gitmodules recursively (keyed by path) and
// returns a deduplicated slice of scan targets.
func expandSubmoduleTargets(homeDir string, roots []ScanTarget) []ScanTarget {
	// Seed the BFS queue with deduplicated root checkout targets.
	seen := make(map[string]struct{}, len(roots))
	queue := make([]ScanTarget, 0, len(roots))
	add := func(t ScanTarget) {
		// Deduplicate targets by canonical symlink-resolved path.
		abs := filepath.Clean(t.AbsPath)
		if resolved, err := filepath.EvalSymlinks(abs); err == nil {
			abs = filepath.Clean(resolved)
		}
		if _, exists := seen[abs]; exists {
			return
		}
		seen[abs] = struct{}{}
		queue = append(queue, t)
	}
	for _, r := range roots {
		if strings.TrimSpace(r.AbsPath) == "" {
			continue
		}
		add(r)
	}

	// Breadth-first expand initialized submodules using .gitmodules path keys.
	for i := 0; i < len(queue); i++ {
		cur := queue[i]
		data, err := os.ReadFile(filepath.Join(cur.AbsPath, ".gitmodules"))
		if err != nil {
			continue
		}
		for _, sub := range ParseGitmodules(data) {
			subAbs := filepath.Join(cur.AbsPath, filepath.FromSlash(sub.Path))
			if _, err := os.Stat(filepath.Join(subAbs, ".git")); err != nil {
				continue
			}
			subRel := path.Join(cur.RelPath, sub.Path)
			if homeDir != "" {
				if norm := normalizeHomeRelative(homeDir, subAbs); norm != "" {
					subRel = norm
				}
			}
			knownRef, _ := ParseSpacewaveGitURL(sub.URL)
			add(ScanTarget{
				RelPath:       subRel,
				AbsPath:       subAbs,
				IsSubmodule:   true,
				ParentPath:    cur.RelPath,
				KnownSpaceRef: knownRef,
			})
		}
	}
	return queue
}

// buildCheckoutResult builds a DelegatedFolder when crossRef is set.
func buildCheckoutResult(
	target ScanTarget,
	_ string,
	remoteURL string,
	crossRef *s4wave_space.CrossSpaceRef,
	branch string,
	headCommit string,
	_ string,
) *s4wave_backup.DelegatedFolder {
	if crossRef == nil {
		return nil
	}
	return &s4wave_backup.DelegatedFolder{
		Path:          target.RelPath,
		Ref:           crossRef.CloneVT(),
		GitBranch:     branch,
		GitHeadCommit: headCommit,
		GitRemoteUrl:  remoteURL,
	}
}

// buildRecordResult builds a GitCheckoutRecord when crossRef is nil.
func buildRecordResult(
	target ScanTarget,
	remoteName string,
	remoteURL string,
	crossRef *s4wave_space.CrossSpaceRef,
	branch string,
	headCommit string,
	pushedCommit string,
) *s4wave_backup.GitCheckoutRecord {
	if crossRef != nil {
		return nil
	}
	recBranch := branch
	if recBranch == "HEAD" {
		recBranch = ""
	}
	return &s4wave_backup.GitCheckoutRecord{
		Path:         target.RelPath,
		RemoteName:   remoteName,
		RemoteUrl:    remoteURL,
		Branch:       recBranch,
		HeadCommit:   headCommit,
		PushedCommit: pushedCommit,
		IsSubmodule:  target.IsSubmodule,
		ParentPath:   target.ParentPath,
		IsWorktree:   !target.IsSubmodule && IsLinkedWorktree(target.AbsPath),
	}
}

// minPositiveInt64 returns the smaller of a and b ignoring non-positive values.
func minPositiveInt64(a, b int64) int64 {
	if a <= 0 {
		return b
	}
	if b <= 0 {
		return a
	}
	return min(a, b)
}

// canonicalTargetDirSet returns a set of canonicalized checkout directories
// for every target in targets.
func canonicalTargetDirSet(targets []ScanTarget) map[string]struct{} {
	out := make(map[string]struct{}, len(targets))
	for _, t := range targets {
		if p := canonicalCheckoutPath(t.AbsPath); p != "" {
			out[p] = struct{}{}
		}
	}
	return out
}

// canonicalCheckoutPath returns the cleaned, symlink-resolved path of dir.
func canonicalCheckoutPath(dir string) string {
	// Resolve to an absolute path and follow symlinks when the directory exists.
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return ""
	}
	clean := filepath.Clean(trimmed)
	if abs, err := filepath.Abs(clean); err == nil {
		clean = filepath.Clean(abs)
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(resolved)
	}
	return clean
}

// linkedWorktreeBranchRefs reads <gitdir>/worktrees/*/gitdir and HEAD and
// returns sorted local branch names checked out in linked worktrees whose
// checkout directory is present in scannedDirs.
func linkedWorktreeBranchRefs(repoDir string, scannedDirs map[string]struct{}) []string {
	// Locate linked worktree metadata directories under the repository gitdir.
	if len(scannedDirs) == 0 {
		return nil
	}
	gitDir, _, ok, err := resolveGitDirs(repoDir)
	if err != nil || !ok {
		return nil
	}
	wtBase := filepath.Join(gitDir, "worktrees")
	entries, err := os.ReadDir(wtBase)
	if err != nil || len(entries) == 0 {
		return nil
	}

	// Collect symbolic branch names only for linked worktrees included in scannedDirs.
	seen := make(map[string]struct{}, len(entries))
	refs := make([]string, 0, len(entries))
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		wtMetaDir := filepath.Join(wtBase, ent.Name())
		gitdirRaw, err := readFileInRoot(wtMetaDir, "gitdir")
		if err != nil {
			continue
		}
		wtGitFile := strings.TrimSpace(string(gitdirRaw))
		if wtGitFile == "" {
			continue
		}
		if !filepath.IsAbs(wtGitFile) {
			wtGitFile = filepath.Join(wtMetaDir, wtGitFile)
		}
		wtCheckout := canonicalCheckoutPath(filepath.Dir(wtGitFile))
		if _, inScan := scannedDirs[wtCheckout]; !inScan {
			continue
		}
		data, err := readFileInRoot(wtMetaDir, "HEAD")
		if err != nil {
			continue
		}
		ref, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "ref:")
		if !ok {
			continue
		}
		branch, ok := strings.CutPrefix(strings.TrimSpace(ref), "refs/heads/")
		if !ok || branch == "" {
			continue
		}
		if _, dup := seen[branch]; dup {
			continue
		}
		seen[branch] = struct{}{}
		refs = append(refs, branch)
	}
	slices.Sort(refs)
	return refs
}

// normalizeHomeRelative converts raw into a clean slash-separated path inside
// absHome, returning empty string when raw escapes absHome.
func normalizeHomeRelative(absHome, raw string) string {
	// Resolve absolute inputs against absHome and convert to slash form.
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var candidate string
	if filepath.IsAbs(trimmed) {
		rel, err := filepath.Rel(absHome, filepath.Clean(trimmed))
		if err != nil {
			return ""
		}
		candidate = filepath.ToSlash(rel)
	} else {
		candidate = filepath.ToSlash(trimmed)
	}

	// Reject empty or escaping paths after normalization.
	clean := path.Clean(candidate)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") {
		return ""
	}
	return clean
}
