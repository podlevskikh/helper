"""Анкета «Договорённости и первая неделя» (helperday.app/tool) на всех языках сайта.

Собирает build.py вместе с лендингом (python3 scripts/landing/build.py). PRD — docs/work/rules-tool/PRD.md фронта.

  scripts/landing/tool/<язык>.json  — тексты: page (страница), ui (анкета), sheet (лист A4; на лист идут два языка сразу)
  scripts/landing/tool.html         — разметка страницы
  landing/site/tool/tool.js, .css   — анкета и лист (пишутся руками; сборка ставит ?v= по содержимому)

Выход: landing/tool/index.html (английская), landing/<язык>/tool/index.html, landing/site/tool/tool-sheet.js
(тексты листа всех языков: помощнице нужен её язык рядом с языком семьи).
"""
import hashlib
import html
import json
import re
import sys
from pathlib import Path

import style

SRC = Path(__file__).resolve().parent
STRINGS = SRC / "tool"
SITE = "https://www.helperday.app"
PLACEHOLDER = re.compile(r"\{[a-z_]+\}")


def path_of(code):
    return "/tool/" if code == "en" else f"/{code}/tool/"


def fail(msg):
    sys.exit(f"анкета /tool: {msg}")


def version(p):
    return hashlib.sha256(p.read_bytes()).hexdigest()[:12]


def load(langs):
    en = json.loads((STRINGS / "en.json").read_text(encoding="utf-8"))
    out = {}
    for code in langs:
        f = STRINGS / f"{code}.json"
        if not f.exists():
            fail(f"нет {f.name}")
        d = json.loads(f.read_text(encoding="utf-8"))
        for part in en:
            if list(d.get(part, {})) != list(en[part]):
                fail(f"{code}.json, {part}: ключи не как в en.json")
            for k, v in en[part].items():
                mine = d[part][k]
                if set(PLACEHOLDER.findall(v)) != set(PLACEHOLDER.findall(mine)):
                    fail(f"{code}.json, {part}.{k}: подстановки не как в en.json")
                if "—" in mine:
                    fail(f"{code}.json, {part}.{k}: длинное тире (docs/brand/voice.md, правило 12)")
                if part == "page" and '"' in mine:
                    fail(f"{code}.json, page.{k}: прямая кавычка — нужны кавычки языка")
        out[code] = d
    return out


def ldjson(code, page):
    url = SITE + path_of(code)
    data = {"@context": "https://schema.org", "@type": "WebApplication", "name": page["og_title"], "url": url,
            "description": page["description"], "inLanguage": code, "applicationCategory": "LifestyleApplication",
            "operatingSystem": "Any", "isAccessibleForFree": True,
            "offers": {"@type": "Offer", "price": "0", "priceCurrency": "EUR"},
            "publisher": {"@id": f"{SITE}/#organization"}}
    return json.dumps(data, ensure_ascii=False).replace("</", "<\\/")


def build(root, langs, site_strings):
    """langs — [(код, самоназвание, og:locale, направление)] из build.py. Возвращает (файлы, адреса для sitemap)."""
    codes = [c for c, _, _, _ in langs]
    data = load(codes)
    assets = root / "landing" / "site" / "tool"
    sheet = "window.TOOL_SHEET=" + json.dumps({c: data[c]["sheet"] for c in codes}, ensure_ascii=False, separators=(",", ":")) + ";\n"
    files = {assets / "tool-sheet.js": sheet}
    sheet_v = hashlib.sha256(sheet.encode("utf-8")).hexdigest()[:12]
    tpl = (SRC / "tool.html").read_text(encoding="utf-8")
    hreflang = "\n".join([f'<link rel="alternate" hreflang="{c}" href="{SITE}{path_of(c)}">' for c in codes] +
                         [f'<link rel="alternate" hreflang="x-default" href="{SITE}/tool/">'])
    langs_list = ", ".join(n for _, n, _, _ in langs)
    urls = []
    for code, name, og_locale, direction in langs:
        page, ui = data[code]["page"], data[code]["ui"]
        switch = "".join(
            f'<li><a href="{"/tool/?lang=en" if c == "en" else path_of(c)}" hreflang="{c}" lang="{c}"{" aria-current=" + chr(34) + "page" + chr(34) if c == code else ""}>{n}</a></li>'
            for c, n, _, _ in langs)
        values = {
            "lang": code, "dir_attr": ' dir="rtl"' if direction == "rtl" else "", "url": SITE + path_of(code),
            "hreflang": hreflang, "og_locale": og_locale, "ldjson": ldjson(code, page),
            "og_image": f"{SITE}/site/og.jpg" if code == "ru" else f"{SITE}/site/og-en.jpg",
            "home": "/?lang=en" if code == "en" else f"/{code}/", "switcher": switch, "lang_name": name,
            "lang_label": html.escape(site_strings[code]["language"]), "langs_list": langs_list,
            "ui_json": json.dumps(ui, ensure_ascii=False).replace("</", "<\\/"),
            "tokens_css": style.TOKENS, "theme_color": style.hex_of("cherry"),
            "css_v": version(assets / "tool.css"), "js_v": version(assets / "tool.js"), "sheet_v": sheet_v,
        }
        for k, v in page.items():
            values.setdefault(k, html.escape(v, quote=False))

        def sub(m):
            if m.group(1) not in values:
                fail(f"{code}: в шаблоне {{{{{m.group(1)}}}}} без значения")
            return values[m.group(1)]

        target = root / "landing" / ("tool" if code == "en" else f"{code}/tool") / "index.html"
        files[target] = re.sub(r"\{\{([a-z_0-9]+)\}\}", sub, tpl)
        alts = "".join(f'<xhtml:link rel="alternate" hreflang="{c}" href="{SITE}{path_of(c)}"/>' for c in codes)
        alts += f'<xhtml:link rel="alternate" hreflang="x-default" href="{SITE}/tool/"/>'
        urls.append(f"  <url><loc>{SITE}{path_of(code)}</loc>{alts}</url>")
    return files, urls
