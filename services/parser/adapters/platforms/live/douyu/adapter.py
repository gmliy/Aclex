from __future__ import annotations

import json
import logging
import re
import shutil
import subprocess
import time
from typing import Optional
from urllib.parse import parse_qs, urlparse

from adapters.base import BasePlatformAdapter
from app.config import config
from app.impersonate import impersonate_request
from app.security import deadline_scope, redact_text, validate_external_url
from schemas.models import LiveStreamInfo

logger = logging.getLogger(__name__)
PC_UA = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "
    "AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

_MD5_JS_SHIM = r"""
function md5(str){
  function rl(v,s){return (v<<s)|(v>>>(32-s));}
  function au(x,y){const l=(x&0xFFFF)+(y&0xFFFF);return (((x>>16)+(y>>16)+(l>>16))<<16)|(l&0xFFFF);}
  const b=new TextEncoder().encode(str), n=b.length;
  const w=[]; for(let i=0;i<n;i++) w[i>>2]|=b[i]<<((i%4)*8);
  w[n>>2]|=0x80<<((n%4)*8); const bl=((n+8)>>6)*16+16; w[bl-2]=n*8;
  let a=0x67452301,B=0xEFCDAB89,c=0x98BADCFE,d=0x10325476;
  const S=[7,12,17,22,5,9,14,20,4,11,16,23,6,10,15,21];
  const K=[]; for(let i=0;i<64;i++) K[i]=Math.floor(Math.abs(Math.sin(i+1))*0x100000000)>>>0;
  for(let i=0;i<bl;i+=16){
    let A=a,BB=B,C=c,D=d;
    for(let j=0;j<64;j++){
      let f,g;
      if(j<16){f=(B&c)|((~B)&d);g=j;}
      else if(j<32){f=(d&B)|((~d)&c);g=(5*j+1)%16;}
      else if(j<48){f=B^c^d;g=(3*j+5)%16;}
      else{f=c^(B|(~d));g=(7*j)%16;}
      const tmp=d; d=c; c=B;
      B=au(B, rl(au(au(a,f), au(K[j], w[i+g]|0)), S[(j>>4)*4+(j%4)]));
      a=tmp;
    }
    a=au(a,A); B=au(B,BB); c=au(c,C); d=au(d,D);
  }
  return [a,B,c,d].map(x=>[0,8,16,24].map(s=>((x>>>s)&255).toString(16).padStart(2,'0')).join('')).join('');
}
const CryptoJS = { MD5: (s) => ({ toString: () => md5(String(s)) }) };
"""


def _extract_room_token(url: str) -> Optional[str]:
    parsed = urlparse(url)
    qs = parse_qs(parsed.query)
    if qs.get("rid") and qs["rid"][0].strip():
        return qs["rid"][0].strip()
    segs = [s for s in (parsed.path or "").split("/") if s]
    if segs:
        last = segs[-1]
        if last.isdigit():
            return last
        return segs[0]
    return None


def _eval_douyu_sign(enc_js: str, rid: str, did: str, tt: str) -> Optional[str]:
    """Run Douyu's homeH5Enc sign function inside a zero-permission Deno sandbox."""
    deno_bin = shutil.which("deno")
    if not deno_bin or not enc_js or "ub98484234" not in enc_js:
        return None
    script = (
        _MD5_JS_SHIM
        + "\n"
        + enc_js
        + f"\nconsole.log(ub98484234({json.dumps(rid)}, {json.dumps(did)}, {json.dumps(tt)}));"
    )
    proc = subprocess.run(
        [deno_bin, "eval", "--no-prompt", script],
        capture_output=True,
        text=True,
        timeout=6,
        check=False,
    )
    if proc.returncode != 0:
        return None
    out = (proc.stdout or "").strip()
    return out if "sign=" in out else None


class DouyuLiveAdapter(BasePlatformAdapter):
    code = "douyu"
    name = "斗鱼"
    media_type = "live"
    engine_name = "douyu-native"
    version = "1.0.0"
    domains = ["douyu.com", "m.douyu.com", "yuba.douyu.com"]
    capabilities = {"live_status": True, "live_record": True}

    def check_live(
        self, room_url: str, quality: str = "best", cookie_file: Optional[str] = None, need_stream: bool = True
    ) -> LiveStreamInfo:
        safe_url = validate_external_url(room_url.strip(), allow_private=config.allow_private_urls)
        token = _extract_room_token(safe_url)
        if not token:
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="无法从斗鱼链接中提取房间号",
            )

        headers = {"User-Agent": PC_UA, "Referer": f"https://www.douyu.com/{token}"}
        try:
            with deadline_scope(config.parse_timeout_seconds):
                rid = token
                if not rid.isdigit():
                    r_page = impersonate_request("GET", safe_url, headers=headers, timeout=10.0)
                    m_rid = re.search(r'"room_id"\s*:\s*(\d+)', r_page.text or "") or re.search(
                        r"room_id\s*=\s*(\d+)", r_page.text or ""
                    )
                    if m_rid:
                        rid = m_rid.group(1)

                r_betard = impersonate_request(
                    "GET",
                    f"https://www.douyu.com/betard/{rid}",
                    headers=headers,
                    timeout=10.0,
                )
                if r_betard.status_code != 200 or not r_betard.text:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        engine=self.engine_name,
                        error=f"斗鱼房间信息获取失败 (HTTP {r_betard.status_code})",
                    )
                body = json.loads(r_betard.text) or {}
                room = body.get("room") if isinstance(body.get("room"), dict) else {}
                real_rid = str(room.get("room_id") or rid)
                streamer_name = str(room.get("nickname") or "").strip() or None
                title = str(room.get("room_name") or "").strip() or None
                avatar_obj = room.get("avatar") if isinstance(room.get("avatar"), dict) else {}
                avatar_url = avatar_obj.get("big") or avatar_obj.get("middle") or avatar_obj.get("small")
                if not isinstance(avatar_url, str) or not avatar_url.startswith(("http://", "https://")):
                    avatar_url = None
                show_status = room.get("show_status")
                video_loop = room.get("videoLoop")
                is_live = (show_status == 1) and (video_loop != 1)

                if not is_live:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        title=title,
                        streamer_name=streamer_name,
                        avatar_url=avatar_url,
                        engine=self.engine_name,
                        error=None,
                    )

                if not need_stream:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=True,
                        title=title,
                        streamer_name=streamer_name,
                        avatar_url=avatar_url,
                        headers={"User-Agent": PC_UA, "Referer": f"https://www.douyu.com/{real_rid}"},
                        engine=self.engine_name,
                        error=None,
                    )

                # Fetch JS signing function and sign getH5Play in sandboxed Deno
                r_enc = impersonate_request(
                    "GET",
                    f"https://www.douyu.com/swf_api/homeH5Enc?rids={real_rid}",
                    headers=headers,
                    timeout=10.0,
                )
                enc_js = ((json.loads(r_enc.text) or {}).get("data") or {}).get(f"room{real_rid}") or ""
                did = "10000000000000000000000000001501"
                tt = str(int(time.time()))
                signed_qs = _eval_douyu_sign(enc_js, real_rid, did, tt)
                if not signed_qs:
                    return LiveStreamInfo(
                        platform_code=self.code,
                        room_url=safe_url,
                        is_live=False,
                        title=title,
                        streamer_name=streamer_name,
                        avatar_url=avatar_url,
                        engine=self.engine_name,
                        error="斗鱼流签名生成失败",
                    )

                post_data = f"{signed_qs}&cdn=&rate=0&ver=Douyu_223061205&iar=1&ive=1&hevc=0&fa=0"
                r_play = impersonate_request(
                    "POST",
                    f"https://www.douyu.com/lapi/live/getH5Play/{real_rid}",
                    data=post_data,
                    headers={
                        "User-Agent": PC_UA,
                        "Referer": f"https://www.douyu.com/{real_rid}",
                        "Content-Type": "application/x-www-form-urlencoded",
                    },
                    timeout=12.0,
                )
                play_body = json.loads(r_play.text) or {}
                pdata = play_body.get("data") if isinstance(play_body.get("data"), dict) else {}
                rtmp_url = str(pdata.get("rtmp_url") or "").strip().rstrip("/")
                rtmp_live = str(pdata.get("rtmp_live") or "").strip().lstrip("/")
                stream_url = f"{rtmp_url}/{rtmp_live}" if rtmp_url and rtmp_live else None

                return LiveStreamInfo(
                    platform_code=self.code,
                    room_url=safe_url,
                    is_live=bool(stream_url),
                    title=title,
                    streamer_name=streamer_name,
                    avatar_url=avatar_url,
                    stream_url=stream_url,
                    headers={"User-Agent": PC_UA, "Referer": f"https://www.douyu.com/{real_rid}"},
                    engine=self.engine_name,
                    error=None if stream_url else (str(play_body.get("msg") or "斗鱼拉流地址为空")),
                )
        except Exception as exc:
            logger.warning("douyu live check failed: %s", redact_text(str(exc)))
            return LiveStreamInfo(
                platform_code=self.code,
                room_url=safe_url,
                is_live=False,
                engine=self.engine_name,
                error="斗鱼直播检测失败，请稍后重试",
            )
