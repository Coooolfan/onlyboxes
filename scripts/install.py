#!/usr/bin/env python3
"""Onlyboxes one-click installer for Linux and macOS."""

import sys

MIN_PYTHON = (3, 7)
if sys.version_info < MIN_PYTHON:
    print(
        "Onlyboxes installer requires Python {}.{} or newer.".format(*MIN_PYTHON),
        file=sys.stderr,
    )
    sys.exit(1)

import argparse
import atexit
import hashlib
import json
import os
import platform
import re
import secrets
import shutil
import signal
import stat
import string
import subprocess
import time
import urllib.error
import urllib.request
import zipfile
from pathlib import Path
from typing import Dict, List, NoReturn, Optional, Tuple

# ---------------------------------------------------------------------------
# Constants
# ---------------------------------------------------------------------------

GITHUB_REPO = "Coooolfan/onlyboxes"
LATEST_RELEASE_URL = "https://github.com/{repo}/releases/latest"
# Rendered into the workdir as docker-compose.yml. Kept inline so the template
# and the code that fills it always ship together.
COMPOSE_TEMPLATE = """services:
  console:
    image: coolfan1024/onlyboxes:{image_tag}
    container_name: onlyboxes-console
    restart: unless-stopped
    environment:
      CONSOLE_HASH_KEY: "{hash_key}"
      CONSOLE_ENABLE_REGISTRATION: "true"
      CONSOLE_DASHBOARD_USERNAME: "admin"     # only for first run
      CONSOLE_DASHBOARD_PASSWORD: "{admin_password}" # only for first run
      CONSOLE_INITIAL_ADMIN_API_KEY: "{initial_api_key}" # explicit initial admin API key, only for first run
    ports:
      - "{http_port}:8089"
      - "{grpc_port}:50051"
    volumes:
      - ./db:/app/db
"""
RELEASE_ASSET_URL = "https://github.com/{repo}/releases/download/{tag}/{filename}"
ARCH_MAP = {
    "x86_64": "amd64",
    "amd64": "amd64",
    "aarch64": "arm64",
    "arm64": "arm64",
}
POLL_INTERVAL = 3
CONSOLE_READY_TIMEOUT = 60
WORKER_ONLINE_TIMEOUT = 60
API_REQUEST_TIMEOUT = 15
DOWNLOAD_TIMEOUT = 60
CHECKSUM_TIMEOUT = 15

CONSOLE_SERVICE_NAME = "onlyboxes-console"
PLATFORM_NAME = "macos" if platform.system() == "Darwin" else "linux"


# ---------------------------------------------------------------------------
# Deployment plan
# ---------------------------------------------------------------------------


class DeploymentPlan:
    def __init__(self, console_start: str, worker_runtime: str, worker_start: str):
        self.console_start = console_start      # "docker" | "systemd" | "foreground"
        self.worker_runtime = worker_runtime    # "docker" | "boxlite"
        self.worker_start = worker_start        # "systemd" | "foreground"

    @property
    def worker_name(self) -> str:
        return f"onlyboxes-worker-{self.worker_runtime}"

    @property
    def has_foreground(self) -> bool:
        return self.console_start == "foreground" or self.worker_start == "foreground"


# ---------------------------------------------------------------------------
# Foreground process tracking & cleanup (atexit)
# ---------------------------------------------------------------------------

_fg_processes: List[subprocess.Popen] = []


def _cleanup_foreground():
    """Terminate all managed foreground processes. Registered via atexit so
    that fatal() -> sys.exit() never leaves orphan children."""
    for proc in reversed(_fg_processes):
        if proc.poll() is None:
            proc.terminate()
    for proc in _fg_processes:
        try:
            proc.wait(timeout=10)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()


atexit.register(_cleanup_foreground)


# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------

USE_COLOR = sys.stdout.isatty() and sys.stderr.isatty()
_step_num = 0


def print_banner() -> None:
    print(r"""
   ____        __      ____                      
  / __ \____  / /_  __/ __ )____  _  _____  _____
 / / / / __ \/ / / / / __  / __ \| |/_/ _ \/ ___/
/ /_/ / / / / / /_/ / /_/ / /_/ />  </  __(__  ) 
\____/_/ /_/_/\__, /_____/\____/_/|_|\___/____/  
             /____/                              
""")


def _c(code: str, text: str) -> str:
    return f"\033[{code}m{text}\033[0m" if USE_COLOR else text


def fatal(stage: str, message: str) -> NoReturn:
    print(f"\n{_c('31', '✗')} [{stage}] {message}", file=sys.stderr)
    sys.exit(1)


def info(message: str) -> None:
    print(f"  {message}")


def warn(message: str) -> None:
    print(f"  {_c('33', '⚠')} {message}", file=sys.stderr)


def write_secret_file(path: Path, content: str) -> None:
    flags = os.O_WRONLY | os.O_CREAT | os.O_TRUNC
    if hasattr(os, "O_NOFOLLOW"):
        flags |= os.O_NOFOLLOW
    fd = os.open(str(path), flags, 0o600)
    fh = None
    try:
        os.fchmod(fd, 0o600)
        fh = os.fdopen(fd, "w", encoding="utf-8")
        with fh:
            fh.write(content)
    except BaseException:
        if fh is None:
            os.close(fd)
        raise


def _unlink_quiet(path: Path) -> None:
    try:
        path.unlink()
    except FileNotFoundError:
        pass


def next_step(title: str) -> None:
    global _step_num
    _step_num += 1
    print(f"\n{_c('36', '●')} Step {_step_num}: {_c('1', title)}")


def generate_password(length: int = 24) -> str:
    alphabet = string.ascii_letters + string.digits
    return "".join(secrets.choice(alphabet) for _ in range(length))


def sanitize_version(tag: str) -> str:
    return re.sub(r"[^A-Za-z0-9._-]+", "-", tag)


def validate_release_tag(tag: str) -> str:
    if not tag or ".." in tag or not re.match(r"^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$", tag):
        fatal(
            "args",
            f"Invalid release tag {tag!r}: must match ^[A-Za-z0-9][A-Za-z0-9._+-]{{0,127}}$ and must not contain '..'.",
        )
    return tag


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):  # noqa: ARG002
        return None


def resolve_latest_tag() -> str:
    # /releases/latest redirects to /releases/tag/<tag>. Reading the redirect
    # target keeps this off api.github.com, which allows only 60 unauthenticated
    # requests per hour per IP and is routinely exhausted behind shared egress.
    url = LATEST_RELEASE_URL.format(repo=GITHUB_REPO)
    reason = "the request was not redirected to a release tag"
    try:
        opener = urllib.request.build_opener(_NoRedirect)
        opener.open(urllib.request.Request(url, method="HEAD"), timeout=15)
    except urllib.error.HTTPError as exc:
        location = exc.headers.get("Location", "") if exc.headers else ""
        if "/tag/" in location:
            tag = location.rsplit("/tag/", 1)[-1].strip()
            if tag:
                return tag
        reason = f"unexpected response {exc.code}" if not location else reason
    except (urllib.error.URLError, OSError) as exc:
        reason = str(exc)
    fatal(
        "resolve-release",
        f"Failed to resolve the latest release from GitHub ({reason}). "
        "Pass --tag <version> to select a release explicitly.",
    )


def run_cmd(args: List[str], cwd: Optional[str] = None, check: bool = True) -> subprocess.CompletedProcess:
    result = subprocess.run(
        args,
        cwd=cwd,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        universal_newlines=True,
    )
    if check and result.returncode != 0:
        stderr = result.stderr.strip() or result.stdout.strip()
        fatal("command", f"`{' '.join(args)}` failed:\n{stderr}")
    return result


def api_request(
    url: str,
    method: str = "GET",
    data: Optional[dict] = None,
    api_key: Optional[str] = None,
) -> dict:
    body = json.dumps(data).encode() if data is not None else None
    req = urllib.request.Request(url, data=body, method=method)
    if body is not None:
        req.add_header("Content-Type", "application/json")
    if api_key:
        req.add_header("Authorization", f"Bearer {api_key}")
    try:
        with urllib.request.urlopen(req, timeout=API_REQUEST_TIMEOUT) as resp:
            return json.loads(resp.read().decode())
    except urllib.error.HTTPError as exc:
        detail = exc.read().decode(errors="replace") if exc.fp else ""
        fatal("api", f"{method} {url} returned {exc.code}: {detail}")
    except urllib.error.URLError as exc:
        fatal("api", f"{method} {url} failed: {exc.reason}")
    except OSError as exc:
        fatal("api", f"{method} {url} failed: {exc}")
    return {}  # unreachable


# ---------------------------------------------------------------------------
# Environment detection
# ---------------------------------------------------------------------------


def cmd_ok(args: List[str]) -> bool:
    return shutil.which(args[0]) is not None and run_cmd(args, check=False).returncode == 0


def detect_environment(args: argparse.Namespace) -> DeploymentPlan:
    if platform.system() not in ("Linux", "Darwin"):
        fatal("environment", "This installer only supports Linux and macOS.")

    machine = platform.machine()
    if ARCH_MAP.get(machine) is None:
        fatal("environment", f"Unsupported architecture: {machine}")

    docker_ok = cmd_ok(["docker", "info"])
    compose_ok = docker_ok and cmd_ok(["docker", "compose", "version"])
    systemd_ok = cmd_ok(["systemctl", "--version"]) and os.access("/etc/systemd/system", os.W_OK)

    info(f"Docker available:         {'yes' if docker_ok else 'no'}")
    info(f"Docker Compose v2:        {'yes' if compose_ok else 'no'}")
    info(f"systemd writable:         {'yes' if systemd_ok else 'no'}")

    # Console start mode
    if args.console_start == "auto":
        if compose_ok:
            console_start = "docker"
        elif systemd_ok:
            console_start = "systemd"
        else:
            console_start = "foreground"
    else:
        console_start = args.console_start
        if console_start == "docker" and not compose_ok:
            fatal("environment", "--console-start=docker requires Docker and Docker Compose v2.")
        if console_start == "systemd" and not systemd_ok:
            fatal("environment", "--console-start=systemd requires systemd with write permission.")

    # Worker runtime
    if args.worker_runtime == "auto":
        worker_runtime = "docker" if docker_ok else "boxlite"
    else:
        worker_runtime = args.worker_runtime
        if worker_runtime == "docker" and not docker_ok:
            fatal("environment", "--worker-runtime=docker requires Docker.")

    if platform.system() == "Darwin" and worker_runtime == "boxlite" and ARCH_MAP.get(machine) == "amd64":
        fatal("environment", "worker-boxlite is not available for macOS amd64. Use --worker-runtime=docker.")

    # Worker start mode
    if args.worker_start == "auto":
        worker_start = "systemd" if systemd_ok else "foreground"
    else:
        worker_start = args.worker_start
        if worker_start == "systemd" and not systemd_ok:
            fatal("environment", "--worker-start=systemd requires systemd with write permission.")

    # Constraint: if any component is foreground, all must be foreground.
    # Mixed lifecycle (e.g. docker compose + foreground worker) adds complexity
    # without benefit — go all-foreground instead.
    if worker_start == "foreground" and console_start != "foreground":
        console_start = "foreground"
        info("Note: console forced to foreground (worker is foreground)")
    if console_start == "foreground" and worker_start != "foreground":
        worker_start = "foreground"
        info("Note: worker forced to foreground (console is foreground)")

    plan = DeploymentPlan(console_start, worker_runtime, worker_start)
    info(f"Console:                  {plan.console_start}")
    info(f"Worker runtime:           {plan.worker_runtime}")
    info(f"Worker:                   {plan.worker_start}")
    return plan


# ---------------------------------------------------------------------------
# Installer steps
# ---------------------------------------------------------------------------


def prepare_workdir(workdir: Path, plan: DeploymentPlan) -> None:
    existing = []
    for name in ["docker-compose.yml", "db"]:
        path = workdir / name
        if path.exists():
            existing.append(str(path))

    if platform.system() == "Linux":
        for svc in [CONSOLE_SERVICE_NAME, "onlyboxes-worker-docker", "onlyboxes-worker-boxlite"]:
            path = Path(f"/etc/systemd/system/{svc}.service")
            if path.exists():
                existing.append(str(path))

    if existing:
        fatal(
            "workdir",
            "Existing installation detected. This installer only supports fresh installs.\n"
            "  Found: " + ", ".join(existing),
        )

    subdirs = ["db", "bin", "install-artifacts"]
    if plan.worker_runtime == "boxlite":
        subdirs.append("data/boxlite")
    for sub in subdirs:
        (workdir / sub).mkdir(parents=True, exist_ok=True)

    info(f"Working directory ready: {workdir}")


def parse_sha256sums(content: str) -> Dict[str, str]:
    checksums: Dict[str, str] = {}
    for line_no, raw_line in enumerate(content.splitlines(), start=1):
        line = raw_line.strip()
        if not line or line.startswith("#"):
            continue
        match = re.match(r"^([0-9a-fA-F]{64})\s+\*?(.+)$", line)
        if not match:
            raise ValueError(f"Malformed SHA256SUMS line {line_no}: {raw_line!r}")
        digest = match.group(1).lower()
        name = match.group(2).strip()
        if name.startswith("./"):
            name = name[2:]
        checksums[name] = digest
    return checksums


def fetch_release_sha256sums(tag: str, allow_missing: bool = False) -> Optional[Dict[str, str]]:
    url = RELEASE_ASSET_URL.format(repo=GITHUB_REPO, tag=tag, filename="SHA256SUMS")
    try:
        req = urllib.request.Request(url)
        with urllib.request.urlopen(req, timeout=CHECKSUM_TIMEOUT) as resp:
            raw = resp.read().decode("utf-8")
    except urllib.error.HTTPError as exc:
        if exc.code == 404:
            if allow_missing:
                warn(
                    f"SHA256SUMS not found for release {tag} (HTTP 404); "
                    "skipping checksum verification (--allow-missing-checksum)."
                )
                return None
            fatal(
                "verify",
                f"SHA256SUMS not found for release {tag} (HTTP 404): {url}\n"
                "  Pass --allow-missing-checksum to install a release without SHA256SUMS.",
            )
        fatal("verify", f"Failed to download SHA256SUMS (HTTP {exc.code}): {url}")
    except urllib.error.URLError as exc:
        fatal("verify", f"Failed to download SHA256SUMS: {exc.reason}")
    except OSError as exc:
        fatal("verify", f"Failed to download SHA256SUMS: {exc}")

    try:
        checksums = parse_sha256sums(raw)
    except ValueError as exc:
        fatal("verify", str(exc))
    if not checksums:
        fatal("verify", f"SHA256SUMS for release {tag} is empty.")
    return checksums


def verify_sha256(filename: str, actual_digest: str, checksums: Dict[str, str]) -> None:
    expected = checksums.get(filename)
    if expected is None:
        fatal("verify", f"{filename} not found in release SHA256SUMS.")
    if not secrets.compare_digest(actual_digest.lower(), expected.lower()):
        fatal(
            "verify",
            f"SHA256 mismatch for {filename}: expected {expected}, got {actual_digest.lower()}",
        )
    info(f"SHA256 verified: {actual_digest.lower()}")


def download_and_extract_release(
    workdir: Path,
    tag: str,
    binary_name: str,
    checksums: Optional[Dict[str, str]] = None,
) -> Path:
    arch = ARCH_MAP[platform.machine()]
    filename = f"{binary_name}_{sanitize_version(tag)}_{PLATFORM_NAME}_{arch}.zip"
    url = RELEASE_ASSET_URL.format(repo=GITHUB_REPO, tag=tag, filename=filename)

    zip_path = workdir / "install-artifacts" / f"{binary_name}-release.zip"
    info(f"Downloading {url}")

    hasher = hashlib.sha256()
    try:
        req = urllib.request.Request(url)
        with urllib.request.urlopen(req, timeout=DOWNLOAD_TIMEOUT) as resp, open(zip_path, "wb") as out:
            total = int(resp.headers.get("Content-Length", 0) or 0)
            downloaded = 0
            while True:
                chunk = resp.read(64 * 1024)
                if not chunk:
                    break
                out.write(chunk)
                hasher.update(chunk)
                downloaded += len(chunk)
                if total and sys.stdout.isatty():
                    pct = downloaded * 100 // total
                    mb = downloaded / 1024 / 1024
                    total_mb = total / 1024 / 1024
                    print(f"\r  Downloading... {mb:.1f}/{total_mb:.1f} MB ({pct}%)", end="", flush=True)
            if total and sys.stdout.isatty():
                print()
    except urllib.error.HTTPError as exc:
        _unlink_quiet(zip_path)
        fatal("download", f"Failed to download release asset (HTTP {exc.code}): {filename}")
    except urllib.error.URLError as exc:
        _unlink_quiet(zip_path)
        fatal("download", f"Failed to download release asset: {exc.reason}")
    except OSError as exc:
        _unlink_quiet(zip_path)
        fatal("download", f"Failed to download release asset: {exc}")

    if checksums is not None:
        try:
            verify_sha256(filename, hasher.hexdigest(), checksums)
        except SystemExit:
            _unlink_quiet(zip_path)
            raise

    info("Extracting binary...")
    bin_path = workdir / "bin" / binary_name
    with zipfile.ZipFile(zip_path, "r") as zf:
        names = zf.namelist()
        if len(names) != 1:
            fatal("extract", f"Expected 1 file in zip, got {len(names)}: {names}")
        with zf.open(names[0]) as src, open(bin_path, "wb") as dst:
            shutil.copyfileobj(src, dst)

    bin_path.chmod(bin_path.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
    info(f"Binary installed at {bin_path}")
    return bin_path


def render_compose(
    workdir: Path, tag: str, hash_key: str, admin_password: str,
    initial_api_key: str, http_port: int, grpc_port: int,
) -> None:
    rendered = COMPOSE_TEMPLATE.format(
        image_tag=sanitize_version(tag),
        hash_key=hash_key,
        admin_password=admin_password,
        initial_api_key=initial_api_key,
        http_port=http_port,
        grpc_port=grpc_port,
    )
    compose_path = workdir / "docker-compose.yml"
    write_secret_file(compose_path, rendered)
    info(f"Compose file written to {compose_path}")


def wait_console_ready(http_port: int, admin_password: str) -> None:
    info("Waiting for console to become ready...")
    url = f"http://127.0.0.1:{http_port}/api/v1/auth/session"
    deadline = time.monotonic() + CONSOLE_READY_TIMEOUT
    while time.monotonic() < deadline:
        try:
            with urllib.request.urlopen(urllib.request.Request(url), timeout=5):
                pass
        except urllib.error.HTTPError:
            pass
        except (urllib.error.URLError, OSError):
            time.sleep(POLL_INTERVAL)
            continue
        info("Console is ready.")
        info(f"Console:  http://127.0.0.1:{http_port}")
        info("Username: admin")
        info(f"Password: {admin_password}")
        return

    fatal("console", f"Console did not become ready within {CONSOLE_READY_TIMEOUT}s.")



def create_worker(http_port: int, api_key: str) -> Tuple[str, str]:
    url = f"http://127.0.0.1:{http_port}/api/v1/workers"
    result = api_request(url, method="POST", data={"type": "normal"}, api_key=api_key)

    node_id = result.get("node_id")
    worker_secret = result.get("worker_secret")
    if not node_id or not worker_secret:
        fatal("worker", f"Unexpected response: {json.dumps(result)}")

    info(f"Worker created: {node_id}")
    return node_id, worker_secret


# ---------------------------------------------------------------------------
# Systemd service helpers
# ---------------------------------------------------------------------------


def install_systemd_service(service_name: str, unit_content: str) -> None:
    service_path = Path(f"/etc/systemd/system/{service_name}.service")
    try:
        service_path.write_text(unit_content, encoding="utf-8")
        service_path.chmod(0o644)
    except PermissionError:
        fatal("systemd", f"Permission denied writing {service_path}. Run as root or with sudo.")

    info(f"Service file written to {service_path}")

    run_cmd(["systemctl", "daemon-reload"])
    info("daemon-reload done.")

    result = run_cmd(["systemctl", "enable", "--now", service_name], check=False)
    if result.returncode != 0:
        fatal(
            "systemd",
            f"Failed to enable/start {service_name}:\n{result.stderr.strip()}\n"
            f"  Check: journalctl -u {service_name} -n 200 --no-pager",
        )

    info(f"Service {service_name} enabled and started.")


def _validate_no_newlines(label: str, value: str) -> None:
    if "\n" in value or "\r" in value:
        fatal("systemd", f"{label} must not contain newline characters.")


def systemd_escape_unit_path(path: Path) -> str:
    raw = str(path)
    _validate_no_newlines("systemd unit path", raw)
    if raw != raw.strip():
        fatal("systemd", f"systemd unit path must not have leading or trailing whitespace: {raw!r}")
    return raw.replace("%", "%%")


def systemd_quote_exec(path: Path) -> str:
    raw = str(path)
    _validate_no_newlines("ExecStart path", raw)
    escaped = raw.replace("\\", "\\\\").replace('"', '\\"').replace("%", "%%")
    return f'"{escaped}"'


def format_systemd_env_file(env_vars: Dict[str, str]) -> str:
    lines: List[str] = []
    for k, v in env_vars.items():
        if not re.match(r"^[A-Za-z_][A-Za-z0-9_]*$", k):
            fatal("systemd", f"Invalid environment variable name: {k!r}")
        _validate_no_newlines(f"Environment variable {k}", v)
        escaped = v.replace("\\", "\\\\").replace('"', '\\"')
        lines.append(f'{k}="{escaped}"')
    return "\n".join(lines) + "\n"


def write_systemd_env_file(env_path: Path, env_vars: Dict[str, str]) -> None:
    write_secret_file(env_path, format_systemd_env_file(env_vars))
    info(f"Environment file written to {env_path}")


def console_env_vars(
    workdir: Path, hash_key: str, admin_password: str,
    initial_api_key: str, http_port: int, grpc_port: int,
) -> Dict[str, str]:
    return {
        "CONSOLE_HASH_KEY": hash_key,
        "CONSOLE_DASHBOARD_USERNAME": "admin",
        "CONSOLE_DASHBOARD_PASSWORD": admin_password,
        "CONSOLE_INITIAL_ADMIN_API_KEY": initial_api_key,
        "CONSOLE_ENABLE_REGISTRATION": "true",
        "CONSOLE_HTTP_ADDR": f":{http_port}",
        "CONSOLE_GRPC_ADDR": f":{grpc_port}",
        "CONSOLE_DB_PATH": str(workdir / "db" / "onlyboxes-console.db"),
    }


def worker_env_vars(
    plan: DeploymentPlan, workdir: Path, grpc_port: int,
    worker_id: str, worker_secret: str,
) -> Dict[str, str]:
    env = {
        "WORKER_CONSOLE_INSECURE": "true",
        "WORKER_CONSOLE_GRPC_TARGET": f"127.0.0.1:{grpc_port}",
        "WORKER_ID": worker_id,
        "WORKER_SECRET": worker_secret,
    }
    if plan.worker_runtime == "boxlite":
        env["WORKER_BOXLITE_HOME"] = str(workdir / "data" / "boxlite")
    return env


def generate_systemd_unit(
    description: str,
    workdir: Path,
    bin_path: Path,
    env_file: Path,
    after: str = "network-online.target",
    requires: str = "",
) -> str:
    _validate_no_newlines("Description", description)
    escaped_desc = description.replace("%", "%%")
    requires_line = f"Requires={requires}\n" if requires else ""
    return (
        f"[Unit]\n"
        f"Description={escaped_desc}\n"
        f"After={after}\n"
        f"Wants=network-online.target\n"
        f"{requires_line}\n"
        f"[Service]\n"
        f"Type=simple\n"
        f"WorkingDirectory={systemd_escape_unit_path(workdir)}\n"
        f"EnvironmentFile={systemd_escape_unit_path(env_file)}\n"
        f"ExecStart={systemd_quote_exec(bin_path)}\n"
        f"Restart=always\n"
        f"RestartSec=3\n\n"
        f"[Install]\n"
        f"WantedBy=multi-user.target\n"
    )


# ---------------------------------------------------------------------------
# Foreground loop
# ---------------------------------------------------------------------------


def enter_foreground_loop() -> None:
    """Block forever, monitoring managed processes.  Ctrl+C / SIGTERM triggers
    sys.exit() which fires the atexit cleanup handler."""

    def _shutdown(signum, frame):
        print(f"\n{_c('33', 'Shutting down...')}")
        sys.exit(0)

    signal.signal(signal.SIGINT, _shutdown)
    signal.signal(signal.SIGTERM, _shutdown)

    print(f"\n{_c('33', 'Services running in foreground. Press Ctrl+C to stop.')}")

    while True:
        for proc in _fg_processes:
            ret = proc.poll()
            if ret is not None:
                print(f"\n{_c('31', 'A managed process exited unexpectedly')} (pid={proc.pid}, code={ret})")
                sys.exit(1)
        time.sleep(1)


# ---------------------------------------------------------------------------
# Wait for worker online
# ---------------------------------------------------------------------------


def wait_worker_online(
    http_port: int, worker_id: str, api_key: str, plan: DeploymentPlan,
) -> None:
    url = f"http://127.0.0.1:{http_port}/api/v1/workers?status=online&page=1&page_size=100"
    deadline = time.monotonic() + WORKER_ONLINE_TIMEOUT
    while time.monotonic() < deadline:
        try:
            result = api_request(url, api_key=api_key)
            workers = result.get("items") or []
            for w in workers:
                if w.get("node_id") == worker_id:
                    info("Worker is online!")
                    return
        except SystemExit:
            pass
        time.sleep(POLL_INTERVAL)

    if plan.worker_start == "systemd":
        hint = (
            f"  Check status:  systemctl status {plan.worker_name}\n"
            f"  Check logs:    journalctl -u {plan.worker_name} -n 200 --no-pager"
        )
    else:
        hint = "  Check the terminal output above for errors."

    fatal(
        "worker-online",
        f"Worker {worker_id} did not come online within {WORKER_ONLINE_TIMEOUT}s.\n{hint}",
    )


# ---------------------------------------------------------------------------
# Summary
# ---------------------------------------------------------------------------


def print_summary(
    plan: DeploymentPlan, workdir: Path, http_port: int,
    admin_password: str, worker_id: str, worker_secret: str,
) -> None:
    lines = [
        "",
        "=" * 56,
        "  Installation complete",
        "=" * 56,
        "",
        f"  Console:          http://127.0.0.1:{http_port}",
        f"  Username:         admin",
        f"  Password:         {admin_password}",
        f"  Worker ID:        {worker_id}",
        f"  Worker Secret:    {worker_secret}",
        f"  Console:          {plan.console_start}",
        f"  Worker runtime:   {plan.worker_runtime}",
        f"  Worker:           {plan.worker_start}",
        "",
        "  ⚠ Save the password and worker secret now.",
        "    They cannot be retrieved later.",
    ]

    # Collect systemd services
    systemd_services: List[str] = []
    if plan.console_start == "systemd":
        systemd_services.append(CONSOLE_SERVICE_NAME)
    if plan.worker_start == "systemd":
        systemd_services.append(plan.worker_name)

    if systemd_services:
        lines.append("")
        for svc in systemd_services:
            lines.append(f"  Start {svc}:")
            lines.append(f"    systemctl start {svc}")
            lines.append(f"  Stop {svc}:")
            lines.append(f"    systemctl stop {svc}")
            lines.append(f"  Status {svc}:")
            lines.append(f"    systemctl status {svc}")
            lines.append(f"  Logs {svc}:")
            lines.append(f"    journalctl -u {svc} -n 200 --no-pager")
            lines.append("")

    if plan.has_foreground:
        lines.append("")
        lines.append("  Foreground services are running.")
        lines.append("  Press Ctrl+C to stop them.")

    # Uninstall
    lines.append("")
    lines.append("  Uninstall:")
    for svc in systemd_services:
        lines.append(f"    systemctl stop {svc}")
        lines.append(f"    systemctl disable {svc}")
        lines.append(f"    rm /etc/systemd/system/{svc}.service")
    if systemd_services:
        lines.append("    systemctl daemon-reload")
    if plan.console_start == "docker":
        lines.append(f"    docker compose -f {workdir}/docker-compose.yml down")
    lines.append(f"    rm -rf {workdir}")

    lines.append("")
    lines.append("  Next:")
    lines.append(f"    - Open the console in your browser: http://127.0.0.1:{http_port}")
    lines.append('    - Log in with username "admin" and the password shown above')
    lines.append("    - Create a mcp token and configure it in your MCP client")
    lines.append("    - Also see: https://github.com/Coooolfan/onlyboxes?tab=readme-ov-file#6-verify-readiness")
    lines.append("")

    print("\n".join(lines))


# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="Onlyboxes installer – deploy console + worker on a single Linux or macOS host."
    )
    parser.add_argument(
        "--tag",
        default=None,
        help="Override release version tag for advanced use cases (default: latest published release)",
    )
    parser.add_argument("--workdir", default=None, help="Working directory (default: $PWD/onlyboxes)")
    parser.add_argument("--yes", "-y", action="store_true", help="Non-interactive mode, skip confirmations")
    parser.add_argument("--console-http-port", type=int, default=8089, help="Console HTTP port (default: 8089)")
    parser.add_argument("--console-grpc-port", type=int, default=50051, help="Console gRPC port (default: 50051)")
    parser.add_argument(
        "--console-start", choices=["auto", "docker", "systemd", "foreground"], default="auto",
        help="Console start mode (default: auto-detect)",
    )
    parser.add_argument(
        "--worker-runtime", choices=["auto", "docker", "boxlite"], default="auto",
        help="Worker runtime (default: auto-detect)",
    )
    parser.add_argument(
        "--worker-start", choices=["auto", "systemd", "foreground"], default="auto",
        help="Worker start mode (default: auto-detect)",
    )
    parser.add_argument(
        "--allow-missing-checksum",
        action="store_true",
        help="Allow installation to continue when a release lacks SHA256SUMS (HTTP 404)",
    )
    return parser.parse_args()


def main() -> None:
    args = parse_args()

    workdir = (Path(args.workdir) if args.workdir else Path.cwd() / "onlyboxes").resolve()

    tag = args.tag
    if not tag:
        info("Resolving latest release tag from GitHub...")
        tag = resolve_latest_tag()
        info(f"Latest release tag: {tag}")
    tag = validate_release_tag(tag)
    http_port = args.console_http_port
    grpc_port = args.console_grpc_port

    admin_password = generate_password()
    hash_key = secrets.token_hex(64)
    api_key = "obxk_" + secrets.token_hex(32)

    print_banner()

    # --- Step: Environment detection ---
    next_step("Environment detection")
    plan = detect_environment(args)

    # --- Execution plan summary ---
    print(f"""
{'=' * 56}
  Execution Plan
{'=' * 56}

  Tag:              {tag}
  Workdir:          {workdir}
  HTTP port:        {http_port}
  gRPC port:        {grpc_port}

  Console:          {plan.console_start}
  Worker runtime:   {plan.worker_runtime}
  Worker:           {plan.worker_start}
""")

    if not args.yes and sys.stdin.isatty():
        try:
            answer = input("Proceed? [Y/n] ").strip().lower()
        except (EOFError, KeyboardInterrupt):
            print()
            sys.exit(1)
        if answer and answer not in ("y", "yes"):
            print("Aborted.")
            sys.exit(0)

    # --- Step: Prepare working directory ---
    next_step("Prepare working directory")
    prepare_workdir(workdir, plan)

    # --- Step: Download releases ---
    next_step("Download releases")
    checksums = fetch_release_sha256sums(tag, allow_missing=args.allow_missing_checksum)
    if plan.console_start == "docker":
        render_compose(workdir, tag, hash_key, admin_password, api_key, http_port, grpc_port)
    else:
        download_and_extract_release(workdir, tag, "onlyboxes-console", checksums=checksums)
    download_and_extract_release(workdir, tag, plan.worker_name, checksums=checksums)

    # --- Step: Deploy console ---
    if plan.console_start == "docker":
        next_step("Start console (Docker Compose)")
        run_cmd(["docker", "compose", "up", "-d"], cwd=str(workdir))
    else:
        c_env = console_env_vars(workdir, hash_key, admin_password, api_key, http_port, grpc_port)
        console_bin = workdir / "bin" / "onlyboxes-console"
        if plan.console_start == "systemd":
            next_step("Setup console systemd service")
            console_env_file = workdir / f"{CONSOLE_SERVICE_NAME}.env"
            write_systemd_env_file(console_env_file, c_env)
            unit = generate_systemd_unit("Onlyboxes Console", workdir, console_bin, console_env_file)
            install_systemd_service(CONSOLE_SERVICE_NAME, unit)
        else:  # foreground
            next_step("Start console (foreground)")
            proc = subprocess.Popen([str(console_bin)], cwd=str(workdir), env={**os.environ, **c_env})
            _fg_processes.append(proc)
            info(f"Console started (pid={proc.pid})")

    # --- Step: Wait for console ready ---
    next_step("Wait for console to become ready")
    wait_console_ready(http_port, admin_password)

    # --- Step: Create worker ---
    next_step("Create worker")
    worker_id, worker_secret = create_worker(http_port, api_key)

    # --- Step: Start worker ---
    w_env = worker_env_vars(plan, workdir, grpc_port, worker_id, worker_secret)
    worker_bin = workdir / "bin" / plan.worker_name
    if plan.worker_start == "systemd":
        next_step(f"Setup {plan.worker_name} systemd service")
        is_docker = plan.worker_runtime == "docker"
        worker_env_file = workdir / f"{plan.worker_name}.env"
        write_systemd_env_file(worker_env_file, w_env)
        unit = generate_systemd_unit(
            f"Onlyboxes Worker {plan.worker_runtime.capitalize()}",
            workdir,
            worker_bin,
            worker_env_file,
            after="network-online.target docker.service" if is_docker else "network-online.target",
            requires="docker.service" if is_docker else "",
        )
        install_systemd_service(plan.worker_name, unit)
    else:  # foreground
        next_step(f"Start worker-{plan.worker_runtime} (foreground)")
        proc = subprocess.Popen([str(worker_bin)], cwd=str(workdir), env={**os.environ, **w_env})
        _fg_processes.append(proc)
        info(f"Worker started (pid={proc.pid})")

    # --- Step: Wait worker online ---
    next_step("Waiting for worker to come online")
    wait_worker_online(http_port, worker_id, api_key, plan)

    # Cleanup
    shutil.rmtree(workdir / "install-artifacts", ignore_errors=True)

    # --- Summary ---
    print_summary(plan, workdir, http_port, admin_password, worker_id, worker_secret)

    # --- Foreground loop ---
    if plan.has_foreground:
        enter_foreground_loop()


if __name__ == "__main__":
    main()
