package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const ledgerName = ".ralph-ledger.md"

// runResult is what a finished run left in its worktree. It is read from Git
// each time, never stored: the user may commit, merge or tidy up by hand.
type runResult struct {
	Commits, Changes int
	Base, Ledger     string
	NoWorktree       bool
	Unknown          bool
}

func (r Run) finished() bool {
	return !r.External && !r.active() && r.Status != "unreadable"
}

func (x runResult) empty() bool { return x.Commits == 0 && x.Changes == 0 }

// inspectRun only reads. A result it cannot establish is reported as unknown,
// so the board never turns a Git failure into "no changes".
func inspectRun(r Run) runResult {
	unknown := runResult{Unknown: true}
	if r.Worktree == "" {
		return unknown
	}
	info, err := os.Lstat(r.Worktree)
	if os.IsNotExist(err) {
		return runResult{NoWorktree: true}
	}
	if err != nil || !info.IsDir() {
		return unknown
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	git := func(args ...string) (string, error) {
		// Neither take the index lock nor start a repository's monitor.
		cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks", "-c", "core.fsmonitor=false"}, args...)...)
		cmd.Dir = r.Worktree
		var out, warnings strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &warnings
		err := cmd.Run()
		// A warning can mean an incomplete answer, and must not count as a change.
		if err == nil && warnings.Len() > 0 {
			err = errors.New(warnings.String())
		}
		return strings.TrimSpace(out.String()), err
	}
	x := runResult{Base: r.Base}
	if x.Base == "" {
		// Runs recorded before Base existed: use the entry that created the branch.
		log, err := git("reflog", "show", "--format=%H %gs", "refs/heads/"+r.Branch, "--")
		if err != nil {
			return unknown
		}
		lines := strings.Split(log, "\n")
		hash, action, _ := strings.Cut(lines[len(lines)-1], " ")
		if !strings.HasPrefix(action, "branch: Created from") {
			return unknown
		}
		x.Base = hash
	}
	count, err := git("rev-list", "--count", x.Base+"..HEAD", "--")
	if err != nil {
		return unknown
	}
	if _, err = fmt.Sscan(count, &x.Commits); err != nil {
		return unknown
	}
	// Ralph's own files are not the user's work.
	status, err := git("status", "--porcelain", "--", ".", ":(exclude)"+ledgerName, ":(exclude).ralph-complete.json")
	if err != nil {
		return unknown
	}
	if status != "" {
		x.Changes = len(strings.Split(status, "\n"))
	}
	ledger := filepath.Join(r.Worktree, ledgerName)
	if info, err := os.Lstat(ledger); err == nil && info.Mode().IsRegular() {
		x.Ledger = ledger
	}
	return x
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// brief fits beside the status in the loop list.
func (x runResult) brief() string {
	switch {
	case x.NoWorktree:
		return "no worktree"
	case x.Changes > 0:
		return "uncommitted"
	case x.Commits > 0:
		return plural(x.Commits, "commit")
	}
	return "no changes"
}

func (r Run) resultSentence() string {
	x := r.Result
	switch {
	case x.NoWorktree && r.Iteration > 0:
		return "Its worktree has been removed. Check its branch for commits."
	case x.NoWorktree:
		return "It ended before its worktree was made, so nothing was changed."
	case x.Commits > 0 && x.Changes > 0:
		return plural(x.Commits, "commit") + " on its branch, plus " + plural(x.Changes, "uncommitted change") + " only in its worktree."
	case x.Changes > 0:
		return "No commits. " + plural(x.Changes, "uncommitted change") + " only in its worktree."
	case x.Commits > 0:
		return plural(x.Commits, "commit") + " on its branch. No uncommitted work."
	}
	return "No commits and no uncommitted work."
}

// needsCare marks results a status such as "complete" would otherwise hide.
func (r Run) needsCare() bool {
	return r.Result != nil && (r.Result.Changes > 0 || (r.Status == "complete" && r.Result.empty()))
}

// reviewCommands are printed for the user to copy; Ralph does not run them.
func reviewCommands(r Run) string {
	x := r.Result
	if x == nil || x.NoWorktree || x.empty() {
		return ""
	}
	lines := []string{"cd " + shellQuote(r.Worktree)}
	if x.Commits > 0 {
		lines = append(lines, "git log -p "+shellQuote(x.Base[:min(12, len(x.Base))])+"..HEAD")
	}
	if x.Changes > 0 {
		lines = append(lines, "git status")
	}
	return strings.Join(lines, "\n")
}

func shellQuote(s string) string {
	if strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-+@") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// iterationFailure says why an iteration ended. Without a fallback model the
// agent's last diagnostic is the only cause Ralph has; with one, err holds both.
func iterationFailure(iteration, minutes int, hasFallback bool, err error, timedOut bool, output string) error {
	what := fmt.Sprintf("iteration %d: ", iteration)
	if timedOut {
		what = fmt.Sprintf("iteration %d reached its %s time limit and was stopped", iteration, plural(minutes, "minute"))
		if hasFallback {
			return fmt.Errorf("%s: %w", what, err)
		}
	} else if hasFallback {
		return fmt.Errorf("%s%w", what, err)
	}
	last := lastDiagnostic(output)
	if last == "" {
		last = "none"
	}
	if timedOut {
		return fmt.Errorf("%s; last output: %s", what, last)
	}
	return fmt.Errorf("%s%w; last output: %s", what, err, last)
}
