package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	agentCommits = `echo work >> made.txt; git add made.txt; git -c commit.gpgsign=false commit -qm work; `
	agentEdits   = `echo more >> README; echo new > untracked.txt; `
	agentLedger  = `echo "- Remaining: more" > .ralph-ledger.md; `
	agentFinish  = `printf '{"token":"%s","iteration":%s}' "$RALPH_COMPLETION_TOKEN" "$RALPH_ITERATION" > .ralph-complete.json; `
)

func finishedRun(t *testing.T, script string, max int) Run {
	t.Helper()
	r := fixtureRun(t, script+"echo done", max)
	// launchRun points the worker's output at this file; do the same in-process.
	log, err := os.Create(r.logPath())
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = log
	workerErr := worker(r.Dir)
	os.Stdout = stdout
	log.Close()
	var got Run
	if err := readJSON(filepath.Join(r.Dir, "run.json"), &got); err != nil {
		t.Fatal(err, workerErr)
	}
	got.Dir = r.Dir
	return got
}

func withResult(r Run) Run {
	m := model{runs: []Run{r}, results: map[string]runResult{r.ID: inspectRun(r)}}
	m.attachResults()
	return m.runs[0]
}

func TestFinishedRunReportsWhatItLeft(t *testing.T) {
	for name, tc := range map[string]struct {
		script           string
		max              int
		commits, changes int
		ledger           bool
		brief, outcome   string
		attention        bool
	}{
		"committed":            {agentCommits + agentLedger + agentFinish, 3, 1, 0, true, "1 commit", "Review the changes", false},
		"complete uncommitted": {agentEdits + agentLedger + agentFinish, 3, 0, 2, true, "uncommitted", "has uncommitted work", true},
		"complete, both":       {agentCommits + agentEdits + agentFinish, 3, 1, 2, false, "uncommitted", "has uncommitted work", true},
		"complete, nothing":    {agentLedger + agentFinish, 3, 0, 0, true, "no changes", "no changes were found", true},
		"budget, nothing":      {"", 2, 0, 0, false, "no changes", "with no changes found", false},
		"budget, ledger":       {agentCommits + agentLedger, 2, 2, 0, true, "2 commits", "Review the ledger", false},
		"budget, no ledger":    {agentCommits, 1, 1, 0, false, "1 commit", "left no ledger", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := withResult(finishedRun(t, tc.script, tc.max))
			x := r.Result
			if x == nil {
				t.Fatal("result unknown")
			}
			if x.Commits != tc.commits || x.Changes != tc.changes || (x.Ledger != "") != tc.ledger || x.brief() != tc.brief {
				t.Fatalf("result: %+v brief %q", *x, x.brief())
			}
			if !strings.Contains(runOutcome(r), tc.outcome) || r.needsCare() != tc.attention {
				t.Fatalf("outcome %q attention %t", runOutcome(r), r.needsCare())
			}
			log, _ := os.ReadFile(r.logPath())
			if r.Status == "budget reached" && strings.Contains(string(log), "review the ledger") != tc.ledger {
				t.Fatalf("log points at the wrong thing: %s", log)
			}
			// Runs recorded by an earlier Ralph have no base commit.
			r.Base = ""
			if old := inspectRun(r); old.Commits != tc.commits || old.Unknown {
				t.Fatalf("older run: %+v", old)
			}
		})
	}
}

func TestResultFollowsManualCommitAndSurvivesMerge(t *testing.T) {
	r := finishedRun(t, agentEdits+agentFinish, 1)
	git := func(dir string, args ...string) {
		t.Helper()
		if _, err := command(context.Background(), dir, "git", args...); err != nil {
			t.Fatal(err)
		}
	}
	git(r.Worktree, "add", "README", "untracked.txt")
	git(r.Worktree, "-c", "commit.gpgsign=false", "commit", "-m", "by hand")
	if x := inspectRun(r); x.Commits != 1 || x.Changes != 0 {
		t.Fatalf("after commit: %+v", x)
	}
	git(r.Worktree, "push", "origin", "HEAD:main")
	git(r.Repo.Path, "fetch", "origin")
	if x := inspectRun(r); x.Commits != 1 {
		t.Fatalf("a merged run must not look empty: %+v", x)
	}
}

func TestUnreadableWorktreeIsNeverReportedAsNoChanges(t *testing.T) {
	r := finishedRun(t, agentEdits+agentFinish, 1)
	for name, breakIt := range map[string]func(Run) Run{
		"git link damaged": func(r Run) Run {
			if err := os.WriteFile(filepath.Join(r.Worktree, ".git"), []byte("gitdir: /nowhere\n"), 0600); err != nil {
				t.Fatal(err)
			}
			return r
		},
		"base commit gone": func(r Run) Run { r.Base = strings.Repeat("0", 40); return r },
		"no creation record": func(r Run) Run {
			r.Base, r.Branch = "", "never-existed"
			return r
		},
		"worktree is a file": func(r Run) Run { r.Worktree = filepath.Join(r.Dir, "run.json"); return r },
		// Git exits 0 here and only warns that it could not look everywhere.
		"folder it may not read": func(r Run) Run {
			locked := filepath.Join(r.Worktree, "locked")
			if err := os.Mkdir(locked, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(locked, 0700) })
			return r
		},
	} {
		if name == "folder it may not read" && os.Geteuid() == 0 {
			continue // root can read it
		}
		if x := inspectRun(breakIt(finishedRun(t, agentEdits+agentFinish, 1))); !x.Unknown {
			t.Errorf("%s: %+v", name, x)
		}
	}
	if text := runOutcome(r); !strings.Contains(text, "Review the changes") {
		t.Fatalf("unknown result changed the outcome: %q", text)
	}
	r.Worktree = filepath.Join(t.TempDir(), "removed")
	if r = withResult(r); !strings.Contains(r.resultSentence(), "has been removed") {
		t.Fatal(r.resultSentence())
	}
	if r.Iteration = 0; !strings.Contains(r.resultSentence(), "before its worktree was made") {
		t.Fatal(r.resultSentence())
	}
}

func TestWorkIsNotHiddenByBranchesOrSettings(t *testing.T) {
	const commit = "echo a > a; git add a; git -c commit.gpgsign=false commit -qm x; "
	const submodule = "git init -q sub; cd sub; git config user.name a; git config user.email a@b.invalid; " + commit + "cd ..; " +
		`printf '[submodule "sub"]\n\tpath = sub\n\turl = ./sub\n\tignore = all\n' > .gitmodules; git add .gitmodules sub 2>/dev/null; ` +
		"git -c commit.gpgsign=false commit -qm sub; echo dirty >> sub/a; "
	for name, tc := range map[string]struct{ script, brief, sentence string }{
		"on another branch":       {"git checkout -qb feat/x; " + commit, "off branch", "on feat/x, not its own branch: 1 commit, 0"},
		"detached with a commit":  {"git checkout -q --detach; " + commit, "off branch", "on a detached commit, not its own branch: 1 commit, 0"},
		"detached at its start":   {commit + "git checkout -q --detach HEAD~1; ", "off branch", "1 commit, 0"},
		"committed and came back": {"git checkout -qb feat/x; " + commit + "git checkout -q codex/ralph-test; ", "no changes", "No commits on its branch"},
		"untracked files hidden":  {"git config status.showUntrackedFiles no; echo a > a; ", "uncommitted", "1 uncommitted change"},
		"submodule ignored":       {submodule, "uncommitted", "1 uncommitted change"},
	} {
		t.Run(name, func(t *testing.T) {
			r := withResult(finishedRun(t, tc.script+agentFinish, 1))
			if r.Result == nil || r.Result.brief() != tc.brief || !strings.Contains(r.resultSentence(), tc.sentence) || !r.needsCare() {
				t.Fatalf("%+v %q", r.Result, r.resultSentence())
			}
			if commands := reviewCommands(r); commands != "" {
				if out, err := command(context.Background(), t.TempDir(), "sh", "-ec", commands); err != nil || out == "" || (name == "untracked files hidden" && !strings.Contains(out, "Untracked files")) {
					t.Fatalf("%s\ngave %v: %q", commands, err, out)
				}
			}
		})
	}
}

func TestSlowGitGivesUpInsteadOfHoldingTheBoard(t *testing.T) {
	survived := filepath.Join(t.TempDir(), "survived")
	r := finishedRun(t, agentFinish, 1)
	if _, err := command(context.Background(), r.Worktree, "git", "config", "filter.slow.clean", "sleep 8; echo > '"+survived+"'; cat"); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{".gitattributes": "README filter=slow\n", "README": "fixturX\n"} {
		if err := os.WriteFile(filepath.Join(r.Worktree, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	if x := inspectRun(r); !x.Unknown || time.Since(start) > 6*time.Second {
		t.Fatalf("after %s: %+v", time.Since(start), x)
	}
	time.Sleep(time.Until(start.Add(9 * time.Second)))
	if _, err := os.Stat(survived); err == nil {
		t.Fatal("the repository's filter was left running")
	}
}

func TestTimeLimitAndFailureSayWhy(t *testing.T) {
	timeoutUnit = 2 * time.Second
	t.Cleanup(func() { timeoutUnit = time.Minute })

	r := finishedRun(t, `echo "Running the test suite"; sleep 30; `, 3)
	if r.Status != "failed" || r.Error != "iteration 1 reached its 1-minute time limit and was stopped" {
		t.Fatalf("%s: %q", r.Status, r.Error)
	}
	if got := runOutcome(withResult(r)); got != r.Error+"; last output: Running the test suite" {
		t.Fatalf("board line: %q", got)
	}
	log, _ := os.ReadFile(r.logPath())
	if !strings.Contains(string(log), "time limit") {
		t.Fatalf("log hides the time limit: %s", log)
	}

	r = finishedRun(t, `touch "__RUN_DIR__/STOP"; sleep 30; `, 3)
	if r.Status != "stopped" || !strings.Contains(runOutcome(r), "time limit") {
		t.Fatalf("stop later hid the time limit: %s %q", r.Status, runOutcome(r))
	}

	timeoutUnit = time.Minute
	r = finishedRun(t, `echo "Error: gave up on test_add" >&2; exit 7; `, 3)
	if r.Status != "failed" || r.Error != "iteration 1: exit status 1 (see iteration log)" {
		t.Fatalf("%s: %q", r.Status, r.Error)
	}
	if got := runOutcome(withResult(r)); got != "Agent failed. Output: Error: gave up on test_add" {
		t.Fatalf("board line: %q", got)
	}
	if d := runDetails(withResult(r)); !strings.Contains(d, r.Error+"\nLast output: Error: gave up on test_add") {
		t.Fatalf("details: %s", d)
	}
	// What the agent said does not depend on Git.
	broken := r
	broken.Branch = "renamed-by-the-agent"
	if broken = withResult(broken); broken.Result != nil || runOutcome(broken) != "Agent failed. Output: Error: gave up on test_add" {
		t.Fatalf("board line without Git: %q", runOutcome(broken))
	}
	// Agents can print anything, so their output stays out of the run record.
	if b, _ := os.ReadFile(filepath.Join(r.Dir, "run.json")); strings.Contains(string(b), "gave up") {
		t.Fatalf("output copied into the record: %s", b)
	}
	if r = withResult(finishedRun(t, "exit 7; ", 1)); r.Error == "" || runOutcome(r) != r.Error {
		t.Fatalf("silent failure: %q, board line %q", r.Error, runOutcome(r))
	}
}

func TestBoardShowsResultsForEveryFinishedLoop(t *testing.T) {
	good, bad := finishedRun(t, agentCommits+agentFinish, 1), finishedRun(t, agentEdits+agentFinish, 1)
	good.ID, bad.ID = "good", "bad"
	m := newModel(Config{Org: "org"}, false)
	m.notice, m.launched = launchNotice, "bad"
	result, _ := m.Update(runsMsg{runs: []Run{good, bad}}) // first load selects a run
	m = result.(model)
	result, cmd := m.Update(runsMsg{runs: []Run{good, bad}, id: "good"})
	m = result.(model)
	if m.notice != "" {
		t.Fatalf("finished loop still announced as running: %q", m.notice)
	}
	if cmd == nil || m.inspect() != nil {
		t.Fatal("expected exactly one inspection in flight")
	}
	result, _ = m.Update(cmd())
	m = result.(model)
	for _, size := range [][2]int{{64, 24}, {80, 24}, {110, 34}, {120, 38}, {160, 50}} {
		for _, selected := range []int{0, 1} {
			m.runIndex = selected
			result, _ = m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			m = result.(model)
			view := m.layout().content
			if lipgloss.Width(view) > size[0] || lipgloss.Height(view) > size[1] {
				t.Fatalf("board exceeds %v", size)
			}
			text := ansi.Strip(view)
			wants := []string{[]string{"1 commit", "uncommitted"}[selected], []string{"Review the changes", "has uncommitted work"}[selected]}
			if size[0] >= 100 {
				wants = append(wants, "1 commit", "uncommitted", "1 of 1 iterations", []string{"No uncommitted work", "2 uncommitted changes"}[selected])
			}
			for _, want := range wants {
				if !strings.Contains(text, want) {
					t.Fatalf("%v selected %d: missing %q\n%s", size, selected, want, text)
				}
			}
		}
	}
	if d := runDetails(m.runs[0]); !strings.Contains(d, "Ledger    none") {
		t.Fatalf("details: %s", d)
	}
	// Run the commands exactly as Details prints them.
	for i, want := range []string{"+work", "untracked.txt"} {
		_, printed, _ := strings.Cut(runDetails(m.runs[i]), "\nReview    ")
		printed, _, _ = strings.Cut(printed, "\nModel ")
		out, err := command(context.Background(), t.TempDir(), "sh", "-ec", printed)
		if err != nil || !strings.Contains(out, want) {
			t.Fatalf("%s\ngave %v: %s", printed, err, out)
		}
	}
	// A loop tidied by hand is noticed without selecting it.
	if _, err := command(context.Background(), bad.Worktree, "git", "checkout", "-q", "README"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(bad.Worktree, "untracked.txt")); err != nil {
		t.Fatal(err)
	}
	m.runIndex = 0
	result, cmd = m.Update(runsMsg{runs: []Run{good, bad}, id: "good"})
	result, cmd = result.Update(cmd())
	if got := result.(model).runs[1].Result.brief(); got != "no changes" || cmd != nil {
		t.Fatalf("stale row %q, or inspection restarted without a refresh (%t)", got, cmd != nil)
	}
	m = result.(model)
	if m.page = workshop; m.inspect() != nil {
		t.Fatal("worktrees read while the board is closed")
	}
	// Results are never kept in the run record.
	b, _ := os.ReadFile(filepath.Join(good.Dir, "run.json"))
	if strings.Contains(string(b), "Commits") {
		t.Fatal("result persisted")
	}
}

func TestRevivedRunIsReadAgainWhenItEnds(t *testing.T) {
	r := finishedRun(t, agentCommits+agentFinish, 1)
	r.ID = "revived"
	m := newModel(Config{Org: "org"}, false)
	m.results["revived"] = runResult{} // read while its heartbeat looked lost
	for _, status := range []string{"running", "complete"} {
		r.Status = status
		m.runs = []Run{{ID: "other", Status: "running"}, r}
		m.attachResults()
		if m.runs[1].Result != nil {
			t.Fatalf("%s: kept a result from before it ended: %+v", status, *m.runs[1].Result)
		}
	}
	cmd := m.inspect()
	if cmd == nil {
		t.Fatal("ended run was not read again")
	}
	result, _ := m.Update(cmd())
	if x := result.(model).runs[1].Result; x == nil || x.Commits != 1 {
		t.Fatalf("result: %+v", x)
	}
}

func TestEveryListResultFitsItsRow(t *testing.T) {
	for _, status := range []string{"complete", "failed", "stopped", "aborted", "interrupted", "budget reached"} {
		for _, x := range []runResult{{}, {Commits: 1}, {Commits: 12}, {Changes: 3}, {Elsewhere: "feat/x"}, {NoWorktree: true}} {
			m := newModel(Config{}, true)
			m.runs = []Run{{ID: "x", Status: status, Iteration: 3, Max: 3, Result: &x}}
			result, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 38})
			if text := ansi.Strip(result.(model).layout().content); !strings.Contains(text, x.brief()) {
				t.Errorf("%s %q is cut off or wrapped", status, x.brief())
			}
		}
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{"/home/me/x-1": "/home/me/x-1", "/a b/it's": `'/a b/it'\''s'`, "/x$(id)": "'/x$(id)'"} {
		if got := shellQuote(in); got != want {
			t.Errorf("%q: got %q", in, got)
		}
	}
}
