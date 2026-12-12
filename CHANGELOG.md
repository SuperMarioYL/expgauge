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
