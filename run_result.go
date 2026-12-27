package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const ledgerName = ".ralph-ledger.md"

// runResult is what a finished run left in its worktree. It is read from Git
// each time, never stored: the user may commit, merge or tidy up by hand.
type runResult struct {
	Commits, Changes int
	Base, Ledger     string
	Elsewhere        string // what is checked out, when not the run's own branch
	LastOutput       string // the agent's last words, when it failed
	NoWorktree       bool
	Unknown          bool
}

func (r Run) finished() bool {
	return !r.External && !r.active() && r.Status != "unreadable"
}

func (x runResult) empty() bool {
	return x.Commits == 0 && x.Changes == 0 && x.Elsewhere == ""
}

// inspectRun only reads. A result it cannot establish is reported as unknown,
// so the board never turns a Git failure into "no changes".
func inspectRun(r Run) runResult {
	x := inspectWorktree(r)
	x.LastOutput = lastOutput(r)
	return x
}

func inspectWorktree(r Run) runResult {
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
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1")
		// Take a repository's own filters down with Git, or they pile up and hold
		// its output open.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = 100 * time.Millisecond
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
	// Agents sometimes move to a branch of their own.
	own := "refs/heads/" + r.Branch
	head, err := git("rev-parse", "--symbolic-full-name", "HEAD")
	if err != nil {
		return unknown
	}
	if head == "HEAD" {
		x.Elsewhere = "a detached commit"
	} else if head != own {
		x.Elsewhere = strings.TrimPrefix(head, "refs/heads/")
	}
	count, err := git("rev-list", "--count", "HEAD", own, "--not", x.Base, "--")
	if err != nil {
		return unknown
	}
	if _, err = fmt.Sscan(count, &x.Commits); err != nil {
		return unknown
	}
	// Ralph's own files are not the user's work. Settings must not hide any that is.
	status, err := git("status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=none", "--", ".", ":(exclude)"+ledgerName, ":(exclude).ralph-complete.json")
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
	case x.Elsewhere != "":
		return "off branch"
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
	case x.Elsewhere != "":
		return "Its worktree is on " + x.Elsewhere + ", not its own branch: " + plural(x.Commits, "commit") + ", " + plural(x.Changes, "uncommitted change") + "."
	case x.Commits > 0 && x.Changes > 0:
		return plural(x.Commits, "commit") + " on its branch, plus " + plural(x.Changes, "uncommitted change") + " only in its worktree."
	case x.Changes > 0:
		return "No commits on its branch. " + plural(x.Changes, "uncommitted change") + " only in its worktree."
	case x.Commits > 0:
		return plural(x.Commits, "commit") + " on its branch. No uncommitted work."
	}
	return "No commits on its branch and no uncommitted work."
}

// needsCare marks results a status such as "complete" would otherwise hide.
func (r Run) needsCare() bool {
	return r.Result != nil && (r.Result.Changes > 0 || r.Result.Elsewhere != "" || (r.Status == "complete" && r.Result.empty()))
}

// reviewCommands are printed for the user to copy; Ralph does not run them.
func reviewCommands(r Run) string {
	x := r.Result
	if x == nil || x.NoWorktree || x.empty() {
		return ""
	}
	lines := []string{"cd " + shellQuote(r.Worktree)}
	base := shellQuote(x.Base[:min(12, len(x.Base))])
	if x.Elsewhere != "" {
		lines = append(lines, "git log -p HEAD "+shellQuote(r.Branch)+" --not "+base)
	} else if x.Commits > 0 {
		lines = append(lines, "git log -p "+base+"..HEAD")
	}
	if x.Changes > 0 {
		lines = append(lines, "git status -u --ignore-submodules=none")
	}
	return strings.Join(lines, "\n")
}

func shellQuote(s string) string {
	if strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-+@") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

const (
	seeLog    = "(see iteration log)"
	timeLimit = "time limit and was stopped"
)

// iterationFailure says why an iteration ended. It is saved in the run record, so
// it adds no agent output, which can contain anything. With a fallback model, err
// already quotes each model's last diagnostic.
func iterationFailure(iteration, minutes int, hasFallback bool, err error, timedOut bool) error {
	if !timedOut {
		return fmt.Errorf("iteration %d: %w %s", iteration, err, seeLog)
	}
	what := fmt.Sprintf("iteration %d reached its %d-minute %s", iteration, minutes, timeLimit)
	if hasFallback {
		return fmt.Errorf("%s: %w", what, err) // names both models' errors
	}
	return errors.New(what)
}

// lastOutput reads the agent's last diagnostic from the log of the iteration
// that ended a run. With a fallback model, the run's error already has it.
func lastOutput(r Run) string {
	if r.FallbackModel != "" || (!strings.Contains(r.Error, seeLog) && !strings.Contains(r.Error, timeLimit)) {
		return ""
	}
	f, err := os.Open(filepath.Join(r.Dir, fmt.Sprintf("iteration-%02d.log", r.Iteration)))
	if err != nil {
		return ""
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return ""
	} else if _, err = f.Seek(max(0, info.Size()-4096), io.SeekStart); err != nil {
		return ""
	}
	tail, _ := io.ReadAll(io.LimitReader(f, 4096))
	return lastDiagnostic(string(tail))
}
