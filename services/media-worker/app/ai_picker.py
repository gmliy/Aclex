from __future__ import annotations

import base64
import json
import logging
import re
from pathlib import Path
from typing import Any, Dict, List, Optional

import httpx

logger = logging.getLogger("aclex.media_worker.ai_picker")

DEFAULT_AI_SNAPSHOT_API_BASE = "https://integrate.api.nvidia.com/v1"
DEFAULT_AI_SNAPSHOT_MODEL = "nvidia/nemotron-3.5-super-vl-120b-a12b"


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
    return "nvidia.com" in lb or "nemotron" in lm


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


def pick_snapshots_with_ai(
    contact_sheet_path: Path,
    total: int,
    count: int,
    ai_config: Dict[str, Any],
    timeout: float = 45.0,
) -> Optional[List[int]]:
    """Send a numbered contact sheet image to an OpenAI-compatible vision model
    and return ranked 1-based tile indices, or None on any error/refusal.
    """
    if not isinstance(ai_config, dict) or not ai_config.get("enabled"):
        return None
    api_base = str(ai_config.get("api_base") or DEFAULT_AI_SNAPSHOT_API_BASE).strip()
    api_key = str(ai_config.get("api_key") or "").strip()
    model = str(ai_config.get("model") or DEFAULT_AI_SNAPSHOT_MODEL).strip()
    if not api_key or not model or not api_base.lower().startswith(("http://", "https://")):
        return None
    if not contact_sheet_path.is_file() or contact_sheet_path.stat().st_size == 0:
        return None

    try:
        b64_image = base64.b64encode(contact_sheet_path.read_bytes()).decode("ascii")
    except OSError as exc:
        logger.warning("ai snapshot picker failed to read contact sheet: %s", exc)
        return None

    custom_prompt = str(ai_config.get("prompt") or "").strip()[:1000]
    custom_section = (
        f"\nUser priority preferences (strongly prioritize frames matching these styles, expressions, and gestures):\n"
        f"{custom_prompt}\n"
        if custom_prompt
        else ""
    )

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
        "max_tokens": 160,
    }
    if _should_disable_thinking(api_base, model):
        payload["chat_template_kwargs"] = {"enable_thinking": False}

    endpoint = build_chat_completions_url(api_base)
    headers = {
        "Content-Type": "application/json",
        "Authorization": f"Bearer {api_key}",
    }

    try:
        with httpx.Client(timeout=timeout) as client:
            resp = client.post(endpoint, headers=headers, json=payload)
        if resp.status_code < 200 or resp.status_code >= 300:
            body_preview = (resp.text or "").replace(api_key, "***")[:240]
            logger.warning(
                "ai snapshot picker HTTP %d from %s (model=%s): %s",
                resp.status_code,
                api_base,
                model,
                body_preview,
            )
            return None
        data = resp.json()
        choices = data.get("choices") if isinstance(data, dict) else None
        if not isinstance(choices, list) or not choices:
            logger.warning("ai snapshot picker received empty choices (model=%s)", model)
            return None
        msg = choices[0].get("message") if isinstance(choices[0], dict) else {}
        content_text = _extract_message_text(msg.get("content") if isinstance(msg, dict) else "")
        picked = parse_ai_selection(content_text, total=total, count=count)
        if not picked:
            logger.warning(
                "ai snapshot picker returned no valid indices (model=%s, reply=%s)",
                model,
                content_text.replace(api_key, "***")[:160],
            )
            return None
        logger.info("ai snapshot picker selected %d/%d frames via %s: %s", len(picked), count, model, picked)
        return picked
    except Exception as exc:
        safe_err = str(exc).replace(api_key, "***")
        logger.warning("ai snapshot picker request failed (falling back to local scoring): %s", safe_err[:240])
        return None
