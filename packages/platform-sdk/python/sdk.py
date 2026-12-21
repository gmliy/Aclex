from dataclasses import dataclass, field
from typing import Dict, List


@dataclass
class PlatformDescriptor:
    code: str
    name: str
    media_type: str
    engine: str
    domains: List[str] = field(default_factory=list)
    capabilities: Dict[str, bool] = field(default_factory=dict)
