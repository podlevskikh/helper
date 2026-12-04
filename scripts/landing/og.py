#!/usr/bin/env python3
"""Картинки для соцсетей к гайдам: landing/site/guides/<id>-<язык>.jpg (1200×630) с заголовком статьи.

  python3 scripts/landing/og.py            # нарисовать недостающие
  python3 scripts/landing/og.py --all      # перерисовать все (поменяли заголовок)

Нужны Pillow и шрифт Nunito из node_modules фронта (../helper или HELPER_FRONT). Картинки кладутся в репозиторий,
сборка сайта их только находит (scripts/landing/guides.py, og_image).
"""
import os
import sys
from pathlib import Path

from PIL import Image, ImageDraw, ImageFont

sys.path.insert(0, str(Path(__file__).resolve().parent))
import guides  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
FRONT = Path(os.environ.get("HELPER_FRONT", Path.home() / "Documents" / "helper"))
FONTS = FRONT / "node_modules" / "@expo-google-fonts" / "nunito"
OUT = ROOT / "landing" / "site" / "guides"
LABEL = {"en": "GUIDE", "ru": "ГАЙД"}

W, H = 1200, 630
MAROON, CREAM, GOLD, SAND = (101, 19, 42), (250, 236, 210), (213, 178, 114), (234, 211, 166)


def font(weight, size):
    name = {"black": "900Black/Nunito_900Black.ttf", "bold": "800ExtraBold/Nunito_800ExtraBold.ttf"}[weight]
    return ImageFont.truetype(str(FONTS / name), size)


def wrap(draw, text, f, width):
    lines, cur = [], ""
    for word in text.split():
        test = f"{cur} {word}".strip()
        if draw.textlength(test, font=f) <= width:
            cur = test
        else:
            lines.append(cur)
            cur = word
    lines.append(cur)
    return lines


def draw(g, path):
    im = Image.new("RGB", (W, H), MAROON)
    # иллюстрация лендинга кругом справа, как в шапке сайта
    ill = Image.open(ROOT / "landing" / "site" / "illustration.jpg").convert("RGB").resize((520, 520))
    mask = Image.new("L", (520, 520), 0)
    ImageDraw.Draw(mask).ellipse((0, 0, 519, 519), fill=150)
    im.paste(ill, (W - 420, (H - 520) // 2), mask)
    d = ImageDraw.Draw(im)

    lab = font("bold", 24)
    tw = d.textlength(LABEL[g["lang"]], font=lab)
    d.rounded_rectangle((72, 64, 72 + tw + 40, 64 + 46), radius=23, fill=GOLD)
    d.text((92, 64 + 23), LABEL[g["lang"]], font=lab, fill=(58, 14, 28), anchor="lm")

    for size in (68, 60, 54, 48):
        f = font("black", size)
        lines = wrap(d, g["title"], f, 740)
        if len(lines) <= 4:
            break
    y = 150
    for ln in lines:
        d.text((72, y), ln, font=f, fill=CREAM)
        y += int(size * 1.14)

    icon = Image.open(ROOT / "webapp" / "site-icon.png").convert("RGBA").resize((56, 56))
    im.paste(icon, (72, H - 64 - 56), icon)
    d.text((72 + 56 + 16, H - 64 - 28), "Helper's Day · helperday.app", font=font("bold", 28), fill=SAND, anchor="lm")
    path.parent.mkdir(parents=True, exist_ok=True)
    im.save(path, "JPEG", quality=86, optimize=True, progressive=True)


def main():
    if not FONTS.is_dir():
        sys.exit(f"нет шрифтов {FONTS} (HELPER_FRONT — папка фронта)")
    for g in guides.load():
        path = OUT / f"{g['id']}-{g['lang']}.jpg"
        if path.exists() and "--all" not in sys.argv:
            continue
        draw(g, path)
        print("✓", path.relative_to(ROOT))


if __name__ == "__main__":
    main()
