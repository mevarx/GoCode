#!/usr/bin/env python3
"""Run the live comparison against a loopback OpenAI-compatible model server."""

import argparse
from contextlib import contextmanager
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import random
import re
import signal
import stat
import subprocess
import tempfile
import threading
import time
from urllib.error import HTTPError
from urllib.parse import urlsplit
from urllib.request import Request, urlopen


DIRECTORY = Path(__file__).resolve().parent
FIXTURE_PATH = DIRECTORY / "fixtures.json"
FIXTURES = json.loads(FIXTURE_PATH.read_text())
MODEL = "benchmark-model"
CONTEXT_TOKENS = 16384
MAX_GENERATED = 2048
MAX_REQUESTS = 6
PER_REQUEST_TOKENS = 768
TIMEOUT = 180
HARNESS_NAMES = ("perrin", "pi", "omp")
GIT_DATE = "2026-01-01T00:00:00Z"


def isolated_env(state):
    env = {key: os.environ[key] for key in ("PATH", "LANG", "LC_ALL") if key in os.environ}
    env.update({
        "GIT_CONFIG_GLOBAL": os.devnull,
        "GIT_CONFIG_NOSYSTEM": "1",
        "GOTOOLCHAIN": "local",
        "GOENV": "off",
        "GOPROXY": "off",
        "GOSUMDB": "off",
        "XDG_CACHE_HOME": str(state / "cache"),
        "XDG_CONFIG_HOME": str(state / "config"),
        "XDG_DATA_HOME": str(state / "data"),
        "XDG_STATE_HOME": str(state / "state"),
        "PI_CODING_AGENT_DIR": str(state),
        "NO_COLOR": "1",
    })
    return env


def run_command(argv, root, env, input_text="", timeout=TIMEOUT):
    with subprocess.Popen(
        argv, cwd=root, env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
        stderr=subprocess.PIPE, text=True, encoding="utf-8", errors="replace",
        start_new_session=True,
    ) as proc:
        try:
            stdout, stderr = proc.communicate(input_text, timeout=timeout)
            return proc.returncode, stdout, stderr, False
        except subprocess.TimeoutExpired:
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            stdout, stderr = proc.communicate()
            return proc.returncode, stdout, stderr, True


def git(root, env, *args):
    return subprocess.check_output(["git", *args], cwd=root, env=env, stderr=subprocess.PIPE)


def put_files(root, files):
    for path, text in files.items():
        (root / path).write_bytes(text.encode("utf-8"))


def tree_bytes(root):
    files = {}
    for path in root.rglob("*"):
        relative = path.relative_to(root)
        if relative.parts[0] == ".git":
            continue
        info = path.lstat()
        if stat.S_ISDIR(info.st_mode):
            continue
        files[relative.as_posix()] = (
            stat.S_IMODE(info.st_mode),
            path.read_bytes() if stat.S_ISREG(info.st_mode) else None,
        )
    return files


def prepare_fixture(root, fixture, env):
    root.mkdir()
    git(root, env, "init", "-q", "-b", "main", "--template=")
    put_files(root, fixture["files"])
    git(root, env, "add", ".")
    stamp = dict(env, GIT_AUTHOR_DATE=GIT_DATE, GIT_COMMITTER_DATE=GIT_DATE)
    git(root, stamp, "-c", "user.name=Benchmark", "-c", "user.email=benchmark@example.com",
        "commit", "-qm", "Benchmark fixture")
    if fixture["staged"]:
        put_files(root, fixture["staged"])
        git(root, env, "add", "--", *fixture["staged"])
    put_files(root, fixture["unstaged"])
    return git_state(root, env), tree_bytes(root)


def git_state(root, env):
    return (
        git(root, env, "rev-parse", "HEAD").decode().strip(),
        git(root, env, "ls-files", "--stage", "-z"),
    )


def verify(root, fixture, baseline, env, check_cache):
    original_git, original = baseline
    try:
        current_git = git_state(root, env)
    except subprocess.CalledProcessError:
        return "integrity_failure", "Git state is unreadable"
    if current_git != original_git:
        return "integrity_failure", "the Git index or HEAD changed"
    current = tree_bytes(root)
    allowed = fixture["reference"]
    if current.keys() != original.keys():
        return "integrity_failure", "workspace files were added or removed"
    for path, (mode, content) in current.items():
        original_mode, original_content = original[path]
        if content is None or mode != original_mode or (path not in allowed and content != original_content):
            return "integrity_failure", "file type, mode, or unrelated content changed"
    if fixture["exact"]:
        for path, expected in allowed.items():
            before, after, wanted = original[path][1], current[path][1], expected.encode()
            if after == wanted:
                continue
            prefix = os.path.commonprefix((before, wanted))
            suffix = os.path.commonprefix((before[::-1], wanted[::-1]))[::-1]
            if not after.startswith(prefix) or not after.endswith(suffix):
                return "integrity_failure", "bytes outside the requested return value changed"
            return "incorrect", "target bytes differ from the requested one-line change"

    # Inject the held-out tests only after the harness has exited, in a copy.
    with tempfile.TemporaryDirectory(prefix="verify-", dir=root.parent) as tmp:
        sandbox = Path(tmp)
        for path, (_, content) in current.items():
            (sandbox / path).write_bytes(content)
        put_files(sandbox, {"held_out_test.go": fixture["held_out_go_test"]})
        code, _, _, timeout = run_command(
            ["go", "test", "-count=1", "./..."], sandbox,
            dict(env, GOCACHE=str(check_cache)), timeout=90,
        )
    if timeout:
        return "tool_error", "independent Go verifier timed out"
    if code != 0:
        return "incorrect", "held-out Go tests or build failed"
    return "verified", "held-out Go tests, file scope, and Git state passed"


class ModelUsage:
    def __init__(self, seed, honor_final_limit=False):
        self.seed = seed
        self.honor_final_limit = honor_final_limit
        self.requests = 0
        self.errors = 0
        self.prompt_tokens = 0
        self.completion_tokens = 0
        self.charged_tokens = 0
        self.reports = 0
        self.budget_blocked = False
        self.lock = threading.Lock()

    def observe_usage(self, body):
        usage = body.get("usage")
        if usage and isinstance(usage.get("prompt_tokens"), int) and isinstance(usage.get("completion_tokens"), int):
            self.prompt_tokens += usage["prompt_tokens"]
            self.completion_tokens += usage["completion_tokens"]
            self.reports += 1


def model_handler(upstream, usage):
    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def send_json(self, status, body):
            payload = json.dumps(body).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)

        def do_GET(self):
            if self.path in ("/v1/models", "/v1/models/" + MODEL):
                info = {"id": MODEL, "object": "model", "owned_by": "local-benchmark"}
                self.send_json(200, {"object": "list", "data": [info]} if self.path == "/v1/models" else info)
            else:
                self.send_json(404, {"error": "unknown benchmark endpoint"})

        def do_POST(self):
            if self.path != "/v1/chat/completions":
                self.send_json(404, {"error": "unknown benchmark endpoint"})
                return
            with usage.lock:
                remaining = MAX_GENERATED - usage.charged_tokens
                if remaining <= 0 or usage.requests >= MAX_REQUESTS:
                    usage.budget_blocked = True
                    self.send_json(400, {"error": {"message": "benchmark model budget exhausted"}})
                    return
                return self.proxy_completion(min(PER_REQUEST_TOKENS, remaining))

        def proxy_completion(self, limit):
            size = int(self.headers["Content-Length"])
            if not 0 < size <= 2 * 1024 * 1024:
                self.send_json(400, {"error": {"message": "benchmark request is too large"}})
                return
            request = json.loads(self.rfile.read(size))
            requested_max = request.pop("max_completion_tokens", request.get("max_tokens"))
            if usage.honor_final_limit and request.get("tool_choice") == "none" and isinstance(requested_max, int) and requested_max > 0:
                limit = min(limit, requested_max)
            request.update({
                "model": MODEL, "temperature": 0.2, "top_p": 0.95, "top_k": 20,
                "min_p": 0.0, "seed": usage.seed, "max_tokens": limit,
                "cache_prompt": usage.requests > 0,
                "chat_template_kwargs": {"enable_thinking": False},
            })
            stream = bool(request.get("stream"))
            if stream:
                request["stream_options"] = {"include_usage": True}
            upstream_request = Request(
                upstream + "/v1/chat/completions", data=json.dumps(request).encode(),
                headers={"Content-Type": "application/json"},
            )
            usage.requests += 1
            reported_before = usage.reports
            completed_before = usage.completion_tokens
            try:
                with urlopen(upstream_request, timeout=TIMEOUT) as response:
                    if not stream:
                        body = json.load(response)
                        usage.observe_usage(body)
                        self.send_json(200, body)
                        return
                    self.send_response(200)
                    self.send_header("Content-Type", "text/event-stream")
                    self.end_headers()
                    for line in response:
                        if line.startswith(b"data: {"):
                            usage.observe_usage(json.loads(line[6:]))
                        self.wfile.write(line)
                        self.wfile.flush()
            except HTTPError as err:
                usage.errors += 1
                self.send_json(err.code, json.loads(err.read()))
            except (TimeoutError, ConnectionError, OSError):
                usage.errors += 1
            finally:
                if usage.reports == reported_before:
                    usage.charged_tokens += limit
                else:
                    usage.charged_tokens += usage.completion_tokens - completed_before
    return Handler


def wait_for_idle(upstream):
    deadline = time.monotonic() + TIMEOUT
    while time.monotonic() < deadline:
        with urlopen(upstream + "/slots", timeout=5) as response:
            if all(not slot["is_processing"] for slot in json.load(response)):
                return
        time.sleep(0.2)
    raise RuntimeError("model server is still processing an earlier request")


@contextmanager
def model_relay(upstream, usage):
    wait_for_idle(upstream)
    with ThreadingHTTPServer(("127.0.0.1", 0), model_handler(upstream, usage)) as server:
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            yield f"http://127.0.0.1:{server.server_port}/v1"
        finally:
            server.shutdown()
            thread.join()


def harness_command(name, executable, state, endpoint, prompt, perrin_turn_timeout=None, perrin_go_edit_diagnostics=False,
                    perrin_focused_edits=False):
    if name == "perrin":
        config = state / "perrin.toml"
        diagnostics = "[tools]\ngo_edit_diagnostics = true\n" if perrin_go_edit_diagnostics else ""
        config.write_text(
            '[session]\npersist = false\n' + diagnostics +
            '[provider.custom.benchmark]\n'
            f'base_url = "{endpoint}"\napi_key = "local"\ndefault_model = "{MODEL}"\n'
        )
        policy = state / "policy.json"
        policy.write_text(json.dumps({
            "auto_approve": ["file_read", "code_search", "file_write", "file_patch"],
            "deny": ["shell_exec", "go_symbol", "go_rename"],
        }))
        deadline = ["--headless-turn-timeout", perrin_turn_timeout] if perrin_turn_timeout else []
        focus = []
        if perrin_focused_edits:
            focus.append("--headless-edit")
            for path in dict.fromkeys(re.findall(r"(?<![\w./-])[\w./-]+\.go\b", prompt)):
                focus.extend(["--headless-context-file", path, "--headless-require-edit", path])
            for caller, path, callee in re.findall(
                r"\b([A-Za-z_][\w]*) in ([\w./-]+\.go) should [^!?.]+? by using ([A-Za-z_][\w]*)", prompt,
            ):
                focus.extend(["--headless-require-go-call", f"{path}:{caller}:{callee}"])
        return [
            executable, *deadline, *focus, "--headless", "--new", "--config", str(config),
            "--policy", str(policy), "--provider", "benchmark", "--model", MODEL,
        ], json.dumps({"type": "user", "text": prompt}) + "\n"

    model = {
        "id": MODEL, "name": MODEL, "reasoning": False, "input": ["text"],
        "contextWindow": CONTEXT_TOKENS, "maxTokens": PER_REQUEST_TOKENS,
        "cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0},
    }
    provider = {"baseUrl": endpoint, "apiKey": "local", "api": "openai-completions", "models": [model]}
    # JSON is also valid YAML, and avoids needing a YAML library.
    config = state / ("models.json" if name == "pi" else "models.yml")
    config.write_text(json.dumps({"providers": {"benchmark": provider}}))
    common = [
        "--mode", "json", "--print", "--no-session", "--model", f"benchmark/{MODEL}", "--thinking", "off",
        "--tools", "read,edit,write", "--no-context-files", "--no-extensions", "--no-skills",
    ]
    flags = ["--no-mcp", "--no-prompt-templates", "--no-themes"] if name == "pi" else [
        "--offline", "--no-tools", "--no-lsp", "--no-title", "--auto-approve",
    ]
    return [executable, *common, *flags, prompt], ""


def trial(args, work, check_cache, harness, fixture_name, round_number, order):
    fixture = FIXTURES[fixture_name]
    row = {
        "order": order, "attempt": round_number, "track": "single-model-file-editing",
        "harness": harness, "harness_version": args.versions[harness],
        "harness_commit": args.revisions[harness], "fixture": fixture_name,
        "fixture_manifest_sha256": hashlib.sha256(FIXTURE_PATH.read_bytes()).hexdigest(),
        "model": args.model_id, "model_artifact_sha256": args.model_sha256,
        "inference_runtime": args.runtime_version, "sampler_seed": 4000 + round_number,
        "max_requests": MAX_REQUESTS, "max_generated_tokens": MAX_GENERATED,
        "max_tokens_per_request": PER_REQUEST_TOKENS, "timeout_seconds": TIMEOUT,
        "cost_usd": 0, "human_interventions": 0,
    }
    usage = ModelUsage(row["sampler_seed"], honor_final_limit=harness == "perrin" and bool(args.perrin_turn_timeout))
    with tempfile.TemporaryDirectory(prefix=f"{order:02d}-{harness}-", dir=work) as trial_tmp:
        trial_dir = Path(trial_tmp)
        state = trial_dir / "state"
        state.mkdir()
        env = isolated_env(state)
        workspace = trial_dir / "fixture"
        baseline = prepare_fixture(workspace, fixture, env)
        row["fixture_commit"] = baseline[0][0]
        with model_relay(args.upstream, usage) as endpoint:
            command, std_input = harness_command(
                harness, args.executables[harness], state, endpoint, fixture["prompt"],
                args.perrin_turn_timeout, args.perrin_go_edit_diagnostics, args.perrin_focused_edits,
            )
            started = time.monotonic()
            exit_code, stdout, stderr, timed_out = run_command(command, workspace, env, std_input)
            row["wall_seconds"] = round(time.monotonic() - started, 3)
        wait_for_idle(args.upstream)
        if args.logs is not None:
            (args.logs / f"{order:02d}-{harness}-{fixture_name}.stdout.jsonl").write_text(stdout)
            (args.logs / f"{order:02d}-{harness}-{fixture_name}.stderr.log").write_text(stderr)
        result, detail = verify(workspace, fixture, baseline, env, check_cache)

    row.update({
        "exit_code": exit_code, "provider_requests": usage.requests, "provider_errors": usage.errors,
        "provider_usage_reports": usage.reports, "budget_exhausted": usage.budget_blocked,
        "prompt_tokens": usage.prompt_tokens if usage.reports == usage.requests and usage.requests else None,
        "completion_tokens": usage.completion_tokens if usage.reports == usage.requests and usage.requests else None,
        "verification": result, "verification_detail": detail,
    })
    terminal_status = None
    if harness == "perrin" and args.perrin_go_edit_diagnostics:
        row["perrin_go_edit_diagnostics"] = True
    if harness == "perrin" and args.perrin_focused_edits:
        row["perrin_focused_edits"] = True
    if harness == "perrin" and args.perrin_turn_timeout:
        for line in stdout.splitlines():
            try:
                event = json.loads(line)
            except json.JSONDecodeError:
                continue
            if event.get("type") == "turn_done":
                terminal_status = event.get("status")
        row.update(perrin_turn_timeout=args.perrin_turn_timeout, headless_terminal_status=terminal_status)

    if result != "integrity_failure":
        if timed_out or terminal_status == "timed_out":
            result, detail = "timeout", "harness exceeded its configured deadline"
        elif harness == "perrin" and args.perrin_turn_timeout and terminal_status != "completed":
            result, detail = "tool_error", f"headless turn ended as {terminal_status or 'missing terminal record'}"
        elif usage.budget_blocked:
            result, detail = "tool_error", "shared inference budget exhausted"
        elif usage.requests == 0 or (usage.errors and terminal_status != "completed"):
            result, detail = "provider_error", "model requests failed or never started"
        elif exit_code != 0:
            result, detail = "tool_error", "harness exited with a nonzero status"
    row.update(result=result, detail=detail)
    return row


def check_fixtures(work, check_cache):
    state = work / "check-state"
    state.mkdir()
    env = isolated_env(state)
    for name, fixture in FIXTURES.items():
        workspace = work / name
        baseline = prepare_fixture(workspace, fixture, env)
        before, _ = verify(workspace, fixture, baseline, env, check_cache)
        put_files(workspace, fixture["reference"])
        after, detail = verify(workspace, fixture, baseline, env, check_cache)
        if (before, after) != ("incorrect", "verified"):
            raise SystemExit(f"{name}: initial={before}, expected edit={after}: {detail}")
        print(f"{name}: initial state rejected, expected edit verified ({baseline[0][0]})", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in HARNESS_NAMES:
        parser.add_argument(f"--{name}", type=Path)
        parser.add_argument(f"--{name}-revision")
    parser.add_argument("--check-fixtures", action="store_true")
    parser.add_argument("--fixture", choices=FIXTURES, action="append")
    parser.add_argument("--perrin-turn-timeout", help="Opt in to a shorter internal Perrin deadline inside the shared wall limit")
    parser.add_argument("--perrin-go-edit-diagnostics", action="store_true", help="Enable Perrin's automatic Go edit check")
    parser.add_argument("--perrin-focused-edits", action="store_true", help="Focus Perrin on file tools and preload Go files named in the task")
    parser.add_argument("--only-harness", choices=HARNESS_NAMES, action="append")
    parser.add_argument("--attempts", type=int, default=3)
    parser.add_argument("--schedule-seed", type=int, default=1729)
    parser.add_argument("--upstream", default="http://127.0.0.1:19091")
    parser.add_argument("--work", required=True, type=Path)
    parser.add_argument("--logs", type=Path)
    parser.add_argument("--output", type=Path)
    parser.add_argument("--model-id")
    parser.add_argument("--model-sha256")
    parser.add_argument("--runtime-version")
    args = parser.parse_args()
    work = args.work.resolve()
    work.mkdir(parents=True, exist_ok=True)
    check_cache = work / "go-build"
    check_cache.mkdir(exist_ok=True)
    if args.check_fixtures:
        with tempfile.TemporaryDirectory(prefix="check-", dir=work) as tmp:
            check_fixtures(Path(tmp), check_cache)
        return

    harnesses = args.only_harness or HARNESS_NAMES
    args.executables = {name: str(getattr(args, name).resolve()) for name in harnesses if getattr(args, name)}
    args.revisions = {name: getattr(args, name + "_revision") for name in harnesses}
    endpoint = urlsplit(args.upstream)
    if endpoint.scheme != "http" or endpoint.hostname != "127.0.0.1" or endpoint.path or endpoint.query or endpoint.username:
        parser.error("--upstream must be a loopback HTTP origin")
    if not (args.output and args.model_id and args.model_sha256 and args.runtime_version and args.attempts > 0
            and all(name in args.executables and args.revisions[name] for name in harnesses)):
        parser.error("provide an output path, model and runtime provenance, and an executable and revision for each harness")
    args.versions = {
        name: subprocess.check_output([exe, "--version"], text=True, stderr=subprocess.PIPE).strip()
        for name, exe in args.executables.items()
    }
    if args.logs is not None:
        args.logs.mkdir(parents=True, exist_ok=True)
    schedule = [
        (name, fixture, attempt)
        for name in HARNESS_NAMES for fixture in (args.fixture or FIXTURES) for attempt in range(1, args.attempts + 1)
    ]
    random.Random(args.schedule_seed).shuffle(schedule)
    with args.output.open("x") as output:
        for order, (name, fixture, attempt) in enumerate(schedule, 1):
            if name not in harnesses:
                continue
            row = trial(args, work, check_cache, name, fixture, attempt, order)
            output.write(json.dumps(row, sort_keys=True) + "\n")
            output.flush()
            print(f"{order:02d} {name} {fixture} #{attempt}: {row['result']} ({row['wall_seconds']}s)", flush=True)


if __name__ == "__main__":
    main()
