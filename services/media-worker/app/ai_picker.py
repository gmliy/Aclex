from __future__ import annotations

import base64
import ipaddress
import json
import logging
import os
import re
import socket
import time
from pathlib import Path
from typing import Any, Dict, List, Optional
from urllib.parse import urlparse

import httpx

logger = logging.getLogger("aclex.media_worker.ai_picker")

DEFAULT_AI_SNAPSHOT_API_BASE = "https://integrate.api.nvidia.com/v1"
DEFAULT_AI_SNAPSHOT_MODEL = "nvidia/nemotron-3.5-super-vl-120b-a12b"

_REFUSAL_MARKERS = (
    "cannot fulfill",
    "can't fulfill",
    "cannot assist",
    "can't assist",
    "cannot help with",
    "cannot process",
    "cannot evaluate",
    "cannot select",
    "unable to process",
    "unable to assist",
    "explicit adult",
    "sexually explicit",
    "nsfw",
    "pornograph",
    "nudity",
    "safety guidelines",
    "content policy",
    "usage policy",
    "violates my",
    "against my guidelines",
    "inappropriate content",
    "i apologize, but i cannot",
    "i'm sorry, i cannot",
    "i am sorry, i cannot",
    "无法协助",
    "无法处理",
    "无法满足",
    "色情",
    "成人内容",
    "违反安全",
    "不符合安全",
)


def build_chat_completions_url(api_base: str) -> str:
    base = (api_base or "").strip().rstrip("/")
    if not base:
        base = DEFAULT_AI_SNAPSHOT_API_BASE
    if base.lower().endswith("/chat/completions"):
        return base
    return f"{base}/chat/completions"


def _should_disable_thinking(api_base: str, model: str) -> bool:
    lb = (api_base or "").lower()
    lm = (model or "").lower()
    for non_thinking in ("gemma", "llava", "pixtral", "llama-3.2"):
        if non_thinking in lm:
            return False
    for thinking in ("nemotron", "qwen", "glm", "deepseek", "kimi", "minimax"):
        if thinking in lm:
            return True
    return "nvidia.com" in lb


def _is_gemini_openai_compat(api_base: str, model: str) -> bool:
    lb = (api_base or "").lower()
    lm = (model or "").lower()
    return "generativelanguage.googleapis.com" in lb or lm.startswith("gemini-")


def _looks_like_safety_refusal(text: str) -> bool:
    lower = (text or "").strip().lower()
    if not lower:
        return False
    return any(marker in lower for marker in _REFUSAL_MARKERS)


def _is_safe_api_base(api_base: str) -> bool:
    allow_private = (os.getenv("ALLOW_PRIVATE_NETWORK_URLS", "false") or "").strip().lower() == "true"
    try:
        parsed = urlparse(api_base)
    except ValueError:
        return False
    if parsed.scheme not in ("http", "https") or not parsed.hostname:
        return False
    if allow_private:
        return True
    host = parsed.hostname.strip().lower().rstrip(".")
    if host in ("localhost", "metadata.google.internal", "metadata.goog"):
        return False
    try:
        infos = socket.getaddrinfo(host, parsed.port or (443 if parsed.scheme == "https" else 80), type=socket.SOCK_STREAM)
    except OSError:
        return True
    for info in infos:
        ip_str = info[4][0].split("%", 1)[0]
        try:
            ip = ipaddress.ip_address(ip_str)
        except ValueError:
            return False
        if ip.is_private or ip.is_loopback or ip.is_link_local or ip.is_multicast or ip.is_reserved or ip.is_unspecified:
            return False
    return True


def _extract_message_text(message_content: Any) -> str:
    if isinstance(message_content, str):
        return message_content
    if isinstance(message_content, list):
        parts: List[str] = []
        for item in message_content:
            if isinstance(item, str):
                parts.append(item)
            elif isinstance(item, dict) and isinstance(item.get("text"), str):
                parts.append(item["text"])
        return "\n".join(parts)
    return ""


def parse_ai_selection(raw_text: str, total: int, count: int) -> List[int]:
    """Parse 1-based selected tile indices from a vision model response.

    Accepts strict JSON (`{"selected": [2, 5, ...]}`), markdown-fenced JSON,
    or a plain JSON integer list, deduplicating while preserving rank order.
    """
    text = (raw_text or "").strip()
    if not text or total <= 0 or count <= 0:
        return []

    # Strip <think>...</think> blocks if a reasoning model emits them anyway.
    text = re.sub(r"<think>.*?</think>", "", text, flags=re.DOTALL | re.IGNORECASE).strip()

    candidates_raw: List[Any] = []
    # Try parsing fenced or embedded JSON object first.
    json_blocks = re.findall(r"\{[^{}]*\}", text, flags=re.DOTALL)
    for block in json_blocks:
        try:
            obj = json.loads(block)
        except Exception:
            continue
        if isinstance(obj, dict):
            for key in ("selected", "indices", "frames", "picks", "best"):
                val = obj.get(key)
                if isinstance(val, list):
                    candidates_raw = val
                    break
            if candidates_raw:
                break

    if not candidates_raw:
        arr_match = re.search(r"\[[\d\s,]+\]", text)
        if arr_match:
            try:
                parsed = json.loads(arr_match.group(0))
                if isinstance(parsed, list):
                    candidates_raw = parsed
            except Exception:
                pass

    selected: List[int] = []
    seen: set[int] = set()
    for item in candidates_raw:
        if isinstance(item, bool):
            continue
        try:
            idx = int(item)
        except (TypeError, ValueError):
            continue
        if 1 <= idx <= total and idx not in seen:
            seen.add(idx)
            selected.append(idx)
            if len(selected) >= count:
                break
    return selected


def _call_single_vision_model(
    b64_image: str,
    prompt: str,
    total: int,
    count: int,
    api_base: str,
    api_key: str,
    model: str,
    timeout: float,
) -> Dict[str, Any]:
    if not api_key or not model or not api_base.lower().startswith(("http://", "https://")):
        return {"picked": None, "refused": False, "model": model}
    if not _is_safe_api_base(api_base):
        logger.warning("ai snapshot picker blocked unsafe api_base: %s", api_base)
        return {"picked": None, "refused": False, "model": model}

    payload: Dict[str, Any] = {
        "model": model,
        "messages": [
            {
                "role": "user",
                "content": [
                    {"type": "text", "text": prompt},
                    {
                        "type": "image_url",
                        "image_url": {"url": f"data:image/jpeg;base64,{b64_image}"},
                    },
                ],
            }
        ],
        "temperature": 0.1,
        "max_tokens": 320,
    }
    if _is_gemini_openai_compat(api_base, model):
        payload["reasoning_effort"] = "none"
    elif _should_disable_thinking(api_base, model):
        payload["chat_template_kwargs"] = {"enable_thinking": False}

    endpoint = build_chat_completions_url(api_base)
    headers = {
        "Content-Type": "application/json",
        "Authorization": f"Bearer {api_key}",
    }

    for attempt in range(2):
        try:
            with httpx.Client(timeout=timeout, follow_redirects=False) as client:
                resp = client.post(endpoint, headers=headers, json=payload)
            if resp.status_code < 200 or resp.status_code >= 300:
                body_preview = (resp.text or "").replace(api_key, "***")[:240]
                logger.warning(
                    "ai snapshot picker HTTP %d from %s (model=%s, attempt=%d): %s",
                    resp.status_code,
                    api_base,
                    model,
                    attempt + 1,
                    body_preview,
                )
                refused = resp.status_code == 400 and _looks_like_safety_refusal(body_preview)
                if refused:
                    return {"picked": None, "refused": True, "model": model}
                if (resp.status_code == 429 or resp.status_code >= 500) and attempt == 0:
                    time.sleep(2.0)
                    continue
                return {"picked": None, "refused": False, "model": model}

            data = resp.json()
            choices = data.get("choices") if isinstance(data, dict) else None
            if not isinstance(choices, list) or not choices:
                logger.warning("ai snapshot picker received empty choices (model=%s)", model)
                return {"picked": None, "refused": False, "model": model}
            first_choice = choices[0] if isinstance(choices[0], dict) else {}
            finish_reason = str(first_choice.get("finish_reason") or "").lower()
            msg = first_choice.get("message") if isinstance(first_choice.get("message"), dict) else {}
            content_text = _extract_message_text(msg.get("content"))
            refusal_field = str(msg.get("refusal") or "").strip()

            picked = parse_ai_selection(content_text, total=total, count=count)
            if picked:
                logger.info("ai snapshot picker selected %d/%d frames via %s: %s", len(picked), count, model, picked)
                return {"picked": picked, "refused": False, "model": model}

            is_refusal = (
                bool(refusal_field)
                or finish_reason in ("content_filter", "safety")
                or _looks_like_safety_refusal(content_text)
            )
            logger.warning(
                "ai snapshot picker returned no valid indices (model=%s, refused=%s, reply=%s)",
                model,
                is_refusal,
                (refusal_field or content_text).replace(api_key, "***")[:160],
            )
            return {"picked": None, "refused": is_refusal, "model": model}
        except Exception as exc:
            safe_err = str(exc).replace(api_key, "***")
            logger.warning(
                "ai snapshot picker request failed (model=%s, attempt=%d): %s",
                model,
                attempt + 1,
                safe_err[:240],
            )
            if attempt == 0:
                time.sleep(1.5)
                continue
            return {"picked": None, "refused": False, "model": model}
    return {"picked": None, "refused": False, "model": model}


def pick_snapshots_with_ai_detailed(
    contact_sheet_path: Path,
    total: int,
    count: int,
    ai_config: Dict[str, Any],
    timeout: float = 45.0,
    cover_tiebreak: bool = False,
) -> Dict[str, Any]:
    """Send a numbered contact sheet image to the configured vision model (with
    optional fallback model) and return `{"picked": list|None, "refused": bool, "model": str}`.
    """
    if not isinstance(ai_config, dict) or not ai_config.get("enabled"):
        return {"picked": None, "refused": False, "model": ""}
    api_base = str(ai_config.get("api_base") or DEFAULT_AI_SNAPSHOT_API_BASE).strip()
    api_key = str(ai_config.get("api_key") or "").strip()
    model = str(ai_config.get("model") or DEFAULT_AI_SNAPSHOT_MODEL).strip()
    if not api_key or not model or not api_base.lower().startswith(("http://", "https://")):
        return {"picked": None, "refused": False, "model": model}
    if not contact_sheet_path.is_file() or contact_sheet_path.stat().st_size == 0:
        return {"picked": None, "refused": False, "model": model}

    try:
        b64_image = base64.b64encode(contact_sheet_path.read_bytes()).decode("ascii")
    except OSError as exc:
        logger.warning("ai snapshot picker failed to read contact sheet: %s", exc)
        return {"picked": None, "refused": False, "model": model}

    custom_prompt = str(ai_config.get("prompt") or "").strip()[:1000]
    custom_section = (
        f"\nUser priority preferences (strongly prioritize frames matching these styles, expressions, and gestures):\n"
        f"{custom_prompt}\n"
        if custom_prompt
        else ""
    )

    if cover_tiebreak and count == 1:
        prompt = (
            f"You are selecting the SINGLE BEST #1 cover thumbnail from {total} finalist frames in this numbered grid (1 to {total}).\n"
            "Pick the ONE most flattering, crisp, eye-catching portrait/highlight frame with clear open eyes, engaging expression, and great lighting.\n"
            f"{custom_section}\n"
            'Respond ONLY with valid JSON: {"selected": [1]}'
        )
    else:
        prompt = (
            f"You are a picky, top-tier portrait & live-stream photo editor curating highlight stills from a numbered grid.\n"
            f"Each tile has a white number badge in its top-left corner from 1 to {total}.\n\n"
            f"Select ONLY the {count} MOST photogenic, eye-catching frames, ranked strictly from #1 (the single best cover shot) to #{count}.\n"
            "Strongly prefer:\n"
            "1. Flattering face & expressive charm: clear sharp eyes (open, not blinking), cute, sweet, playful, lively, or alluring expressions — especially playful tongue-out, blowing a kiss / kissy lips, cheeky wink, cute pout, bright smile, or captivating gaze toward the camera.\n"
            "2. Attractive & dynamic highlights: cute, playful, lively, or stylishly alluring poses, charming hand gestures (blowing kiss, heart, peace sign, hair flip), flattering outfit/silhouette framing, and dance/interactive highlights instead of dull idle sitting.\n"
            "3. Visual variety: choose noticeably different poses, expressions, angles, or moments — avoid picking multiple near-identical sitting shots.\n"
            "Strictly reject whenever better frames exist:\n"
            "- Looking down at phone/screen, turned away, back of head, or obscured face (hand/hair/mic/cup blocking face).\n"
            "- Awkward mid-speech mouth, half-closed eyes, motion blur, dark/grainy/overexposed lighting, or cluttered multi-box split screens.\n"
            f"{custom_section}\n"
            'Respond ONLY with valid JSON in this exact format, with no markdown or extra text:\n'
            '{"selected": [1, 2]}'
        )

    res = _call_single_vision_model(b64_image, prompt, total, count, api_base, api_key, model, timeout)
    if res.get("picked"):
        return res

    # Optional fallback model when primary fails, times out, or refuses.
    fb_base = str(ai_config.get("fallback_api_base") or "").strip()
    fb_model = str(ai_config.get("fallback_model") or "").strip()
    fb_key = str(ai_config.get("fallback_api_key") or "").strip()
    if fb_base and fb_model and fb_key:
        logger.info("trying fallback vision model %s after primary %s returned no picks", fb_model, model)
        fb_res = _call_single_vision_model(b64_image, prompt, total, count, fb_base, fb_key, fb_model, timeout)
        if fb_res.get("picked"):
            return fb_res
        return {
            "picked": None,
            "refused": bool(res.get("refused") and fb_res.get("refused")),
            "model": fb_model,
        }
    return res


def pick_snapshots_with_ai(
    contact_sheet_path: Path,
    total: int,
    count: int,
    ai_config: Dict[str, Any],
    timeout: float = 45.0,
) -> Optional[List[int]]:
    """Backward-compatible wrapper returning ranked 1-based tile indices, or None."""
    res = pick_snapshots_with_ai_detailed(
        contact_sheet_path,
        total=total,
        count=count,
        ai_config=ai_config,
        timeout=timeout,
    )
    picked = res.get("picked")
    return picked if isinstance(picked, list) and picked else None
