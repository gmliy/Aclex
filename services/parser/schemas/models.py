from __future__ import annotations

from typing import Any, Dict, List, Optional
from pydantic import BaseModel, Field


class VideoFormat(BaseModel):
    format_id: str
    ext: Optional[str] = None
    resolution: Optional[str] = None
    width: Optional[int] = None
    height: Optional[int] = None
    fps: Optional[float] = None
    vcodec: Optional[str] = None
    acodec: Optional[str] = None
    filesize_bytes: Optional[int] = None
    tbr: Optional[float] = None
    format_note: Optional[str] = None


class SubtitleInfo(BaseModel):
    lang: str
    ext: Optional[str] = None
    name: Optional[str] = None
    auto_generated: bool = False


class ImageItem(BaseModel):
    index: int
    url: str
    preview_url: Optional[str] = None
    backup_urls: List[str] = Field(default_factory=list)
    live_video_url: Optional[str] = None
    live_video_backup_urls: List[str] = Field(default_factory=list)
    is_live_photo: bool = False
    filename: Optional[str] = None
    ext: Optional[str] = None
    width: Optional[int] = None
    height: Optional[int] = None
    filesize_bytes: Optional[int] = None


class ParseResult(BaseModel):
    platform_code: str
    media_kind: str  # video, image, gallery, audio
    engine: str
    source_url: str
    external_id: Optional[str] = None
    title: Optional[str] = None
    author: Optional[str] = None
    author_url: Optional[str] = None
    author_avatar: Optional[str] = None
    description: Optional[str] = None
    thumbnail_url: Optional[str] = None
    duration_seconds: Optional[float] = None
    upload_date: Optional[str] = None
    resolution: Optional[str] = None
    video_codec: Optional[str] = None
    audio_codec: Optional[str] = None
    estimated_size_bytes: Optional[int] = None
    item_count: int = 1
    formats: List[VideoFormat] = Field(default_factory=list)
    subtitles: List[SubtitleInfo] = Field(default_factory=list)
    items: List[ImageItem] = Field(default_factory=list)
    raw_summary: Dict[str, Any] = Field(default_factory=dict)


class ParseRequest(BaseModel):
    url: str
    media_kind: str = "video"
    platform_hint: Optional[str] = None
    user_id: Optional[str] = None


class LivePhotoBuildRequest(BaseModel):
    image_urls: List[str] = Field(default_factory=list)
    video_urls: List[str] = Field(default_factory=list)
    platform_code: str = ""
    output_format: str = "livp"  # livp, mov, or motion (Android Motion Photo JPG)


class MediaMuxRequest(BaseModel):
    video_urls: List[str] = Field(default_factory=list)
    audio_urls: Optional[List[str]] = None
    platform_code: str = ""
    headers: Optional[Dict[str, str]] = None
    audio_only: bool = False
    audio_format: str = "m4a"  # m4a or mp3


class LiveStreamRequest(BaseModel):
    platform_code: str
    room_url: str
    quality: str = "best"
    user_id: Optional[str] = None


class LiveStreamInfo(BaseModel):
    platform_code: str
    room_url: str
    is_live: bool = False
    title: Optional[str] = None
    streamer_name: Optional[str] = None
    avatar_url: Optional[str] = None
    viewer_count: Optional[int] = None
    stream_url: Optional[str] = None
    headers: Dict[str, str] = Field(default_factory=dict)
    engine: str = "yt-dlp"
    error: Optional[str] = None
