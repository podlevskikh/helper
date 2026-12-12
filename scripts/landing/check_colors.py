#!/usr/bin/env python3
"""Цвета сайта — только из scripts/landing/tokens.css (check.sh; правило — AGENTS.md, «Цвета сайта»).

  python3 scripts/landing/check_colors.py           # упасть, если hex, rgb()/rgba()/hsl() стоит вне tokens.css,
                                                    # var(--…) нет в tokens.css или токен в tokens.css никто не берёт
  python3 scripts/landing/check_colors.py --count   # сколько цветовых литералов в исходниках сайта (для отчётов)

Смотрит исходники сайта: шаблоны и скрипты scripts/landing, стили и скрипты landing/site. Собранные страницы
(landing/**/index.html) не смотрит: в них tokens.css вставлен сборкой, а совпадение с шаблонами проверяет build.py --check.
Чужой цвет, который не бренд (логотипы Google и Apple и т. п.), — в ALLOWED с причиной.
"""
import re
import sys
from pathlib import Path

SRC = Path(__file__).resolve().parent
ROOT = SRC.parents[1]
TOKENS = SRC / "tokens.css"

# Где искать: исходники сайта. landing/site/tool/tool-sheet.js собирает tool.py из текстов — цветов в нём нет, но смотрим.
FILES = sorted(
    [p for p in SRC.rglob("*") if p.suffix in {".html", ".css", ".py", ".js"} and p not in (TOKENS, Path(__file__).resolve())]
    + [p for p in (ROOT / "landing" / "site").rglob("*") if p.suffix in {".css", ".js"}]
)

# (файл от корня репозитория, литерал как в файле) → почему можно. Пусто: всё цветное на сайте — бренд.
ALLOWED: dict[tuple[str, str], str] = {}

# #abc, #abcd, #aabbcc, #aabbccdd (не &#123; и не %23 в адресе), rgb(...)/rgba(...)/hsl(...)/hsla(...).
COLOR = re.compile(r"(?<![&\w%])#(?:[0-9a-fA-F]{8}|[0-9a-fA-F]{6}|[0-9a-fA-F]{3,4})\b|%23[0-9a-fA-F]{6}\b|\b(?:rgba?|hsla?)\(")


def literals():
    for p in FILES:
        rel = p.relative_to(ROOT).as_posix()
        for n, line in enumerate(p.read_text(encoding="utf-8").splitlines(), 1):
            for m in COLOR.finditer(line):
                yield rel, n, m.group(0)


def tokens():
    """Токены из tokens.css и токены, которые берут стили сайта (var(--…) в FILES)."""
    defined = set(re.findall(r"^\s*--([a-z0-9-]+):", TOKENS.read_text(encoding="utf-8"), flags=re.M))
    used = set()
    for p in FILES:
        used |= set(re.findall(r"var\(--([a-z0-9-]+)\)", p.read_text(encoding="utf-8")))
    used |= set(re.findall(r"var\(--([a-z0-9-]+)\)", TOKENS.read_text(encoding="utf-8")))
    # style.hex_of("…") / rgb_of("…") — цвет для <meta> и картинок
    for p in FILES:
        used |= set(re.findall(r"(?:hex|rgb)_of\(\"([a-z0-9-]+)\"\)", p.read_text(encoding="utf-8")))
    used |= {n for p in FILES for n in re.findall(r"rgb_of\(n\) for n in \(([^)]*)\)", p.read_text(encoding="utf-8"))
             for n in re.findall(r"\"([a-z0-9-]+)\"", n)}
    return defined, used


def main():
    found = list(literals())
    if "--count" in sys.argv:
        print(len(found))
        return
    errors = [f"{f}:{n}: {lit} — цвет вне tokens.css, возьмите var(--…)" for f, n, lit in found if (f, lit) not in ALLOWED]
    defined, used = tokens()
    errors += [f"var(--{t}) — нет в tokens.css" for t in sorted(used - defined)]
    errors += [f"--{t} в tokens.css никто не берёт — уберите" for t in sorted(defined - used)]
    if errors:
        sys.exit("цвета сайта (AGENTS.md, «Цвета сайта»):\n  " + "\n  ".join(errors))


if __name__ == "__main__":
    main()
