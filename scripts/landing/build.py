#!/usr/bin/env python3
"""Лендинг на всех языках приложения из одного шаблона.

  python3 scripts/landing/build.py          # пересобрать landing/index.html, landing/<язык>/index.html и sitemap.xml
  python3 scripts/landing/build.py --partial  # без языков, для которых ещё нет strings/<язык>.json
  python3 scripts/landing/build.py --check  # собранное совпадает с файлами (check.sh: правили страницу руками — упадёт)

Разметка — scripts/landing/template.html ({{sNN}} — строки, {{lang}} и др. — язык), тексты — strings/<язык>.json
(ключи как в en.json; голос — docs/brand/voice.md и словари docs/brand/glossary фронта).
Английская страница на /, остальные на /<язык>/. Порядок языков — LOCALES фронта (src/i18n/locales.ts).
Какой язык открыть на / — решает сервер (internal/handlers/landing.go, siteLangs).
Гайды (/guides/, /ru/guides/) собираются тем же запуском из scripts/landing/guides/*.md — см. guides.py и guides/README.md.
Анкета «Договорённости и первая неделя» (/tool/, /<язык>/tool/) — тоже, из scripts/landing/tool/*.json — см. tool.py.
"""
import html
import json
import re
import sys
from pathlib import Path

import guides
import tool

ROOT = Path(__file__).resolve().parents[2]
SRC = Path(__file__).resolve().parent
SITE = "https://www.helperday.app"

# код, самоназвание в переключателе, og:locale (как у Facebook), направление письма
LANGS = [
    ("en", "English", "en_US", "ltr"),
    ("es", "Español", "es_ES", "ltr"),
    ("ar", "العربية", "ar_AR", "rtl"),
    ("id", "Bahasa Indonesia", "id_ID", "ltr"),
    ("ru", "Русский", "ru_RU", "ltr"),
    ("fil", "Filipino", "tl_PH", "ltr"),
    ("uk", "Українська", "uk_UA", "ltr"),
    ("ne", "नेपाली", "ne_NP", "ltr"),
    ("si", "සිංහල", "si_LK", "ltr"),
    ("el", "Ελληνικά", "el_GR", "ltr"),
]


def path_of(code):
    return "/" if code == "en" else f"/{code}/"


CSS = (
    ".langs{position:relative}"
    ".langs summary{list-style:none;cursor:pointer;display:inline-flex;align-items:center;gap:8px;min-height:44px;"
    "box-sizing:border-box;padding:8px 14px;border:1px solid rgba(250,236,210,0.3);border-radius:999px;color:#FAECD2;"
    "font-size:14px;font-weight:800}"
    ".langs summary::-webkit-details-marker{display:none}"
    ".langs summary:focus-visible{outline:3px solid #D5B272;outline-offset:3px}"
    ".langs[open] summary{background:rgba(250,236,210,0.12)}"
    ".langs[open] .chev{transform:rotate(180deg)}"
    ".langs ul{position:absolute;z-index:20;top:calc(100% + 8px);inset-inline-end:0;margin:0;padding:6px;list-style:none;"
    "min-width:220px;background:#FFF8EE;border:1px solid #EADFC4;border-radius:18px;box-shadow:0 18px 40px rgba(20,4,10,0.28)}"
    ".langs a{display:flex;align-items:center;gap:10px;min-height:44px;padding:0 14px;border-radius:12px;color:#3A0E1C;"
    "text-decoration:none;font-size:16px;font-weight:700}"
    ".langs a:hover{background:rgba(213,178,114,0.2);color:#3A0E1C}"
    ".langs a[aria-current]{background:rgba(213,178,114,0.32);font-weight:900}"
    ".langs a svg{margin-inline-start:auto}"
    # на телефоне кнопка — код языка: самоназвание с логотипом в одну строку не влезает (375px)
    ".langs .code{display:none}"
    "@media (max-width:640px){.langs .name{display:none}.langs .code{display:inline}}"
    # Арабское письмо связное: разрядка рвёт буквы. Деванагари, сингальское и арабское выше латиницы — заголовкам нужна высота строки.
    ":lang(ar) *{letter-spacing:0 !important}"
    ":lang(ar) h1,:lang(ne) h1,:lang(si) h1{line-height:1.3 !important}"
    ":lang(ar) h2,:lang(ne) h2,:lang(si) h2,:lang(ar) h3,:lang(ne) h3,:lang(si) h3{line-height:1.4 !important}"
)

# Меню языков закрывается по щелчку мимо и по Esc; без скрипта работает как обычный <details>.
SCRIPT = (
    "<script>document.addEventListener('click',function(e){document.querySelectorAll('details.langs[open]').forEach("
    "function(d){if(!d.contains(e.target))d.removeAttribute('open')})});document.addEventListener('keydown',function(e){"
    "var d=document.querySelector('details.langs[open]');if(e.key==='Escape'&&d){d.removeAttribute('open');"
    "d.querySelector('summary').focus()}})</script>\n"
)

GLOBE = ('<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" '
         'stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="9"/>'
         '<path d="M3 12h18M12 3c2.5 2.6 3.8 5.6 3.8 9s-1.3 6.4-3.8 9c-2.5-2.6-3.8-5.6-3.8-9S9.5 5.6 12 3z"/></svg>')
CHEV = ('<svg class="chev" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.6" '
        'stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6 9l6 6 6-6"/></svg>')
CHECK = ('<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="#65132A" stroke-width="2.6" '
         'stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg>')

# Короткое имя языка на кнопке, где самоназвание длинное.
SHORT = {"id": "Indonesia"}


def switcher(cur, label):
    items = []
    for code, name, _, _ in LANGS:
        # английский — / с явным выбором: без ?lang= сервер вернул бы человека на язык браузера
        href = "/?lang=en" if code == "en" else path_of(code)
        if code == cur:
            items.append(f'<li><a href="{href}" hreflang="{code}" lang="{code}" aria-current="page">{name}{CHECK}</a></li>')
        else:
            items.append(f'<li><a href="{href}" hreflang="{code}" lang="{code}">{name}</a></li>')
    name = dict((c, n) for c, n, _, _ in LANGS)[cur]
    return (f'      <details class="langs"><summary aria-label="{label}: {name}">{GLOBE}<span class="name">{SHORT.get(cur, name)}</span><span class="code">{cur.upper()}</span>{CHEV}</summary>'
            f'<ul>{"".join(items)}</ul></details>')


def hreflang():
    links = [f'<link rel="alternate" hreflang="{c}" href="{SITE}{path_of(c)}">' for c, _, _, _ in LANGS]
    links.append(f'<link rel="alternate" hreflang="x-default" href="{SITE}/">')
    return "\n".join(links)


# Блок «Вопросы» на странице: (вопрос, ответ). Разметка FAQPage повторяет его слово в слово — так требует поиск.
FAQ = [("s82", "s83"), ("s84", "s85"), ("s86", "s87"), ("s88", "s89")]


def plain(fragment):
    """Текст строки без разметки: &nbsp; и другие сущности — символами, теги — прочь."""
    return html.unescape(re.sub(r"<[^>]+>", "", fragment))


def ldjson(code, strings):
    url = SITE + path_of(code)
    description = strings["s02"]
    data = {"@context": "https://schema.org", "@graph": [
        {"@type": "Organization", "@id": f"{SITE}/#organization", "name": "Helper's Day", "url": f"{SITE}/",
         "logo": f"{SITE}/app/site-icon.png", "email": "support@helperday.app"},
        {"@type": "WebSite", "@id": f"{SITE}/#website", "name": "Helper's Day", "alternateName": "helperday.app",
         "url": f"{SITE}/", "inLanguage": [c for c, _, _, _ in LANGS], "publisher": {"@id": f"{SITE}/#organization"}},
        {"@type": "WebApplication", "@id": f"{url}#app", "name": "Helper's Day", "url": url,
         "description": html.unescape(description), "image": og_image(code),
         "applicationCategory": "LifestyleApplication", "operatingSystem": "Any",
         "browserRequirements": "Requires JavaScript", "inLanguage": code, "publisher": {"@id": f"{SITE}/#organization"}},
        {"@type": "FAQPage", "@id": f"{url}#faq", "url": url, "inLanguage": code,
         "mainEntity": [{"@type": "Question", "name": plain(strings[q]),
                         "acceptedAnswer": {"@type": "Answer", "text": plain(strings[a])}} for q, a in FAQ]},
    ]}
    return json.dumps(data, ensure_ascii=False).replace("</", "<\\/")


def og_image(code):
    return f"{SITE}/site/og.jpg" if code == "ru" else f"{SITE}/site/og-en.jpg"


# Справа налево: телефон в шапке отражаем, как его рисует приложение на арабском.
RTL = [
    ("left: 24px; top: 58px;", "right: 24px; top: 58px;"),
    ("right: 14px; top: 44px;", "left: 14px; top: 44px;"),
    ("text-align: right", "text-align: left"),
    ("margin-right: 6px", "margin-left: 6px"),
    ("padding: 7px 12px 7px 10px", "padding: 7px 10px 7px 12px"),
    ('aria-hidden="true"><path d="M5 12h13M13 6l6 6-6 6"/>', 'aria-hidden="true" style="transform: scaleX(-1)"><path d="M5 12h13M13 6l6 6-6 6"/>'),
]


# Ссылка на гайды (scripts/landing/guides.py) — на языках, где они есть: в шапке и в подвале.
# Ссылка на гайды — на языках, где есть хоть одна статья (scripts/landing/guides/<id>.<язык>.md).
GUIDE_LANGS = {g["lang"] for g in guides.load()}


def guides_links(code):
    if code not in GUIDE_LANGS:
        return "", ""
    href, label = guides.index_path(code), guides.UI[code]["guides"]
    return (f'      <a href="{href}" class="tap wide-only" style="color: #FAECD2; text-decoration: none">{label}</a>\n',
            f'      <a class="tap" href="{href}">{label}</a>\n')


def render(code, og_locale, direction, strings):
    tpl = (SRC / "template.html").read_text(encoding="utf-8")
    values = {
        "lang": code,
        "dir_attr": ' dir="rtl"' if direction == "rtl" else "",
        "url": SITE + path_of(code),
        "hreflang": hreflang(),
        "og_image": og_image(code),
        "og_locale": og_locale,
        "ldjson": ldjson(code, strings),
        "switcher": switcher(code, strings["language"]),
        "extra_css": CSS + "\n",
        "script": SCRIPT + guides.UTM_SCRIPT,
    }
    values["guides_nav"], values["guides_footer"] = guides_links(code)
    for k, v in strings.items():
        if '"' in v:
            sys.exit(f"{code}.json {k}: прямая кавычка в тексте — нужны кавычки языка")
        values.setdefault(k, v)

    def sub(m):
        if m.group(1) not in values:
            sys.exit(f"{code}: нет строки {m.group(1)}")
        return values[m.group(1)]

    out = re.sub(r"\{\{([a-z_0-9]+)\}\}", sub, tpl)
    if direction == "rtl":
        for a, b in RTL:
            if a not in out:
                sys.exit(f"RTL: в шаблоне нет «{a}»")
            out = out.replace(a, b)
    return out


def sitemap(current, guide_urls):
    landing = []
    for code, _, _, _ in LANGS:
        alts = "".join(f'<xhtml:link rel="alternate" hreflang="{c}" href="{SITE}{path_of(c)}"/>' for c, _, _, _ in LANGS)
        alts += f'<xhtml:link rel="alternate" hreflang="x-default" href="{SITE}/"/>'
        landing.append(f"  <url><loc>{SITE}{path_of(code)}</loc>{alts}</url>")
    codes = "|".join(c for c, _, _, _ in LANGS)
    lines = [l for l in current.split("\n") if not re.match(rf"  <url><loc>{re.escape(SITE)}/(({codes})/)?(guides/.*|tool/)?</loc>", l)]
    i = next(n for n, l in enumerate(lines) if l.startswith("  <url>"))
    end = lines.index("</urlset>")
    return "\n".join(lines[:i] + landing + lines[i:end] + guide_urls + lines[end:])


def main():
    check = "--check" in sys.argv
    en = json.loads((SRC / "strings" / "en.json").read_text(encoding="utf-8"))
    files = {}
    site_strings = {}
    for code, _, og_locale, direction in LANGS:
        src = SRC / "strings" / f"{code}.json"
        if not src.exists():
            if "--partial" in sys.argv:  # пока перевод не готов: собрать остальные
                continue
            sys.exit(f"нет {src.relative_to(ROOT)}")
        strings = json.loads(src.read_text(encoding="utf-8"))
        if list(strings) != list(en):
            sys.exit(f"{code}.json: ключи не как в en.json")
        site_strings[code] = strings
        target = ROOT / "landing" / ("index.html" if code == "en" else f"{code}/index.html")
        files[target] = render(code, og_locale, direction, strings)
    guide_files, guide_urls, orphans = guides.build(ROOT)
    files.update(guide_files)
    tool_langs = [l for l in LANGS if l[0] in site_strings and
                  ("--partial" not in sys.argv or (SRC / "tool" / f"{l[0]}.json").exists())]
    tool_files, tool_urls = tool.build(ROOT, tool_langs, site_strings)
    files.update(tool_files)
    sm = ROOT / "landing" / "sitemap.xml"
    files[sm] = sitemap(sm.read_text(encoding="utf-8"), guide_urls + tool_urls)

    stale = [p for p, body in files.items() if not p.exists() or p.read_text(encoding="utf-8") != body]
    if check:
        if stale or orphans:
            stale += orphans
            sys.exit("лендинг не совпадает с шаблоном, пересоберите: python3 scripts/landing/build.py\n  "
                     + "\n  ".join(str(p.relative_to(ROOT)) for p in stale))
        return
    for p in stale:
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(files[p], encoding="utf-8")
        print("✓", p.relative_to(ROOT))
    for p in orphans:  # статью убрали или переименовали: старой страницы быть не должно
        p.unlink()
        p.parent.rmdir()
        print("✗", p.relative_to(ROOT))


if __name__ == "__main__":
    main()
