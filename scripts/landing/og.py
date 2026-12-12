#!/usr/bin/env python3
"""Картинки для соцсетей к гайдам: landing/site/guides/<id>-<язык>.jpg (1200×630) с заголовком статьи.

  python3 scripts/landing/og.py            # нарисовать недостающие
  python3 scripts/landing/og.py --all      # перерисовать все (поменяли заголовок)

Нужны Pillow и шрифт Nunito из node_modules фронта (../app или HELPER_FRONT). Картинки кладутся в репозиторий,
сборка сайта их только находит (scripts/landing/guides.py, og_image).
"""
import html
import os
import subprocess
import sys
import tempfile
from pathlib import Path

from PIL import Image, ImageDraw, ImageFont

sys.path.insert(0, str(Path(__file__).resolve().parent))
import guides  # noqa: E402
import style  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
FRONT = Path(os.environ.get("HELPER_FRONT", Path.home() / "Documents" / "Helper" / "app"))
FONTS = FRONT / "node_modules" / "@expo-google-fonts" / "nunito"
OUT = ROOT / "landing" / "site" / "guides"
LABEL = {"en": "GUIDE", "ru": "ГАЙД", "fil": "GABAY", "id": "PANDUAN", "ne": "गाइड", "uk": "ГАЙД", "es": "GUÍA",
         "el": "ΟΔΗΓΟΣ", "ar": "دليل", "si": "මාර්ගෝපදේශය"}
# Деванагари Pillow без libraqm собирает неправильно (огласовки не на месте), поэтому подпись и заголовок
# непальской картинки рисует Chromium из Playwright фронта (node_modules/playwright) поверх остального.
SHAPED = {"ne", "si", "ar", "el"}  # в Nunito нет греческого: греческий тоже через браузер
SHOT_JS = """
const { chromium } = require(process.argv[2]);
(async () => {
  const b = await chromium.launch(); const p = await b.newPage({ viewport: { width: 820, height: 470 } });
  await p.goto('file://' + process.argv[3]); await p.evaluate(() => document.fonts.ready);
  await p.locator('#box').screenshot({ path: process.argv[4], omitBackground: true }); await b.close();
})();
"""

W, H = 1200, 630
MAROON, CREAM, GOLD, SAND = (style.rgb_of(n) for n in ("cherry", "cream", "gold", "sand"))  # цвета — scripts/landing/tokens.css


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
    if g["lang"] in SHAPED:
        im.paste(*shaped_head(g))
    else:
        head(d, g)

    icon = Image.open(ROOT / "webapp" / "site-icon.png").convert("RGBA").resize((56, 56))
    im.paste(icon, (72, H - 64 - 56), icon)
    d.text((72 + 56 + 16, H - 64 - 28), "Helper's Day · helperday.app", font=font("bold", 28), fill=SAND, anchor="lm")
    path.parent.mkdir(parents=True, exist_ok=True)
    im.save(path, "JPEG", quality=86, optimize=True, progressive=True)


def head(d, g):
    lab = font("bold", 24)
    tw = d.textlength(LABEL[g["lang"]], font=lab)
    d.rounded_rectangle((72, 64, 72 + tw + 40, 64 + 46), radius=23, fill=GOLD)
    d.text((92, 64 + 23), LABEL[g["lang"]], font=lab, fill=style.rgb_of("cherry-deep"), anchor="lm")

    for size in (68, 60, 54, 48):
        f = font("black", size)
        lines = wrap(d, g["title"], f, 740)
        if len(lines) <= 4:
            break
    y = 150
    for ln in lines:
        d.text((72, y), ln, font=f, fill=CREAM)
        y += int(size * 1.14)


def shaped_head(g):
    """Подпись и заголовок, набранные браузером: (картинка с прозрачным фоном, позиция, маска)."""
    page = f"""<!doctype html><meta charset="utf-8"><style>
@font-face{{font-family:Nunito;font-weight:900;src:url('file://{FONTS}/900Black/Nunito_900Black.ttf')}}
@font-face{{font-family:Nunito;font-weight:700;src:url('file://{FONTS}/800ExtraBold/Nunito_800ExtraBold.ttf')}}
body{{margin:0;background:transparent;font-family:Nunito,'Kohinoor Devanagari','Sinhala Sangam MN','SF Arabic','Geeza Pro',
'Helvetica Neue',sans-serif}}
#box{{width:760px;padding:0;direction:{'rtl' if g['lang'] == 'ar' else 'ltr'}}}
.lab{{display:inline-block;background:rgb{GOLD};color:{style.hex_of("cherry-deep")};font-weight:700;font-size:24px;line-height:46px;
padding:0 20px;border-radius:23px}}
h1{{margin:32px 0 0;color:rgb{CREAM};font-weight:{900 if g['lang'] == 'el' else 700};font-size:{52 if g['lang'] == 'el' else 50 if g['lang'] == 'si' else 56}px;line-height:1.3;width:740px}}
</style><div id="box"><span class="lab">{html.escape(LABEL[g["lang"]])}</span><h1>{html.escape(g["title"]).replace("Helper&#x27;s Day", "<bdi style=\"white-space:nowrap\">Helper&#x27;s Day</bdi>")}</h1></div>"""
    with tempfile.TemporaryDirectory() as tmp:
        src, png = Path(tmp) / "head.html", Path(tmp) / "head.png"
        src.write_text(page, encoding="utf-8")
        js = Path(tmp) / "shot.js"
        js.write_text(SHOT_JS, encoding="utf-8")
        subprocess.run(["node", str(js), str(FRONT / "node_modules" / "playwright"), str(src), str(png)], check=True)
        shot = Image.open(png).convert("RGBA")
        shot.load()
    return shot, (72, 64), shot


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
