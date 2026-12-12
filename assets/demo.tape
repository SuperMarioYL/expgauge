#!/usr/bin/env bash
# demo.tape — reproducible recording script for assets/demo.cast.
#
# Records the quickstart loop against the built binary and a sandboxed HOME:
# a fake agent is running, `expgauge watch` renders the live badge, the
# 3-second wall-clock threshold forces a review prompt, declining it (n) leaves
# the agent paused, and `expgauge status` / `expgauge review` show the paused
# state and the resume.
#
# Re-record with:
#
#   asciinema rec --overwrite --output-format asciicast-v2 --window-size 100x30 \
#     --title "expgauge — live badge, threshold pause, review" \
#     -c "bash assets/demo.tape" assets/demo.cast
#
# No network and no real coding agent are involved. The demo agent keeps the
# shell's default SIGTSTP handling so the pause and resume are observable.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DEMO="${DEMO_DIR:-/tmp/expgauge-demo}"
BIN="$DEMO/bin/expgauge"

say() { printf '\n\033[2m%s\033[0m\n' "$1"; }
run() {
  local command="$1"
  shift
  printf '\n\033[1;36m$ %s\033[0m\n' "$command"
  "$@"
}

chmod -R u+w "$DEMO" 2>/dev/null || true
rm -rf "$DEMO"
mkdir -p "$DEMO/home" "$DEMO/work" "$DEMO/bin"

go build -o "$BIN" "$ROOT/cmd/expgauge"
export HOME="$DEMO/home"

cat > "$HOME/.expgauge.yaml" <<YAML
watch_paths:
  - $DEMO/work
thresholds:
  wall_clock_sec: 3
  mutations: 50
  tokens: 1000000
agent:
  log_path: $DEMO/agent.log
YAML

: > "$DEMO/agent.log"
printf 'package work\n' > "$DEMO/work/seed.go"

# Start the fake agent from an interactive bash inside its own pty. A process
# backgrounded from a non-interactive shell sits in an orphaned process group,
# where SIGTSTP is discarded; the interactive job-control shell gives the
# agent a group that can actually be stopped and continued.
python3 - "$DEMO/agent.pid" <<'PY' &
import os, pty, re, select, sys, time

pidfile = sys.argv[1]
shell, fd = pty.fork()
if shell == 0:
    os.environ["TERM"] = "xterm-256color"
    os.execvp("bash", ["bash", "-i"])

time.sleep(0.6)
os.write(fd, b"set +H\nsleep 300 &\necho __AGENT_PID__=$!\n")
out = b""
deadline = time.time() + 10
match = None
while not match and time.time() < deadline:
    ready, _, _ = select.select([fd], [], [], 0.2)
    if ready:
        out += os.read(fd, 4096)
    match = re.search(rb"__AGENT_PID__=(\d+)", out)
if not match:
    sys.exit("fake agent did not start")
with open(pidfile, "w", encoding="ascii") as f:
    f.write(match.group(1).decode())
while True:
    time.sleep(1)
PY
AGENT_HELPER=$!

for _ in $(seq 1 100); do
  [ -s "$DEMO/agent.pid" ] && break
  sleep 0.1
done
AGENT="$(cat "$DEMO/agent.pid")"

cleanup() {
  kill -CONT "$AGENT" 2>/dev/null || true
  kill "$AGENT" 2>/dev/null || true
  kill "$AGENT_HELPER" 2>/dev/null || true
}
trap cleanup EXIT

say "a local coding agent has been running unattended"

say "live badge, then the 3-second wall-clock threshold forces a review"
printf '\n\033[1;36m$ expgauge watch --pid %s --paths ./work --log ./agent.log\033[0m\n' "$AGENT"
python3 - "$BIN" "$AGENT" "$DEMO" <<'PY'
import fcntl, os, pty, select, struct, sys, termios, time

binary, agent, demo = sys.argv[1:4]
pid, fd = pty.fork()
if pid == 0:
    # dumb terminals do not answer the color/position queries bubbletea sends,
    # so use it to keep the scripted session from blocking on a reply.
    os.environ["TERM"] = "dumb"
    fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack("HHHH", 30, 100, 0, 0))
    os.execv(binary, [
        binary, "watch", "--pid", agent,
        "--paths", demo + "/work", "--log", demo + "/agent.log",
    ])
fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack("HHHH", 30, 100, 0, 0))

start = time.time()
mutated = False
declined = False
while True:
    ready, _, _ = select.select([fd], [], [], 0.1)
    if ready:
        try:
            data = os.read(fd, 65536)
        except OSError:
            break
        if not data:
            break
        sys.stdout.buffer.write(data)
        sys.stdout.buffer.flush()
    elapsed = time.time() - start
    if not mutated and elapsed > 0.6:
        with open(os.path.join(demo, "agent.log"), "a", encoding="utf-8") as f:
            f.write("total_tokens: 4200\n")
        with open(os.path.join(demo, "work", "c.go"), "w", encoding="utf-8") as f:
            f.write("package work\n\nfunc C() int { return 3 }\n")
        mutated = True
    if not declined and elapsed > 6.2:
        os.write(fd, b"n")
        declined = True
    if declined and elapsed > 7.2:
        break
os.waitpid(pid, 0)
PY

say "declining the prompt leaves the agent paused until a review"
run "ps -o pid=,stat= -p $AGENT" ps -o pid=,stat= -p "$AGENT"
run "expgauge status" "$BIN" status
run "expgauge review" "$BIN" review
run "ps -o pid=,stat= -p $AGENT" ps -o pid=,stat= -p "$AGENT"
run "expgauge status" "$BIN" status
