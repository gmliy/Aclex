import os
from dataclasses import dataclass
from typing import Optional


def _env_int(key: str, default: int, minimum: Optional[int] = None) -> int:
    raw = (os.getenv(key) or "").strip()
    try:
        val = int(raw) if raw else default
    except ValueError:
        val = default
    if minimum is not None and val < minimum:
        val = minimum
    return val


@dataclass(frozen=True)
class ParserConfig:
    redis_url: str = os.getenv("REDIS_URL", "redis://localhost:6379/0")
    api_internal_url: str = os.getenv("API_INTERNAL_URL", "http://localhost:8080").rstrip("/")
    internal_service_token: str = os.getenv("INTERNAL_SERVICE_TOKEN", "dev_internal_token_replace_me")
    allow_private_urls: bool = os.getenv("ALLOW_PRIVATE_NETWORK_URLS", "false").strip().lower() == "true"
    parse_timeout_seconds: int = _env_int("PARSE_TIMEOUT_SECONDS", 90, minimum=5)
    gallerydl_parse_max_items: int = _env_int("GALLERYDL_PARSE_MAX_ITEMS", 100, minimum=0)
    worker_concurrency: int = _env_int("PARSER_CONCURRENCY", 4, minimum=1)
    app_version: str = os.getenv("APP_VERSION", "0.2.0")
    host: str = os.getenv("PARSER_HOST", "0.0.0.0")
    port: int = _env_int("PARSER_PORT", 8090, minimum=1)
    # Optional public no-watermark resolver used by the Pipixia adapter as a
    # preferred source. Pipixia's own H5/APP endpoints only expose a watermarked
    # stream (overlay logo in corners + a ~4s branded tail), so a dedicated
    # resolver is required to obtain a genuinely clean master.
    #
    # PRIVACY: when set, every Pipixia share URL a user parses is sent to that
    # third-party endpoint (leaking the link, and by extension browsing
    # interest, to an outside service). It therefore defaults to EMPTY
    # (disabled): the adapter falls back to native parsing, which yields the
    # watermarked stream. Set it only if you trust the resolver and accept the
    # exfiltration, e.g. your own self-hosted service.
    pipixia_clean_api: str = os.getenv("PIPIXIA_CLEAN_API", "").strip()
    pipixia_clean_api_timeout: int = _env_int("PIPIXIA_CLEAN_API_TIMEOUT", 12, minimum=3)


config = ParserConfig()
