"""Гайды сайта: статьи из Markdown в scripts/landing/guides/<id>.<язык>.md → landing/guides/… и landing/ru/guides/….

Собирает build.py вместе с лендингом (python3 scripts/landing/build.py). Как писать статью — guides/README.md.

Английские статьи на /guides/<slug>/, русские на /ru/guides/<slug>/, списки на /guides/ и /ru/guides/.
Пара статей на двух языках — одинаковый id: между ними hreflang, x-default — английская.
"""
import datetime
import html
import json
import re
import sys
from pathlib import Path

SRC = Path(__file__).resolve().parent / "guides"
SITE = "https://www.helperday.app"
LANGS = ("en", "id", "ru", "fil", "ne")  # порядок в hreflang и sitemap (как на лендинге); x-default — английская
LANG_NAME = {"en": "English", "id": "Bahasa Indonesia", "ru": "Русский", "fil": "Filipino", "ne": "नेपाली"}

UI = {
    "en": {
        "home": "Home", "home_href": "/?lang=en", "guides": "Guides", "nav": "Sections",
        "open_app": "Open the app", "try": "Try it free", "do_in_app": "Do this in the app",
        "short": "Short answer", "faq": "Questions", "related": "Read next", "breadcrumbs": "Breadcrumbs",
        "updated": "Updated", "min": "min read", "docs": "Documents",
        "privacy": "Privacy", "terms": "Terms", "support": "Support",
        "cta_title": "Write it down once. Your helper takes it from there.",
        "cta_text": "Helper's Day turns your routines, recipes and cleaning into a plan for each day. "
                    "It’s free, and your helper doesn’t need to install anything.",
        "index_title": "Guides for running a home with a helper | Helper's Day",
        "index_h1": "Guides for running a home with a helper",
        "index_lead": "Practical templates and checklists for families with a nanny, housekeeper or cook: "
                      "house rules, weekly schedules, meal plans and daily routines.",
        "index_desc": "Templates and checklists for families with a nanny, housekeeper or cook: house rules, "
                      "weekly cleaning schedule, meal plan and the nanny’s daily routine.",
        "months": "January February March April May June July August September October November December".split(),
        "date": "{m} {d}, {y}", "also": "Also in",
    },
    "ru": {
        "home": "Главная", "home_href": "/ru/", "guides": "Гайды", "nav": "Разделы",
        "open_app": "Открыть приложение", "try": "Попробовать бесплатно", "do_in_app": "Сделать это в приложении",
        "short": "Коротко", "faq": "Частые вопросы", "related": "Читайте также", "breadcrumbs": "Навигация",
        "updated": "Обновлено", "min": "мин чтения", "docs": "Документы",
        "privacy": "Конфиденциальность", "terms": "Условия", "support": "Поддержка",
        "cta_title": "Запишите один раз, а помощник дальше сам",
        "cta_text": "Helper's Day собирает распорядок, рецепты и уборку в план на каждый день. "
                    "Это бесплатно, а помощнику ничего не нужно устанавливать.",
        "index_title": "Гайды: как вести дом с помощником | Helper's Day",
        "index_h1": "Гайды: как вести дом с помощником",
        "index_lead": "Шаблоны и чек-листы для семей с няней, домработницей или поваром: договорённости, "
                      "график уборки, меню на неделю и распорядок дня.",
        "index_desc": "Шаблоны и чек-листы для семей с няней, домработницей или поваром: правила дома, "
                      "график уборки по дням, меню на неделю и распорядок дня няни.",
        "months": "января февраля марта апреля мая июня июля августа сентября октября ноября декабря".split(),
        "date": "{d} {m} {y}", "also": "Есть на языках",
    },
    # Языки помощниц (Филиппины, Индонезия, Непал): гайды здесь в первую очередь для них самих.
    "fil": {
        "home": "Home", "home_href": "/fil/", "guides": "Mga gabay", "nav": "Mga seksyon",
        "open_app": "Buksan ang app", "try": "Buksan ang Helper's Day", "do_in_app": "Gawin ito sa app",
        "short": "Sa madaling salita", "faq": "Mga tanong", "related": "Basahin din", "breadcrumbs": "Nabigasyon",
        "updated": "Na-update", "min": "minutong basa", "docs": "Mga dokumento",
        "privacy": "Privacy", "terms": "Terms", "support": "Support",
        "cta_title": "Makikita ng buong team ng bahay ang plano ng bawat araw",
        "cta_text": "Pinagsasama ng Helper's Day ang mga gawain, recipe at paglilinis sa isang plano para sa bawat araw. "
                    "Walang kailangang i-install.",
        "index_title": "Mga gabay para sa mga helper at pamilya | Helper's Day",
        "index_h1": "Mga gabay para sa mga helper at pamilya",
        "index_lead": "Mga praktikal na gabay para sa trabaho sa bahay: ang plano ng araw, mga day off, "
                      "at kung paano magsimula sa Helper's Day.",
        "index_desc": "Mga praktikal na gabay para sa mga helper at pamilya: malinaw na plano ng araw, mga day off "
                      "at kung paano magsimula sa Helper's Day.",
        "months": "Enero Pebrero Marso Abril Mayo Hunyo Hulyo Agosto Setyembre Oktubre Nobyembre Disyembre".split(),
        "date": "{m} {d}, {y}", "also": "Basahin sa ibang wika",
    },
    "id": {
        "home": "Beranda", "home_href": "/id/", "guides": "Panduan", "nav": "Bagian",
        "open_app": "Buka aplikasi", "try": "Buka Helper's Day", "do_in_app": "Lakukan ini di aplikasi",
        "short": "Singkatnya", "faq": "Pertanyaan umum", "related": "Baca juga", "breadcrumbs": "Navigasi",
        "updated": "Diperbarui", "min": "menit baca", "docs": "Dokumen",
        "privacy": "Privasi", "terms": "Ketentuan", "support": "Bantuan",
        "cta_title": "Seluruh tim rumah bisa melihat rencana setiap hari",
        "cta_text": "Helper's Day menyusun tugas, resep, dan bersih-bersih menjadi rencana untuk setiap hari. "
                    "Tidak perlu memasang apa pun.",
        "index_title": "Panduan untuk asisten dan keluarga | Helper's Day",
        "index_h1": "Panduan untuk asisten rumah tangga dan keluarga",
        "index_lead": "Panduan praktis untuk bekerja di rumah: rencana hari ini, hari libur, "
                      "dan cara mulai memakai Helper's Day.",
        "index_desc": "Panduan praktis untuk asisten rumah tangga dan keluarga: rencana harian yang jelas, hari libur, "
                      "dan cara mulai memakai Helper's Day.",
        "months": "Januari Februari Maret April Mei Juni Juli Agustus September Oktober November Desember".split(),
        "date": "{d} {m} {y}", "also": "Baca dalam bahasa lain",
    },
    "ne": {
        "home": "मुख्य पेज", "home_href": "/ne/", "guides": "गाइडहरू", "nav": "खण्डहरू",
        "open_app": "एप खोल्नुहोस्", "try": "Helper's Day खोल्नुहोस्", "do_in_app": "एपमा यो गर्नुहोस्",
        "short": "छोटकरीमा", "faq": "धेरै सोधिने प्रश्न", "related": "यो पनि पढ्नुहोस्", "breadcrumbs": "नेभिगेसन",
        "updated": "अपडेट गरिएको", "min": "मिनेट पढ्ने", "docs": "कागजात",
        "privacy": "गोपनीयता", "terms": "सर्त", "support": "सहायता",
        "cta_title": "घरको पूरै टोलीले हरेक दिनको योजना देख्छ",
        "cta_text": "Helper's Day ले काम, रेसिपी र सरसफाइलाई हरेक दिनको योजनामा मिलाउँछ। "
                    "केही पनि इन्स्टल गर्नु पर्दैन।",
        "index_title": "सहयोगी र परिवारका लागि गाइडहरू | Helper's Day",
        "index_h1": "सहयोगी र परिवारका लागि गाइडहरू",
        "index_lead": "घरको कामका लागि काम लाग्ने गाइड: दिनको योजना, बिदा, र Helper's Day कसरी सुरु गर्ने।",
        "index_desc": "सहयोगी र परिवारका लागि काम लाग्ने गाइड: दिनको स्पष्ट योजना, बिदा, र Helper's Day "
                      "कसरी सुरु गर्ने।",
        "months": "जनवरी फेब्रुअरी मार्च अप्रिल मे जुन जुलाई अगस्ट सेप्टेम्बर अक्टोबर नोभेम्बर डिसेम्बर".split(),
        "date": "{m} {d}, {y}", "also": "अन्य भाषामा",
    },
}
OG_LOCALE = {"en": "en_US", "ru": "ru_RU", "fil": "tl_PH", "id": "id_ID", "ne": "ne_NP"}
# \w в Python не считает буквами огласовки деванагари (ा ि े ्): без них слова рвутся
WORD = r"[\w\u0900-\u097F]+"

# Метки рекламы (utm_*) из адреса страницы — в ссылки на приложение (/app/?lang=…), чтобы не терялись на первом
# клике. Без cookie и без сторонних скриптов: только переписывает href. Общий для лендинга (build.py) и гайдов.
UTM_SCRIPT = (
    "<script>(function(){var q=new URLSearchParams(location.search),p=[];"
    "['utm_source','utm_medium','utm_campaign','utm_content','utm_term'].forEach(function(k){var v=q.get(k);"
    "if(v)p.push(k+'='+encodeURIComponent(v))});if(!p.length)return;"
    "document.querySelectorAll('a[href^=\"/app/?\"]').forEach(function(a){a.setAttribute('href',a.getAttribute('href')+'&'+p.join('&'))})"
    "})()</script>\n"
)
REQUIRED = ("id", "lang", "slug", "title", "seo_title", "description", "keyword", "card", "published", "updated")


def fail(msg):
    sys.exit(f"гайды: {msg}")


def index_path(lang):
    return "/guides/" if lang == "en" else f"/{lang}/guides/"


def guide_path(g):
    return index_path(g["lang"]) + g["slug"] + "/"


def app_href(lang):
    return f"/app/?lang={lang}"


# ── Markdown (небольшое подмножество, см. guides/README.md) ─────────────────────────────────────────────


def smart_quotes(text, lang):
    """Прямые кавычки → кавычки языка, апостроф → ’ (как на лендинге)."""
    text = text.replace("Helper's Day", "\x01")  # название пишется с прямым апострофом, как на лендинге
    text = re.sub(r"(?<=\w)'|'(?=\w)", "’", text)
    opn, cls = ("«", "»") if lang == "ru" else ("“", "”")
    out, open_ = [], False
    for ch in text:
        if ch == '"':
            out.append(cls if open_ else opn)
            open_ = not open_
        else:
            out.append(ch)
    return "".join(out).replace("\x01", "Helper's Day")


def inline(text, lang):
    links = []

    def keep_link(m):
        links.append((m.group(1), m.group(2)))
        return f"\x00{len(links) - 1}\x00"

    text = re.sub(r"\[([^\]]+)\]\(([^)\s]+)\)", keep_link, text)
    text = html.escape(smart_quotes(text, lang), quote=False)
    text = re.sub(r"\*\*(.+?)\*\*", r"<strong>\1</strong>", text)
    text = re.sub(r"(?<![\w*])\*(?!\s)(.+?)(?<!\s)\*(?![\w*])", r"<em>\1</em>", text)

    def put_link(m):
        label, url = links[int(m.group(1))]
        label = html.escape(smart_quotes(label, lang), quote=False)
        label = re.sub(r"\*\*(.+?)\*\*", r"<strong>\1</strong>", label)
        ext = url.startswith("http") and not url.startswith(SITE)
        attrs = ' rel="noopener" target="_blank"' if ext else ""
        return f'<a href="{html.escape(url)}"{attrs}>{label}</a>'

    return re.sub(r"\x00(\d+)\x00", put_link, text)


def plain(fragment):
    return html.unescape(re.sub(r"<[^>]+>", "", fragment))


def anchor(text):
    s = re.sub(r"[^\w\u0900-\u097F\s-]", "", plain(text).lower(), flags=re.U).strip()
    return re.sub(r"[\s_]+", "-", s)[:60].strip("-")


CHECK_SVG = ('<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" '
             'stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3.5" y="3.5" width="17" '
             'height="17" rx="5"/></svg>')


def blocks(lines, lang, ctx):
    """Строки Markdown → HTML. ctx собирает FAQ для разметки."""
    out, i = [], 0
    while i < len(lines):
        line = lines[i]
        s = line.strip()
        if not s:
            i += 1
            continue
        m = re.match(r"^:::(\w+)\s*(.*)$", s)
        if m:
            kind, arg = m.group(1), m.group(2).strip()
            j = i + 1
            while j < len(lines) and lines[j].strip() != ":::":
                j += 1
            if j == len(lines):
                fail(f"{ctx['file']}: блок :::{kind} не закрыт")
            out.append(container(kind, arg, lines[i + 1:j], lang, ctx))
            i = j + 1
            continue
        if s.startswith("#"):
            m = re.match(r"^(#{2,3})\s+(.+)$", s)
            if not m:
                fail(f"{ctx['file']}: заголовок «{s}» — только ## и ### (# — заголовок статьи из title)")
            lvl, text = len(m.group(1)), inline(m.group(2), lang)
            out.append(f'<h{lvl} id="{anchor(text)}">{text}</h{lvl}>')
            i += 1
            continue
        if s.startswith("|"):
            rows = []
            while i < len(lines) and lines[i].strip().startswith("|"):
                rows.append([c.strip() for c in lines[i].strip().strip("|").split("|")])
                i += 1
            if len(rows) < 2 or not all(re.fullmatch(r":?-{3,}:?", c) for c in rows[1]):
                fail(f"{ctx['file']}: таблица без строки |---|")
            head = "".join(f"<th scope=\"col\">{inline(c, lang)}</th>" for c in rows[0])
            body = "".join("<tr>" + "".join(f"<td>{inline(c, lang)}</td>" for c in r) + "</tr>" for r in rows[2:])
            out.append(f'<div class="table"><table><thead><tr>{head}</tr></thead><tbody>{body}</tbody></table></div>')
            continue
        m = re.match(r"^(-|\d+\.)\s+", s)
        if m:
            ordered = m.group(1) != "-"
            items = []
            while i < len(lines):
                s2 = lines[i].strip()
                m2 = re.match(r"^(-|\d+\.)\s+(.*)$", s2)
                if m2 and (m2.group(1) != "-") == ordered:
                    items.append(m2.group(2))
                elif s2 and lines[i].startswith("  ") and items:
                    items[-1] += " " + s2
                else:
                    break
                i += 1
            if ordered:
                out.append("<ol>" + "".join(f"<li>{inline(t, lang)}</li>" for t in items) + "</ol>")
            elif all(t.startswith("[ ] ") for t in items):
                out.append('<ul class="check">' + "".join(
                    f"<li>{CHECK_SVG}<span>{inline(t[4:], lang)}</span></li>" for t in items) + "</ul>")
            else:
                out.append("<ul>" + "".join(f"<li>{inline(t, lang)}</li>" for t in items) + "</ul>")
            continue
        para = []
        while i < len(lines) and lines[i].strip() and not re.match(r"^(#|\||-\s|\d+\.\s|:::)", lines[i].strip()):
            para.append(lines[i].strip())
            i += 1
        out.append(f"<p>{inline(' '.join(para), lang)}</p>")
    return "\n".join(out)


def container(kind, arg, lines, lang, ctx):
    ui = UI[lang]
    if kind == "short":
        return f'<aside class="short" aria-label="{ui["short"]}"><p class="label">{ui["short"]}</p>{blocks(lines, lang, ctx)}</aside>'
    if kind == "template":
        title = f'<p class="label">{inline(arg, lang)}</p>' if arg else ""
        return f'<div class="template">{title}{blocks(lines, lang, ctx)}</div>'
    if kind == "app":
        href = arg or app_href(lang)
        if not href.startswith("/app/"):
            fail(f"{ctx['file']}: :::app ведёт не в приложение: {href}")
        return (f'<aside class="app"><img src="/app/site-icon.png?v=2" alt="" width="44" height="44" loading="lazy">'
                f'<div>{blocks(lines, lang, ctx)}<a class="btn" href="{html.escape(href)}">{ui["do_in_app"]}</a></div></aside>')
    if kind == "faq":
        qa, cur = [], None
        for ln in lines:
            m = re.match(r"^###\s+(.+)$", ln.strip())
            if m:
                cur = [m.group(1), []]
                qa.append(cur)
            elif cur:
                cur[1].append(ln)
            elif ln.strip():
                fail(f"{ctx['file']}: в :::faq текст до первого вопроса ###")
        if not 3 <= len(qa) <= 8:
            fail(f"{ctx['file']}: в :::faq {len(qa)} вопросов, нужно 3–8")
        items = []
        for q, a in qa:
            qh, ah = inline(q, lang), blocks(a, lang, ctx)
            answer = " ".join(plain(re.sub(r"</(p|li)>", " ", ah)).split())
            ctx["faq"].append((plain(qh), answer))
            items.append(f'<div class="qa"><h3>{qh}</h3>{ah}</div>')
        return f'<section class="faq" id="faq"><h2>{ui["faq"]}</h2>{"".join(items)}</section>'
    fail(f"{ctx['file']}: неизвестный блок :::{kind}")


# ── Чтение статей ───────────────────────────────────────────────────────────────────────────────────────


def read_guide(path):
    text = path.read_text(encoding="utf-8")
    m = re.match(r"^---\n(.*?)\n---\n(.*)$", text, re.S)
    if not m:
        fail(f"{path.name}: нет шапки между строками ---")
    meta = {}
    for ln in m.group(1).split("\n"):
        if ln.strip():
            k, _, v = ln.partition(":")
            meta[k.strip()] = v.strip()
    for k in REQUIRED:
        if not meta.get(k):
            fail(f"{path.name}: в шапке нет {k}")
    if path.name != f"{meta['id']}.{meta['lang']}.md":
        fail(f"{path.name}: файл должен называться {meta['id']}.{meta['lang']}.md")
    if meta["lang"] not in LANGS:
        fail(f"{path.name}: язык {meta['lang']} — только {', '.join(LANGS)}")
    if not re.fullmatch(r"[a-z0-9]+(-[a-z0-9]+)*", meta["slug"]):
        fail(f"{path.name}: slug — латиница, цифры и дефисы")
    if "—" in text:
        fail(f"{path.name}: длинное тире (docs/brand/voice.md, правило 12) — точка, запятая или двоеточие")
    if len(meta["seo_title"]) > 60:
        fail(f"{path.name}: seo_title длиннее 60 знаков ({len(meta['seo_title'])})")
    if not 70 <= len(meta["description"]) <= 160:
        fail(f"{path.name}: description {len(meta['description'])} знаков, нужно 70–160")
    for k in ("published", "updated"):
        datetime.date.fromisoformat(meta[k])
    meta["related"] = [r.strip() for r in meta.get("related", "").split(",") if r.strip()]
    meta["queries"] = [q.strip() for q in meta.get("queries", "").split(",") if q.strip()]
    meta["body"] = m.group(2)
    meta["file"] = path.name
    return meta


def load():
    guides = [read_guide(p) for p in sorted(SRC.glob("*.md")) if p.name != "README.md"]
    seen = {}
    for g in guides:
        key = (g["lang"], g["slug"])
        if key in seen:
            fail(f"{g['file']} и {seen[key]}: один адрес")
        seen[key] = g["file"]
    ids = {g["id"] for g in guides}
    for g in guides:
        for r in g["related"]:
            if r not in ids:
                fail(f"{g['file']}: в related нет статьи {r}")
    order = lambda g: (g.get("order", "99").zfill(3), g["id"])  # noqa: E731
    return sorted(guides, key=order)


# ── Страницы ────────────────────────────────────────────────────────────────────────────────────────────


def fmt_date(d, lang):
    d = datetime.date.fromisoformat(d)
    month = UI[lang]["months"][d.month - 1]
    return UI[lang]["date"].format(m=month, d=d.day, y=d.year)


def og_image(g):
    p = Path(__file__).resolve().parents[2] / "landing" / "site" / "guides" / f"{g['id']}-{g['lang']}.jpg"
    if p.exists():
        return f"{SITE}/site/guides/{p.name}"
    return f"{SITE}/site/og.jpg" if g["lang"] == "ru" else f"{SITE}/site/og-en.jpg"


def alternates(by_lang):
    """hreflang: языковые версии одной страницы и x-default (английская, если есть)."""
    links = [f'<link rel="alternate" hreflang="{l}" href="{SITE}{by_lang[l]}">' for l in LANGS if l in by_lang]
    default = by_lang.get("en") or next(iter(by_lang.values()))
    links.append(f'<link rel="alternate" hreflang="x-default" href="{SITE}{default}">')
    return "\n".join(links)


def ld(data):
    return json.dumps({"@context": "https://schema.org", "@graph": data}, ensure_ascii=False).replace("</", "<\\/")


ORG = {"@type": "Organization", "@id": f"{SITE}/#organization", "name": "Helper's Day", "url": f"{SITE}/",
       "logo": {"@type": "ImageObject", "url": f"{SITE}/app/site-icon.png"}}


# Приложение, о котором статьи: для поиска и ИИ-ассистентов — что это, для кого и сколько стоит.
APP = {"@type": "WebApplication", "@id": f"{SITE}/#app", "name": "Helper's Day", "url": f"{SITE}/",
       "applicationCategory": "LifestyleApplication", "operatingSystem": "Any",
       "offers": {"@type": "Offer", "price": "0", "priceCurrency": "USD"}}


def crumbs_ld(url, items):
    return {"@type": "BreadcrumbList", "@id": f"{url}#breadcrumbs", "itemListElement": [
        {"@type": "ListItem", "position": n + 1, "name": name, "item": SITE + href} for n, (name, href) in enumerate(items)]}


def crumbs_html(lang, items):
    ui = UI[lang]
    parts = []
    for n, (name, href) in enumerate(items):
        if n == len(items) - 1:
            parts.append(f'<li><span aria-current="page">{html.escape(name)}</span></li>')
        else:
            parts.append(f'<li><a href="{href}">{html.escape(name)}</a></li>')
    return f'<nav class="crumbs" aria-label="{ui["breadcrumbs"]}"><ol>{"".join(parts)}</ol></nav>'


def page(tpl, lang, values):
    ui = UI[lang]
    base = {
        "lang": lang, "og_locale": OG_LOCALE[lang], "home_href": ui["home_href"], "nav": ui["nav"],
        "guides": ui["guides"], "guides_href": index_path(lang), "open_app": ui["open_app"], "app_href": app_href(lang),
        "docs": ui["docs"], "privacy": ui["privacy"], "terms": ui["terms"], "support": ui["support"],
        "cta_title": ui["cta_title"], "cta_text": ui["cta_text"], "try": ui["try"], "script": UTM_SCRIPT,
    }
    base.update(values)

    def sub(m):
        if m.group(1) not in base:
            fail(f"в шаблоне {{{{{m.group(1)}}}}} без значения")
        return base[m.group(1)]

    return re.sub(r"\{\{([a-z_0-9]+)\}\}", sub, tpl)


def other_lang(lang, by_lang):
    """Язык для ссылки в шапке: с английского — на русский (или первый другой), с остальных — на английский."""
    others = [l for l in LANGS if l in by_lang and l != lang]
    if not others:
        return None
    prefer = "ru" if lang == "en" else "en"
    return prefer if prefer in others else others[0]


def lang_link(lang, by_lang):
    o = other_lang(lang, by_lang)
    if not o:
        return ""
    return (f'<a href="{by_lang[o]}" hreflang="{o}" lang="{o}" '
            f'class="tap wide-only" style="color: #FAECD2; text-decoration: none">{LANG_NAME[o]}</a>')


def also_in(lang, by_lang):
    """Строка «Есть на языках: …» — когда версий больше двух (статью пересылают подруге на её языке)."""
    others = [l for l in LANGS if l in by_lang and l != lang]
    if len(others) < 2:
        return ""
    links = " · ".join(f'<a href="{by_lang[l]}" hreflang="{l}" lang="{l}">{LANG_NAME[l]}</a>' for l in others)
    return f' · {UI[lang]["also"]}: {links}'


def card(g):
    words = len(re.findall(WORD, plain(g["html"])))
    mins = max(1, round(words / 200))
    return (f'<a class="card" href="{guide_path(g)}"><span class="h">{html.escape(g["title"])}</span>'
            f'<span class="t">{html.escape(g["card"])}</span><span class="m">{mins} {UI[g["lang"]]["min"]}</span></a>')


def render_guide(tpl, g, versions, guides):
    lang, ui = g["lang"], UI[g["lang"]]
    url = SITE + guide_path(g)
    by_lang = {x["lang"]: guide_path(x) for x in versions}
    items = [(ui["home"], ui["home_href"]), (ui["guides"], index_path(lang)), (g["title"], guide_path(g))]
    same = [x for x in guides if x["lang"] == lang and x["id"] != g["id"]]
    rel = [x for r in g["related"] for x in same if x["id"] == r] or same
    rel = rel[:3]
    image = og_image(g)
    data = [
        ORG,
        {"@type": "Article", "@id": f"{url}#article", "headline": g["title"], "description": g["description"],
         "image": image, "inLanguage": lang, "datePublished": g["published"], "dateModified": g["updated"],
         "author": {"@id": f"{SITE}/#organization"}, "publisher": {"@id": f"{SITE}/#organization"},
         "mainEntityOfPage": url, "keywords": ", ".join([g["keyword"]] + g["queries"]),
         # no_price: yes — без цены в разметке (решение владелицы 05.12.2026: про деньги пишем как можно меньше)
         "about": {k: v for k, v in APP.items() if k != "offers"} if g.get("no_price") == "yes" else APP},
        crumbs_ld(url, items),
    ]
    if g["faq"]:
        data.append({"@type": "FAQPage", "@id": f"{url}#faq", "url": url, "inLanguage": lang, "mainEntity": [
            {"@type": "Question", "name": q, "acceptedAnswer": {"@type": "Answer", "text": a}} for q, a in g["faq"]]})
    related = ""
    if rel:
        related = (f'<section class="related"><h2>{ui["related"]}</h2><div class="cards">'
                   + "".join(card(x) for x in rel) + "</div></section>")
    return page(tpl, lang, {
        "title": html.escape(g["seo_title"]), "description": html.escape(g["description"]), "url": url,
        "hreflang": alternates(by_lang), "og_type": "article", "og_title": html.escape(g["title"]),
        "og_image": image, "ldjson": ld(data), "crumbs": crumbs_html(lang, items), "h1": html.escape(g["title"]),
        "meta": f'{ui["updated"]} <time datetime="{g["updated"]}">{fmt_date(g["updated"], lang)}</time>'
                + also_in(lang, by_lang),
        "lang_link": lang_link(lang, by_lang), "body": g["html"], "related": related,
        # своя финальная плашка у статьи (например, для помощниц, а не для семьи)
        "cta_title": html.escape(g.get("cta_title") or ui["cta_title"], quote=False),
        "cta_text": html.escape(g.get("cta_text") or ui["cta_text"], quote=False),
        "try": html.escape(g.get("cta_button") or ui["try"], quote=False),
    })


def render_index(tpl, lang, guides, langs_present):
    ui = UI[lang]
    url = SITE + index_path(lang)
    items = [(ui["home"], ui["home_href"]), (ui["guides"], index_path(lang))]
    mine = [g for g in guides if g["lang"] == lang]
    data = [ORG, crumbs_ld(url, items),
            {"@type": "CollectionPage", "@id": f"{url}#page", "url": url, "name": ui["index_h1"], "inLanguage": lang,
             "description": ui["index_desc"], "publisher": {"@id": f"{SITE}/#organization"},
             "hasPart": [{"@type": "Article", "@id": f"{SITE}{guide_path(g)}#article", "headline": g["title"],
                          "url": SITE + guide_path(g)} for g in mine]}]
    return page(tpl, lang, {
        "title": ui["index_title"], "description": ui["index_desc"], "url": url,
        "hreflang": alternates({l: index_path(l) for l in langs_present}), "og_type": "website",
        "og_title": ui["index_h1"], "og_image": f"{SITE}/site/og.jpg" if lang == "ru" else f"{SITE}/site/og-en.jpg",
        "ldjson": ld(data), "crumbs": crumbs_html(lang, items), "h1": ui["index_h1"],
        "meta": html.escape(ui["index_lead"]),
        "lang_link": lang_link(lang, {l: index_path(l) for l in langs_present}),
        "body": '<div class="cards list">' + "".join(card(g) for g in mine) + "</div>", "related": "",
    })


def build(root):
    """{файл: содержимое} для всех страниц гайдов и строки <url> для sitemap.xml."""
    guides = load()
    tpl = (Path(__file__).resolve().parent / "guide.html").read_text(encoding="utf-8")
    for g in guides:
        ctx = {"file": g["file"], "faq": []}
        g["html"] = blocks(g["body"].split("\n"), g["lang"], ctx)
        g["faq"] = ctx["faq"]
    files, urls = {}, []
    langs_present = [l for l in LANGS if any(g["lang"] == l for g in guides)]
    for lang in langs_present:
        files[root / "landing" / index_path(lang).strip("/") / "index.html"] = render_index(tpl, lang, guides, langs_present)
        urls.append(sitemap_url(index_path(lang), {l: index_path(l) for l in langs_present}))
    for g in guides:
        versions = [x for x in guides if x["id"] == g["id"]]
        files[root / "landing" / guide_path(g).strip("/") / "index.html"] = render_guide(tpl, g, versions, guides)
        by_lang = {x["lang"]: guide_path(x) for x in versions}
        urls.append(sitemap_url(guide_path(g), by_lang, g["updated"]))
    files[root / "landing" / "llms.txt"] = llms_txt(guides)
    # статьи, которых больше нет в guides/: их папки надо убрать
    orphans = []
    for lang in langs_present or LANGS:
        d = root / "landing" / index_path(lang).strip("/")
        if d.is_dir():
            for p in d.glob("*/index.html"):
                if p not in files:
                    orphans.append(p)
    return files, urls, orphans


LLMS_HEAD = """# Helper's Day

> Helper's Day is a free web app for running a home together with a nanny, housekeeper, cook or other helper. \
You write down once how things work in your home (meals from your own recipes, cleaning, the child's routine), \
and every day your helper gets a clear plan for the day. You see what's done without asking.

Facts (December 2026):

- Free, no ads. Works in the browser on phone and desktop; the helper installs nothing and joins with an invite link.
- 10 interface languages: English, Spanish, Arabic, Indonesian, Russian, Filipino, Ukrainian, Nepali, Sinhala, Greek. \
Each person picks their own; a Translate link shows a task or recipe in their language.
- Routines: repeating tasks on chosen weekdays or every few days, at an exact time, in a time range or any time that day; \
types Food, Cleaning, Child, Pets, Other; important tasks are marked; each task can carry a comment for the helper.
- Cleaning tasks can list what's included (up to 15 items); the helper ticks each one off and the admin sees progress.
- Meals: each meal says what it includes (for example soup and a main); dishes are picked from the family's own recipes \
so they don't repeat while others are available; a dish can be replaced for one day. Recipes have ingredients per \
serving, steps and a video link; up to 50 recipes can be uploaded from a spreadsheet or added through an AI assistant.
- Shopping list from the meal plan for 1 to 7 days, with amounts added up and spices in a separate "check at home" list.
- Helper's days off, vacations and public holidays (42 countries); for each task that day the admin chooses: \
do it, give it to someone else, move it or skip it.
- Roles: admins set up the home, members add tasks, helpers see their day and tick off what's done.
- Not included: family calendar or calendar sync, pay or expense tracking.

Best for: families with a nanny, housekeeper, cook or a grandparent who helps; also families sharing chores at home.

- App: https://www.helperday.app/app/
- Website: https://www.helperday.app/ (Russian: https://www.helperday.app/ru/)
- Support: support@helperday.app
"""


def llms_txt(guides):
    """llms.txt — краткая справка о приложении и гайдах для ИИ-ассистентов (llmstxt.org)."""
    out = [LLMS_HEAD]
    names = {"en": "English", "id": "Indonesian", "ru": "Russian", "fil": "Filipino", "ne": "Nepali"}
    for lang in LANGS:
        if not any(g["lang"] == lang for g in guides):
            continue
        out.append(f"\n## Guides ({names[lang]})\n")
        for g in guides:
            if g["lang"] == lang:
                out.append(f"- [{g['title']}]({SITE}{guide_path(g)}): {g['description']}")
    return "\n".join(out) + "\n"


def sitemap_url(path, by_lang, lastmod=None):
    alts = "".join(f'<xhtml:link rel="alternate" hreflang="{l}" href="{SITE}{by_lang[l]}"/>' for l in LANGS if l in by_lang)
    alts += f'<xhtml:link rel="alternate" hreflang="x-default" href="{SITE}{by_lang.get("en") or by_lang[next(iter(by_lang))]}"/>'
    mod = f"<lastmod>{lastmod}</lastmod>" if lastmod else ""
    return f"  <url><loc>{SITE}{path}</loc>{mod}{alts}</url>"
