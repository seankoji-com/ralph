# Ralph

A terminal home for your coding loops. Pick a repo, work out a prompt with DeepSeek, then let Ralph take a few passes at it.

Built with [Charm](https://charm.land/libs/): Bubble Tea v2, Bubbles, Lip Gloss, Glamour and Huh. Violet panels, mint progress bars, Markdown conversations, keyboard controls and a small robot who wants you to take a coffee break.

```mermaid
flowchart LR
    A["Pick a repo"] --> B["Shape the prompt<br/>talk it through first"]
    B --> C["Review settings<br/>model, passes, timeout"]
    C --> D["Run the loop<br/>own Git worktree per run"]
    D --> E["Watch or walk away<br/>workers keep running"]
    E --> F["Keep, stop or remove<br/>merged work only"]
    D -.->|"another pass"| D
```

Each loop runs in its own Git worktree, so closing the terminal never strands work and removing a finished run never deletes an unmerged branch.

## Run it

Requires Go 1.26.7 or newer, Git, an authenticated GitHub CLI (`gh auth login`), and [OpenCode](https://opencode.ai) on your `PATH` as `opencode`. Ralph calls `opencode run --standalone --auto` and `opencode models --standalone`; both were checked against OpenCode 2.0.32. If your OpenCode binary has another name or path, set `RALPH_RUNNER` to it. macOS and Linux are supported; detached workers use Unix process groups.

```sh
go build -o bin/ralph .
./bin/ralph
```

`./bin/ralph --demo` is a playground with sample repos, runs and simulated chat. It does not clone, write state, contact an AI service or launch agents. `--doctor` checks local tools and configuration; `--check-ai` makes one small request to LiteLLM.

If colours are missing, run `./bin/ralph --color always`. Automatic mode respects `NO_COLOR` and terminal detection; `--color never` explicitly disables colours. The main run panel uses the supplied ASCII Ralph as a colourised watermark, blended at 10% opacity against its background. Foreground text stays intact.

1. Press `n`, choose a repo, then `enter`. Use `/` to filter. Cloud repos can be cloned with `c`.
2. Describe an idea. `enter` sends to DeepSeek; `shift+enter` adds a newline; `ctrl+d` turns the conversation into a prompt. For a prompt you've already written, use `ctrl+p`.
3. Edit the prompt. `ctrl+o` opens the Huh settings form. `ctrl+l` launches the loop.
4. Follow output on the run board. Close the TUI whenever you like; workers keep running. Reopen it to reconnect.

## Controls

| Where | Key | Action |
| --- | --- | --- |
| Everywhere except settings | `ctrl+k` | Search available commands |
| Main screens | `1` / `2` / `3` | Loops / repos / last workshop |
| Main screens | `j` / `k`, arrows | Select a run or repo |
| Repos | `/`, then `enter` | Filter, then leave the search field |
| Repos | `c` / `r` | Clone / refresh GitHub |
| Workshop | `enter` / `shift+enter` | Send / insert a newline |
| Workshop | `ctrl+s` / `ctrl+d` | Retry or send / draft the prompt |
| Workshop | `ctrl+p` | Use your text or return to the saved prompt |
| Review | `ctrl+o` | Model, iterations, rest and timeout settings |
| Review | Click `−` / `+` | Adjust iteration count |
| Review | `ctrl+l` | Launch the reviewed prompt |
| Loops | `tab` | Output / run details |
| Output, details or conversation | `ctrl+b` / `ctrl+f`, scroll wheel | Scroll back / forward |
| Output | `f` | Follow the latest output |
| Loops | `s` | Stop after the current iteration |
| Loops | `x` | Stop the current agent immediately; preserve the worktree |
| Loops | `d` | Remove a finished run only if its worktree is clean and branch merged |
| Main screens | `?` / `q` | Help / quit |
| Everywhere | `ctrl+c` | Save the open draft and quit; loops continue |

Click the tabs and coloured action buttons to navigate. Click a run to view its output; click a repository to select it, then click again or use Open for its workshop. Drag inside the prompt to select text. `⌃` on a button means Control.

`esc` goes back or cancels an AI request. Drafts and conversations are saved when you send, change screens or quit normally. Aim for a 110 × 34 terminal; smaller windows use a stacked run view.

## Your configuration

Defaults match the author's setup: organisation `seankoji-com`, checkouts in `~/repos`, runner `opencode`, and `litellm/deepseek-v4.1-flash` for coding. The prompt partner uses `deepseek-v4.1-flash` through LiteLLM's OpenAI-compatible API.

On your own machine, set at least these, then run `./bin/ralph --doctor`:

```sh
export RALPH_ORG=your-github-org              # an organisation; user accounts are not listed
export RALPH_MODEL=provider/model             # any model `opencode models` lists
export RALPH_LITELLM_URL=https://host/v1      # OpenAI-compatible endpoint for the prompt partner
export RALPH_LITELLM_API_KEY=...
export RALPH_ASSIST_MODEL=model-id            # a model that endpoint serves
```

Ralph reads `litellm` and `devpass` providers from an optional isolated OpenCode root (`$OPENCODE2_ROOT/config/opencode/opencode.json`, default `~/.local/share/opencode2`), then the main OpenCode `opencode.json`. It supports literal keys, `{env:NAME}` and `{file:path}`. Credentials stay in memory and are never copied into run records. JSONC files are not parsed; use environment overrides for those configurations.

| Variable | Purpose |
| --- | --- |
| `RALPH_ORG` | GitHub organisation |
| `RALPH_REPOS_DIR` | Local checkout directory |
| `RALPH_STATE_DIR` | Private state directory; defaults to `$XDG_STATE_HOME/ralph` or `~/.local/state/ralph` |
| `RALPH_LITELLM_URL` | API base URL, including `/v1` |
| `RALPH_LITELLM_API_KEY` | API key override; `LITELLM_API_KEY` also works |
| `RALPH_FALLBACK_PROVIDER` | Set `devpass` to opt into fallback. Unset or empty disables fallback even with a key or fallback model configured. |
| `DEVPASS_API_KEY` | DevPass key; does not enable fallback by itself |
| `RALPH_DEVPASS_URL` | Explicit DevPass API base URL, or use the OpenCode `devpass` provider URL. No default third-party destination. |
| `RALPH_ASSIST_MODEL` | Prompt partner model |
| `RALPH_MODEL` | Default coding model, in `provider/model` form |
| `RALPH_FALLBACK_MODEL` | Explicit runner fallback after opt-in; otherwise a selected `litellm/...` model maps to `devpass/...` when a DevPass key and URL are configured. Other provider prefixes are not mapped. |
| `RALPH_RUNNER` | OpenCode executable to run; defaults to `opencode` on `PATH`. Must support the command below |
| `RALPH_AGENT_ENV` | Comma-separated extra variable names passed to the agent; see [How a loop runs](#how-a-loop-runs) |

```sh
export RALPH_LITELLM_URL='http://litellm.example.internal:4000/v1'
./bin/ralph --check-ai
```

Only the conversation and selected repo name go to the prompt partner. It has no tools or automatic source access. Org discovery uses paginated GitHub REST requests; local checkouts remain available when GitHub is offline.

Before each workshop reply or draft, Ralph reads the current provider's authenticated `/models` endpoint. For tasks that change code, the prompt partner suggests Open Code Review (OCR) and a reviewer from that live list, preferably a different model family from the selected coding model. It includes the proposed review step in the draft unless you decline. Reviewer selection uses per-run OCR flags and does not change shared OCR defaults. A failed model lookup is disclosed instead of presenting a guessed or stale model as available. `./bin/ralph --models` prints the same live inventory.

After explicit opt-in, the prompt partner retries through DevPass after LiteLLM transport errors, HTTP 408/429, or HTTP 5xx. The primary gets two thirds of the remaining 90-second request budget, reserving time for fallback if it stalls. Model discovery also caps the primary at 10 seconds. Cancellation or an exhausted budget never starts a fallback request. Failures retain both providers' diagnostics without their response bodies. The workshop discloses that fallback sends the full conversation and labels replies and drafts with the responding provider. `--doctor` shows the destination without URL credentials and checks that the runner resolves the fallback model.

A loop retries once within the current iteration's total timeout, only if at least one third of its budget remains. Stop and abort prevent retry; both attempt errors survive if fallback fails. Detection examines the last error diagnostic within eight lines of a bounded 4 KiB output tail, tolerating decorated errors and trailing summaries. Text can still be misclassified; unrecognised failures stop for inspection and log why fallback was skipped. The fixture in `testdata/opencode2-connection-refused.txt` was captured from an OpenCode 2 pre-release build (v0.0.0-beta-19296) with a dummy key and closed loopback port. Before writing a run record, launch checks the selected fallback against `runner models --standalone` and rejects unresolved routes. This checks runner configuration, not live provider health. The review screen discloses the full-prompt destination; the board, Details and logs record fallback use without hiding run status.

## How a loop runs

Launch fetches `origin` and creates a dedicated worktree from its default branch on `codex/ralph-<run-id>`. Every iteration starts a new process:

```text
opencode run --standalone --auto --model <model> -- <prompt>
```

A guardian launches each agent, holds an independent run lock, and watches an anonymous pipe owned by the worker. If the worker dies, including from SIGKILL, the pipe closes and the guardian stops the agent. `agent.json` records the agent process group; cleanup checks both the lease and group liveness. If both supervisors are force-killed, a surviving agent is shown as orphaned and cleanup stays blocked. Historical group IDs are never used to send signals because they may have been reused. Inspect that record before manual recovery.

The agent has its normal configured tool permissions. `--auto` runs unattended. A worktree isolates file edits; it is not a security sandbox or a limit on external tool actions.

Agents get a filtered environment: `PATH`, `HOME`, user, shell, temp, terminal and locale variables, XDG directories, `SSH_AUTH_SOCK`, git identity, proxy and CA variables, `OPENCODE*`, plus any variable the OpenCode configs above reference as `{env:NAME}`. Ralph's own keys (`RALPH_LITELLM_API_KEY`, `LITELLM_API_KEY`, `DEVPASS_API_KEY`) and other ambient secrets are withheld unless the runner config references them. List anything else the runner needs in `RALPH_AGENT_ENV`. Logs mask configured key values, `Bearer` tokens and URL credentials.

Ralph asks the agent to carry progress in `.ralph-ledger.md`. It does not reset or rebase between iterations, so unfinished changes stay available. Dependencies are the agent's responsibility according to each repo's instructions. The original checkout is left alone.

Defaults are five iterations, a 15-second rest and a 30-minute timeout per iteration. A non-zero exit or timeout stops the run; the board says which, with the agent's last output read from its log. The agent marks completion by writing `.ralph-complete.json` with the current iteration and a fresh token supplied in its prompt. Ralph validates and removes the file; log text cannot mark completion. Reaching the iteration budget is recorded separately. Completion is the agent's report, not independent verification. Once a run ends, the board reads its worktree and shows how many commits its branch gained and whether any work is uncommitted, in amber when work is uncommitted, the worktree is on another branch, or a "complete" run has no changes. The ledger, stashes and files Git ignores are not counted. Details adds the ledger's path and Git commands for reviewing the work. Ralph only reads for this; if Git cannot answer, the board makes no claim. `s` creates a stop request, allowing the current iteration to finish. `x` requests an immediate abort and kills the current agent process group. Once the worker observes either request, it latches and records it. Both preserve the worktree. Timeout and worker shutdown send SIGTERM first, then SIGKILL after two seconds if needed. Shutdown without a stop request is recorded as interrupted.

Each private `runs/<id>/` directory contains `run.json`, `prompt.md`, `output.log`, per-iteration logs and a worker heartbeat. New worktrees live separately in `worktrees/<id>/`, outside the control directories. Agents retain the same OS user permissions and can access other paths; this separation prevents accidental parent-directory cleanup, not deliberate tampering. Log viewing reads only the latest 128 KiB and strips terminal control sequences. Ordinary output streams without a line-length limit. URL credentials are redacted before native output is saved; exceptionally large URL authorities are replaced with a redaction notice. Logs can still contain source code and other sensitive content printed by the agent. A lost heartbeat is recorded as interrupted only after the worker lock confirms no worker owns the run; Ralph never guesses that an interrupted run succeeded. State writes sync both the file and directory. Unreadable metadata remains visible with its recovery path. The board refreshes every five seconds. `./bin/ralph --prune` removes finished runs older than 30 days only when their worktree is clean (including ignored files) and their branch is merged into the locally known origin default branch. Fetch that repository first to update the merge check. Interrupted runs use the same cleanup guards. The `d` action names the selected run and asks for `y` confirmation before removing it and its logs under those guards, without an age cutoff. Dirty, unmerged, active and uncertain runs are preserved; Git worktree tooling remains available for manual cleanup.

Existing `~/repos/*/.ralph/logs/*.log` files are grouped by run and appear as external script logs. These are read-only: the old scripts have no heartbeat, so the app shows last-write activity rather than claiming they are running or complete. Keep using the script's `scripts/ralph/STOP` file to stop those runs. Zooma's original script, npm setup and issue-count guard remain unchanged; the app's native runner is a general coding loop.

## Development

```sh
go test -race ./...
go vet ./...
go build -o bin/ralph .
python3 scripts/smoke.py
```

The smoke test drives a real terminal through the repo picker, prompt review, Huh settings and launch. It closes the TUI, verifies detached completion, and checks that the original dirty checkout survived. It uses disposable local Git remotes and a fake agent; no real model or GitHub mutations are involved.

`RALPH_LIVE_TEST=1 go test -run TestLiveReviewerSuggestion -v` optionally verifies model discovery and an OCR recommendation against your configured provider. It sends a short sample coding request; it does not execute OCR or a coding agent.

The [Crush pattern notes](docs/ui-patterns.md) link the inspected source to Ralph's command dialog, workshop sidebar, message styling and scroll behaviour.
