# cc-connect Program Notes

This file is the project-specific dynamic knowledge base for this repo on this
machine. Read it before making changes so you do not repeat the environment,
deployment, session-routing, and platform-integration mistakes that were
already debugged here.

Only keep project-specific, high-value lessons in this file. Do not append
generic tool usage, basic Git/Go knowledge, or one-off operation logs unless
they reveal a stable failure mode that future sessions are likely to hit again.

## 1. Verified Go Environment on This Machine

- `go.mod` requires `go 1.25.0`.
- A working toolchain is installed at `/root/.local/go1.25.0`.
- A workspace-local stable path points to it: `/mnt/step3-abla/siming/.local/go/bin/go`.
- Verified command:

```bash
/mnt/step3-abla/siming/.local/go/bin/go version
```

- Persisted Go environment:

```bash
/mnt/step3-abla/siming/.local/go/bin/go env GOPROXY GOSUMDB GOCACHE GOMODCACHE
```

- Current values:
  - `GOPROXY=https://goproxy.cn,direct`
  - `GOSUMDB=sum.golang.google.cn`
  - `GOCACHE=/mnt/step3-abla/siming/.cache/go-build`
  - `GOMODCACHE=/mnt/step3-abla/siming/.cache/go-mod`
- New login shells and interactive bash shells now pick this up automatically via `/root/.profile` and `/root/.bashrc`, so plain `go` resolves to `go1.25.0`.
- For scripted verification, using the absolute path `/mnt/step3-abla/siming/.local/go/bin/go` is still the least ambiguous option.

## 2. Environment Lessons That Matter

- Do not unpack the Go toolchain directly onto JuiceFS and expect it to be fast. Extracting into `/mnt/step3-abla/...` was slow enough to look broken and produced a partially extracted tree during verification.
- The reliable approach on this host is:
  1. Download the archive once.
  2. Extract it onto the local disk under `/root/.local/go1.25.0`.
  3. Symlink the workspace path `/mnt/step3-abla/siming/.local/go` to that local install.
- `proxy.golang.org` timed out here during module resolution.
- `goproxy.cn` worked for module fetches in this environment.
- Re-verify the recorded Go toolchain path before relying on it for source
  builds. During the 2026-04-02 cc-connect install session, the symlink
  `/mnt/step3-abla/siming/.local/go -> /root/.local/go1.25.0` still existed but
  the target directory had disappeared, so `/mnt/step3-abla/siming/.local/go/bin/go`
  failed with `No such file or directory`.
- On this machine, `npm view cc-connect` could reach the npm registry, but
  `npm install -g cc-connect` stalled inside the package's `postinstall`
  downloader and left an empty `/usr/lib/node_modules/cc-connect`. A direct
  GitHub release download of the versioned tarball succeeded immediately, so
  manual binary install is the faster fallback here than trying to debug npm's
  wrapper.

## 3. Network Rule of Thumb for This Repo

- For any networked terminal command, first try the proxy bootstrap from `AGENTS.md`:

```bash
eval "$(curl -s --max-time 5 http://deploy.i.shaipower.com/httpproxy)"
```

- If external downloads still stall, explicitly fall back with:

```bash
unset https_proxy http_proxy all_proxy
```

- This fallback was needed for downloading the Go tarball from `dl.google.com`.

## 4. cc-connect Slash Command Design Rules

- Do not add cc-connect slash commands that collide with agent-native slash commands.
- Codex already has `/status`, so cc-connect must not intercept `/status`.
- The safe rule is: cc-connect-only commands must use names that the agent does not already own.
- In this repo, `/details` is the non-conflicting cc-connect-side status-style command.

If you add or change a cc-connect command, check all of these places:

- `core/engine.go`
  - `builtinCommands`
  - `handleCommand`
  - card help groups
  - card navigation / action handlers if the command has card UI
- `core/i18n.go`
  - long `/help` text
  - help section text
  - builtin command description if it should appear in bot command menus
- tests
  - command dispatch
  - card path
  - bot command exposure via `GetAllCommands`

## 5. Session Continuity Rules for Codex

- When a change must start a brand-new Codex-side session, use the local fresh marker instead of only clearing the stored agent session ID.
- The relevant mechanism is `Session.ForceFreshNext` plus `markSessionFreshStart(...)`.
- This marker must be preserved across both text commands and card actions.
- `/new` must do two things:
  - mark the old active session as fresh/reset so it cannot be accidentally resumed
  - mark the newly created active session as fresh for its first real turn

This matters because the initial continue-bridge logic can otherwise pick up the
wrong Codex session and create the illusion that context was lost or that a new
session was spawned unexpectedly.

## 6. Transcript / Details Implementation Rules

- Core must stay provider-neutral. Do not hardcode `"codex"` checks inside `core/`.
- Use capability interfaces such as `SessionDetailsProvider`.
- For transcript-derived context usage:
  - do not show the `Official Context %` line in `/details`
  - the transcript may still contain official `[ctx: ~N%]` markers, but they are no longer rendered in `/details`
- For transcript metadata tests, use a synthetic JSONL transcript under `agent/codex` tests rather than depending on a real Codex session directory.
- `/details` runtime fields cannot rely only on the live agent config:
  - on this machine, `Runtime.Model` and `Runtime.Reasoning` can be empty even when the Codex transcript already recorded `turn_context.model` and `turn_context.effort`
  - the safe fallback order is: live agent setting first, transcript metadata second
- `/details` `Context Window` is a runtime transcript field, not a direct echo of `~/.codex/config.toml`.
  - cc-connect currently reads `event_msg.task_started.model_context_window` and `event_msg.token_count.info.model_context_window`
  - if Codex runtime emits `243200`, `/details` should show `243200` even when `config.toml` contains `model_context_window = 256000`
  - that means the running Codex/provider layer resolved an effective context window different from the configured ceiling; do not silently rewrite it to the config value in cc-connect
  - label this field as `Effective Context Window` in `/details` so users do not confuse it with the raw config ceiling
- `Plan Return Mode` is a `cc-connect` concept, not a Codex transcript concept.
  - do not try to infer it from Codex JSONL
  - persist it on the cc-connect side keyed by logical `sessionKey`, not only on the currently active local session object
  - this is required so `/details` and `/default` still behave correctly after `/new`, fresh-session resets, or other local session rebinding
- `/details` should stop at runtime, session binding, and transcript metadata.
  - Do not show `Usage Buckets` or call `UsageReporter` from `/details`.
  - Account/quota inspection belongs to `/usage`, not `/details`.
  - When changing this behavior, update both output tests and the `/details` help/menu text in `core/i18n.go`.

## 7. Runtime Deployment Pitfalls

- Do not assume the Feishu-facing `cc-connect` process is running the current repo checkout.
- This repo has already hit a mixed-version failure mode where the installed binary at `/usr/local/bin/cc-connect` only contained part of the recent command changes:
  - `/plan` and `/default` were present
  - `/details` was still missing
  - `/new` behavior in the running process did not match the current source tree
- The symptom pattern for "running binary is older than the repo" is:
  - source tests pass locally
  - code search shows the command exists in `core/engine.go`
  - but Feishu still says `"/details is not a cc-connect command, forwarding to agent..."`
  - or `/list` still highlights an old agent session after `/new`
- When runtime behavior disagrees with the checked-out code, verify the deployed binary first:

```bash
strings /usr/local/bin/cc-connect | rg '/details|/plan|/default|Show runtime, binding, and transcript details'
```

- A useful quick check after the `/details` usage removal:
  - the deployed binary should contain `Show runtime, binding, and transcript details`
  - it should no longer contain `Show runtime, binding, transcript, and usage details`

- Also inspect the live process and startup logs:

```bash
ps -ef | rg '/usr/local/bin/cc-connect --config /root/.cc-connect/config.toml'
tail -n 80 /root/.cc-connect/logs/cc-connect.nohup.log
```

- In this environment the persistent service is managed by tmux wrappers under `/root/.cc-connect/`:
  - `/root/.cc-connect/start.sh`
  - `/root/.cc-connect/stop.sh`
  - `/root/.cc-connect/restart.sh`
- The generated tmux wrapper bakes in `DEFAULT_BIN_PATH` from `command -v cc-connect`
  at install time. On this machine it resolved to `/usr/local/bin/cc-connect`,
  so the service kept launching the published release binary even while repo-local
  builds existed under `codex_assets/`.
- To switch the tmux-managed service to a repo-built binary, do one of these:
  - replace `/usr/local/bin/cc-connect` with the freshly built binary
  - reinstall the tmux helpers after the desired binary is first in `PATH`
  - set `CC_CONNECT_BIN` in `/root/.cc-connect/env.sh` and then restart
- After rebuilding from the repo, replace `/usr/local/bin/cc-connect` and restart the service. Do not assume `go build` alone changes the live bot.
- After any functional code change in this repo, sync the rebuilt binary to the live `cc-connect` service in the same task unless the user explicitly says not to deploy yet.
- Confirm the restarted service actually loaded the expected state by checking the startup log lines under `/root/.cc-connect/logs/cc-connect.nohup.log`.

## 8. Session Store Recovery Rules

- An older or partially deployed binary can leave the local cc-connect session store inconsistent with user intent.
- The local mapping file for the Feishu project in this environment is `/root/.cc-connect/sessions/siming_84817ef1.json`.
- A concrete failure already seen here:
  - user ran `/new`
  - old runtime logged `command=new`
  - but the persisted `active_session` still pointed at the previous local session
  - `/list` therefore kept highlighting the old Codex session
  - `/details` was forwarded to the agent and got written into the wrong local session history
- If the deployed runtime already wrote wrong local session state:
  - stop the service first
  - back up the session JSON
  - repair only the local cc-connect session mapping
  - restart the service and confirm it reloaded the corrected session count/state
- Prefer repairing the cc-connect local mapping before touching real Codex transcript/session directories. The problem may be entirely in cc-connect's local state layer.

## 9. Recommended Verification Workflow

Run these from the repo root:

```bash
git diff --check
```

```bash
/mnt/step3-abla/siming/.local/go/bin/go test ./core -count=1
```

```bash
/mnt/step3-abla/siming/.local/go/bin/go test ./agent/codex -count=1
```

For focused iteration on the work that was recently changed:

```bash
/mnt/step3-abla/siming/.local/go/bin/go test ./core -run 'TestCmdStatus_IsForwardedToAgentWhenNotBuiltin|TestGetAllCommands_DoesNotExposeStatusCommand|TestCmdDetails_ShowsSessionBindingAndTranscriptInfo|TestCmdDetails_UsesCardOnCardPlatform|TestCmdNew_MarksFreshNextTurn|TestExecuteCardActionNew_MarksOldAndNewSessionsFresh' -count=1
```

```bash
/mnt/step3-abla/siming/.local/go/bin/go test ./agent/codex -run 'TestGetSessionDetails_ParsesTranscriptMetadata|TestParseOfficialCtxPercent' -count=1
```

## 10. Practical Expectations for Future Codex Sessions

- Read this file first.
- `go` is now available in new shells, but the verified absolute path `/mnt/step3-abla/siming/.local/go/bin/go` is still the safest choice in automation.
- Avoid naming cc-connect commands after Codex built-ins.
- When changing session-routing behavior, test both normal text commands and card actions.
- When adding user-facing text, update i18n and menu exposure in the same change.
- When Feishu behavior and the repo differ, debug the deployed binary and the persisted session store before changing source again.

## 11. Feishu WS Delay / Replay Rules

- If Feishu `payload.event.message.create_time` is already minutes older than the local `message received` log, treat the delay as upstream of `core.handleMessage`, usually websocket stall, reconnect, or replay.
- If create_time and local receive time are close but the reply is still slow, inspect command execution time or outbound reply APIs instead.
- `/list` in `agent/codex` is local transcript scanning work under `~/.codex/sessions`; unless transcript volume or storage latency is pathological, a multi-minute delay is unlikely to come from `/list` itself.
- Feishu websocket reconnects can replay old `message_id` values long after their original send time. This repo now defaults Feishu dedup to 24 hours via `platform/feishu`, with optional override `dedup_window_secs` in `[projects.platforms.options]`.
- Feishu ingress still does synchronous `resolveUserName` / `resolveChatName` lookups on cache miss before dispatching to core. That can add a few seconds to first-touch messages after startup, but it does not explain multi-minute delays where event create_time itself is stale.
- Verification shortcuts for this area:
  - `go test ./core -run TestMessageDedup -count=1`
  - `go test ./platform/feishu -run 'TestNew_Feishu.*DedupWindow' -count=1`
