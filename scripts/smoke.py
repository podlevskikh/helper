#!/usr/bin/env python3
"""Смоук-тест Helper Day через API — без браузера и без зависимостей.

    python3 scripts/smoke.py http://localhost:8340 [--mail-log server.log] [--quiet]
    python3 scripts/smoke.py https://www.helperday.app [--expect-sha <sha>] [--quiet]

Локально (localhost / *.test): полный прогон — одноразовые учётки *@test.local, ключевые сценарии,
удаление учёток в конце (даже при падении). Сервер для полного прогона запускать с RATE_LIMIT_SCALE=100,
иначе повторные прогоны упрутся в лимит попыток (scripts/release-check.sh делает это сам).
--mail-log: путь к логу сервера с MAIL_DEV_LOG=1 — тогда проверяется весь сценарий сброса пароля.

На любом другом адресе — только проверки без входа: пароли на проде не вводим.
--expect-sha: сначала дождаться, пока /version отдаст этот коммит (до 6 минут), затем проверять.

Коды кейсов (AUTH-01 и т.п.) — из реестра docs/qa/test-cases.md во фронте.
Выход: 0 — всё прошло, 1 — есть провалы.
"""
import argparse
import base64
import hashlib
import json
import re
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from datetime import date, datetime, timedelta, timezone
from zoneinfo import ZoneInfo

ap = argparse.ArgumentParser()
ap.add_argument("base", nargs="?", default="http://localhost:8080")
ap.add_argument("--quiet", action="store_true", help="печатать только провалы и итог")
ap.add_argument("--mail-log", help="лог сервера с MAIL_DEV_LOG=1 (локально)")
ap.add_argument("--expect-sha", help="ждать этот коммит в /version")
args = ap.parse_args()

BASE = args.base.rstrip("/")
HOST = urllib.parse.urlparse(BASE).hostname or ""
LOCAL = HOST in ("localhost", "127.0.0.1", "::1") or HOST.endswith(".localhost") or HOST.endswith(".test")

fails: list[str] = []
passed = 0


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *a, **k):
        return None


opener = urllib.request.build_opener(NoRedirect)


def call(method, path, body=None, token=None, org=None, headers=None):
    req = urllib.request.Request(BASE + path, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", f"Bearer {token}")
    if org:
        req.add_header("X-Org-Id", str(org))
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    data = json.dumps(body).encode() if body is not None else None
    try:
        with opener.open(req, data, timeout=20) as r:
            status, raw, hdrs = r.status, r.read(), r.headers
    except urllib.error.HTTPError as e:
        status, raw, hdrs = e.code, e.read(), e.headers
    try:
        js = json.loads(raw) if raw else None
    except ValueError:
        js = None
    return status, js, hdrs


def check(case, ok, detail=""):
    global passed
    if ok:
        passed += 1
        if not args.quiet:
            print(f"  ✓ {case}")
    else:
        fails.append(f"{case} {detail}".strip())
        print(f"  ✗ {case} {detail}")


def expect(case, got, want, extra=""):
    check(case, got == want, f"(получили {got}, ждали {want}) {extra}".strip())


def section(name):
    if not args.quiet:
        print(f"\n{name}")


def sha_matches(sha, want):
    return bool(sha) and bool(want) and (sha.startswith(want) or want.startswith(sha))


# ── Ожидание нужной версии на проде ─────────────────────────────────────────
if args.expect_sha:
    deadline, sha = time.time() + 360, None
    while time.time() < deadline:
        s, js, _ = call("GET", "/version")
        sha = (js or {}).get("sha") if s == 200 else None
        if sha_matches(sha, args.expect_sha):
            break
        time.sleep(10)
    check("PUB-04 /version отдаёт выкаченный коммит", sha_matches(sha, args.expect_sha), f"(отдаёт {sha}, ждали {args.expect_sha})")

# ── Публичные проверки (и прод, и локально) ────────────────────────────────
print(f"Смоук {BASE} — {'полный' if LOCAL else 'только публичный'}")
section("Публичные страницы")
for path, want in [("/app/", 200), ("/app/login", 200), ("/app/delete-account", 200),
                   ("/app/privacy/en", 200), ("/app/support/en", 200), ("/app/no-such-page", 404), ("/app/privacy/zz", 404)]:
    s, _, _ = call("GET", path)
    expect(f"PUB-01 GET {path}", s, want)
def page(path):
    try:
        with opener.open(BASE + path, timeout=20) as r:
            return r.status, r.read().decode("utf-8", "replace"), r.headers
    except urllib.error.HTTPError as e:
        return e.code, "", e.headers


SITE_LANGS = "en es ar id ru fil uk ne si el".split()  # порядок LOCALES фронта
SITE_PATHS = ["/" if l == "en" else f"/{l}/" for l in SITE_LANGS]
for path, lang in zip(SITE_PATHS, SITE_LANGS):
    s, html, h = page(path)
    check(f"PUB-02 лендинг {path}", s == 200 and (h.get("Content-Type") or "").startswith("text/html")
          and f'<html lang="{lang}"' in html and f'href="/app/?lang={lang}"' in html and "/app/site-icon.png?v=2" in html
          and all(f'href="/app/{p}/{lang}"' in html for p in ("privacy", "terms", "support")), f"({s})")
for path in ["/robots.txt", "/sitemap.xml", "/llms.txt"]:
    s, _, _ = call("GET", path)
    expect(f"PUB-02 {path}", s, 200)
s, _, h = call("GET", "/favicon.ico")
check("PUB-02 /favicon.ico → иконка сайта", s == 301 and "site-icon.png" in (h.get("Location") or ""), f"({s} {h.get('Location')})")
for path, to in [("/en", "/?lang=en"), ("/en/", "/?lang=en"), ("/en/?utm_source=x", "/?lang=en&utm_source=x"), ("/ru", "/ru/")]:
    s, _, h = call("GET", path)
    check(f"PUB-02 {path} → {to}", s == 301 and h.get("Location") == to, f"({s} {h.get('Location')})")
for path in ["/site/mascot.png", "/site/illustration.jpg", "/site/og.jpg", "/site/og-en.jpg"]:
    s, _, h = call("GET", path)
    check(f"PUB-02 картинка {path}", s == 200 and (h.get("Content-Type") or "").startswith("image/"), f"({s} {h.get('Content-Type')})")
# LANG-22: языки в порядке LOCALES — в hreflang страницы и в переключателе, английский первый
for path in SITE_PATHS:
    s, html, _ = page(path)
    head, _, body = html.partition("<body>")
    menu = re.search(r'(?s)<details class="langs">.*?</details>', body)
    check(f"LANG-22 {path} — языки по порядку", re.findall(r'hreflang="([a-z-]+)"', head) == SITE_LANGS + ["x-default"]
          and bool(menu) and re.findall(r'hreflang="([a-z-]+)"', menu.group(0)) == SITE_LANGS, f"({s})")
# LANG-23: / открывает язык браузера, явный выбор (?lang=, кука site_lang) сильнее, без наших языков — английский.
# На адресе Railway страницы сразу уходят на www.helperday.app (canonicalHost) — там язык и проверяем.
for al, cookie, path, want in [] if ".up.railway.app" in BASE else [("", None, "/", None), ("ru-RU,ru;q=0.9,en;q=0.8", None, "/", "/ru/"),
                               ("es-MX,es;q=0.9", None, "/", "/es/"), ("de-DE,de;q=0.9", None, "/", None),
                               ("ru", "en", "/", None), ("en", "ar", "/", "/ar/"), ("ru", None, "/?lang=en", None),
                               ("", None, "/?lang=si&utm_source=x", "/si/?utm_source=x"), ("en", "en", "/uk/", None)]:
    hdr = {"Accept": "text/html"}
    if al:
        hdr["Accept-Language"] = al
    if cookie:
        hdr["Cookie"] = f"site_lang={cookie}"
    s, _, h = call("GET", path, headers=hdr)
    ok = s == 302 and h.get("Location") == want if want else s == 200
    check(f"LANG-23 {path} [{al or '-'}{', выбран ' + cookie if cookie else ''}] → {want or 'страница'}",
          ok and (not path.startswith("/?") and path != "/" or "Accept-Language" in (h.get("Vary") or "")),
          f"({s} {h.get('Location')} Vary={h.get('Vary')})")
# PUB-12: поиск — разметка лендинга; экраны приложения закрыты от индексации, документы — нет
for path in SITE_PATHS:
    s, html, h = page(path)
    check(f"PUB-12 {path} — разметка для поиска", s == 200 and "application/ld+json" in html
          and 'hreflang="x-default" href="https://www.helperday.app/"' in html and not h.get("X-Robots-Tag"), f"({s})")
    ld = re.search(r'(?s)<script type="application/ld\+json">(.*?)</script>', html)
    try:
        faq = [g for g in json.loads(ld.group(1))["@graph"] if g.get("@type") == "FAQPage"] if ld else []
    except ValueError:
        faq = []
    check(f"PUB-12 {path} — FAQPage", len(faq) == 1 and len(faq[0].get("mainEntity", [])) == 4, f"({len(faq)})")
for path, want in [("/app/", "noindex"), ("/app/login", "noindex"), ("/app/privacy", None), ("/app/support", None)]:
    s, _, h = page(path)
    # документ без языка может вести на свою языковую версию (302) — запрета на индексацию нет и там
    check(f"PUB-12 индексация {path}", s in ((200,) if want else (200, 302)) and h.get("X-Robots-Tag") == want, f"({s} {h.get('X-Robots-Tag')})")
# PUB-13: HEAD у страниц и файлов для поиска; 404 — браузеру страницей, приложению текстом
# PUB-20: метки рекламы (utm_*) из адреса переносятся скриптом в ссылки на приложение — скрипт на месте
for path in SITE_PATHS:
    s, html, _ = page(path)
    check(f"PUB-20 {path} — utm_* в ссылки на приложение", s == 200 and "'utm_source','utm_medium','utm_campaign'" in html
          and 'a[href^="/app/?"]' in html, f"({s})")
# SITE-GUIDES: гайды из sitemap открываются, у каждого canonical на себя, hreflang и разметка Article/FAQPage
_, smap, _ = page("/sitemap.xml")
guide_paths = [u.replace("https://www.helperday.app", "") for u in re.findall(r"<loc>(https://www\.helperday\.app/(?:[a-z]{2,3}/)?guides/[^<]*)</loc>", smap)]
check("SITE-GUIDES гайды в sitemap", "/guides/" in guide_paths and "/ru/guides/" in guide_paths, f"({len(guide_paths)})")
for path in guide_paths:
    s, html, _ = page(path)
    article = not path.endswith("/guides/")
    check(f"SITE-GUIDES {path}", s == 200 and f'<link rel="canonical" href="https://www.helperday.app{path}">' in html
          and 'hreflang="x-default"' in html and '"BreadcrumbList"' in html
          and (not article or '"Article"' in html and '"FAQPage"' in html), f"({s})")
# TOOL-01/02/30: анкета helperday.app/tool на всех языках; /tool ведёт на язык человека с метками;
# подписка без галочки согласия не принимается (письмо не уходит — на проде безопасно).
TOOL_PATHS = ["/tool/" if l == "en" else f"/{l}/tool/" for l in SITE_LANGS]
for path, lang in zip(TOOL_PATHS, SITE_LANGS):
    s, html, _ = page(path)
    check(f"TOOL-01 анкета {path}", s == 200 and f'<html lang="{lang}"' in html and "/site/tool/tool.js?v=" in html
          and f'<link rel="canonical" href="https://www.helperday.app{path}">' in html, f"({s})")
s, _, h = call("GET", "/tool?utm_source=sheet&utm_medium=qr", headers={"Accept-Language": "ru-RU,ru"})
check("TOOL-02 /tool → язык человека с метками", s == 302 and h.get("Location") == "/ru/tool/?utm_source=sheet&utm_medium=qr"
      or (".up.railway.app" in BASE and s == 301), f"({s} {h.get('Location')})")
s, js, _ = call("POST", "/tool/subscribe", {"email": "smoke@example.com", "lang": "en"})
check("TOOL-30 подписка без согласия — 400", s == 400 and (js or {}).get("code") == "no_consent", f"({s} {js})")
if LOCAL:
    s, _, _ = call("POST", "/tool/event", {"event": "start", "lang": "en"}, headers={"User-Agent": "Mozilla/5.0 smoke"})
    expect("TOOL-03 счётчик анкеты", s, 204)
for path in SITE_PATHS + ["/robots.txt", "/sitemap.xml", "/llms.txt"]:
    s, _, _ = call("HEAD", path)
    expect(f"PUB-13 HEAD {path}", s, 200)
for accept, want in [("text/html", "text/html"), ("application/json", "text/plain")]:
    if accept == "text/html" and ".up.railway.app" in BASE:
        continue  # PUB-18: страницы на адресе Railway переадресуются на www.helperday.app
    s, _, h = call("GET", "/no-such-page", headers={"Accept": accept})
    check(f"PUB-13 404 [{accept}]", s == 404 and (h.get("Content-Type") or "").startswith(want), f"({s} {h.get('Content-Type')})")
for path in ["/admin2/", "/helper2/"]:
    s, _, h = call("GET", path)
    check(f"PUB-02 {path} → /app/", s == 302 and (h.get("Location") or "").endswith("/app/"), f"({s} {h.get('Location')})")
for path, ctype in [("/app/favicon.ico", "image/"), ("/app/site-icon.png", "image/png"), ("/app/site-touch-icon.png", "image/png")]:
    s, _, h = call("GET", path)
    check(f"PUB-07 иконка {path}", s == 200 and (h.get("Content-Type") or "").startswith(ctype), f"({s} {h.get('Content-Type')})")
for path, icon in [("/app/", "favicon.ico?v="), ("/app/privacy/en", "site-icon.png?v="), ("/app/privacy/en", "site-touch-icon.png?v=")]:
    try:
        with opener.open(BASE + path, timeout=20) as r:
            html = r.read().decode("utf-8", "replace")
    except Exception as e:
        html = str(e)
    check(f"PUB-07 версия иконки {icon.split('?')[0]} в {path}", icon in html)
# PWA-01: установка на экран — манифест, иконки, service worker без долгого кэша
s, man, h = call("GET", "/app/manifest.webmanifest")
icons = {(i.get("sizes"), i.get("purpose", "any")) for i in (man or {}).get("icons", [])} if isinstance(man, dict) else set()
check("PWA-01 манифест", s == 200 and (h.get("Content-Type") or "").startswith("application/manifest+json") and isinstance(man, dict)
      and man.get("name") == "Helper's Day" and man.get("display") == "standalone" and man.get("id") == "/app/"
      and {("192x192", "any"), ("512x512", "any"), ("512x512", "maskable")} <= icons, f"({s} {h.get('Content-Type')} {icons})")
for i in (man or {}).get("icons", []) if isinstance(man, dict) else []:
    s, _, h = call("GET", "/app/" + i["src"])
    check(f"PWA-01 {i['src'].split('?')[0]}", s == 200 and h.get("Content-Type") == "image/png" and "?v=" in i["src"], f"({s} {h.get('Content-Type')})")
s, html, _ = page("/app/")
check("PWA-01 ссылка на манифест в /app/", 'rel="manifest"' in html and "/app/manifest.webmanifest" in html)
s, _, h = page("/app/sw.js")
check("PWA-01 /app/sw.js", s == 200 and "javascript" in (h.get("Content-Type") or "") and h.get("Cache-Control") == "no-cache",
      f"({s} {h.get('Content-Type')} {h.get('Cache-Control')})")
# PUB-08: заголовок вкладки приложения.
s, html, _ = page("/app/")
check("PUB-08 /app/ — заголовок вкладки Helper's Day", s == 200
      and re.search(r"<title[^>]*>Helper(?:'|&#x27;|&#39;|&apos;)s Day</title>", html) is not None, f"({s})")
# LEGAL-04: документы — страница на каждый из 10 языков; адрес без языка ведёт на ?lang=, язык браузера, английский.
LEGAL_LANGS = ["en", "es", "ar", "id", "ru", "fil", "uk", "ne", "si", "el"]  # порядок как в LOCALES фронта (LANG-22)
for doc in ["privacy", "terms", "support"]:
    bad = []
    for l in LEGAL_LANGS:
        s, html, _ = page(f"/app/{doc}/{l}")
        want = [f'<html lang="{l}" dir="{"rtl" if l == "ar" else "ltr"}">', "Helper's Day", 'href="mailto:support@helperday.app"',
                f'rel="canonical" href="https://www.helperday.app/app/{doc}/{l}"', f'href="../terms/{l}"', f'href="../{doc}/ar"',
                # LEGAL-03: «Helper's Day» ведёт на главную того же языка (английская — явным выбором)
                '<a class="home" href="' + ("/?lang=en" if l == "en" else f"/{l}/") + '">']
        if s != 200 or any(w not in html for w in want) or html.count('rel="alternate"') != 11 or "{{" in html or "Helper Day" in html \
                or re.search(r'mailto:[^"]*\.(?=")', html):
            bad.append(l)
        if re.findall(r'<link rel="alternate" hreflang="([a-z-]+)"', html) != LEGAL_LANGS + ["x-default"] \
                or re.findall(r'<li><a id="([a-z]+)"', html) != LEGAL_LANGS:
            bad.append(f"{l}: порядок языков")
    check(f"LEGAL-04 /app/{doc} на {len(LEGAL_LANGS)} языках", not bad, f"({bad})")
    # язык приложения (?lang=) → выбранный на сайте (кука site_lang, как у главной) → браузера → английский
    for q, accept, cookie, want in [("", "el-GR,el;q=0.9", None, "el"), ("?lang=ar", "ru", None, "ar"), ("", "de", None, "en"),
                                    ("", None, None, "en"), ("", "ru", "es", "es"), ("", "ru", "en", "en"), ("?lang=ar", "ru", "es", "ar")]:
        hdr = {"Accept-Language": accept} if accept else {}
        if cookie:
            hdr["Cookie"] = f"site_lang={cookie}"
        s, _, h = call("GET", f"/app/{doc}{q}", headers=hdr)
        check(f"LEGAL-03 /app/{doc}{q} [{accept}{', на сайте ' + cookie if cookie else ''}] → {want}", s == 302 and (h.get("Location") or "").endswith(f"/app/{doc}/{want}"), f"({s} {h.get('Location')})")
# PUB-09: шрифты веба загружаются заранее (preload в /app/) и кешируются навсегда, как и JS со CSS.
s, html, _ = page("/app/")
fonts = sorted(set(re.findall(r'<link rel="preload" href="(/app/fonts/[^"]+\.woff2)"', html)))
check("PUB-09 /app/ — шрифты WOFF2 заранее", s == 200 and len(fonts) == 4, f"({s}, {len(fonts)})")
if fonts:
    s, _, h = call("GET", fonts[0])
    check("PUB-09 шрифт кешируется навсегда", s == 200 and "immutable" in (h.get("Cache-Control") or ""), f"({s} {h.get('Cache-Control')})")
s, _, _ = call("POST", "/me/client-errors", {"message": "smoke"})
expect("OBS-04 отчёт об ошибке без входа", s, 401)
s, _, _ = call("POST", "/me/feedback", {"text": "smoke"})
expect("FEED-04 сообщение об ошибке без входа", s, 401)
for m, path in (("GET", "/me/support"), ("GET", "/me/support/thread"), ("POST", "/me/support/messages")):
    s, _, _ = call(m, path, {} if m == "POST" else None)
    expect(f"CHAT-01 чат поддержки без входа {path}", s, 401)
s, _, _ = call("POST", "/telegram/support/smoke", {})
expect("CHAT-02 вебхук бота с неверным секретом", s, 404)
s, js, _ = call("GET", "/healthz")
check("PUB-05 /healthz", s == 200 and (js or {}).get("status") == "ok", f"({s} {js})")
s, _, _ = call("DELETE", "/auth/me")
expect("PUB-03 DELETE /auth/me без входа", s, 401)
s, _, _ = call("GET", "/admin/api/recipes")
expect("PUB-03 /admin/api без входа", s, 401)
# PUB-19: /.well-known/change-password — на «Забыли пароль?»; PUB-18: страницы с адреса Railway — на www.helperday.app
s, _, h = call("GET", "/.well-known/change-password")
check("PUB-19 change-password", s == 302 and (h.get("Location") or "").endswith("/app/forgot-password"), f"({s} {h.get('Location')})")
if ".up.railway.app" in BASE:
    s, _, h = call("GET", "/app/login", headers={"Accept": "text/html"})
    check("PUB-18 Railway → www", s == 301 and (h.get("Location") or "") == "https://www.helperday.app/app/login", f"({s} {h.get('Location')})")
    s, _, _ = call("GET", "/healthz", headers={"Accept": "text/html"})
    expect("PUB-18 /healthz на Railway без переадресации", s, 200)
else:
    s, _, h = call("GET", "/app/login", headers={"Accept": "text/html"})
    check("PUB-18 свой адрес без переадресации", s == 200, f"({s} {h.get('Location')})")
# MCP-51: /mcp из браузера — страница-инструкция (если она в сборке), программам — 401
s, _, h = call("GET", "/mcp", headers={"Accept": "text/html"})
check("MCP-51 /mcp в браузере", (s == 302 and h.get("Location") == "/app/mcp") or s == 401
      or (".up.railway.app" in BASE and s == 301 and h.get("Location") == "https://www.helperday.app/mcp"), f"({s} {h.get('Location')})")
s, _, h = call("GET", "/mcp", headers={"Accept": "text/event-stream"})
check("MCP-51 /mcp программе — 401", s == 401 and "resource_metadata" in (h.get("WWW-Authenticate") or ""), f"({s})")
# LINK-01: универсальные ссылки iOS — файла нет (Team ID не задан) или в нём только экраны приложения.
s, js, h = call("GET", "/.well-known/apple-app-site-association")
paths = [c.get("/") for d in (js or {}).get("applinks", {}).get("details", []) for c in d.get("components", [])] if s == 200 and isinstance(js, dict) else []
check("LINK-01 apple-app-site-association", s == 404 or (s == 200 and "/app/reset-password" in paths and all(p.startswith("/app/") for p in paths)), f"({s} {paths})")

# MCP-01/02: подключение ИИ-приложений — discovery, 401 с адресом метаданных, регистрация только со знакомым адресом возврата.
s, js, _ = call("GET", "/.well-known/oauth-protected-resource/mcp")
check("MCP-01 метаданные ресурса /mcp", s == 200 and (js or {}).get("resource", "").endswith("/mcp")
      and (js or {}).get("authorization_servers"), f"({s} {js})")
s, js, _ = call("GET", "/.well-known/oauth-authorization-server")
check("MCP-01 метаданные OAuth: регистрация, PKCE S256", s == 200 and (js or {}).get("registration_endpoint", "").endswith("/oauth/register")
      and (js or {}).get("code_challenge_methods_supported") == ["S256"], f"({s} {js})")
check("MCP-56 метаданные OAuth: отзыв токена (RFC 7009)", (js or {}).get("revocation_endpoint", "").endswith("/oauth/revoke"),
      f"({(js or {}).get('revocation_endpoint')})")
_rq = urllib.request.Request(BASE + "/oauth/revoke", data=b"token=hd_rt_smoke_unknown", method="POST")
_rq.add_header("Content-Type", "application/x-www-form-urlencoded")
try:
    with opener.open(_rq, timeout=20) as _r:
        _rs = _r.status
except urllib.error.HTTPError as _e:
    _rs = _e.code
expect("MCP-56 отзыв неизвестного токена → 200", _rs, 200)
s, _, h = call("POST", "/mcp", {"jsonrpc": "2.0", "id": 1, "method": "tools/list"}, headers={"Accept": "application/json, text/event-stream"})
check("MCP-01 /mcp без токена → 401 с resource_metadata", s == 401 and "resource_metadata=" in (h.get("WWW-Authenticate") or ""),
      f"({s} {h.get('WWW-Authenticate')})")
known = {"recipes", "tasks", "kitchen", "shopping", "team", "offline_access"}
check("MCP-21 права подключения: только знакомые", set((js or {}).get("scopes_supported") or ["?"]) <= known, f"({(js or {}).get('scopes_supported')})")
s, _, _ = call("PUT", "/me/connections/1/rights", {"rights": ["tasks"]})
expect("MCP-23 сменить права без входа", s, 401)
s, _, _ = call("POST", "/oauth/register", {"redirect_uris": ["https://evil.example/cb"]})
expect("MCP-02 регистрация клиента с чужим адресом возврата", s, 400)
# MCP-61: начало подключения ставит браузеру метку (cookie только для /oauth/, HttpOnly) — согласие примет только он.
# Только локально: на проде шаг завёл бы клиента и запрос.
if LOCAL:
    s, js, _ = call("POST", "/oauth/register", {"redirect_uris": ["https://claude.ai/api/mcp/auth_callback"], "client_name": "Smoke"})
    _q = urllib.parse.urlencode({"response_type": "code", "client_id": (js or {}).get("client_id", ""), "redirect_uri": "https://claude.ai/api/mcp/auth_callback",
                                 "code_challenge": "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM", "code_challenge_method": "S256", "state": "smoke", "scope": "recipes"})
    s, _, h = call("GET", "/oauth/authorize?" + _q)
    _ck = h.get("Set-Cookie") or ""
    check("MCP-61 начало подключения ставит метку браузера", s == 302 and _ck.startswith("hd_oauth_browser=") and "Path=/oauth/" in _ck
          and "HttpOnly" in _ck, f"({s} {_ck[:80]})")
s, _, h = call("OPTIONS", "/mcp", headers={"Origin": "https://chatgpt.com", "Access-Control-Request-Method": "POST"})
check("MCP-12 /mcp открыт приложениям с других сайтов, без cookie", s == 204 and h.get("Access-Control-Allow-Origin") == "*"
      and not h.get("Access-Control-Allow-Credentials"), f"({s} {h.get('Access-Control-Allow-Origin')})")
s, _, h = call("GET", "/app/login")
check("SEC-16 заголовки безопасности", h.get("X-Frame-Options") == "DENY" and h.get("X-Content-Type-Options") == "nosniff",
      f"({h.get('X-Frame-Options')}, {h.get('X-Content-Type-Options')})")
s, _, h = call("OPTIONS", "/auth/login", headers={"Origin": "https://evil.example", "Access-Control-Request-Method": "POST"})
check("SEC-10 CORS: чужой Origin не разрешён", h.get("Access-Control-Allow-Origin") is None, f"({h.get('Access-Control-Allow-Origin')})")

s, js, _ = call("GET", "/auth/providers")
check("SOC-04 /auth/providers отвечает, секретов нет", s == 200 and set(js or {}) == {"email_code", "google", "apple", "qr"}, f"({s} {js})")
# QRL-09: вход на сайт по QR — флаг QR_LOGIN_ENABLED (на проде по умолчанию выключен).
_qr = (js or {}).get("qr")
check("QRL-09 /auth/providers: qr — да или нет", isinstance(_qr, bool), f"({_qr!r})")
if _qr is False:
    s, js, _ = call("POST", "/auth/qr")
    check("QRL-09 вход по QR выключен — запрос не создаётся", s == 404 and (js or {}).get("code") == "method_disabled", f"({s} {js})")
elif _qr and LOCAL:  # на проде запросы не заводим
    s, js, _ = call("POST", "/auth/qr")
    _id, _sec = (js or {}).get("id", ""), (js or {}).get("poll_secret", "")
    check("QRL-01 запрос входа по QR: ссылка /app/qr#код", s == 200 and "/app/qr#" in (js or {}).get("qr_url", ""), f"({s})")
    s, js, _ = call("GET", f"/auth/qr/{_id}", headers={"X-QR-Secret": _sec})
    check("QRL-01 сайт опрашивает запрос", s == 200 and (js or {}).get("status") == "pending", f"({s} {js})")
    s, js, _ = call("GET", f"/auth/qr/{_id}", headers={"X-QR-Secret": "wrong"})
    check("QRL-02 чужой секрет опроса — 404", s == 404 and (js or {}).get("code") == "qr_not_found", f"({s} {js})")
s, _, _ = call("GET", "/auth/methods")
expect("SOC-16 /auth/methods без входа", s, 401)
# MARK-09: кнопка «Да, готово» в уведомлении (POST /notify/done) без верного токена ничего не отмечает. Без записи в базу.
s, js, _ = call("POST", "/notify/done", {"token": "d1.1.1.2026-01-01.1.bad"})
check("MARK-09 /notify/done: чужой токен — 400 bad_token", s == 400 and (js or {}).get("code") == "bad_token", f"({s} {js})")

if not LOCAL:
    print(f"\nИтог: {passed} ✓, {len(fails)} ✗ (полный прогон — только на локальном адресе)")
    for f in fails:
        print("  ✗", f)
    sys.exit(1 if fails else 0)

# ── Полный прогон (только локально) ────────────────────────────────────────
RUN = uuid.uuid4().hex[:10]
PW = "smoke-pass-" + RUN
# «Сегодня» сервер считает в поясе дома (по умолчанию Europe/Nicosia, internal/clock), не в UTC:
# с 00:00 до 02:00 по Кипру даты по UTC отстают на день, и DAY-01/RT-69 падали.
HOME_TZ = ZoneInfo("Europe/Nicosia")
today = datetime.now(HOME_TZ).strftime("%Y-%m-%d")
created: dict[str, tuple[str, str]] = {}  # тег → (токен, пароль): удалить в конце


def email(tag):
    return f"smoke-{RUN}-{tag}@test.local"


def register(tag):
    s, js, _ = call("POST", "/auth/register", {"email": email(tag), "password": PW, "org_name": f"Smoke {tag}", "locale": "ru"})
    org = next((m["organization_id"] for m in (js or {}).get("memberships", []) if m.get("status") == "active"), None)
    tok = (js or {}).get("access")
    if tok:
        created[tag] = (tok, PW)
    return s, tok, org


def log_len():
    try:
        with open(args.mail_log, encoding="utf-8", errors="replace") as f:
            return len(f.read().splitlines())
    except (OSError, TypeError):
        return 0


def mail_link(kind, after_lines):
    """Последняя ссылка вида …/<kind>?token=… из лога сервера (MAIL_DEV_LOG=1)."""
    for _ in range(20):
        try:
            with open(args.mail_log, encoding="utf-8", errors="replace") as f:
                text = "\n".join(f.read().splitlines()[after_lines:])
        except (OSError, TypeError):
            return None
        m = re.findall(r"https?://\S+/" + kind + r"\?token=[0-9a-f]+", text)
        if m:
            return m[-1]
        time.sleep(0.3)
    return None


def mail_code(after_lines):
    """Последний 6-значный код из письма в логе сервера (MAIL_DEV_LOG=1)."""
    for _ in range(20):
        try:
            with open(args.mail_log, encoding="utf-8", errors="replace") as f:
                text = "\n".join(f.read().splitlines()[after_lines:])
        except (OSError, TypeError):
            return None
        m = re.findall(r"^\d{6}$", text, re.M)
        if m:
            return m[-1]
        time.sleep(0.3)
    return None


try:
    section("Наниматель A")
    s, tokA, orgA = register("a")
    expect("AUTH-01 регистрация", s, 201)
    if not tokA:
        raise SystemExit("Дальше без токена не пройти.")
    s, js, _ = call("GET", f"/orgs/{orgA}/task-categories", token=tokA, org=orgA)
    keys = sorted((c.get("system_key") or "") for c in (js or []))
    check("CAT-01 у нового дома ровно 4 системные категории", s == 200 and keys == ["childcare", "cleaning", "custom", "meal"], f"({s}, {keys})")
    s1, js1, _ = call("POST", "/auth/login", {"email": email("a"), "password": "wrong-pass"})
    s2, js2, _ = call("POST", "/auth/login", {"email": email("nobody"), "password": "wrong-pass"})
    check("AUTH-03 неверный пароль и чужой email — одинаковый 401", s1 == 401 and s2 == 401 and js1 == js2, f"({s1} {js1} / {s2} {js2})")
    s, js, _ = call("POST", "/admin/api/custom-tasks", {"date": today, "title": "Smoke задача", "time": "10:00", "priority": "high"}, tokA, orgA)
    expect("TASK-01 разовая задача", s, 201)
    taskA = (js or {}).get("id")
    s, _, _ = call("GET", f"/admin/api/tasks/{taskA}", token=tokA, org=orgA)
    expect("TASK-02 задача открывается по ссылке", s, 200)
    weekday = datetime.now(HOME_TZ).isoweekday()
    other = 1 if weekday != 1 else 2
    s, _, _ = call("POST", "/admin/api/recurring-tasks", {"title": "Smoke сегодняшний день недели", "time": "09:00", "weekdays": [weekday], "start_date": today}, tokA, orgA)
    expect("RECUR-01 повторяющаяся задача", s, 201)
    s, _, _ = call("POST", "/admin/api/recurring-tasks", {"title": "Smoke другой день", "weekdays": [other], "start_date": today}, tokA, orgA)
    expect("RECUR-01 повторяющаяся на другой день", s, 201)
    s, _, _ = call("POST", "/admin/api/mealtimes", {"name": "Smoke перекус", "default_time": "16:00", "family_member": "all"}, tokA, orgA)
    expect("MEAL-02 приём пищи", s, 201)
    s, _, _ = call("POST", "/admin/api/zones", {"name": "Smoke кухня", "frequency_per_week": 7, "priority": "high"}, tokA, orgA)
    expect("ZONE-01 зона уборки", s, 201)

    def switches(case, tok, org, want, solo):
        s, js, _ = call("GET", f"/orgs/{org}/notification-prefs", token=tok, org=org)
        got = ((js or {}).get("switches"), (js or {}).get("no_helpers"))
        check(case, s == 200 and got == (want, solo), f"({s} {got})")

    switches("NOTIF-42 переключатели: один в доме", tokA, orgA, ["morning", "remind", "digest"], True)
    s, _, _ = call("PUT", f"/orgs/{orgA}/notification-prefs", {"disabled": ["left"]}, tokA, orgA)
    expect("NOTIF-42 незнакомый переключатель", s, 400)

    section("Приглашение и помощник")
    s, js, _ = call("POST", f"/orgs/{orgA}/invites", {"email": email("h"), "role": "helper"}, tokA, orgA)
    expect("INV-01 приглашение", s, 201)
    inv = js or {}
    check("INV-01 ссылка ведёт в приложение", "/invite?token=" in inv.get("invite_url", ""), inv.get("invite_url", ""))
    s, _, _ = call("GET", f"/invites/{inv.get('token')}?via=paste")
    expect("ANL-04 приглашение открыто вставкой ссылки (invite_opened, join_method)", s, 200)
    s, _, _ = call("POST", f"/orgs/{orgA}/invites", {"email": email("x"), "role": "owner"}, tokA, orgA)
    expect("INV-05 приглашение с ролью owner запрещено", s, 400)
    s, js, _ = call("POST", f"/invites/{inv.get('token')}/accept", {"name": "Smoke Помощник", "password": PW, "email": email("h")})
    expect("INV-02 приглашение принято", s, 200)
    tokH = (js or {}).get("access")
    uidH = ((js or {}).get("user") or {}).get("id")
    if tokH:
        created["h"] = (tokH, PW)
    # Новый помощник: сервер напоминает настроить его день — выходные и повторяющиеся задачи (TEAM-SETUP).
    def setup_of():
        s, js, _ = call("GET", f"/orgs/{orgA}/members", token=tokA, org=orgA)
        return s, next((m for m in js or [] if m.get("user_id") == uidH), {}).get("setup")
    s, st = setup_of()
    check("TEAM-SETUP-02 новый помощник: настроить день 0 из 2", s == 200 and st == {"days_off": False, "routines": False, "done": 0, "total": 2, "hidden": False}, f"({s} {st})")
    s, _, _ = call("POST", f"/orgs/{orgA}/members/{uidH}/day-setup/hide", {}, tokA, orgA)
    expect("TEAM-SETUP-03 крестик на «Доме»", s, 204)
    # По умолчанию у помощника выходной в воскресенье и праздники Кипра — в такой день его список и еда дома пусты.
    # Смоук не должен зависеть от дня недели: снимаем выходные (CAL-кейсы проверяют их отдельно).
    s, _, _ = call("PATCH", f"/orgs/{orgA}/members/{uidH}/schedule-settings", {"days_off": [], "holiday_country": "-"}, tokA, orgA)
    expect("CAL-04 помощник без выходных (смоук в любой день)", s, 200)
    s, st = setup_of()
    check("TEAM-SETUP-03 выходные сохранили — 1 из 2, карточка закрыта", s == 200 and (st or {}).get("days_off") is True and (st or {}).get("done") == 1 and (st or {}).get("hidden") is True, f"({s} {st})")
    switches("NOTIF-42 переключатели: ведёт дом с помощником", tokA, orgA, ["digest", "important"], False)
    switches("NOTIF-42 переключатели: помощник", tokH, orgA, ["morning", "remind", "changes", "bought"], False)
    s, _, _ = call("POST", f"/invites/{inv.get('token')}/accept", {"name": "ещё раз", "password": PW, "email": email("h")})
    expect("INV-05 повторное принятие", s, 410)
    s, js, _ = call("POST", f"/orgs/{orgA}/invites", {"role": "helper", "name": "Smoke Мария"}, tokA, orgA)
    expect("INV-14 приглашение с именем", s, 201)
    inv2 = js or {}
    s, js, _ = call("POST", f"/orgs/{orgA}/invites", {"role": "helper", "name": "smoke мария"}, tokA, orgA)
    check("INV-14 повторное приглашение — та же ссылка", s == 200 and (js or {}).get("token") == inv2.get("token"), f"({s})")
    s, js, _ = call("PATCH", f"/orgs/{orgA}/invites/{inv2.get('id')}", {"name": "Smoke Бабушка"}, tokA, orgA)
    check("INV-16 имя в приглашении поправили, ссылка та же", s == 200 and (js or {}).get("invite_url") == inv2.get("invite_url"), f"({s})")
    s, _, _ = call("POST", f"/invites/{inv2.get('token')}/join")
    expect("INV-10 присоединиться без входа нельзя", s, 401)
    s, js, _ = call("POST", f"/invites/{inv2.get('token')}/join", {}, tokA)
    check("INV-12 кто в доме, ссылку не тратит", s == 200 and (js or {}).get("already_member") is True, f"({s})")
    s, tokJ, orgJ = register("j")
    expect("INV-10 человек со своим домом", s, 201)
    s, js, _ = call("POST", f"/invites/{inv2.get('token')}/join", {}, tokJ)
    homes = {m.get("organization_id"): m for m in (js or {}).get("memberships") or []}
    check("INV-10 присоединился своим аккаунтом", s == 200 and (js or {}).get("organization_id") == orgA and orgJ in homes
          and homes.get(orgA, {}).get("role") == "helper", f"({s})")
    check("INV-17 имя из приглашения — только подсказка", homes.get(orgA, {}).get("display_name") == "", str(homes.get(orgA)))
    s, _, _ = call("PATCH", "/auth/me", {"name": "Smoke Новое имя"}, tokJ)
    s, js, _ = call("GET", f"/orgs/{orgA}/members", token=tokA, org=orgA)
    check("INV-17 своё новое имя видно команде", "Smoke Новое имя" in [m.get("name") for m in js or []], f"({s})")
    s, _, _ = call("POST", f"/invites/{inv2.get('token')}/join", {}, tokH)
    expect("INV-10 второй раз по ссылке нельзя", s, 410)
    s, js, _ = call("GET", f"/invites/{inv2.get('token')}")
    check("INV-30 ссылка говорит, что с ней, без имён", s == 410 and js == {"error": "invite expired or already used", "code": "invite_used", "reason": "used"}, f"({s} {js})")
    s, js, _ = call("GET", f"/orgs/{orgA}/invites", token=tokA, org=orgA)
    check("INV-15 никого больше не ждём", s == 200 and js == [], f"({s} {js})")
    s, js, _ = call("GET", f"/orgs/{orgA}/invites/history?limit=10", token=tokA, org=orgA)
    hist = {i.get("id"): i for i in js} if isinstance(js, list) else {}
    check("INV-33 история приглашений: принятое, кто пригласил, без токенов и почты",
          s == 200 and hist.get(inv2.get("id"), {}).get("status") == "accepted" and hist.get(inv2.get("id"), {}).get("inviter_name") is not None
          and "token" not in json.dumps(js) and "@" not in json.dumps(js), f"({s})")
    s, _, _ = call("GET", f"/orgs/{orgA}/invites/history", token=tokH, org=orgA)
    expect("INV-33 помощнику история приглашений не видна", s, 403)
    s, _, _ = call("POST", f"/orgs/{orgA}/leave", {}, tokJ, orgA)
    expect("INV-10 ушёл из дома — свой дом остался", s, 204)
    # HOME-10…12 «Мои дома»: завести ещё один дом, переименовать
    s, _, _ = call("POST", "/orgs", {"name": "Smoke дача"})
    expect("HOME-10 завести дом без входа нельзя", s, 401)
    s, js, _ = call("POST", "/orgs", {"name": " Smoke  дача "}, tokJ)
    orgJ2 = (js or {}).get("organization_id")
    mine = [(m.get("organization_id"), m.get("role"), m.get("org_name")) for m in (js or {}).get("memberships") or []]
    check("HOME-10 второй дом: основной админ, первый дом на месте", s == 201 and mine[:1] and mine[0][0] == orgJ
          and mine[-1] == (orgJ2, "owner", "Smoke дача"), f"({s} {mine})")
    s, _, _ = call("POST", "/orgs", {"name": "  "}, tokJ)
    expect("HOME-11 дом без названия", s, 400)
    s, js, _ = call("PATCH", f"/orgs/{orgJ2}", {"name": "Smoke у моря"}, tokJ, orgJ2)
    check("HOME-12 основной админ переименовал дом", s == 200 and (js or {}).get("name") == "Smoke у моря", f"({s})")
    s, _, _ = call("PATCH", f"/orgs/{orgA}", {"name": "нет"}, tokH, orgA)
    expect("HOME-12 помощник дом не переименует", s, 403)
    s, _, _ = call("PATCH", f"/orgs/{orgJ2}", {"name": "нет"}, tokA, orgA)
    expect("HOME-12 чужой дом не переименовать", s, 403)
    s, js, _ = call("GET", "/helper/api/schedule/today", token=tokH, org=orgA)
    titles = [t.get("title") for t in (js or {}).get("tasks", [])]
    check("DAY-01 помощник видит задачи дня (и только своего дня недели)", s == 200 and "Smoke задача" in titles
          and "Smoke сегодняшний день недели" in titles and "Smoke другой день" not in titles, f"({s} {titles})")
    s, _, _ = call("POST", f"/helper/api/tasks/{taskA}/complete", {}, tokH, orgA)
    expect("DAY-02 отметить выполнение", s, 200)
    s, _, _ = call("POST", f"/helper/api/tasks/{taskA}/uncomplete", {}, tokH, orgA)
    expect("DAY-02 снять отметку", s, 200)
    for case, method, path, body in [
        ("ROLE-01 помощник не создаёт задачи", "POST", "/admin/api/custom-tasks", {"date": today, "title": "нельзя"}),
        ("ROLE-01 помощник не удаляет задачи", "DELETE", f"/admin/api/custom-tasks/{taskA}", None),
        ("ROLE-01 помощник не меняет приёмы пищи", "POST", "/admin/api/mealtimes", {"name": "нельзя", "default_time": "10:00"}),
        ("ROLE-01 помощник не заводит повторяющиеся", "POST", "/admin/api/recurring-tasks", {"title": "нельзя", "weekdays": [1]}),
        ("ROLE-03 помощник не меняет распорядок ребёнка", "POST", "/helper/api/childcare/today", {}),
    ]:
        s, _, _ = call(method, path, body, tokH, orgA)
        expect(case, s, 403)

    # WEBPUSH-01: ключ VAPID — есть или нет, ответ понятный; на произвольный адрес сервер не подписывается
    s, js, _ = call("GET", "/me/web-push")
    expect("WEBPUSH-01 ключ без входа", s, 401)
    s, js, _ = call("GET", "/me/web-push", token=tokH)
    webKey = (js or {}).get("public_key")
    check("WEBPUSH-01 открытый ключ", s == 200 and webKey is not None and len(webKey) in (0, 87), f"({s} {js})")
    s, js, _ = call("POST", "/me/devices", {"platform": "web", "subscription": {"endpoint": "https://127.0.0.1/x", "keys": {"p256dh": "AA", "auth": "AA"}}}, tokH)
    check("WEBPUSH-05 чужой адрес подписки", s == 400 and (js or {}).get("code") == ("bad_subscription" if webKey else "web_push_off"), f"({s} {js})")

    section("Ритм дома")
    s, js, _ = call("POST", "/admin/api/dish-types", {"name": "Smoke суп"}, tokA, orgA)
    expect("RT-01 тип блюда", s, 201)
    soup = (js or {}).get("id")
    s, _, _ = call("POST", "/admin/api/dish-types", {"name": "smoke СУП"}, tokA, orgA)
    expect("RT-11 тип-дубль без учёта регистра", s, 409)
    for name in ("Smoke щи", "Smoke борщ"):
        s, _, _ = call("POST", "/admin/api/recipes", {"name": name, "ingredients": "Капуста — 100 г", "family_member": "all",
                                                       "is_active": True, "servings": 1, "dish_type_id": soup}, tokA, orgA)
        expect(f"RT-01 рецепт с типом «{name}»", s, 201)
    s, js, _ = call("POST", "/admin/api/routines", {"kind": "food", "title": "Smoke обед", "repeat_kind": "weekdays",
                                                    "weekdays": [1, 2, 3, 4, 5, 6, 7], "start_date": today, "time_mode": "exact",
                                                    "times": ["13:30"], "assigned_to_user_id": uidH,
                                                    "dishes": [{"dish_type_id": soup, "servings": 1}, {"dish_type_id": soup, "servings": 2}]},
                    tokA, orgA)
    expect("RT-01 регулярная задача «Еда» из двух блюд", s, 201)
    rid = (js or {}).get("id")
    s, js, _ = call("GET", "/helper/api/schedule/today", token=tokA, org=orgA)
    lunch = next((t for t in (js or {}).get("tasks", []) if t.get("title") == "Smoke обед"), {})
    dishes = lunch.get("dishes") or []
    check("RT-01 в дне — обед из двух блюд с порциями и подобранными рецептами",
          s == 200 and [d.get("servings") for d in dishes] == [1, 2] and all(d.get("recipe_id") for d in dishes)
          and lunch.get("assigned_to_user_id") is not None, f"({s} {lunch})")
    # RT-68: правка повторяющейся задачи (даже та же самая) пересобирает дни, но рецепты сегодняшнего обеда те же. RT-69: журнал рецептов — владелице, не помощнику.
    s, js, _ = call("GET", "/helper/api/schedule/today", token=tokA, org=orgA)
    before = [d.get("recipe_id") for d in (next((t for t in (js or {}).get("tasks", []) if t.get("title") == "Smoke обед"), {}).get("dishes") or [])]
    s, _, _ = call("PUT", f"/admin/api/routines/{rid}", {"kind": "food", "title": "Smoke обед", "repeat_kind": "weekdays",
                                                         "weekdays": [1, 2, 3, 4, 5, 6, 7], "start_date": today, "time_mode": "exact",
                                                         "times": ["13:30"], "assigned_to_user_id": uidH,
                                                         "dishes": [{"dish_type_id": soup, "servings": 1}, {"dish_type_id": soup, "servings": 2}]},
                   tokA, orgA)
    expect("RT-68 правка регулярной задачи", s, 200)
    s, js, _ = call("GET", "/helper/api/schedule/today", token=tokA, org=orgA)
    after = [d.get("recipe_id") for d in (next((t for t in (js or {}).get("tasks", []) if t.get("title") == "Smoke обед"), {}).get("dishes") or [])]
    check("RT-68 сегодняшний обед — с теми же рецептами", before and after == before, f"({before} → {after})")
    s, js, _ = call("GET", f"/admin/api/recipe-changes?date={today}", token=tokA, org=orgA)
    reasons = {c.get("reason") for c in (js or {}).get("changes", [])}
    check("RT-69 журнал рецептов: подбор и пересборка", s == 200 and {"auto_pick", "rebuild", "carry_over"} <= reasons, f"({s} {reasons})")
    s, _, _ = call("GET", "/admin/api/recipe-changes", token=tokH, org=orgA)
    expect("RT-69 помощнику журнал не отдаём", s, 403)
    # TWICE-01: блюдо на два раза — порции, «готовое» на другой день, отмена возвращает прежнее
    def smoke_lunch(n):
        _, d, _ = call("GET", f"/helper/api/schedule/date/{(date.fromisoformat(today) + timedelta(days=n)).isoformat()}", token=tokA, org=orgA)
        return next((t for t in (d or {}).get("tasks", []) if t.get("title") == "Smoke обед"), {})
    first, second = smoke_lunch(1), smoke_lunch(5)
    dish = ((first.get("dishes") or [{}])[0]).get("recipe_id")
    was = ((second.get("dishes") or [{}])[0]).get("recipe_id")
    s, js, _ = call("GET", f"/admin/api/tasks/{first.get('id')}/batch-days?recipe_id={dish}", token=tokA, org=orgA)
    opt = next((o for o in (js or {}).get("days", []) if o.get("task_id") == second.get("id")), {})
    check("TWICE-01 на какой день оставить", s == 200 and opt.get("place") == "freezer", f"({s} {js})")
    places = {o.get("date"): o.get("place") for o in (js or {}).get("days", [])}
    cook = date.fromisoformat(today) + timedelta(days=1)
    check("TWICE-08 холодильник только на следующий день", places and all(
        p == ("fridge" if d == (cook + timedelta(days=1)).isoformat() else "freezer") for d, p in places.items()), f"({places})")
    body = {"recipe_id": dish, "eat_task_id": second.get("id")}
    s, _, _ = call("PUT", f"/admin/api/tasks/{first.get('id')}/batch", body, tokH, orgA)
    expect("TWICE-03 помощник не меняет", s, 403)
    s, js, _ = call("PUT", f"/admin/api/tasks/{first.get('id')}/batch", body, tokA, orgA)
    b = ((js or {}).get("batches") or [{}])[0]
    check("TWICE-01 приготовить и на другой день", s == 200 and b.get("total") == b.get("cook_servings", 0) + b.get("eat_servings", 0)
          and b.get("state") == "planned", f"({s} {js})")
    ready = [x for x in smoke_lunch(5).get("batches") or [] if x.get("role") == "eat"]
    check("TWICE-02 второй день — готовое", len(ready) == 1 and ready[0].get("recipe_id") == dish, f"({ready})")
    _, d, _ = call("GET", f"/helper/api/schedule/date/{(date.fromisoformat(today) + timedelta(days=4)).isoformat()}", token=tokA, org=orgA)
    check("TWICE-08 накануне нет задачи «Достать из морозилки»", d is not None and not any(t.get("thaw_batch_id") for t in d.get("tasks", [])))
    s, js, _ = call("POST", f"/admin/api/batches/{b.get('id')}/answer", {"cooked": False}, tokH, orgA)
    check("TWICE-03 помощник: «не готовили» заранее нельзя", s == 400 and (js or {}).get("code") == "not_yet", f"({s} {js})")
    s, _, _ = call("DELETE", f"/admin/api/batches/{b.get('id')}", None, tokA, orgA)
    expect("TWICE-05 отмена", s, 200)
    check("TWICE-05 второй день — прежнее блюдо", ((smoke_lunch(5).get("dishes") or [{}])[0]).get("recipe_id") == was)
    # WP-05: часть «сразу» — ужин того же дня; вместе со вторым днём две части; пусто — снова на один раз
    s, js, _ = call("POST", "/admin/api/routines", {"kind": "food", "title": "Smoke ужин", "repeat_kind": "weekdays",
                                                    "weekdays": [1, 2, 3, 4, 5, 6, 7], "start_date": today, "time_mode": "exact",
                                                    "times": ["19:00"], "assigned_to_user_id": uidH,
                                                    "dishes": [{"dish_type_id": soup, "servings": 2}]}, tokA, orgA)
    supper_rid = (js or {}).get("id")
    _, d, _ = call("GET", f"/helper/api/schedule/date/{(date.fromisoformat(today) + timedelta(days=1)).isoformat()}", token=tokA, org=orgA)
    supper = next((t for t in (d or {}).get("tasks", []) if t.get("title") == "Smoke ужин"), {})
    s, js, _ = call("GET", f"/admin/api/tasks/{first.get('id')}/batch-days?recipe_id={dish}&same_day=1", token=tokA, org=orgA)
    now_opt = next((o for o in (js or {}).get("days", []) if o.get("task_id") == supper.get("id")), {})
    check("WP-05 тот же день — часть «сразу», до двух частей", s == 200 and now_opt.get("place") == "now" and (js or {}).get("max_parts") == 2,
          f"({s} {now_opt} {(js or {}).get('max_parts')})")
    s, js, _ = call("PUT", f"/admin/api/tasks/{first.get('id')}/batch", {"recipe_id": dish, "eat_task_ids": [supper.get("id"), second.get("id")]}, tokA, orgA)
    cooks = [x for x in (js or {}).get("batches") or [] if x.get("role") == "cook"]
    check("WP-05 одна готовка на обед, ужин и другой день", s == 200 and sorted(x.get("place") for x in cooks) == ["freezer", "now"]
          and cooks[0].get("total") == cooks[0].get("cook_servings", 0) + sum(x.get("eat_servings", 0) for x in cooks), f"({s} {js})")
    s, js, _ = call("PUT", f"/admin/api/tasks/{first.get('id')}/batch", {"recipe_id": dish, "eat_task_ids": []}, tokA, orgA)
    check("WP-05 пусто — снова на один раз", s == 200 and not (js or {}).get("batches"), f"({s} {js})")
    call("DELETE", f"/admin/api/routines/{supper_rid}", None, tokA, orgA)

    # RT-65: «другие дни» — завтра своё время и свои порции, остальные дни как были
    wd = (date.fromisoformat(today) + timedelta(days=1)).isoweekday()
    s, _, _ = call("PUT", f"/admin/api/routines/{rid}", {"kind": "food", "title": "Smoke обед", "repeat_kind": "weekdays",
                                                       "weekdays": [1, 2, 3, 4, 5, 6, 7], "start_date": today, "time_mode": "exact",
                                                       "times": ["13:30"], "assigned_to_user_id": uidH,
                                                       "dishes": [{"dish_type_id": soup, "servings": 1}, {"dish_type_id": soup, "servings": 2}],
                                                       "day_groups": [{"weekdays": [wd], "times": ["14:00"], "servings": [3, 3]}]}, tokA, orgA)
    expect("RT-65 другие дни: своё время и порции", s, 200)
    t1, t2 = smoke_lunch(1), smoke_lunch(2)
    check("RT-65 завтра — своё время и порции, послезавтра — обычные",
          t1.get("time") == "14:00" and [d.get("servings") for d in t1.get("dishes") or []] == [3, 3]
          and t2.get("time") == "13:30" and [d.get("servings") for d in t2.get("dishes") or []] == [1, 2], f"({t1} {t2})")

    # WP-01, WP-03: порции в половинках. Новое приложение шлёт servings_half, старое видит 2.5 и шлёт servings:
    # целое, равное округлённому текущему (3 при 2½), ½ не затирает.
    halves = {"kind": "food", "title": "Smoke обед", "repeat_kind": "weekdays", "weekdays": [1, 2, 3, 4, 5, 6, 7], "start_date": today,
              "time_mode": "exact", "times": ["13:30"], "assigned_to_user_id": uidH}
    s, _, _ = call("PUT", f"/admin/api/routines/{rid}", {**halves, "dishes": [{"dish_type_id": soup, "servings_half": 1},
                                                                             {"dish_type_id": soup, "servings_half": 5}],
                                                       "day_groups": [{"weekdays": [wd], "times": ["14:00"], "servings_half": [3, 3]}]}, tokA, orgA)
    expect("WP-01 распорядок: ½ и 2½", s, 200)
    t1, t2 = smoke_lunch(1), smoke_lunch(2)
    check("WP-01 в дне ½ и 2½, в «других днях» 1½",
          [d.get("servings") for d in t2.get("dishes") or []] == [0.5, 2.5]
          and [d.get("servings") for d in t1.get("dishes") or []] == [1.5, 1.5], f"({t1} {t2})")
    s, _, _ = call("PUT", f"/admin/api/routines/{rid}", {**halves, "dishes": [{"dish_type_id": soup, "servings": 1},
                                                                             {"dish_type_id": soup, "servings": 3}]}, tokA, orgA)
    expect("WP-03 правка старым приложением (1 и 3 вместо ½ и 2½)", s, 200)
    s, js, _ = call("GET", f"/admin/api/routines/{rid}", token=tokA, org=orgA)
    check("WP-03 старое приложение не затёрло ½, «другие дни» на месте",
          s == 200 and [d.get("servings") for d in (js or {}).get("dishes") or []] == [0.5, 2.5]
          and [g.get("servings") for g in (js or {}).get("day_groups") or []] == [[1.5, 1.5]], f"({s} {js})")

    # WP-04: еда «для малыша» и «как кормим»; старое приложение (без полей) их не затирает; «Перекус» с reuse — тот же тип.
    s, _, _ = call("PUT", f"/admin/api/routines/{rid}", {**halves, "for_kid": True, "feed_mode": "nocook",
                                                       "dishes": [{"dish_type_id": soup, "dish_types": [soup]},
                                                                  {"dish_type_id": soup, "servings_half": 5}]}, tokA, orgA)
    expect("WP-04 для малыша", s, 200)
    s, _, _ = call("PUT", f"/admin/api/routines/{rid}", {**halves, "dishes": [{"dish_type_id": soup, "servings": 1},
                                                                             {"dish_type_id": soup, "servings": 3}]}, tokA, orgA)
    expect("WP-04 правка старым приложением", s, 200)
    s, js, _ = call("GET", f"/admin/api/routines/{rid}", token=tokA, org=orgA)
    check("WP-04 «для малыша», «без готовки» и ½ на месте",
          s == 200 and (js or {}).get("for_kid") is True and (js or {}).get("feed_mode") == "nocook"
          and ((js or {}).get("dishes") or [{}])[0].get("servings") == 0.5, f"({s} {js})")
    check("WP-04 в дне значок малыша", smoke_lunch(2).get("for_kid") is True, f"({smoke_lunch(2)})")
    ids = []
    for _ in range(2):
        s, js, _ = call("POST", "/admin/api/dish-types", {"name": "Перекус", "reuse": True}, tokA, orgA)
        ids.append((s, (js or {}).get("id")))
    check("WP-04 «Перекус» с reuse — без 409, тот же тип", ids[0][0] in (200, 201) and ids[1] == (200, ids[0][1]), f"({ids})")
    if ids[0][0] == 201:
        call("DELETE", f"/admin/api/dish-types/{ids[0][1]}", None, tokA, orgA)

    s, _, _ = call("POST", "/admin/api/routines", {"kind": "other", "title": "нельзя", "repeat_kind": "every_n", "every_n": 2,
                                                   "time_mode": "any", "assigned_to_user_id": uidH}, tokH, orgA)
    expect("RT-08 помощник не меняет «Ритм дома»", s, 403)
    s, _, _ = call("PATCH", f"/admin/api/routines/{rid}/active", {"active": False}, tokA, orgA)
    expect("RT-07 пауза", s, 200)
    s, js, _ = call("GET", "/helper/api/schedule/today", token=tokA, org=orgA)
    check("RT-07 на паузе — задачи нет в дне", s == 200 and all(t.get("title") != "Smoke обед" for t in (js or {}).get("tasks", [])), f"({s})")
    s, _, _ = call("DELETE", f"/admin/api/routines/{rid}", None, tokA, orgA)
    expect("RT-07 удалить регулярную задачу", s, 200)
    # RT-50, RT-51, SEC-50: разовая отдыхающего — на том, кто поставил. «Рабочий» и «отгул» на один день заменяют друг друга.
    dOff = (datetime.now(HOME_TZ) + timedelta(days=12)).strftime("%Y-%m-%d")
    ovr = f"/orgs/{orgA}/members/{uidH}/day-overrides"
    call("POST", ovr, {"kind": "work", "start_date": dOff}, tokA, orgA)
    s, js, _ = call("POST", "/admin/api/custom-tasks", {"date": dOff, "title": "Smoke мастер", "time": "15:00", "assigned_to_user_id": uidH}, tokA, orgA)
    one = (js or {}).get("id")
    s, js, _ = call("POST", ovr, {"kind": "day_off", "start_date": dOff}, tokA, orgA)
    check("RT-50 выходной: разовая перешла", s == 201 and (js or {}).get("tasks_to_you") == 1, f"({s} {js})")

    def smokeOne():
        _, d, _ = call("GET", f"/helper/api/schedule/date/{dOff}", token=tokA, org=orgA)
        return next((t.get("assigned_to_user_id") for t in (d or {}).get("tasks", []) if t.get("id") == one), None)

    s, js, _ = call("GET", f"/admin/api/routines/day-off?date={dOff}", token=tokA, org=orgA)
    check("RT-50 в плане — отдельно от регулярных", s == 200 and any(t.get("task_id") == one and t.get("action") == "me" for t in js.get("tasks", []))
          and all(x.get("routine_id") for x in js.get("items", [])) and smokeOne() not in (None, uidH), f"({s} {js})")
    s, _, _ = call("PUT", f"/admin/api/tasks/{one}/day-decision", {"date": dOff, "action": "skip"}, tokH, orgA)
    expect("SEC-50 помощник не решает", s, 403)
    s, _, _ = call("PUT", f"/admin/api/tasks/{one}/day-decision", {"date": dOff, "action": "skip"}, tokA, orgA)
    check("RT-51 «не делать»", s == 200 and smokeOne() is None, f"({s})")
    s, _, _ = call("PUT", f"/admin/api/tasks/{one}/day-decision", {"date": dOff, "action": "me"}, tokA, orgA)
    check("RT-51 вернули", s == 200 and smokeOne() not in (None, uidH), f"({s})")
    s, _, _ = call("POST", ovr, {"kind": "work", "start_date": dOff}, tokA, orgA)
    check("RT-50 вышел на работу — снова у помощника", s == 201 and smokeOne() == uidH, f"({s} {smokeOne()})")
    s, js, _ = call("POST", f"/orgs/{orgA}/task-categories", {"name": "Smoke машина"}, tokA, orgA)
    expect("RT-31 своя категория", s, 201)
    cid = (js or {}).get("id")
    s, js, _ = call("POST", "/admin/api/routines", {"kind": "other", "title": "Smoke мойка", "repeat_kind": "weekdays",
                                                    "weekdays": [1, 2, 3, 4, 5, 6, 7], "start_date": today, "time_mode": "any",
                                                    "assigned_to_user_id": uidH, "task_category_id": cid}, tokA, orgA)
    check("RT-31 регулярная задача в своей категории", s == 201 and (js or {}).get("task_category_id") == cid, f"({s} {js})")
    rid = (js or {}).get("id")
    s, _, _ = call("DELETE", f"/orgs/{orgA}/task-categories/{cid}", None, tokA, orgA)
    expect("RT-31 удалить категорию", s, 204)
    for on in (False, True):
        call("PATCH", f"/admin/api/routines/{rid}/active", {"active": on}, tokA, orgA)
    s, js, _ = call("GET", "/helper/api/schedule/today", token=tokA, org=orgA)
    wash = next((t for t in (js or {}).get("tasks", []) if t.get("title") == "Smoke мойка"), {})
    check("RT-31 категорию удалили — задача в дне, в системной категории",
          s == 200 and (wash.get("task_category") or {}).get("system_key") == "custom", f"({s} {wash})")
    call("DELETE", f"/admin/api/routines/{rid}", None, tokA, orgA)

    section("Запас")
    # WP-08, WP-12, WP-13, ANL-24: пакет руками (и помощник), холодильник дальше завтра — 400, помощник «В еду…» — 403, «Съели».
    s, js, _ = call("POST", "/admin/api/recipes", {"name": "Smoke запас", "ingredients": "Рис — 80 г", "family_member": "all"}, tokA, orgA)
    rec = (js or {}).get("id")
    s, js, _ = call("POST", "/admin/api/stock", {"recipe_id": rec, "servings_half": 2, "place": "freezer"}, tokA, orgA)
    check("WP-08 без «можно заморозить» — не в морозилку", s == 400 and (js or {}).get("code") == "freezer_not_ok", f"({s} {js})")
    s, js, _ = call("POST", "/admin/api/stock", {"recipe_id": rec, "servings_half": 2, "place": "fridge"}, tokH, orgA)
    check("WP-13 помощник кладёт пакет", s == 201 and (js or {}).get("state") == "in_stock", f"({s} {js})")
    pid = (js or {}).get("id")
    s, js, _ = call("POST", "/admin/api/stock", {"label": "Smoke пельмени", "servings_half": 2, "place": "freezer"}, tokH, orgA)
    check("WP-12 пакет без рецепта (покупное)", s == 201 and (js or {}).get("label") == "Smoke пельмени" and not (js or {}).get("recipe_id"), f"({s} {js})")
    named = (js or {}).get("id")
    if named:
        call("POST", f"/admin/api/stock/{named}/close", {"state": "discarded"}, tokA, orgA)
    far = (datetime.now(HOME_TZ) + timedelta(days=5)).strftime("%Y-%m-%d")
    s, js, _ = call("POST", "/admin/api/stock", {"recipe_id": rec, "servings_half": 2, "place": "fridge", "best_before": far}, tokA, orgA)
    check("WP-08 холодильник дальше завтра — 400", s == 400 and (js or {}).get("code") == "fridge_too_long", f"({s} {js})")
    s, js, _ = call("POST", "/admin/api/stock", {"label": "Smoke сырники", "servings_half": 2, "place": "fridge", "best_before": far}, tokH, orgA)
    check("WP-12 покупное в холодильник со сроком с упаковки", s == 201 and (js or {}).get("best_before") == far, f"({s} {js})")
    if s == 201:
        call("POST", f"/admin/api/stock/{js['id']}/close", {"state": "discarded"}, tokA, orgA)
    s, _, _ = call("GET", f"/admin/api/stock/{pid}/meals", token=tokH, org=orgA)
    expect("WP-13 помощник «В еду…» — нет", s, 403)
    s, js, _ = call("POST", f"/admin/api/stock/{pid}/close", {"state": "eaten"}, tokH, orgA)
    check("WP-12 помощник: «Съели»", s == 200 and (js or {}).get("state") == "eaten", f"({s} {js})")
    s, js, _ = call("GET", "/admin/api/stock", token=tokA, org=orgA)
    check("WP-12 съеденного в запасе нет", s == 200 and all(p.get("id") != pid for p in (js or {}).get("packs", [])), f"({s})")
    # WP-08 (задача 14, ответ специалиста): детские пакеты включены по умолчанию; детская порция в морозилке — до 3 месяцев.
    check("WP-08 детские пакеты по умолчанию включены", (js or {}).get("kid_stock_enabled") is True, f"({js and js.get('kid_stock_enabled')})")
    call("PUT", f"/admin/api/recipes/{rec}", {"name": "Smoke запас", "ingredients": "Рис — 80 г", "freezer_ok": True, "freezer_months": 6}, tokA, orgA)
    s, js, _ = call("POST", "/admin/api/stock", {"recipe_id": rec, "servings_half": 1, "place": "freezer", "before_salt": True}, tokA, orgA)
    kid_days = (date.fromisoformat((js or {}).get("best_before") or "1970-01-01") - datetime.now(HOME_TZ).date()).days
    check("WP-08 детская порция в морозилке — до 3 месяцев", s == 201 and 85 <= kid_days <= 93, f"({s} {js})")
    if (js or {}).get("id"):
        call("POST", f"/admin/api/stock/{js['id']}/close", {"state": "discarded"}, tokA, orgA)
    call("DELETE", f"/admin/api/recipes/{rec}", None, tokA, orgA)

    section("День заготовки")
    # WP-10: день заготовки без блюд, готовка с пакетами; в меню его нет, помощник готовки не задумывает.
    s, js, _ = call("POST", "/admin/api/recipes", {"name": "Smoke заготовка", "ingredients": "Гречка — 80 г", "family_member": "all"}, tokA, orgA)
    rec = (js or {}).get("id")
    s, js, _ = call("POST", "/admin/api/routines", {"kind": "prep", "title": "Smoke заготовка", "repeat_kind": "weekdays",
                                                    "weekdays": [1, 2, 3, 4, 5, 6, 7], "start_date": today, "time_mode": "exact",
                                                    "times": ["23:00"], "duration_min": 90, "assigned_to_user_id": uidH}, tokA, orgA)
    check("WP-10 день заготовки", s == 201 and (js or {}).get("kind") == "prep" and (js or {}).get("duration_min") == 90, f"({s} {js})")
    prid, prep = (js or {}).get("id"), {}
    for n in range(1, 8):
        _, d, _ = call("GET", f"/helper/api/schedule/date/{(date.fromisoformat(today) + timedelta(days=n)).isoformat()}", token=tokA, org=orgA)
        prep = next((t for t in (d or {}).get("tasks", []) if t.get("task_type") == "prep"), {})
        if prep:
            break
    check("WP-10 в дне — заготовка на 90 мин без порций", prep.get("duration") == 90 and not prep.get("servings"), f"({prep})")
    cook = {"recipe_id": rec, "packs": 2, "pack_servings": 0.5, "place": "freezer"}
    s, _, _ = call("POST", f"/admin/api/tasks/{prep.get('id')}/prep/cooks", cook, tokH, orgA)
    expect("WP-10 помощник готовки не задумывает", s, 403)
    s, js, _ = call("POST", f"/admin/api/tasks/{prep.get('id')}/prep/cooks", cook, tokA, orgA)
    cooks = (js or {}).get("cooks") or [{}]
    check("WP-10 готовка: 2 пакета по ½", s == 200 and cooks[0].get("total") == 1 and len(cooks[0].get("parts") or []) == 2, f"({s} {js})")
    s, js, _ = call("GET", f"/admin/api/tasks/{prep.get('id')}/prep", token=tokH, org=orgA)
    check("WP-10 помощник видит готовки", s == 200 and len((js or {}).get("cooks") or []) == 1, f"({s} {js})")
    s, _, _ = call("DELETE", f"/admin/api/prep-cooks/{cooks[0].get('id')}", None, tokA, orgA)
    expect("WP-10 убрать готовку", s, 200)
    call("DELETE", f"/admin/api/routines/{prid}", None, tokA, orgA)
    call("DELETE", f"/admin/api/recipes/{rec}", None, tokA, orgA)

    section("Кухня и готовка впрок")
    # docs/заготовки/разработка-24-12, 03-тесты, 6.2: посуда, метки рецептов, количество, кастрюля в покупках, перенос и
    # отмена. Свой дом: посуда ещё не отмечена, выходных и праздников нет — задачи есть в любой день. PREP_LINK_HOMES не нужен. Дом
    # удаляется в конце прогона вместе с аккаунтом, как у остальных разделов.
    s, tokK, orgK = register("kitchen")
    expect("KIT-01 дом для кухни", s, 201)
    _, js, _ = call("GET", "/auth/me", token=tokK)
    uidK = ((js or {}).get("user") or js or {}).get("id")
    s, js, _ = call("PATCH", f"/orgs/{orgK}/members/{uidK}/schedule-settings", {"holiday_country": "-", "days_off": []}, tokK, orgK)
    expect("KIT-01 без выходных и праздников", s, 200, js)
    KE = "/admin/api/kitchen-equipment"
    s, js, _ = call("GET", KE, token=tokK, org=orgK)
    eq = (js or {}).get("equipment") or {}
    blank = [v for k, v in eq.items() if k not in ("items", "pans")] + list((eq.get("pans") or {}).values())
    check("KIT-01 посуда нового дома не отмечена", s == 200 and js.get("filled") is False and blank and all(v is None for v in blank)
          and not eq.get("items"), f"({s} {js})")
    s, _, _ = call("PUT", KE, {"equipment": {"pots": 9}}, tokH, orgA)
    expect("KIT-03 помощник посуду не меняет", s, 403)
    s, js, _ = call("PUT", KE, {"equipment": {"pots": 1, "max_pot_l": 5, "items": ["meat_grinder"]}}, tokK, orgK)
    check("KIT-01 посуда сохранена", s == 200 and (js or {}).get("filled") is True, f"({s} {js})")
    s, js, _ = call("PUT", KE, {"equipment": {"pots": 2}}, tokK, orgK)
    eq = (js or {}).get("equipment") or {}
    check("KIT-01 одно поле — остальные прежние", s == 200 and (eq.get("pots"), eq.get("max_pot_l"), eq.get("items")) == (2, 5, ["meat_grinder"]), f"({s} {js})")

    s, js, _ = call("POST", "/admin/api/recipes", {"name": "Smoke вафли", "ingredients": "Мука — 80 г", "family_member": "all", "needs": [["waffle_maker"]]}, tokK, orgK)
    waf = (js or {}).get("id")
    s, js, _ = call("PUT", f"/admin/api/recipes/{waf}", {"name": "Smoke вафли 2", "ingredients": "Мука — 80 г", "family_member": "all"}, tokK, orgK)
    expect("KIT-14 рецепт изменён без поля needs", s, 200)
    s, js, _ = call("GET", f"/admin/api/recipes/{waf}", token=tokK, org=orgK)
    check("KIT-14 метка прежняя, вафельницы нет", s == 200 and js.get("name") == "Smoke вафли 2" and js.get("needs") == [["waffle_maker"]]
          and js.get("missing") == [["waffle_maker"]], f"({s} {js})")

    batch = {"kind": "base", "default": 12, "min": 8, "max": 12, "pack_servings": 2, "active_min": 70, "vessels": [{"code": "pot", "l_per_serving": 0.45}]}
    sbase = {"name": "Smoke соус", "ingredients": "Лопатка — 150 г", "family_member": "all"}
    s, js, _ = call("POST", "/admin/api/recipes", {**sbase, "batch": batch}, tokK, orgK)
    sauce = (js or {}).get("id")
    s, js, _ = call("GET", f"/admin/api/recipes/{sauce}", token=tokK, org=orgK)
    got = (js or {}).get("batch") or {}
    check("PB-16 данные о партии читаются те же", s == 200 and {k: got.get(k) for k in batch} == batch, f"({s} {got})")
    s, js, _ = call("PUT", f"/admin/api/recipes/{sauce}", {**sbase, "made_from": {"base_recipe_id": sauce, "servings": 1, "replaces": ["Лопатка"], "active_min": 5, "steps": "Разогреть."}}, tokK, orgK)
    check("PB-16 основа из самой себя — 400", s == 400 and (js or {}).get("code") == "bad_made_from", f"({s} {js})")

    # Готовка — на ближайший будущий день этой недели; в воскресенье — на сегодня, 23:00, и перенос меняет только время.
    d0 = date.fromisoformat(today)
    sunday = d0 + timedelta(days=7 - d0.isoweekday())
    s, js, _ = call("POST", "/admin/api/routines", {"kind": "prep", "title": "Smoke впрок", "repeat_kind": "weekdays", "weekdays": [1, 2, 3, 4, 5, 6, 7],
                                                    "start_date": today, "time_mode": "exact", "times": ["23:00"], "duration_min": 180, "assigned_to_user_id": uidK}, tokK, orgK)
    expect("PB-14 распорядок готовки впрок", s, 201, js)
    prep, pday = {}, d0
    for n in range(0 if d0 == sunday else 1, 7 - d0.isoweekday() + 1):
        pday = d0 + timedelta(days=n)
        _, d, _ = call("GET", f"/helper/api/schedule/date/{pday.isoformat()}", token=tokK, org=orgK)
        prep = next((t for t in (d or {}).get("tasks", []) if t.get("task_type") == "prep"), {})
        if prep:
            break
    PT = f"/admin/api/tasks/{prep.get('id')}/prep"

    def sauce_now():
        _, d, _ = call("GET", PT, token=tokK, org=orgK)
        c = ((d or {}).get("cooks") or [{}])[0]
        return c, c.get("fit") or {}

    s, js, _ = call("POST", f"{PT}/cooks", {"recipe_id": sauce, "packs": 6, "pack_servings": 2, "place": "freezer"}, tokK, orgK)
    expect("PB-14 соус на 12 порций задуман", s, 200, js)
    c, fit = sauce_now()
    PC = f"/admin/api/prep-cooks/{c.get('id')}"
    check("PB-14 12 порций в 5 л не войдут: входит 8, есть «на двух кастрюлях»", c.get("total") == 12 and fit.get("code") == "pot_small"
          and fit.get("holds") == 8 and "two_pots" in [o.get("code") for o in fit.get("options") or []], f"({c})")
    s, js, _ = call("PUT", PC, {"packs": 4, "pack_servings": 2}, tokK, orgK)
    c, fit = sauce_now()
    check("PB-03 четыре заготовки: 8 порций входят, минут меньше", s == 200 and c.get("total") == 8 and fit.get("code") == "ok" and c.get("active_min") == 55, f"({s} {c})")
    call("PUT", PC, {"packs": 6, "pack_servings": 2}, tokK, orgK)
    s, js, _ = call("PUT", f"{PC}/fit", {"choice": "two_pots"}, tokK, orgK)
    c, fit = sauce_now()
    check("PB-14 выбор «на двух кастрюлях» сохранён", s == 200 and c.get("total") == 12 and fit.get("choice") == "two_pots", f"({s} {c})")

    pot = "Кастрюля на 8 л"
    buy = {"choice": "buy_pot", "item": pot, "quantity": "1 шт.", "client_id": str(uuid.uuid4())}
    s1, _, _ = call("PUT", f"{PC}/fit", buy, tokK, orgK)
    s2, _, _ = call("PUT", f"{PC}/fit", {**buy, "client_id": str(uuid.uuid4())}, tokK, orgK)
    _, js, _ = call("GET", "/helper/api/shopping", token=tokK, org=orgK)
    pots = [i for i in (js or {}).get("items", []) if i.get("equipment")]
    check("PB-15 кастрюля в покупках одна, хоть купить дважды", (s1, s2) == (200, 200) and [i.get("item") for i in pots] == [pot], f"({s1} {s2} {pots})")
    PI = f"/helper/api/shopping/items/{pots[0]['id'] if pots else 0}"
    s, _, _ = call("POST", f"{PI}/tick", {"op_id": str(uuid.uuid4()), "done": True}, tokK, orgK)
    expect("KIT-13 кастрюля куплена", s, 200)
    s1, _, _ = call("POST", f"{PI}/equipment", {"op_id": str(uuid.uuid4()), "add": True}, tokK, orgK)
    s2, _, _ = call("POST", f"{PI}/equipment", {"op_id": str(uuid.uuid4()), "add": True}, tokK, orgK)
    _, js, _ = call("GET", KE, token=tokK, org=orgK)
    eq = (js or {}).get("equipment") or {}
    _, fit = sauce_now()
    check("KIT-13 кастрюля добавлена в «Кухню» один раз, партия входит", (s1, s2) == (200, 200) and (eq.get("pots"), eq.get("max_pot_l")) == (3, 8)
          and fit.get("code") == "ok", f"({s1} {s2} {eq} {fit})")
    call("POST", f"{PI}/tick", {"op_id": str(uuid.uuid4()), "done": False}, tokK, orgK)
    s, _, _ = call("DELETE", PI, None, tokK, orgK)
    expect("PB-15 пункт убран", s, 204)

    s, js, _ = call("GET", f"{PT}/days", token=tokK, org=orgK)
    days = js if isinstance(js, list) else (js or {}).get("days") or []
    check("PB-10 перенести можно только до воскресенья", s == 200 and days and max(d["date"] for d in days) == sunday.isoformat(), f"({s} {js})")
    there = next((d["date"] for d in days if d.get("open") and d["date"] != pday.isoformat()), pday.isoformat())
    s, js, _ = call("POST", f"{PT}/move", {"date": there, "time": "23:30"}, tokK, orgK)
    check("PB-11 перенос: та же задача", s == 200 and (js or {}).get("task_id") == prep.get("id") and (js or {}).get("date") == there
          and (js or {}).get("time") == "23:30", f"({s} {js})")
    s, js, _ = call("POST", f"{PT}/move", {"date": pday.isoformat(), "time": "23:00"}, tokK, orgK)
    check("PB-11 «Вернуть»: день и время прежние", s == 200 and (js or {}).get("task_id") == prep.get("id") and (js or {}).get("date") == pday.isoformat()
          and (js or {}).get("time") == "23:00", f"({s} {js})")

    s, js, _ = call("POST", "/admin/api/dish-types", {"name": "Smoke паста"}, tokK, orgK)
    dt = (js or {}).get("id")
    s, js, _ = call("POST", "/admin/api/recipes", {"name": "Smoke паста", "ingredients": "Спагетти — 100 г\nЛопатка — 150 г", "family_member": "all", "dish_type_id": dt,
                                                   "made_from": {"base_recipe_id": sauce, "servings": 1, "replaces": ["Лопатка"], "active_min": 15, "steps": "Разогреть соус."}}, tokK, orgK)
    pasta = (js or {}).get("id")
    check("PB-16 блюдо из основы", s == 201 and ((js or {}).get("made_from") or {}).get("base_recipe_id") == sauce, f"({s} {js})")
    call("POST", "/admin/api/routines", {"kind": "food", "title": "Smoke обед", "repeat_kind": "weekdays", "weekdays": [1, 2, 3, 4, 5, 6, 7], "start_date": today,
                                         "time_mode": "exact", "times": ["13:30"], "assigned_to_user_id": uidK, "dishes": [{"dish_type_id": dt, "servings": 2}]}, tokK, orgK)
    _, d, _ = call("GET", f"/helper/api/schedule/date/{sunday.isoformat()}", token=tokK, org=orgK)
    meal = next((t for t in (d or {}).get("tasks", []) if t.get("title") == "Smoke обед"), {})
    s, js, _ = call("GET", f"/admin/api/tasks/{meal.get('id')}", token=tokK, org=orgK)
    check("PB-20 дом без связки: паста в обеде без основ", s == 200 and [x.get("recipe_id") for x in (js or {}).get("dishes") or []] == [pasta]
          and '"bases"' not in json.dumps(js), f"({s} {js})")

    call("PUT", "/admin/api/kitchen-rules", {"autoplan": True}, tokK, orgK)
    s, js, _ = call("POST", "/admin/api/week-plans/build", {"week": today}, tokK, orgK)
    expect("PB-13 план этой недели собран", s, 200, js)
    s, js, _ = call("GET", f"/admin/api/week-plans?week={today}", token=tokK, org=orgK)
    preps = ((js or {}).get("draft") or {}).get("preps") or []
    check("PB-13 готовка впрок видна в плане недели: соус, 12 порций", s == 200
          and [(p.get("date"), [(c.get("name"), c.get("servings")) for c in p.get("cooks") or []]) for p in preps] == [(pday.isoformat(), [("Smoke соус", 12)])],
          f"({s} {preps})")

    # MCP: приложение подключается как настоящее (регистрация, согласие, PKCE); подключение уходит вместе с аккаунтом.
    # Право «Рецепты и меню» включают на сервере (MCP_RIGHTS); выключено — шагов нет.
    _, js, _ = call("GET", "/.well-known/oauth-authorization-server")
    if "kitchen" in ((js or {}).get("scopes_supported") or []):
        back, ver = "https://claude.ai/api/mcp/auth_callback", "smoke" + uuid.uuid4().hex * 2
        s, js, _ = call("POST", "/oauth/register", {"redirect_uris": [back], "client_name": "Smoke", "token_endpoint_auth_method": "none"})
        cid = (js or {}).get("client_id", "")
        chal = base64.urlsafe_b64encode(hashlib.sha256(ver.encode()).digest()).rstrip(b"=").decode()
        s, js, _ = call("GET", "/.well-known/oauth-protected-resource/mcp")
        resource = (js or {}).get("resource", "")
        s, _, h = call("GET", "/oauth/authorize?" + urllib.parse.urlencode({
            "response_type": "code", "client_id": cid, "redirect_uri": back, "code_challenge": chal, "code_challenge_method": "S256",
            "state": "smoke", "scope": "kitchen", "resource": resource}))
        rid = urllib.parse.parse_qs(urllib.parse.urlparse(h.get("Location") or "").query).get("req", [""])[0]
        ck = {"Cookie": (h.get("Set-Cookie") or "").split(";")[0]}
        s, req, _ = call("GET", f"/oauth/requests/{rid}", token=tokK, headers=ck)
        s, js, _ = call("POST", f"/oauth/requests/{rid}/decision", {"approve": True, "org_id": orgK, "rights": ["kitchen"]}, tokK, headers=ck)
        code = urllib.parse.parse_qs(urllib.parse.urlparse((js or {}).get("redirect") or "").query).get("code", [""])[0]
        form = urllib.parse.urlencode({"grant_type": "authorization_code", "code": code, "redirect_uri": back, "client_id": cid,
                                       "code_verifier": ver, "resource": resource}).encode()
        try:
            with opener.open(urllib.request.Request(BASE + "/oauth/token", data=form, headers={"Content-Type": "application/x-www-form-urlencoded"}), timeout=20) as r:
                mcp = json.loads(r.read()).get("access_token")
        except urllib.error.HTTPError as e:
            mcp = None
            print("  /oauth/token:", e.code)
        check("MCP-01 подключение с правом «Рецепты и меню»", bool(mcp), f"({s} {js} {req})")

        def tool(name, **a):
            rq = urllib.request.Request(BASE + "/mcp", method="POST", headers={
                "Content-Type": "application/json", "Accept": "application/json, text/event-stream", "Authorization": f"Bearer {mcp}"},
                data=json.dumps({"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": name, "arguments": a}}).encode())
            try:
                with opener.open(rq, timeout=20) as r:
                    raw = r.read().decode()
                m = re.search(r"^data: (.+)$", raw, re.M)  # ответ бывает потоком событий
                res = json.loads(m.group(1) if m else raw)["result"]
                return "" if res.get("isError") else res["content"][0]["text"]
            except (urllib.error.HTTPError, KeyError, IndexError, ValueError):
                return ""

        js = json.loads(tool("get_kitchen_equipment") or "{}")
        check("PB-23 MCP get_kitchen_equipment — как в приложении", js.get("filled") is True and (js.get("equipment") or {}).get("pots") == 3
              and any(c.get("code") == "waffle_maker" for c in js.get("codes") or []), f"({js})")
        js = json.loads(tool("get_guide") or "{}")
        check("PB-24 MCP get_guide — список тем", len(js.get("topics") or []) == 9, f"({js})")
        txt = tool("get_guide", topic="kitchen")
        check("PB-24 MCP get_guide — тема kitchen", "get_kitchen_equipment" in txt, f"({txt[:200]})")

    s, js, _ = call("POST", f"{PT}/cancel", {}, tokK, orgK)
    expect("PB-12 готовку впрок отменили", s, 200, js)
    s, js, _ = call("POST", f"{PT}/cancel", {}, tokK, orgK)
    _, d, _ = call("GET", f"/helper/api/schedule/date/{pday.isoformat()}", token=tokK, org=orgK)
    check("PB-12 в этот день её нет, повтор ничего не ломает", s in (200, 404) and all(t.get("task_type") != "prep" for t in (d or {}).get("tasks", [])), f"({s} {js})")
    s, js, _ = call("PUT", KE, {"equipment": {"pots": None, "max_pot_l": None, "items": None}}, tokK, orgK)
    check("KIT-01 null снимает ответы", s == 200 and (js.get("equipment") or {}).get("pots") is None, f"({s} {js})")

    section("Есть дома")
    # WP-32, ANL-26: помощник добавляет продукт руками («на этой неделе»), срок ставит сервер; кривое количество — 400;
    # «Закончилось» — записи нет.
    s, js, _ = call("POST", "/admin/api/pantry", {"product": "Smoke шампиньоны", "quantity": "500 г", "use_soon": True}, tokH, orgA)
    check("WP-32 помощник добавляет продукт", s == 201 and (js or {}).get("source") == "manual" and (js or {}).get("use_soon") is True
          and bool((js or {}).get("use_by")) and (js or {}).get("amount") == 500, f"({s} {js})")
    iid = (js or {}).get("id")
    s, js, _ = call("POST", "/admin/api/pantry", {"product": "Smoke укроп", "quantity": "много-много"}, tokA, orgA)
    check("WP-32 кривое количество — 400", s == 400 and (js or {}).get("code") == "bad_quantity", f"({s} {js})")
    s, js, _ = call("GET", "/admin/api/pantry", token=tokA, org=orgA)
    check("WP-32 продукт виден дома", s == 200 and any(i.get("id") == iid for i in (js or {}).get("items", [])), f"({s})")
    s, js, _ = call("PUT", f"/admin/api/pantry/{iid}", {"closed": True}, tokH, orgA)
    expect("WP-32 «Закончилось»", s, 200)
    s, js, _ = call("GET", "/admin/api/pantry", token=tokA, org=orgA)
    check("WP-32 закончившегося дома нет", s == 200 and all(i.get("id") != iid for i in (js or {}).get("items", [])), f"({s})")

    section("План недели")
    # Задача 09: «Кухня» видна всем, меняет владелица; без автоплана план не собирается; собрать и утвердить следующую
    # неделю — владелица, помощница видит план; утверждение в список покупок не пишет (SHOP-48). В конце автоплан
    # выключается обратно — остальные шаги идут как раньше.
    s, js, _ = call("GET", "/admin/api/kitchen-rules", token=tokH, org=orgA)
    check("WP-29 «Кухня» видна помощнице", s == 200 and (js or {}).get("autoplan") is False, f"({s} {js})")
    s, _, _ = call("PUT", "/admin/api/kitchen-rules", {"autoplan": True}, tokH, orgA)
    expect("WP-29 помощница «Кухню» не меняет", s, 403)
    nxt = (date.fromisoformat(today) + timedelta(days=7)).isoformat()
    s, js, _ = call("POST", "/admin/api/week-plans/build", {"week": nxt}, tokA, orgA)
    check("WP-27 без автоплана план не собирается", s == 400 and (js or {}).get("code") == "autoplan_off", f"({s} {js})")
    s, _, _ = call("PUT", "/admin/api/kitchen-rules", {"autoplan": True}, tokA, orgA)
    expect("WP-27 автоплан включён", s, 200)
    _, before, _ = call("GET", "/helper/api/shopping", token=tokA, org=orgA)
    s, plan, _ = call("POST", "/admin/api/week-plans/build", {"week": nxt}, tokA, orgA)
    check("WP-27 черновик недели", s == 200 and (plan or {}).get("state") == "draft" and (plan or {}).get("version") == 1, f"({s} {plan})")
    s, _, _ = call("POST", "/admin/api/week-plans/build", {"week": nxt}, tokH, orgA)
    expect("WP-27 помощница план не собирает", s, 403)
    s, js, _ = call("GET", f"/admin/api/week-plans?week={nxt}", token=tokH, org=orgA)
    check("WP-27 помощница видит черновик", s == 200 and ((js or {}).get("draft") or {}).get("id") == (plan or {}).get("id"), f"({s})")
    s, js, _ = call("POST", f"/admin/api/week-plans/{(plan or {}).get('id')}/approve", {"version": 99}, tokA, orgA)
    check("WP-26 старая версия — 409", s == 409 and (js or {}).get("code") == "version_conflict", f"({s} {js})")
    s, js, _ = call("POST", f"/admin/api/week-plans/{(plan or {}).get('id')}/approve", {"version": (plan or {}).get("version")}, tokA, orgA)
    check("WP-27 план утверждён", s == 200 and (js or {}).get("state") == "approved", f"({s} {js})")
    _, after, _ = call("GET", "/helper/api/shopping", token=tokA, org=orgA)
    check("SHOP-48 утверждение не пишет в список", len((before or {}).get("items", [])) == len((after or {}).get("items", [])), "")
    s, _, _ = call("PUT", "/admin/api/kitchen-rules", {"autoplan": False}, tokA, orgA)
    expect("WP-27 автоплан выключен обратно", s, 200)

    section("Онбординг")
    # Дом заводят без названия дома, день — на послезавтра (в любом поясе дома это будущее), задачи няни — с меткой.
    s, tokO, orgO = register("onb")
    expect("ONB-50 дом для онбординга", s, 201)
    later = (datetime.now(HOME_TZ) + timedelta(days=2)).strftime("%Y-%m-%d")
    every = [1, 2, 3, 4, 5, 6, 7]
    plan = {"draft_id": "smoke-" + RUN, "people": [{"key": "nanny", "role": "helper", "label": "няня"}],
            "tasks": [{"key": "breakfast", "title": "Завтрак", "kind": "food", "time_mode": "exact", "times": ["08:30"],
                       "weekdays": every, "start_date": later, "person_key": "nanny"},
                      {"key": "clean_kitchen", "title": "Убрать кухню", "kind": "clean", "time_mode": "any", "times": [],
                       "weekdays": every, "start_date": later, "person_key": None}]}
    s, js, _ = call("POST", f"/orgs/{orgO}/plan", plan, tokO, orgO)
    rs = {r.get("key"): r for r in (js or {}).get("routines", [])}
    dtB = next((d.get("id") for d in (js or {}).get("dish_types", []) if d.get("name") == "Завтрак"), None)
    check("ONB-50 день сохранён: еда с типом «Завтрак», задача няни с меткой",
          s == 201 and [d.get("name") for d in (js or {}).get("dish_types", [])] == ["Завтрак"]
          and rs.get("breakfast", {}).get("assignee_label") == "няня", f"({s} {js})")
    s, js, _ = call("POST", f"/orgs/{orgO}/plan", plan, tokO, orgO)
    _, rl, _ = call("GET", "/admin/api/routines", token=tokO, org=orgO)
    check("ONB-51 повтор с тем же draft_id ничего не задваивает", s == 200 and len(rl or []) == 2, f"({s} {len(rl or [])})")
    _, js, _ = call("GET", f"/helper/api/schedule/date/{later}", token=tokO, org=orgO)
    brk = next((t for t in (js or {}).get("tasks", []) if t.get("title") == "Завтрак"), {})
    check("ONB-50 задача дня с меткой «няня»", brk.get("assignee_label") == "няня", f"({brk})")
    s, js, _ = call("POST", f"/helper/api/tasks/{brk.get('id')}/complete", {}, tokO, orgO)
    check("ONB-56 будущее не отметить", s == 409 and (js or {}).get("code") == "task_in_future", f"({s} {js})")
    s, js, _ = call("POST", f"/orgs/{orgO}/invites", {"role": "helper", "name": "Smoke Няня", "label": "nanny", "days_off": []}, tokO, orgO)
    invO = js or {}
    check("ONB-53 приглашение с меткой", s == 201 and invO.get("label") == "nanny" and invO.get("days_off") == [], f"({s} {js})")
    s, js, _ = call("GET", f"/invites/{invO.get('token')}")
    check("ONB-55 в ссылке имя позвавшего", s == 200 and bool((js or {}).get("inviter_name")), f"({s} {js})")
    s, js, _ = call("POST", f"/invites/{invO.get('token')}/accept", {"name": "Smoke Няня", "password": PW, "email": email("onbh")})
    expect("ONB-54 няня вступила", s, 200)
    tokN, uidN = (js or {}).get("access"), ((js or {}).get("user") or {}).get("id")
    if tokN:
        created["onbh"] = (tokN, PW)
    call("PATCH", f"/orgs/{orgO}/members/{uidN}/schedule-settings", {"holiday_country": "-"}, tokO, orgO)
    _, rl, _ = call("GET", "/admin/api/routines", token=tokO, org=orgO)
    mine = [r for r in rl or [] if r.get("assigned_to_user_id") == uidN]
    check("ONB-54 задачи с меткой перешли к ней, метки нет", len(mine) == 1 and mine[0].get("assignee_label") == "", f"({rl})")
    _, js, _ = call("GET", f"/helper/api/schedule/date/{later}", token=tokN, org=orgO)
    brk = next((t for t in (js or {}).get("tasks", []) if t.get("title") == "Завтрак"), {})
    check("ONB-54 завтрак в её дне", brk.get("assigned_to_user_id") == uidN and not brk.get("assignee_label"), f"({brk})")
    s, _, _ = call("POST", "/events", {"platform": "web", "events": [{"name": "day_saved", "tasks": 2, "method": "email"}, {"name": "x"}]}, tokO)
    expect("ONB-58 события", s, 204)
    # Модель событий этапа 2: новые события и общие свойства из заголовков (сервер их проверяет; проверка в базе — Go-тесты).
    s, _, _ = call("POST", "/events", {"platform": "ios", "events": [
        {"name": "push_permission_result", "answer": "granted", "offer_source": "evening"},
        {"name": "push_opened", "type": "task_done"},
        {"name": "translate_used", "place": "recipe", "method": "google", "result": "ok"}]},
        tokO, orgO, {"X-App-Platform": "ios", "X-App-Version": "1.0.0"})
    expect("ANL-01 ANL-02 события этапа 2 с общими свойствами", s, 204)
    s, _, _ = call("POST", "/events", {"events": [
        {"name": "usage_summary", "days": 1, "recipe_opened": 1, "items_added": 2, "early_check_tapped": 1, "items_from_recipe": 1},
        {"name": "support_opened", "place": "settings"}]},
        tokO, orgO, {"X-App-Platform": "ios", "X-App-Version": "1.0.0",
                     "X-App-Device": "build=1&osv=18.2&model=iPhone15%2C2&tz=UTC&screen=393x852&dlang=en-US"})
    expect("ANL-13 ANL-14 ключевые действия и устройство", s, 204)
    s, js, _ = call("PATCH", "/auth/me", {"analytics_off": True}, tokO)
    check("ANL-15 «Помогать улучшать приложение» выключается", s == 200 and (js or {}).get("user", {}).get("analytics_off") is True, f"({s} {js})")
    s, _, _ = call("POST", "/events", {"events": [{"name": "support_opened", "place": "settings"}]}, tokO, orgO)
    expect("ANL-15 выключено — события молча не пишутся", s, 204)
    # «Взять из меню» в новом доме: почему пусто, рецепт сразу в заведённые дни, пустое добавление дни не помечает.
    menuO = "/helper/api/shopping/menu?days=4"
    s, js, _ = call("GET", menuO, token=tokO, org=orgO)
    check("SHOP-34 приёмы пищи есть, рецептов нет", s == 200 and (js or {}).get("empty") == "no_recipes"
          and any(m.get("meal") == "Завтрак" for d in (js or {}).get("days", []) for m in d.get("meals", [])), f"({s} {js})")
    s, js, _ = call("POST", "/admin/api/recipes", {"name": "Smoke Овсянка", "ingredients": "", "family_member": "all",
                                                    "is_active": True, "servings": 1, "dish_type_id": dtB}, tokO, orgO)
    expect("SHOP-33 рецепт завтрака", s, 201)
    oat = (js or {}).get("id")
    # «Рецепт по ссылке»: спрашиваем только, включено ли; модель не зовём — это деньги.
    s, js, _ = call("GET", "/admin/api/recipe-links", None, tokO, orgO)
    check("RLNK-09 рецепт по ссылке: включено или нет", s == 200 and isinstance((js or {}).get("enabled"), bool), f"({s} {js})")
    s, js, _ = call("PUT", f"/admin/api/recipes/{oat}/rating", {"rating": 4}, tokO, orgO)
    check("REC-14 оценка одним касанием", s == 200 and (js or {}).get("rating") == 4, f"({s} {js})")
    s, js, _ = call("PUT", f"/admin/api/recipes/{oat}/rating", {"rating": 6}, tokO, orgO)
    check("REC-14 оценка больше 5 — 400", s == 400 and (js or {}).get("code") == "bad_rating", f"({s} {js})")
    s, js, _ = call("GET", menuO, token=tokO, org=orgO)
    day = next((d for d in (js or {}).get("days", []) if d.get("date") == later), {})
    check("SHOP-33 рецепт встал в заведённый день", any("Smoke Овсянка" in m.get("dishes", []) for m in day.get("meals", [])), f"({day})")
    check("SHOP-34 у блюда нет продуктов", (js or {}).get("empty") == "no_products"
          and [d.get("name") for d in (js or {}).get("no_products", [])] == ["Smoke Овсянка"], f"({js})")
    s, js, _ = call("POST", "/helper/api/shopping/menu", {"days": 4, "op_id": str(uuid.uuid4())}, tokO, orgO)
    check("SHOP-35 пустое добавление не помечает дни", s == 200 and (js or {}).get("added_days") == [], f"({s} {js})")
    s, js, _ = call("GET", menuO, token=tokO, org=orgO)
    check("SHOP-58 «Взять из меню»: changed_days и covered", s == 200 and (js or {}).get("changed_days") == []
          and (js or {}).get("covered") == [] and (js or {}).get("changed_products") == 0, f"({s} {js})")
    week_from = (date.fromisoformat((js or {}).get("from")) + timedelta(days=5)).isoformat()
    s, js, _ = call("GET", f"/helper/api/shopping/menu?days=7&from={week_from}", token=tokO, org=orgO)
    check("SHOP-63 меню с выбранного дня: 7 дней от него", s == 200 and (js or {}).get("from") == week_from
          and len((js or {}).get("days", [])) == 7, f"({s} {js})")
    s, _, _ = call("GET", "/helper/api/shopping/menu?days=7&from=soon", token=tokO, org=orgO)
    expect("SHOP-63 непонятная дата — 400", s, 400)

    section("Покупки")
    shop = "/helper/api/shopping"
    op = lambda: str(uuid.uuid4())
    s, js, _ = call("GET", shop, token=tokH, org=orgA)
    check("SHOP-22 живой список пуст", s == 200 and (js or {}).get("items") == [] and (js or {}).get("trip") is None, f"({s} {js})")
    cid = op()
    s, milk, _ = call("POST", f"{shop}/items", {"client_id": cid, "item": "Молоко", "quantity": "1 л"}, tokH, orgA)
    expect("SHOP-22 помощник добавил", s, 201)
    s, js, _ = call("POST", f"{shop}/items", {"client_id": cid, "item": "Молоко", "quantity": "1 л"}, tokH, orgA)
    check("SHOP-22 повтор client_id не создаёт второй", s == 200 and (js or {}).get("id") == (milk or {}).get("id"), f"({s})")
    s, _, _ = call("POST", f"{shop}/items", {"client_id": op(), "item": "молоко", "quantity": "2 l"}, tokA, orgA)
    expect("SHOP-22 такой уже есть", s, 409)
    s, js, _ = call("POST", f"{shop}/items", {"client_id": op(), "item": "молоко", "quantity": "2 l", "merge": True}, tokA, orgA)
    check("SHOP-22 количества складываются", s == 200 and (js or {}).get("parts") == [{"amount": 3, "unit": "л"}], f"({s} {js})")
    s, bread, _ = call("POST", f"{shop}/items", {"client_id": op(), "item": "Хлеб"}, tokA, orgA)
    expect("SHOP-22 хлеб", s, 201)
    mid, bid = (milk or {}).get("id"), (bread or {}).get("id")
    s, js, _ = call("PATCH", f"{shop}/items/{bid}", {"quantity": "2 шт"}, tokH, orgA)
    check("SHOP-22 правка", s == 200 and (js or {}).get("quantity") == "2 шт" and (js or {}).get("item") == "Хлеб", f"({s} {js})")
    check("SHOP-DEPT-02 отдел по словарю", (js or {}).get("category") == "bakery", f"({js})")
    s, js, _ = call("PATCH", f"{shop}/items/{bid}", {"category": "grocery"}, tokH, orgA)
    check("SHOP-DEPT-02 выбрали отдел", s == 200 and (js or {}).get("category") == "grocery", f"({s} {js})")
    s, js, _ = call("PATCH", f"{shop}/items/{bid}", {"category": "other"}, tokH, orgA)
    check("SHOP-DEPT-02 «Другое» не выбрать", s == 400 and (js or {}).get("code") == "bad_category", f"({s} {js})")
    # Прошедшие дни (решение 21.12.2026): блок «Блюда уже прошли» — отдельным полем; «Ещё нужно» и «Убрать все».
    s, js, _ = call("GET", shop, token=tokH, org=orgA)
    check("SHOP-55 блок «Блюда уже прошли» отдельно", s == 200 and (js or {}).get("past") == [], f"({s} {js})")
    s, js, _ = call("POST", f"{shop}/items/{bid}/keep", None, tokH, orgA)
    check("SHOP-57 «Ещё нужно» у пункта не из блока — как есть", s == 200 and (js or {}).get("item") == "Хлеб", f"({s} {js})")
    s, js, _ = call("POST", f"{shop}/past/clear", {"op_id": op()}, tokH, orgA)
    check("SHOP-57 «Убрать все» в пустом блоке", s == 200 and (js or {}).get("removed") == 0, f"({s} {js})")
    tick = {"op_id": op(), "done": True, "at": datetime.now(timezone.utc).isoformat()}
    s, _, _ = call("POST", f"{shop}/items/{mid}/tick", tick, tokA, orgA)
    expect("SHOP-24 отметка", s, 200)
    s, _, _ = call("POST", f"{shop}/items/{mid}/tick", tick, tokA, orgA)
    expect("SHOP-24 повтор op_id", s, 200)
    s, js, _ = call("POST", f"{shop}/items/{mid}/tick", {"op_id": op(), "done": True}, tokH, orgA)
    check("SHOP-24 второй отмечает — кто первый", s == 409 and (js or {}).get("by_name"), f"({s} {js})")
    s, _, _ = call("DELETE", f"{shop}/items/{mid}", None, tokH, orgA)
    expect("SHOP-24 из чужой корзины не удаляется", s, 409)
    s, js, _ = call("GET", shop, token=tokA, org=orgA)
    check("SHOP-24 поход идёт, купленное внизу", s == 200 and (js or {}).get("trip") and [i["purchased"] for i in js["items"]] == [False, True], f"({s})")
    # Сборки 3–5 и открытые вкладки.
    s, js, _ = call("GET", "/helper/api/shopping-lists", token=tokH, org=orgA)
    lists = js if isinstance(js, list) else []
    check("SHOP-31 старым приложениям — одна открытая запись", s == 200 and len(lists) == 1 and lists[0].get("total") == 2, f"({s} {js})")
    lid = lists[0]["id"] if lists else 0
    s, _, _ = call("POST", f"/helper/api/shopping-lists/{lid}/send", {}, tokH, orgA)
    expect("SHOP-31 «отправить» ничего не делает", s, 200)
    s, js, _ = call("POST", f"/helper/api/shopping-lists/{lid}/items", {"item": "сыр"}, tokH, orgA)
    expect("SHOP-31 пункт из старого приложения", s, 201)
    s, js, _ = call("DELETE", f"/helper/api/shopping-lists/{lid}", None, tokA, orgA)
    expect("SHOP-31 живой список не удаляется", s, 409)
    s, f, _ = call("POST", f"{shop}/finish", {"op_id": op()}, tokA, orgA)
    check("SHOP-24 «Закончить»", s == 200 and (f or {}).get("bought") == 1 and (f or {}).get("total") == 3 and f.get("trip_id"), f"({s} {f})")
    s, js, _ = call("GET", f"{shop}/history", token=tokH, org=orgA)
    rows = js if isinstance(js, list) else []
    check("SHOP-24 история", s == 200 and len(rows) == 1 and rows[0].get("names") == ["Молоко"], f"({s} {js})")
    s, js, _ = call("GET", f"{shop}/history/{(f or {}).get('trip_id')}", token=tokH, org=orgA)
    check("SHOP-24 поход в истории", s == 200 and len((js or {}).get("other", [])) == 1 and len(js.get("left", [])) == 2, f"({s} {js})")
    s, js, _ = call("GET", f"{shop}/menu?days=3", token=tokH, org=orgA)
    check("SHOP-28 взять из меню: три дня", s == 200 and len((js or {}).get("days", [])) == 3 and "add" in js and "pantry" in js, f"({s})")
    s, js, _ = call("POST", f"{shop}/menu", {"days": 3, "op_id": op()}, tokH, orgA)
    check("SHOP-28 добавить дни", s == 200 and isinstance((js or {}).get("added_days"), list), f"({s} {js})")
    s, js, _ = call("POST", f"{shop}/pantry", {"item": "Соль"}, tokH, orgA)
    check("SHOP-30 «+ Соль»", s == 200 and (js or {}).get("item", "").lower().startswith("соль"), f"({s} {js})")
    s, _, _ = call("DELETE", f"{shop}/items/{bid}", None, tokH, orgA)
    expect("SHOP-22 удалить", s, 204)

    section("Загрузка рецептов")
    call("POST", "/admin/api/recipes", {"name": "Smoke импорт", "ingredients": "Рис — 80 г", "family_member": "all",
                                        "is_active": True, "servings": 1}, tokA, orgA)
    text = ("## Smoke импорт\nИнгредиенты:\nРис — 80 г\n\n"
            "## Smoke новый\nType: Smoke тип\nServings: 1 · Prep: 5 min · Cooking: 10 min\n"
            "Link: https://example.com/smoke\nIngredients:\nEggs — 2 pcs\nHow to cook:\nFry.\n\n"
            "## Smoke пустой\nИнгредиенты:\n")
    s, _, _ = call("POST", "/admin/api/recipe-imports", {"text": text, "dry_run": True}, tokH, orgA)
    expect("RIMP-02 помощник не загружает рецепты", s, 403)
    s, js, _ = call("POST", "/admin/api/recipe-imports", {"text": text, "dry_run": True}, tokA, orgA)
    st = [(i.get("status"), i.get("new_dish_type")) for i in (js or {}).get("items") or []]
    check("RIMP-01 предпросмотр: дубль, новый с новым типом, ошибка",
          s == 200 and st == [("duplicate", ""), ("new", "Smoke тип"), ("error", "")], f"({s} {st})")
    call("POST", "/admin/api/recipes", {"name": "Smoke лосось", "ingredients": "Salmon fillet — 100 g", "family_member": "all",
                                        "is_active": True, "servings": 1}, tokA, orgA)
    s, js, _ = call("POST", "/admin/api/recipe-imports", {"text": "## Smoke похожий\nIngredients:\nSalmon — 100 g\n",
                                                          "dry_run": True}, tokA, orgA)
    ws = [w for i in (js or {}).get("items") or [] for w in i.get("warnings") or [] if w.get("code") == "similar_product"]
    check("RIMP-20 предпросмотр: в доме уже есть похожий продукт",
          s == 200 and len(ws) == 1 and ws[0].get("value") == "Salmon" and ws[0].get("product") == "Salmon fillet", f"({s} {ws})")
    s, js, _ = call("POST", "/admin/api/recipe-imports", {"text": text, "decisions": [
        {"index": 1, "action": "skip"}, {"index": 2, "action": "create"}, {"index": 3, "action": "create"}]}, tokA, orgA)
    check("RIMP-01 сохранить: 1 добавлен, 2 пропущены",
          s == 201 and (js or {}).get("created") == 1 and (js or {}).get("skipped") == 2, f"({s} {js})")
    imp_id = (js or {}).get("import_id")
    new_id = ((js or {}).get("recipes") or [{}])[0].get("id")
    s, js, _ = call("GET", f"/admin/api/recipes/{new_id}", token=tokA, org=orgA)
    check("RIMP-01 рецепт: «готовим сейчас», источник, время", s == 200 and (js or {}).get("is_active")
          and (js or {}).get("source_url") == "https://example.com/smoke" and (js or {}).get("cook_time") == 10, f"({s} {js})")
    s, js, _ = call("DELETE", f"/admin/api/recipe-imports/{imp_id}", None, tokA, orgA)
    check("RIMP-04 отменить загрузку", s == 200 and (js or {}).get("deleted") == 1, f"({s} {js})")
    s, _, _ = call("GET", f"/admin/api/recipes/{new_id}", token=tokA, org=orgA)
    expect("RIMP-04 рецепт загрузки удалён", s, 404)
    # Убранные рецепты и правило оценок (recipe-cleanup): 1–2 убирает, 3–5 возвращает, руками — remove/restore.
    s, js, _ = call("POST", "/admin/api/recipes", {"name": "Smoke убрать", "ingredients": "Рис — 80 г", "servings": 1}, tokA, orgA)
    rm_id = (js or {}).get("id")
    s, js, _ = call("PUT", f"/admin/api/recipes/{rm_id}/rating", {"rating": 2}, tokA, orgA)
    check("REC-19 оценка 2 убирает рецепт", s == 200 and (js or {}).get("is_active") is False
          and (js or {}).get("removed_reason") == "rating" and isinstance((js or {}).get("replaced"), list), f"({s} {js})")
    s, js, _ = call("PUT", f"/admin/api/recipes/{rm_id}/rating", {"rating": 4}, tokA, orgA)
    check("REC-19 оценка 4 возвращает убранный оценкой", s == 200 and (js or {}).get("is_active") is True
          and (js or {}).get("restored") is True and (js or {}).get("rated_at"), f"({s} {js})")
    s, js, _ = call("GET", f"/admin/api/recipes/{rm_id}/menu-use", token=tokA, org=orgA)
    check("REC-16 где стоит в меню", s == 200 and isinstance((js or {}).get("uses"), list), f"({s} {js})")
    s, _, _ = call("POST", f"/admin/api/recipes/{rm_id}/remove", {}, tokH, orgA)
    expect("REC-16 помощник не убирает", s, 403)
    s, js, _ = call("POST", f"/admin/api/recipes/{rm_id}/remove", {}, tokA, orgA)
    check("REC-16 убрать руками", s == 200 and ((js or {}).get("recipe") or {}).get("removed_reason") == "manual"
          and isinstance((js or {}).get("replaced"), list), f"({s} {js})")
    s, js, _ = call("PUT", f"/admin/api/recipes/{rm_id}/rating", {"rating": 5}, tokA, orgA)
    check("REC-19 оценка не возвращает убранный руками", s == 200 and (js or {}).get("is_active") is False, f"({s} {js})")
    s, js, _ = call("POST", f"/admin/api/recipes/{rm_id}/restore", {}, tokA, orgA)
    check("REC-17 вернуть: оценка снята", s == 200 and (js or {}).get("is_active") is True and (js or {}).get("rating") == 0, f"({s} {js})")
    s, js, _ = call("POST", f"/admin/api/recipes/{rm_id}/fix-done", {}, tokA, orgA)
    check("REC-21 «Оставить как есть»", s == 200 and (js or {}).get("fix_done_at"), f"({s} {js})")
    call("DELETE", f"/admin/api/recipes/{rm_id}", None, tokA, orgA)
    table = ("Название (обязательно);Тип блюда (обязательно);Ингредиенты (обязательно)\n"
             "Smoke CSV;Smoke тип;Рис — 80 г\nSmoke импорт;Smoke тип;Рис — 80 г\nSmoke пусто;Smoke тип;\n")
    b64 = base64.b64encode(table.encode()).decode()
    s, _, _ = call("POST", "/admin/api/recipe-imports/csv", {"data": b64}, tokH, orgA)
    expect("RIMP-11 помощник не загружает файл", s, 403)
    s, js, _ = call("POST", "/admin/api/recipe-imports/csv", {"data": b64}, tokA, orgA)
    js = js or {}
    check("RIMP-10 файл CSV: 1 добавлен, 1 уже есть, 1 не подошёл", s == 200 and js.get("created") == 1
          and [r.get("row") for r in js.get("existing_rows") or []] == [3]
          and [r.get("row") for r in js.get("bad_rows") or []] == [4], f"({s} {js})")
    s, js, _ = call("DELETE", f"/admin/api/recipe-imports/{js.get('import_id')}", None, tokA, orgA)
    check("RIMP-10 отменить загрузку файла", s == 200 and (js or {}).get("deleted") == 1, f"({s} {js})")
    s, js, _ = call("POST", "/admin/api/recipe-imports/csv", {"data": base64.b64encode("Название\nСуп\n".encode()).decode()}, tokA, orgA)
    check("RIMP-11 нет обязательных столбцов → 400 bad_file", s == 400 and (js or {}).get("code") == "bad_file", f"({s} {js})")

    section("Калории рецепта")
    s, js, _ = call("POST", "/admin/api/recipes", {"name": "Smoke ккал", "ingredients": "Рис — 80 г", "family_member": "all",
                                                   "servings": 1, "kcal": 320}, tokA, orgA)
    kid = (js or {}).get("id")
    expect("REC-10 создать рецепт с ккал", s, 201)
    call("PUT", f"/admin/api/recipes/{kid}", {"name": "Smoke ккал", "servings": 1}, tokA, orgA)
    s, js, _ = call("GET", f"/admin/api/recipes/{kid}", token=tokA, org=orgA)
    check("REC-10 правка без поля не стирает ккал", s == 200 and (js or {}).get("kcal") == 320, f"({s} {js})")
    s, js, _ = call("PUT", f"/admin/api/recipes/{kid}", {"name": "Smoke ккал", "kcal": 99999}, tokA, orgA)
    check("REC-10 больше 5000 → 400 bad_kcal", s == 400 and (js or {}).get("code") == "bad_kcal", f"({s} {js})")
    call("DELETE", f"/admin/api/recipes/{kid}", None, tokA, orgA)

    section("Короткое название рецепта")
    s, js, _ = call("POST", "/admin/api/recipes", {"name": "Smoke бирьяни с креветками по-хайдарабадски", "ingredients": "Рис — 80 г",
                                                   "servings": 1, "short_name": " Smoke бирьяни "}, tokA, orgA)
    sid = (js or {}).get("id")
    check("WP-62 создать рецепт с short_name (пробелы убраны)", s == 201 and (js or {}).get("short_name") == "Smoke бирьяни", f"({s} {js})")
    call("PUT", f"/admin/api/recipes/{sid}", {"name": "Smoke бирьяни с креветками по-хайдарабадски", "servings": 1}, tokA, orgA)
    s, js, _ = call("GET", f"/admin/api/recipes/{sid}", token=tokA, org=orgA)
    check("WP-62 правка без поля не стирает short_name", s == 200 and (js or {}).get("short_name") == "Smoke бирьяни", f"({s} {js})")
    s, js, _ = call("PUT", f"/admin/api/recipes/{sid}", {"name": "Smoke бирьяни", "short_name": "я" * 41}, tokA, orgA)
    check("WP-62 short_name длиннее 40 → 400 bad_short_name", s == 400 and (js or {}).get("code") == "bad_short_name", f"({s} {js})")
    call("DELETE", f"/admin/api/recipes/{sid}", None, tokA, orgA)

    section("Фото рецепта")
    s, js, _ = call("POST", "/admin/api/recipes", {"name": "Smoke фото", "ingredients": "Рис — 80 г", "family_member": "all",
                                                   "servings": 1}, tokA, orgA)
    pid = (js or {}).get("id")
    s, js, _ = call("GET", f"/admin/api/recipes/{pid}", token=tokA, org=orgA)
    s2, lst, _ = call("GET", "/admin/api/recipes", token=tokA, org=orgA)
    mine = [r for r in (lst or []) if isinstance(r, dict) and r.get("id") == pid]
    check("PHOTO-01 у рецепта массив photos (карточка и список)", s == 200 and (js or {}).get("photos") == []
          and s2 == 200 and len(mine) == 1 and mine[0].get("photos") == [], f"({s} {s2} {(js or {}).get('photos')})")
    s, js, _ = call("POST", f"/admin/api/recipes/{pid}/photos/uploads",
                    {"bytes": 250000, "thumb_bytes": 30000, "width": 1600, "height": 1200}, tokA, orgA)
    js = js or {}
    check("PHOTO-02 загрузка: 503 photos_off без бакета или 200 со ссылками",
          (s == 503 and js.get("code") == "photos_off")
          or (s == 200 and bool(js.get("upload_id")) and str(js.get("url", "")).startswith("https://")
              and str(js.get("thumb_url", "")).startswith("https://") and (js.get("headers") or {}).get("Content-Type") == "image/jpeg"),
          f"({s} {js.get('code')})")
    call("DELETE", f"/admin/api/recipes/{pid}", None, tokA, orgA)
    s, js, _ = call("POST", "/admin/api/recipe-imports", {"text": "## Smoke ккал списком\nПорций: 1 · Ккал: 450\nИнгредиенты:\nРис — 80 г\n",
                                                          "dry_run": True}, tokA, orgA)
    items = (js or {}).get("items") or [{}]
    check("RIMP-13 «Ккал: 450» в загрузке списком", s == 200 and items[0].get("kcal") == 450, f"({s} {js})")
    s, js, _ = call("POST", "/admin/api/recipe-imports", {"text": "## Smoke не готовим\nСейчас готовим: нет\nИнгредиенты:\nРис — 80 г\n",
                                                          "dry_run": True}, tokA, orgA)
    items = (js or {}).get("items") or [{}]
    check("RIMP-14 «Сейчас готовим: нет» в загрузке списком", s == 200 and items[0].get("cooking_now") is False, f"({s} {js})")

    section("Изоляция домов")
    s, tokB, orgB = register("b")
    expect("AUTH-01 регистрация второго дома", s, 201)
    s, _, _ = call("GET", f"/admin/api/tasks/{taskA}", token=tokB, org=orgB)
    expect("SEC-01 чужая задача по id", s, 404)
    s, _, _ = call("GET", "/helper/api/schedule/today", token=tokB, org=orgA)
    expect("SEC-02 чужой дом через X-Org-Id", s, 403)
    s, _, _ = call("GET", f"/orgs/{orgA}/settings", token=tokB, org=orgB)
    expect("SEC-06 чужой дом в адресе", s, 403)
    # В доме A есть свой приём пищи и зона — им есть куда «протечь». Дом B пустой.
    s, _, _ = call("POST", "/admin/api/regenerate-schedule", {}, tokA, orgA)
    expect("SCHED-04 пересборка дней своего дома", s, 200)
    call("POST", "/admin/api/regenerate-schedule", {}, tokB, orgB)
    s, js, _ = call("GET", "/helper/api/schedule/today", token=tokB, org=orgB)
    tasksB = (js or {}).get("tasks", [])
    titlesB = [t.get("title") or "" for t in tasksB]
    _, jsA, _ = call("GET", "/helper/api/schedule/today", token=tokA, org=orgA)
    tasksA = (jsA or {}).get("tasks", [])
    titlesA = [t.get("title") or "" for t in tasksA]
    shared_ids = {t.get("id") for t in tasksA} & {t.get("id") for t in tasksB}
    check("SEC-03 в расписании B нет задач, еды и уборки A, у A они есть",
          s == 200 and not shared_ids and not any("smoke" in t.lower() for t in titlesB)
          and any("кухня" in t.lower() for t in titlesA) and any("перекус" in t.lower() for t in titlesA),
          f"(B={titlesB}, A={titlesA}, общие id={shared_ids})")
    s1, js1, _ = call("GET", "/admin/api/mealtimes", token=tokB, org=orgB)
    s2, js2, _ = call("GET", "/admin/api/routines", token=tokB, org=orgB)
    check("MEAL-01 новый дом начинает с пустого «Ритма дома»", s1 == 200 and not js1 and s2 == 200 and js2 == [],
          f"({s1} {js1} / {s2} {js2})")

    # Еда в дне: порции на день и замена блюда с «Вернуть» (дом A, сегодняшний приём пищи; блюдо ставим сами).
    mealA = next((t for t in tasksA if t.get("task_type") == "meal"), None)
    if mealA:
        ids = []
        for name in ("Smoke блюдо", "Smoke замена"):
            _, rec, _ = call("POST", "/admin/api/recipes", {"name": name, "ingredients": "Рис — 80 г",
                                                             "family_member": "all", "is_active": True, "servings": 1}, tokA, orgA)
            ids.append((rec or {}).get("id"))
        dish, alt = ids
        call("POST", f"/admin/api/tasks/{mealA['id']}/recipes", {"recipe_id": dish}, tokA, orgA)
        s, js, _ = call("PUT", f"/admin/api/tasks/{mealA['id']}/servings", {"servings": 3}, tokA, orgA)
        check("MEALDAY-01 порции на день", s == 200 and (js or {}).get("servings") == 3 and (js or {}).get("usual_servings"), f"({s} {js})")
        s, _, _ = call("PUT", f"/admin/api/tasks/{mealA['id']}/servings", {"servings": 2}, tokH, orgA)
        expect("MEALDAY-01 помощник не меняет порции", s, 403)
        call("PUT", f"/admin/api/tasks/{mealA['id']}/servings", {"servings": 0}, tokA, orgA)
        s, js, _ = call("POST", f"/admin/api/tasks/{mealA['id']}/swap", {"from_recipe_id": dish, "to_recipe_id": alt}, tokA, orgA)
        sw = ((js or {}).get("swaps") or [{}])[0]
        check("MEALDAY-02 замена блюда", s == 200 and sw.get("original_recipe_id") == dish and sw.get("current_recipe_id") == alt, f"({s} {js})")
        s, js, _ = call("POST", f"/admin/api/tasks/{mealA['id']}/swap/undo", {"recipe_id": alt}, tokA, orgA)
        got = [r.get("id") for r in (js or {}).get("recipes") or []]
        check("MEALDAY-02 «Вернуть» — снова исходное блюдо", s == 200 and got == [dish] and not (js or {}).get("swaps"), f"({s} {js})")
        s, js, _ = call("PUT", f"/admin/api/tasks/{mealA['id']}", {"title": mealA["title"], "description": mealA.get("description", ""),
                        "time": mealA.get("time", ""), "end_time": mealA.get("end_time", ""), "priority": "mid"}, tokA, orgA)
        got = [r.get("id") for r in (js or {}).get("recipes") or []]
        check("MEALDAY-06 правка важности не стирает блюда", s == 200 and got == [dish] and (js or {}).get("priority") == "mid", f"({s} {js})")
    else:
        check("MEALDAY-01 в дне дома A есть приём пищи", False, f"({titlesA})")

    section("Команда и роли")
    s, js, _ = call("POST", f"/orgs/{orgA}/invites", {"email": email("adm"), "role": "admin", "name": "Smoke Админ"}, tokA, orgA)
    expect("ROLE-16 приглашение с именем", s, 201)
    s, js, _ = call("POST", f"/invites/{(js or {}).get('token')}/accept", {"name": "Свое имя", "password": PW, "email": email("adm")})
    expect("ROLE-16 админ принял приглашение", s, 200)
    tokAdm = (js or {}).get("access")
    admId = ((js or {}).get("user") or {}).get("id")
    if tokAdm:
        created["adm"] = (tokAdm, PW)
    s, js, _ = call("GET", f"/orgs/{orgA}/members", token=tokA, org=orgA)
    names = {m.get("user_id"): m.get("name") for m in (js or [])}
    check("ROLE-16 в команде имя, которое человек указал сам", names.get(admId) == "Свое имя", f"({names})")
    helperId = next((m.get("user_id") for m in (js or []) if m.get("role") == "helper"), None)
    s, js, _ = call("PATCH", f"/orgs/{orgA}/members/{helperId}", {"role": "manager"}, tokAdm, orgA)
    check("ROLE-11 админ меняет роль помощника", s == 200 and (js or {}).get("role") == "manager", f"({s} {js})")
    switches("NOTIF-42 переключатели: ведут несколько, помощников нет", tokA, orgA, ["morning", "remind", "changes", "digest", "important"], True)
    s, _, _ = call("PATCH", f"/orgs/{orgA}/members/{helperId}", {"role": "helper"}, tokAdm, orgA)
    expect("ROLE-11 роль вернули", s, 200)
    s, _, _ = call("PATCH", f"/orgs/{orgA}/members/{helperId}", {"name": "Не своё имя"}, tokAdm, orgA)
    expect("INV-31 чужое имя не поменять", s, 403)
    s, _, _ = call("PATCH", f"/orgs/{orgA}/members/{helperId}", {"name": ""}, tokAdm, orgA)
    expect("INV-31 вернуть собственное имя можно", s, 200)
    s, _, _ = call("PATCH", f"/orgs/{orgA}/members/{helperId}", {"role": "owner"}, tokAdm, orgA)
    expect("ROLE-11 роль owner не выдаётся", s, 400)
    # LANG-03: сервер принимает все языки приложения и отвергает незнакомые
    for code in ("es", "fil", "id", "el", "uk", "ne", "si", "ar"):
        s, js, _ = call("PATCH", "/auth/me", {"locale": code}, tokA)
        check(f"LANG-03 язык {code} сохраняется", s == 200, f"({s} {js})")
    s, js, _ = call("GET", "/auth/me", token=tokA)
    check("LANG-03 /auth/me отдаёт выбранный язык", ((js or {}).get("user") or {}).get("locale") == "ar", f"({js})")
    s, _, _ = call("PATCH", "/auth/me", {"locale": "de"}, tokA)
    expect("LANG-03 незнакомый язык", s, 400)
    s, _, _ = call("PATCH", "/auth/me", {"locale": "ru"}, tokA)
    expect("LANG-03 язык вернули", s, 200)
    # LANG-11: часовой пояс устройства → пояс дома, неделя с воскресенья в Заливе
    s, js, _ = call("POST", "/auth/register", {"email": email("gulf"), "password": PW, "org_name": "Smoke gulf", "locale": "ar", "timezone": "Asia/Riyadh"})
    tokG = (js or {}).get("access")
    orgG = next((m["organization_id"] for m in (js or {}).get("memberships", []) if m.get("status") == "active"), None)
    if tokG:
        created["gulf"] = (tokG, PW)
    s, js, _ = call("GET", f"/orgs/{orgG}/settings", token=tokG, org=orgG)
    check("LANG-11 дом в Эр-Рияде: пояс и неделя с воскресенья", s == 200 and (js or {}).get("timezone") == "Asia/Riyadh" and (js or {}).get("week_start") == 7, f"({s} {js})")
    # LANG-51: языки людей дома — в настройках (для автоперевода в приложении); LANG-53: события автоперевода.
    check("LANG-51 языки людей дома в настройках", (js or {}).get("member_langs") == ["ar"], f"({js})")
    s, _, _ = call("POST", "/events", {"events": [{"name": "translate_original", "place": "task"},
        {"name": "usage_summary", "days": 1, "translated_auto": 3, "translate_failed": 0, "translate_unavailable": 0}]}, tokG, orgG)
    expect("LANG-53 события автоперевода", s, 204)
    s, js, _ = call("GET", "/auth/me", token=tokA)
    ownerId = ((js or {}).get("user") or {}).get("id")
    s, _, _ = call("PATCH", f"/orgs/{orgA}/members/{ownerId}", {"role": "helper"}, tokAdm, orgA)
    expect("ROLE-11 основного админа не понизить", s, 403)
    s, _, _ = call("PUT", f"/orgs/{orgA}/settings", {}, tokAdm, orgA)
    expect("ROLE-10 админ меняет настройки дома", s, 200)
    s, _, _ = call("POST", f"/orgs/{orgA}/leave", {}, tokA, orgA)
    expect("ROLE-13 основной админ не покидает команду", s, 409)
    s, _, _ = call("POST", f"/orgs/{orgA}/transfer-ownership", {"user_id": admId, "password": "wrong-pass"}, tokA, orgA)
    expect("ROLE-14 передача с неверным паролем", s, 403)
    s, _, _ = call("POST", f"/orgs/{orgA}/transfer-ownership", {"user_id": admId, "password": PW}, tokA, orgA)
    expect("ROLE-14 передача роли админу", s, 204)
    s, _, _ = call("POST", f"/orgs/{orgA}/transfer-ownership", {"user_id": ownerId, "password": PW}, tokAdm, orgA)
    expect("ROLE-14 роль вернули обратно", s, 204)
    s, _, _ = call("DELETE", "/auth/me", {"password": PW}, tokA)
    expect("ROLE-12 основной админ без решения про дом — 409", s, 409)
    s, _, _ = call("POST", f"/orgs/{orgA}/leave", {}, tokAdm, orgA)
    expect("ROLE-13 админ покидает команду", s, 204)
    s, _, _ = call("GET", f"/orgs/{orgA}/members", token=tokAdm, org=orgA)
    expect("ROLE-13 после выхода дома нет", s, 403)
    s, js, _ = call("POST", f"/orgs/{orgA}/invites", {"email": email("mgr"), "role": "manager", "name": "Smoke Модератор"}, tokA, orgA)
    s, js, _ = call("POST", f"/invites/{(js or {}).get('token')}/accept", {"name": "Smoke Модератор", "password": PW, "email": email("mgr")})
    tokMgr = (js or {}).get("access")
    mgrId = ((js or {}).get("user") or {}).get("id")
    if tokMgr:
        created["mgr"] = (tokMgr, PW)
    s, _, _ = call("DELETE", f"/orgs/{orgA}/members/{helperId}", None, tokMgr, orgA)
    expect("ROLE-13 модератор не убирает людей", s, 403)
    s, _, _ = call("DELETE", f"/orgs/{orgA}/members/{mgrId}", None, tokA, orgA)
    expect("ROLE-13 убрать из команды", s, 204)
    s, _, _ = call("GET", "/helper/api/schedule/today", token=tokMgr, org=orgA)
    expect("ROLE-13 убранный не видит дом", s, 403)

    section("Почта")
    s, _, _ = call("POST", "/auth/email", {"current_password": "wrong-pass", "new_email": email("b2")}, tokB)
    expect("AUTH-EMAIL-01 смена почты с неверным паролем", s, 403)
    s, js_free, _ = call("POST", "/auth/email", {"current_password": PW, "new_email": email("b-free")}, tokB)
    s2, js_busy, _ = call("POST", "/auth/email", {"current_password": PW, "new_email": email("a")}, tokB)
    check("AUTH-EMAIL-04 занятый адрес отвечает так же, как свободный", s == s2 == 202, f"({s} / {s2})")
    mark = log_len()
    s, js, _ = call("POST", "/auth/email", {"current_password": PW, "new_email": email("b2")}, tokB)
    expect("AUTH-EMAIL-01 запрос смены почты", s, 202)
    s, js, _ = call("GET", "/auth/email", token=tokB)
    check("AUTH-EMAIL-02 «ожидает подтверждения»", s == 200 and ((js or {}).get("pending") or {}).get("email") == email("b2"), f"({s} {js})")
    s, _, _ = call("POST", "/auth/login", {"email": email("b"), "password": PW})
    expect("AUTH-EMAIL-02 до подтверждения вход по старой почте", s, 200)
    if args.mail_log:
        link = mail_link("confirm-email", mark)
        check("AUTH-EMAIL-01 ссылка подтверждения в письме", bool(link), "(в логе нет ссылки — сервер запущен с MAIL_DEV_LOG=1?)")
        cancel = mail_link("cancel-email", mark)
        check("AUTH-EMAIL-03 ссылка «это не я» в письме на старый адрес", bool(cancel))
        if link:
            token = link.split("token=")[1]
            s, _, _ = call("POST", "/auth/email/check", {"token": token})
            expect("AUTH-EMAIL-05 ссылка проверяется до действий", s, 200)
            s, js, _ = call("POST", "/auth/email/confirm", {"token": token})
            expect("AUTH-EMAIL-01 подтверждение по ссылке", s, 200)
            s, _, _ = call("POST", "/auth/email/confirm", {"token": token})
            expect("AUTH-EMAIL-05 ссылка одноразовая", s, 410)
            s, js, _ = call("POST", "/auth/login", {"email": email("b2"), "password": PW})
            expect("AUTH-EMAIL-01 вход по новой почте", s, 200)
            s, _, _ = call("POST", "/auth/login", {"email": email("b"), "password": PW})
            expect("AUTH-EMAIL-01 старая почта не работает", s, 401)
            s, _, _ = call("GET", "/auth/me", token=tokB)
            expect("AUTH-EMAIL-01 старые сессии завершены", s, 401)
            if (js or {}).get("access"):
                tokB = js["access"]
                created["b"] = (tokB, PW)
    elif not args.quiet:
        print("  · AUTH-EMAIL полный сценарий пропущен: нужен --mail-log")

    section("Способы входа")
    for prov in ("google", "apple"):  # в смоуке ключей нет
        s, js, _ = call("POST", f"/auth/social/{prov}", {"id_token": "x", "nonce": "x"})
        check(f"SOC-04 {prov} без ключей выключен", s == 404 and (js or {}).get("code") == "method_disabled", f"({s} {js})")
    s, js, _ = call("GET", "/auth/methods", token=tokB)
    check("SOC-16 способы входа: пароль, без Apple и Google", s == 200 and (js or {}).get("has_password") is True and js.get("identities") == [], f"({s} {js})")
    s, _, _ = call("DELETE", "/auth/methods/google", {"password": PW}, tokB)
    expect("SOC-16 отключить неподключённое", s, 404)
    s, js, _ = call("POST", "/auth/reauth/password", {"password": "wrong-pass"}, tokB)
    expect("SOC-14 подтверждение неверным паролем", s, 403)
    _, providers, _ = call("GET", "/auth/providers")
    if args.mail_log and (providers or {}).get("email_code"):
        mark = log_len()
        s, js, _ = call("POST", "/auth/code", {"email": email("code"), "locale": "ru"})
        expect("CODE-01 код на новый адрес", s, 200)
        rid = (js or {}).get("request_id")
        s, js2, _ = call("POST", "/auth/code", {"email": email("code"), "locale": "ru"})
        check("CODE-03 второй код сразу — рано", s == 429 and (js2 or {}).get("code") == "too_soon", f"({s} {js2})")
        code = mail_code(mark)
        check("CODE-01 код в письме", bool(code), "(в логе нет кода)")
        s, js, _ = call("POST", "/auth/code/verify", {"request_id": rid, "code": "000000" if code != "000000" else "111111"})
        check("CODE-01 неверный код", s == 400 and (js or {}).get("code") == "code_invalid", f"({s} {js})")
        s, js, _ = call("POST", "/auth/code/verify", {"request_id": rid, "code": code})
        check("CODE-01 новый человек — шаг «дом и имя»", s == 200 and (js or {}).get("status") == "signup", f"({s} {js})")
        ticket = (js or {}).get("ticket")
        s, _, _ = call("POST", "/auth/code/verify", {"request_id": rid, "code": code})
        expect("CODE-01 код одноразовый", s, 410)
        s, js, _ = call("POST", "/auth/ticket/signup", {"ticket": ticket, "name": "Smoke Код", "org_name": "Smoke code", "locale": "ru"})
        expect("CODE-01 регистрация по коду", s, 200)
        tokC = (js or {}).get("access")
        s, _, _ = call("POST", "/auth/ticket/signup", {"ticket": ticket, "name": "x", "org_name": "x"})
        expect("SOC-06 билет одноразовый", s, 410)
        s, js, _ = call("DELETE", "/auth/me", {"password": "any-pass"}, tokC)
        check("SOC-14 без пароля нужно подтверждение", s == 403 and (js or {}).get("code") == "reauth_required", f"({s} {js})")
        mark = log_len()
        s, js, _ = call("POST", "/auth/reauth/code", {}, tokC)
        expect("SOC-14 код подтверждения", s, 200)
        s, js, _ = call("POST", "/auth/reauth/code/verify", {"request_id": (js or {}).get("request_id"), "code": mail_code(mark)}, tokC)
        expect("SOC-14 подтверждение кодом", s, 200)
        s, _, _ = call("DELETE", "/auth/me", {"reauth": (js or {}).get("reauth")}, tokC)
        expect("SOC-14 удаление аккаунта без пароля", s, 204)
    elif not args.quiet:
        print("  · CODE: нужен --mail-log и AUTH_EMAIL_CODE=1")

    section("Пароль")
    mark = log_len()
    s, _, _ = call("POST", "/auth/password/forgot", {"email": email("a")})
    expect("PWD-01 «Забыли пароль?»", s, 200)
    if args.mail_log:
        link = mail_link("reset-password", mark)
        check("PWD-01 ссылка в письме", bool(link), "(в логе нет ссылки — сервер запущен с MAIL_DEV_LOG=1?)")
        if link:
            token = link.split("token=")[1]
            newpw = "smoke-new-" + RUN
            s, js, _ = call("POST", "/auth/password/reset", {"token": token, "password": newpw})
            expect("PWD-01 новый пароль по ссылке", s, 200)
            s, _, _ = call("GET", "/auth/me", token=tokA)
            expect("PWD-04 старый токен после сброса", s, 401)
            s, _, _ = call("POST", "/auth/password/reset", {"token": token, "password": "again-" + RUN})
            expect("PWD-02 ссылка одноразовая", s, 410)
            if (js or {}).get("access"):
                created["a"] = (js["access"], newpw)
    elif not args.quiet:
        print("  · PWD-01 полный сценарий пропущен: нужен --mail-log")

    section("Удаление аккаунтов")
    tokA = created["a"][0]
    s, js, _ = call("GET", "/auth/me/homes", token=tokA)
    check("DEL-10 свои дома и люди в них", s == 200 and any(h["org_id"] == orgA and h["members"] >= 1 for h in js["homes"]), f"({s} {js})")
    s, js, _ = call("DELETE", "/auth/me", {"password": created["a"][1], "homes": []}, tokA)
    check("DEL-10 без решения про дом ничего не удаляется", s == 409 and js["homes"][0]["org_id"] == orgA, f"({s} {js})")
    s, _, _ = call("DELETE", "/auth/me", {"password": "wrong-pass"}, tokH)
    expect("DEL-03 неверный пароль при удалении", s, 403)
    ownTok = created["a"][0]
    _, meH, _ = call("GET", "/auth/me", token=tokH)
    idH = ((meH or {}).get("user") or meH or {}).get("id")
    inHome = any(m.get("organization_id") == orgA for m in (meH or {}).get("memberships") or [])
    rdel = None
    if inHome:
        s, js, _ = call("POST", "/admin/api/routines", {"kind": "other", "title": "Smoke дело помощника", "repeat_kind": "weekdays",
            "weekdays": [1, 2, 3, 4, 5, 6, 7], "start_date": today, "time_mode": "any", "assigned_to_user_id": idH}, ownTok, orgA)
        rdel = (js or {}).get("id")
        check("DEL-07 регулярная задача помощника создана", s in (200, 201) and bool(rdel), f"({s} {js})")
    s, _, _ = call("DELETE", "/auth/me", {"password": PW}, tokH)
    expect("DEL-02 удаление помощника", s, 204)
    if rdel:  # чужой дом не пострадал: дело перешло к тому, кто его поставил
        _, js, _ = call("GET", "/admin/api/routines", token=ownTok, org=orgA)
        left = next((r for r in js or [] if r.get("id") == rdel), None)
        check("DEL-07 дело удалённого помощника не потерялось", bool(left) and left.get("assigned_to_user_id") not in (0, None, idH), f"({left})")
    elif not args.quiet:
        print("  · DEL-07: помощник уже не в доме")
    s, _, _ = call("POST", "/auth/login", {"email": email("h"), "password": PW})
    expect("DEL-02 после удаления вход невозможен", s, 401)
    s, _, _ = call("GET", "/auth/me", token=tokH)
    expect("SEC-08 токен удалённого не работает", s, 401)
    created.pop("h", None)
finally:
    for tag, (tok, pw) in created.items():  # уборка даже при падении
        s, _, _ = call("DELETE", "/auth/me", {"password": pw, "delete_home": True}, tok)
        if s != 204:
            print(f"  ! не удалось удалить учётку {tag}: {s}")

print(f"\nИтог: {passed} ✓, {len(fails)} ✗")
for f in fails:
    print("  ✗", f)
sys.exit(1 if fails else 0)
