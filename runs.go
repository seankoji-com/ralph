package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type Run struct {
	ID             string    `json:"id"`
	Repo           Repo      `json:"repo"`
	Prompt         string    `json:"prompt"`
	Model          string    `json:"model"`
	FallbackModel  string    `json:"fallback_model,omitempty"`
	ActiveModel    string    `json:"active_model,omitempty"`
	Runner         string    `json:"runner"`
	Status         string    `json:"status"`
	Iteration      int       `json:"iteration"`
	Max            int       `json:"max"`
	Cooldown       int       `json:"cooldown_seconds"`
	Timeout        int       `json:"timeout_minutes"`
	Started        time.Time `json:"started"`
	Updated        time.Time `json:"updated"`
	PID            int       `json:"pid"`
	Worktree       string    `json:"worktree"`
	Branch         string    `json:"branch"`
	Base           string    `json:"base,omitempty"`
	Error          string    `json:"error,omitempty"`
	StopRequested  bool      `json:"stop_requested,omitempty"`
	AbortRequested bool      `json:"abort_requested,omitempty"`
	Dir            string    `json:"-"`
	External       bool      `json:"-"`
	LogPath        string    `json:"-"`
	// Result is filled in by the board; nil means not known (yet).
	Result *runResult `json:"-"`
}

func (r Run) active() bool {
	return r.Status == "queued" || r.Status == "preparing" || r.Status == "running" || r.Status == "cooldown" || r.Status == "stopping" || r.Status == "aborting" || r.Status == "orphaned"
}
func (r Run) logPath() string {
	if r.External {
		return r.LogPath
	}
	return filepath.Join(r.Dir, "output.log")
}

func launchRun(c Config, repo Repo, prompt string, options RunOptions) (Run, error) {
	if repo.Path == "" {
		return Run{}, fmt.Errorf("clone this repository first")
	}
	if strings.TrimSpace(prompt) == "" {
		return Run{}, fmt.Errorf("provide a prompt")
	}
	if err := options.validate(); err != nil {
		return Run{}, err
	}
	runner, err := exec.LookPath(c.Runner)
	if err != nil {
		return Run{}, fmt.Errorf("runner %s is not on PATH", c.Runner)
	}
	runner, err = filepath.Abs(runner)
	if err != nil {
		return Run{}, err
	}
	fallback := c.fallbackModel(options.Model)
	if fallback != "" && fallback != options.Model {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := validateRunnerFallback(ctx, runner, repo.Path, fallback); err != nil {
			return Run{}, err
		}
	}
	var random [4]byte
	if _, err := rand.Read(random[:]); err != nil {
		return Run{}, err
	}
	id := time.Now().Format("20060102-150405") + "-" + hex.EncodeToString(random[:])
	dir := filepath.Join(c.StateDir, "runs", id)
	r := Run{ID: id, Repo: repo, Prompt: prompt, Model: options.Model, FallbackModel: fallback, Runner: runner, Status: "queued", Max: options.Max, Cooldown: options.Cooldown, Timeout: options.Timeout, Started: time.Now(), Updated: time.Now(), Dir: dir, Branch: "codex/ralph-" + id, Worktree: filepath.Join(c.StateDir, "worktrees", id)}
	if err := writeJSON(filepath.Join(dir, "run.json"), r); err != nil {
		return r, err
	}
	if err := os.WriteFile(filepath.Join(dir, "prompt.md"), []byte(prompt), 0600); err != nil {
		return r, err
	}
	exe, err := os.Executable()
	if err != nil {
		return r, err
	}
	log, err := os.OpenFile(r.logPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return r, err
	}
	defer log.Close()
	cmd := exec.Command(exe, "worker", dir)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = cmd.Start(); err != nil {
		r.Status = "failed"
		r.Error = err.Error()
		_ = writeJSON(filepath.Join(dir, "run.json"), r)
		return r, err
	}
	// Only the worker writes its state after spawning. This avoids a startup race.
	go func() { _ = cmd.Wait() }()
	return r, nil
}

func requestStop(r Run) error {
	if r.Status == "orphaned" {
		return fmt.Errorf("worker unavailable; inspect %s before manual agent recovery", filepath.Join(r.Dir, "agent.json"))
	}
	if r.External {
		return fmt.Errorf("external logs are read-only; use the script's STOP file")
	}
	if !r.active() {
		return fmt.Errorf("this run is not active")
	}
	return os.WriteFile(filepath.Join(r.Dir, "STOP"), []byte("stop after current iteration\n"), 0600)
}

func requestAbort(r Run) error {
	if r.Status == "orphaned" {
		return fmt.Errorf("guardian could not finish recovery; inspect %s before manually stopping the process group", filepath.Join(r.Dir, "agent.json"))
	}
	if r.External || !r.active() {
		return fmt.Errorf("only active native runs can be stopped immediately")
	}
	return os.WriteFile(filepath.Join(r.Dir, "ABORT"), []byte("stop now\n"), 0600)
}

func loadRuns(c Config, repos []Repo) []Run {
	entries, _ := os.ReadDir(filepath.Join(c.StateDir, "runs"))
	runs := []Run{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(c.StateDir, "runs", entry.Name())
		var r Run
		if err := readJSON(filepath.Join(dir, "run.json"), &r); err != nil {
			r = Run{ID: entry.Name(), Dir: dir, Repo: Repo{Name: "Unknown repository"}, Status: "unreadable", Error: "Run metadata could not be read: " + redactCredentials(err.Error()) + ". Logs are preserved at " + dir + "; inspect this directory to recover the run."}
			if info, err := entry.Info(); err == nil {
				r.Started, r.Updated = info.ModTime(), info.ModTime()
			}
			runs = append(runs, r)
			continue
		}
		r.Dir = dir
		if r.active() {
			last := r.Updated
			if info, err := os.Stat(filepath.Join(dir, "heartbeat")); err == nil {
				last = info.ModTime()
			}
			if time.Since(last) > 20*time.Second {
				r = recoverInterrupted(r)
			} else if _, err := os.Stat(filepath.Join(dir, "ABORT")); err == nil || r.AbortRequested {
				r.Status = "aborting"
			} else if _, err := os.Stat(filepath.Join(dir, "STOP")); err == nil || r.StopRequested {
				r.Status = "stopping"
			}
		}
		runs = append(runs, r)
	}
	// Existing scripts have no state protocol. Report activity, never invent a PID or success.
	for _, repo := range repos {
		if repo.Path == "" {
			continue
		}
		files, _ := filepath.Glob(filepath.Join(repo.Path, ".ralph/logs/*.log"))
		groups := map[string]Run{}
		for _, path := range files {
			info, err := os.Stat(path)
			if err != nil {
				continue
			}
			base := filepath.Base(path)
			key := strings.TrimSuffix(base, filepath.Ext(base))
			if i := strings.LastIndex(key, "-"); i > 0 {
				key = key[:i]
			}
			r := Run{ID: repo.Name + "/" + key, Repo: repo, Status: "external", Started: info.ModTime(), Updated: info.ModTime(), External: true, LogPath: path, Dir: filepath.Dir(path)}
			if old, ok := groups[key]; !ok || r.Updated.After(old.Updated) {
				groups[key] = r
			}
		}
		for _, r := range groups {
			runs = append(runs, r)
		}
	}
	sort.Slice(runs, func(i, j int) bool {
		if runs[i].active() != runs[j].active() {
			return runs[i].active()
		}
		return runs[i].Started.After(runs[j].Started)
	})
	return runs
}

func tailFile(path string, limit int64) string {
	f, err := os.Open(path)
	if err != nil {
		return "Waiting for output…"
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err.Error()
	}
	start := max(int64(0), info.Size()-limit)
	if _, err = f.Seek(start, io.SeekStart); err != nil {
		return err.Error()
	}
	b, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return err.Error()
	}
	if start > 0 {
		if i := strings.IndexByte(string(b), '\n'); i >= 0 {
			b = b[i+1:]
		}
	}
	return string(b)
}

func worker(dir string) (result error) {
	var r Run
	if err := readJSON(filepath.Join(dir, "run.json"), &r); err != nil {
		return err
	}
	r.Dir = dir
	// The worker is its own process: register configured keys here so the
	// iteration logs mask them, not only the TUI process.
	loadConfig()
	// A lock prevents accidentally starting a second worker for the same record.
	lock, err := os.OpenFile(filepath.Join(dir, "worker.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("worker already owns this run")
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	if r.Status != "queued" {
		return fmt.Errorf("run is already %s; create a new run to retry", r.Status)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	var stopRequested, abortRequested atomic.Bool
	stopRequested.Store(r.StopRequested)
	abortRequested.Store(r.AbortRequested)
	var stateMu sync.Mutex
	r.PID = os.Getpid()
	save := func(status string) error {
		stateMu.Lock()
		defer stateMu.Unlock()
		if status != "" {
			r.Status = status
		}
		r.StopRequested, r.AbortRequested = stopRequested.Load(), abortRequested.Load()
		r.Updated = time.Now()
		return writeJSON(filepath.Join(dir, "run.json"), r)
	}
	observe := func() {
		changed := false
		if _, err := os.Stat(filepath.Join(dir, "STOP")); err == nil {
			changed = stopRequested.CompareAndSwap(false, true)
		}
		if _, err := os.Stat(filepath.Join(dir, "ABORT")); err == nil {
			changed = abortRequested.CompareAndSwap(false, true) || changed
		}
		if abortRequested.Load() {
			cancel()
		}
		if changed {
			_ = save("")
		}
	}
	stopStatus := func() string {
		if abortRequested.Load() {
			return "aborted"
		}
		if !stopRequested.Load() && ctx.Err() != nil {
			return "interrupted"
		}
		return "stopped"
	}
	heartbeat := filepath.Join(dir, "heartbeat")
	if err = os.WriteFile(heartbeat, nil, 0600); err != nil {
		return err
	}
	done, monitorDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(monitorDone)
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case t := <-ticker.C:
				observe()
				_ = os.Chtimes(heartbeat, t, t)
			}
		}
	}()
	defer func() { close(done); <-monitorDone }()
	defer func() {
		if result != nil {
			if ctx.Err() != nil {
				result = save(stopStatus())
				return
			}
			stateMu.Lock()
			r.Error = redactCredentials(result.Error())
			stateMu.Unlock()
			_ = save("failed")
			fmt.Println("ralph: failed:", r.Error)
		}
	}()
	if err = save("preparing"); err != nil {
		return err
	}
	stopped := func() bool {
		observe()
		return stopRequested.Load() || abortRequested.Load() || ctx.Err() != nil
	}
	if stopped() {
		return save(stopStatus())
	}
	fmt.Printf("ralph: preparing %s on %s\n", r.Repo.Name, r.Branch)
	setupCtx, setupCancel := context.WithTimeout(ctx, 3*time.Minute)
	defer setupCancel()
	if _, err = command(setupCtx, r.Repo.Path, "git", "fetch", "origin"); err != nil {
		return err
	}
	base, err := command(setupCtx, r.Repo.Path, "git", "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
	if err != nil {
		if _, err = command(setupCtx, r.Repo.Path, "git", "remote", "set-head", "origin", "-a"); err != nil {
			return err
		}
		base, err = command(setupCtx, r.Repo.Path, "git", "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
		if err != nil {
			return err
		}
	}
	if stopped() {
		return save(stopStatus())
	}
	if err = os.MkdirAll(filepath.Dir(r.Worktree), 0700); err != nil {
		return err
	}
	if _, err = command(setupCtx, r.Repo.Path, "git", "worktree", "add", "-b", r.Branch, r.Worktree, base); err != nil {
		return err
	}
	fmt.Printf("ralph: worktree %s\n", r.Worktree)
	start, err := command(setupCtx, r.Worktree, "git", "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	stateMu.Lock()
	r.Base = start
	stateMu.Unlock()
	requiredEnv := runnerEnvNames()
	for i := 1; i <= r.Max; i++ {
		if stopped() {
			return save(stopStatus())
		}
		stateMu.Lock()
		r.Iteration = i
		r.ActiveModel = r.Model
		stateMu.Unlock()
		if err = save("running"); err != nil {
			return err
		}
		fmt.Printf("\nralph: ── iteration %d/%d ── %s\n", i, r.Max, time.Now().Format(time.RFC3339))
		var nonce [16]byte
		if _, err = rand.Read(nonce[:]); err != nil {
			return err
		}
		token := hex.EncodeToString(nonce[:])
		completionPath := filepath.Join(r.Worktree, ".ralph-complete.json")
		if err = os.Remove(completionPath); err != nil && !os.IsNotExist(err) {
			return err
		}
		signal := completionSignal{Token: token, Iteration: i}
		payload, _ := json.Marshal(signal)
		prompt := r.Prompt + fmt.Sprintf("\n\nRalph loop iteration %d of %d. Work only in this dedicated worktree. Read .ralph-ledger.md if present and update it with progress, validation, and remaining work before finishing. Do not overwrite unrelated changes. Do not publish, merge, or send messages unless the task explicitly authorizes it. If the entire task is complete and verified, write this exact JSON to .ralph-complete.json: %s. Do not commit this completion file; Ralph removes it after reading. Otherwise leave concrete next steps in the ledger and do not create the completion file.", i, r.Max, payload)
		iterationLog := filepath.Join(dir, fmt.Sprintf("iteration-%02d.log", i))
		f, err := os.OpenFile(iterationLog, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			return err
		}
		iterationCtx, iterationCancel := context.WithTimeout(ctx, time.Duration(r.Timeout)*timeoutUnit)
		var captured diagnosticTail
		output := &redactingWriter{dst: io.MultiWriter(os.Stdout, f, &captured)}
		env := append(agentEnv(os.Environ(), requiredEnv), "RALPH_COMPLETION_TOKEN="+token, fmt.Sprintf("RALPH_ITERATION=%d", i))
		timedOut := false
		attempt := func(model string) error {
			err := runGuarded(iterationCtx, dir, r.Worktree, runnerArgs(r.Runner, model, prompt), env, output, &abortRequested)
			timedOut = err != nil && errors.Is(iterationCtx.Err(), context.DeadlineExceeded)
			return err
		}
		err = attempt(r.Model)
		if err != nil {
			if flushErr := output.Flush(); flushErr != nil {
				iterationCancel()
				f.Close()
				return flushErr
			}
			primaryErr := fmt.Errorf("%s: %w; %s", r.Model, err, lastDiagnostic(captured.String()))
			if canRetryProvider(iterationCtx, r.Model, r.FallbackModel, err, captured.String()) && retryBudgetAvailable(iterationCtx, time.Duration(r.Timeout)*timeoutUnit) && !stopped() {
				stateMu.Lock()
				r.ActiveModel = r.FallbackModel
				stateMu.Unlock()
				if err = save("running"); err == nil {
					_, err = fmt.Fprintf(output, "\nralph: %s unavailable; retrying iteration with %s\n", r.Model, r.FallbackModel)
				}
				beforeFallback()
				if err == nil && stopped() {
					// Stop won the race: keep the primary failure so its completion file is never read.
					err = primaryErr
				} else {
					if err == nil {
						// A failed primary must not leave a completion signal for its retry.
						err = os.Remove(completionPath)
						if err == nil || os.IsNotExist(err) {
							err = attempt(r.FallbackModel)
						}
					}
					if err != nil {
						err = errors.Join(primaryErr, fmt.Errorf("%s: %w", r.FallbackModel, err))
					}
				}
			} else if r.FallbackModel != "" {
				_, _ = fmt.Fprintln(output, "ralph: fallback skipped (unrecognised outage, insufficient time, or stop requested); diagnostic:", lastDiagnostic(captured.String()))
				err = primaryErr
			}
		}
		iterationCancel()
		flushErr := output.Flush()
		closeErr := f.Close()
		if stopped() && (err != nil || ctx.Err() != nil) {
			if timedOut && ctx.Err() == nil {
				// "Stop later" promised this iteration would finish; it did not.
				stateMu.Lock()
				r.Error = redactCredentials(iterationFailure(i, r.Timeout, r.FallbackModel != "", err, true, captured.String()).Error())
				stateMu.Unlock()
				fmt.Println("ralph: stopped:", r.Error)
			}
			return save(stopStatus())
		}
		if err != nil {
			return iterationFailure(i, r.Timeout, r.FallbackModel != "", err, timedOut, captured.String())
		}
		if closeErr != nil {
			return closeErr
		}
		if flushErr != nil {
			return flushErr
		}
		complete := readCompletion(completionPath, signal)
		if err = os.Remove(completionPath); err != nil && !os.IsNotExist(err) {
			return err
		}
		if complete {
			fmt.Println("\nralph: task complete. Nice work, Ralph.")
			return save("complete")
		}
		if stopped() {
			return save(stopStatus())
		}
		if i < r.Max {
			if err = save("cooldown"); err != nil {
				return err
			}
			for s := 0; s < r.Cooldown; s++ {
				if stopped() {
					return save(stopStatus())
				}
				select {
				case <-ctx.Done():
					return save(stopStatus())
				case <-time.After(time.Second):
				}
			}
		}
	}
	advice := "it left no ledger; review the output before continuing."
	if _, err := os.Lstat(filepath.Join(r.Worktree, ledgerName)); err == nil {
		advice = "review the ledger before continuing."
	}
	fmt.Println("\nralph: iteration budget reached;", advice)
	return save("budget reached")
}

// beforeFallback lets tests land a stop request after the retry decision.
var beforeFallback = func() {}

// timeoutUnit lets tests reach an iteration's time limit quickly.
var timeoutUnit = time.Minute

func runnerArgs(runner, model, prompt string) []string {
	return []string{runner, "run", "--standalone", "--auto", "--model", model, "--", prompt}
}

func validateRunnerFallback(ctx context.Context, runner, repo, model string) error {
	_, _, ok := strings.Cut(model, "/")
	if !ok {
		return fmt.Errorf("fallback must use provider/model form")
	}
	output, err := command(ctx, repo, runner, "models", "--standalone")
	if err != nil {
		return fmt.Errorf("cannot validate fallback %s: %w", model, err)
	}
	for _, id := range strings.Fields(safeText(output)) {
		if id == model {
			return nil
		}
	}
	return fmt.Errorf("runner cannot resolve fallback %s; configure its provider/model or disable RALPH_FALLBACK_PROVIDER", model)
}

func retryBudgetAvailable(ctx context.Context, total time.Duration) bool {
	deadline, ok := ctx.Deadline()
	return ctx.Err() == nil && (!ok || time.Until(deadline) >= total/3)
}

func lastDiagnostic(output string) string {
	lines := strings.Split(strings.TrimSpace(safeText(output)), "\n")
	for i := len(lines) - 1; i >= max(0, len(lines)-8); i-- {
		line := strings.ToLower(lines[i])
		if strings.Contains(line, "error") || strings.Contains(line, "request failed:") {
			return clip(strings.TrimSpace(lines[i]), 300)
		}
	}
	return clip(strings.TrimSpace(lines[len(lines)-1]), 300)
}

// The timeout is the total iteration budget, including a possible retry.
func canRetryProvider(ctx context.Context, model, fallback string, err error, output string) bool {
	return ctx.Err() == nil && fallback != "" && fallback != model && providerUnavailable(err, output)
}

// Runner text is not a structured error channel. Inspect the last diagnostic
// within eight tail lines, tolerating decorations and trailing summaries.
func providerUnavailable(err error, output string) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(lastDiagnostic(output))
	if !strings.Contains(text, "error") && !strings.Contains(text, "request failed:") {
		return false
	}
	for _, marker := range []string{
		"connection refused", "connectionrefused", "connection reset", "econnrefused", "econnreset", "enotfound", "etimedout",
		"no such host", "network error", "failed to connect", "fetch failed",
		"provider unavailable", "service unavailable", "temporarily unavailable",
		"http 408", "http 429", "http 500", "http 502", "http 503", "http 504",
		"429 too many requests", "502 bad gateway", "503 service unavailable", "504 gateway timeout",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// Keep streaming logs intact while bounding memory used for outage detection.
type diagnosticTail struct{ data []byte }

func (tail *diagnosticTail) Write(p []byte) (int, error) {
	const limit = 4096
	n := len(p)
	if n >= limit {
		tail.data = append(tail.data[:0], p[n-limit:]...)
	} else {
		if extra := len(tail.data) + n - limit; extra > 0 {
			copy(tail.data, tail.data[extra:])
			tail.data = tail.data[:len(tail.data)-extra]
		}
		tail.data = append(tail.data, p...)
	}
	return n, nil
}

func (tail *diagnosticTail) String() string { return string(tail.data) }

type completionSignal struct {
	Token     string `json:"token"`
	Iteration int    `json:"iteration"`
}

func readCompletion(path string, want completionSignal) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1024 {
		return false
	}
	var got completionSignal
	return readJSON(path, &got) == nil && got == want
}
