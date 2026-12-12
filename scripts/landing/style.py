"""Стили сайта для сборки: tokens.css (цвета) и site.css (общее лендинга и гайдов) — вставляются в <style> страниц.

Цвет там, где CSS-переменная не работает (<meta name="theme-color">, картинки og.py), — тоже из tokens.css: hex_of(), rgb_of().
"""
import re
from pathlib import Path

SRC = Path(__file__).resolve().parent


def _css(name):
    """Файл стилей для вставки в страницу: без комментариев и переводов строк."""
    text = re.sub(r"/\*.*?\*/", "", (SRC / name).read_text(encoding="utf-8"), flags=re.S)
    return re.sub(r"\s*\n\s*", "", text) + "\n"


TOKENS = _css("tokens.css")
SITE = _css("site.css")


def hex_of(name):
    """#RRGGBB токена --<name> из tokens.css."""
    m = re.search(rf"--{re.escape(name)}:(#[0-9A-Fa-f]{{6}});", TOKENS)
    if not m:
        raise KeyError(f"tokens.css: нет --{name}")
    return m.group(1)


def rgb_of(name):
    """(r, g, b) токена --<name> — для Pillow."""
    h = hex_of(name)
    return tuple(int(h[i:i + 2], 16) for i in (1, 3, 5))
