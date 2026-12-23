#!/usr/bin/env python3
"""生成 app.ico：蓝色圆角底 + 白色 NC + 橙色虚线（分割线）。需要 Pillow。"""
import os
from PIL import Image, ImageDraw, ImageFont

S = 256
img = Image.new("RGBA", (S, S), (0, 0, 0, 0))
d = ImageDraw.Draw(img)
for y in range(S):
    t = y / S
    d.line([(0, y), (S, y)], fill=(int(23 - 15 * t), int(105 - 45 * t), int(200 - 40 * t), 255))
mask = Image.new("L", (S, S), 0)
ImageDraw.Draw(mask).rounded_rectangle([4, 4, S - 5, S - 5], radius=44, fill=255)
img.putalpha(mask)
d = ImageDraw.Draw(img)

font = None
for path in [
    "/usr/share/fonts/truetype/dejavu/DejaVuSans-Bold.ttf",
    "C:/Windows/Fonts/arialbd.ttf",
    "/System/Library/Fonts/Supplemental/Arial Bold.ttf",
]:
    if os.path.exists(path):
        font = ImageFont.truetype(path, 118)
        break
if font is None:
    font = ImageFont.load_default(size=118)
d.text((S / 2, 104), "NC", font=font, fill=(255, 255, 255, 255), anchor="mm")
for x in range(28, S - 28, 26):
    d.line([(x, 196), (x + 15, 196)], fill=(255, 150, 30, 255), width=9)

out = os.path.join(os.path.dirname(os.path.abspath(__file__)), "app.ico")
img.save(out, sizes=[(16, 16), (24, 24), (32, 32), (48, 48), (64, 64), (128, 128), (256, 256)])
print("icon ok:", out)
