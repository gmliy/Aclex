#!/usr/bin/env python3
"""Generate Aclex site icons: white line-art origami paper plane on a
near-black rounded square (matches public/aclex-icon.svg and the
AclexLogo component).

PNG/ICO outputs are build artifacts generated during the Docker build so
the repository only needs text sources.
"""
from pathlib import Path

from PIL import Image, ImageDraw

BG = (20, 20, 20, 255)
FG = (255, 255, 255, 255)
PUBLIC = Path(__file__).resolve().parent.parent / "public"
SS = 4

# Plane vertices in the 512x512 artwork space.
POINTS = {
    "N": (454, 107),  # nose
    "L": (58, 242),   # left wingtip
    "A": (253, 231),  # center fold junction
    "B": (258, 271),
    "C": (273, 262),
    "D": (324, 399),  # lower right tip
    "E": (151, 296),
    "F": (177, 405),  # lower left tip
    "G": (194, 324),
    "H": (245, 351),
}
SEGMENTS = [
    ("L", "N"), ("L", "A"), ("A", "N"), ("L", "E"), ("E", "A"),
    ("E", "F"), ("F", "G"), ("G", "D"), ("F", "H"), ("N", "G"),
    ("A", "B"), ("C", "D"), ("D", "N"),
]


def draw_icon(size: int, *, full_bleed: bool = False, bold: bool = False) -> Image.Image:
    canvas = size * SS
    k = canvas / 512
    img = Image.new("RGBA", (canvas, canvas), (0, 0, 0, 0))
    d = ImageDraw.Draw(img)
    if full_bleed:
        d.rectangle([0, 0, canvas - 1, canvas - 1], fill=BG)
    else:
        d.rounded_rectangle([0, 0, canvas - 1, canvas - 1],
                            radius=112 * k, fill=BG)
    # Thicken the line art for favicon sizes so it survives 16/32px.
    width = max(1, round((12 if bold else 5) * k))
    for a, b in SEGMENTS:
        pa = (POINTS[a][0] * k, POINTS[a][1] * k)
        pb = (POINTS[b][0] * k, POINTS[b][1] * k)
        d.line([pa, pb], fill=FG, width=width)
        r = width / 2
        for x, y in (pa, pb):
            d.ellipse([x - r, y - r, x + r, y + r], fill=FG)
    return img.resize((size, size), Image.LANCZOS)


def main() -> None:
    PUBLIC.mkdir(parents=True, exist_ok=True)
    apple = draw_icon(180, full_bleed=True)
    apple.save(PUBLIC / "aclex-apple-touch-icon.png")
    apple.save(PUBLIC / "apple-touch-icon.png")
    draw_icon(192).save(PUBLIC / "aclex-icon-192.png")
    draw_icon(512).save(PUBLIC / "aclex-icon-512.png")
    ico = draw_icon(256, bold=True)
    ico.save(PUBLIC / "aclex-favicon.ico", sizes=[(16, 16), (32, 32), (48, 48)])
    ico.save(PUBLIC / "favicon.ico", sizes=[(16, 16), (32, 32), (48, 48)])
    print("icons generated in", PUBLIC)


if __name__ == "__main__":
    main()
