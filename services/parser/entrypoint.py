"""Unified entrypoint for the Aclex parser container.

Runs the FastAPI parser server (uvicorn) and, when EMBED_MEDIA_WORKER is
enabled (default true), supervises the media-worker background process in
the same container so the Compose stack runs 7 containers instead of 9
while keeping parser and media-worker modules isolated.
"""
from __future__ import annotations

import logging
import os
import signal
import subprocess
import sys
import threading
import time
from typing import Optional

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s %(levelname)s [parser-supervisor] %(message)s",
)
logger = logging.getLogger("aclex.supervisor")

MEDIA_WORKER_DIR = "/app/media_worker_svc"
_stopping = False
_uvicorn_proc: Optional[subprocess.Popen] = None
_worker_proc: Optional[subprocess.Popen] = None


def _env_bool(name: str, default: bool = True) -> bool:
    raw = os.getenv(name)
    if raw is None or raw.strip() == "":
        return default
    return raw.strip().lower() in ("1", "true", "yes", "on")


def _terminate_proc(proc: Optional[subprocess.Popen], name: str, timeout: float = 12.0) -> None:
    if proc is None or proc.poll() is not None:
        return
    try:
        proc.terminate()
    except OSError:
        return
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if proc.poll() is not None:
            return
        time.sleep(0.2)
    logger.warning("%s did not exit within %.0fs; sending SIGKILL", name, timeout)
    try:
        proc.kill()
        proc.wait(timeout=3)
    except Exception:
        pass


def _shutdown_all() -> None:
    """SIGTERM uvicorn and media-worker in parallel, then wait for both.

    The old sequential _terminate_proc(uvicorn) + _terminate_proc(worker)
    could spend 2x the per-process timeout waiting and blow past the
    container stop_grace_period (Docker then SIGKILLs PID 1, orphaning
    children). Sending both signals up front and waiting concurrently
    keeps the whole shutdown inside the grace period.
    """
    procs = [(p, n) for p, n in ((_uvicorn_proc, "uvicorn"), (_worker_proc, "media-worker")) if p is not None]
    for proc, _name in procs:
        if proc.poll() is not None:
            continue
        try:
            proc.terminate()
        except OSError:
            pass
    errors: list = []

    def _wait(proc: subprocess.Popen, name: str) -> None:
        try:
            proc.wait(timeout=12.0)
        except subprocess.TimeoutExpired:
            errors.append(name)
        except Exception:
            pass

    threads = [
        threading.Thread(target=_wait, args=(proc, name), daemon=True)
        for proc, name in procs
    ]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    for name in errors:
        logger.warning("%s did not exit within 12s; sending SIGKILL", name)
    for proc, _name in procs:
        if proc.poll() is None:
            try:
                proc.kill()
                proc.wait(timeout=3)
            except Exception:
                pass


def _handle_signal(signum: int, _frame: object) -> None:
    global _stopping
    _stopping = True


def _start_media_worker() -> subprocess.Popen:
    env = os.environ.copy()
    env["PYTHONPATH"] = MEDIA_WORKER_DIR
    return subprocess.Popen(
        [sys.executable, "-m", "app.main"],
        cwd=MEDIA_WORKER_DIR,
        env=env,
        shell=False,
    )


def _start_uvicorn() -> subprocess.Popen:
    host = os.getenv("PARSER_HOST", "0.0.0.0").strip() or "0.0.0.0"
    port = os.getenv("PARSER_PORT", "8090").strip() or "8090"
    return subprocess.Popen(
        [sys.executable, "-m", "uvicorn", "app.main:app", "--host", host, "--port", port],
        cwd="/app",
        shell=False,
    )


def main() -> int:
    global _uvicorn_proc, _worker_proc

    signal.signal(signal.SIGTERM, _handle_signal)
    signal.signal(signal.SIGINT, _handle_signal)

    embed_worker = _env_bool("EMBED_MEDIA_WORKER", True) and os.path.isfile(
        os.path.join(MEDIA_WORKER_DIR, "app", "main.py")
    )

    _uvicorn_proc = _start_uvicorn()
    if embed_worker:
        logger.info("Starting embedded media-worker process")
        _worker_proc = _start_media_worker()

    rapid_restarts = 0
    last_restart = 0.0

    while not _stopping:
        uv_rc = _uvicorn_proc.poll()
        if uv_rc is not None:
            logger.error("uvicorn exited with code %d; stopping container", uv_rc)
            _terminate_proc(_worker_proc, "media-worker", timeout=10.0)
            return uv_rc if uv_rc != 0 else 1

        if _worker_proc is not None:
            wk_rc = _worker_proc.poll()
            if wk_rc is not None:
                now = time.monotonic()
                if now - last_restart < 60.0:
                    rapid_restarts += 1
                else:
                    rapid_restarts = 1
                last_restart = now
                if rapid_restarts > 5:
                    logger.error("media-worker crashed repeatedly (%d times/min); exiting", rapid_restarts)
                    _terminate_proc(_uvicorn_proc, "uvicorn", timeout=10.0)
                    return 1
                # Exponential backoff between crashes: 3s, 6s, 12s, 24s,
                # 30s (capped) — a crash-looping worker gets slower restarts
                # instead of hammering CPU/memory every 3 seconds. The
                # >5-per-minute cap above still forces container exit.
                delay = min(3.0 * (2 ** (rapid_restarts - 1)), 30.0)
                logger.warning("media-worker exited (%d); restarting in %.0fs...", wk_rc, delay)
                for _ in range(int(delay / 0.2)):
                    if _stopping:
                        break
                    time.sleep(0.2)
                if not _stopping:
                    _worker_proc = _start_media_worker()

        time.sleep(0.5)

    logger.info("Shutting down parser and media-worker...")
    _shutdown_all()
    return 0


if __name__ == "__main__":
    sys.exit(main())
