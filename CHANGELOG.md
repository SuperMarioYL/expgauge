# Changelog

All notable changes to expgauge are recorded here. Versions follow semantic
versioning; git tags carry a `v` prefix.

## 0.4.0 — 2026-12-12

- Config parsing strips inline `#` comments from values and section headers, so
  `wall_clock_sec: 3600  # one hour` loads as 3600 instead of silently falling
  back to the default. An unparseable numeric threshold is now a load error.
- `expgauge export -o` refuses to write over the timeline it is reading and
  replaces the destination only after the copy completes.
- `expgauge review` resumes an agent stopped by a threshold pause and reports a
  resume failure instead of printing unconditional success.
- Mutation counting covers the whole watched tree: existing subdirectories are
  registered at startup and directories created or moved in during the run are
  added as they appear.
- A pause is reported and persisted only after it was delivered. Without a PID
  the badge says the agent was not paused, a failed signal is shown instead of
  being recorded as paused, and a CLI review clears the live review prompt.
- Restarting `watch` resumes the persisted exposure window; a persisted
  `last_review` in the future is rejected instead of producing negative time.
- The token tail waits for a newline-terminated record, so a token line split
  across polls is counted once, and a log truncated and rewritten past its old
  size is re-read from the start.
- Watcher errors are drained and surfaced: a run that lost events is marked
  degraded in the badge, `status`, and `run.json` instead of showing OK.

## 0.3.0 — 2026-11-04

- `watch` refuses to start when a watch path, the agent log, or an explicit PID
  cannot be observed, instead of reporting a permanent zero.
- Token tail follows truncation and log rotation.
- Each watch run starts a fresh timeline, so export cannot mix runs.
- Version surfaces are locked to the bare-semver `VERSION` file.

## 0.2.0 — 2026-09-27

- A review resets all three exposure counters, and a live watch adopts a CLI
  review instead of overwriting it.
- Token tail counts only the current run and keeps up during filesystem activity.
- `status` prints per-dimension threshold usage and the review count.
- `--version` reports the shared version constant.

## 0.1.0 — 2026-09-08

- Initial release: `watch`, `status`, `review`, and `export`; filesystem-based
  mutation counting; log-based token burn; threshold pause with a review prompt.
