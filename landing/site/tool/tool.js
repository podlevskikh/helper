/* Анкета «Договорённости и первая неделя» (helperday.app/tool). Источник — этот файл; страницы собирает
 * scripts/landing/build.py (tool.py): тексты интерфейса — window.TOOL_UI, тексты листа на всех языках — tool-sheet.js.
 * Ответы живут только в этом браузере (localStorage hd_tool). «Сделать живым планом» кладёт черновик в onboarding_draft —
 * его подхватит приложение на /app после входа (src/core/features/onboarding фронта). PRD: docs/work/rules-tool/PRD.md фронта. */
(function () {
  'use strict';
  var UI = window.TOOL_UI || {};
  var SHEET = window.TOOL_SHEET || {};
  var PAGE_LANG = document.documentElement.lang || 'en';
  var LANGS = ['en', 'es', 'ar', 'id', 'ru', 'fil', 'uk', 'ne', 'si', 'el'];
  // Код языка попадает в разметку (атрибут lang="…"), поэтому из недоверенного ввода
  // (ссылка #s= от постороннего, localStorage) берём только известные коды. Иначе — язык по умолчанию.
  function okLang(l) { return LANGS.indexOf(l) >= 0; }
  function cleanLang(l, dflt) { return okLang(l) ? l : dflt; }
  var HELPER_FIRST = ['ne', 'fil', 'si', 'id', 'en'];
  var RTL = { ar: 1 };
  var KEY = 'hd_tool';
  var DRAFT_KEY = 'onboarding_draft';
  var STEPS = 5;

  // Обычный день ребёнка по возрасту: [ключ, время]. Ключи — строки листа day_<ключ>.
  var DAY = {
    baby: [['wake', '07:00'], ['feed', '07:30'], ['walk', '10:00'], ['nap', '11:30'], ['lunch', '13:00'], ['walk2', '16:00'],
      ['dinner', '18:00'], ['bath', '19:00'], ['bed', '20:00']],
    small: [['wake', '07:30'], ['breakfast', '08:00'], ['walk', '10:00'], ['lunch', '12:30'], ['nap', '13:00'], ['snack', '15:30'],
      ['walk2', '16:30'], ['dinner', '18:30'], ['bath', '19:30'], ['bed', '20:30']],
    school: [['wake', '07:00'], ['breakfast', '07:20'], ['school', '08:00'], ['pickup', '13:30'], ['lunch', '14:00'],
      ['homework', '15:30'], ['activity', '17:00'], ['dinner', '18:30'], ['shower', '20:00'], ['bed', '21:00']]
  };
  // Снята по умолчанию: обычно это делают родители.
  var DAY_OFF = { breakfast: 1, bath: 1, bed: 1, shower: 1 };
  var MEALS = ['breakfast', 'lunch', 'dinner'];
  var MEAL_TIME = { breakfast: '08:30', lunch: '13:00', dinner: '19:00' };
  var ALLERGENS = ['nuts', 'peanuts', 'milk', 'eggs', 'gluten', 'fish', 'seafood', 'honey'];
  var ZONES = [['kitchen', 'd'], ['bathrooms', '2'], ['bedrooms', '2'], ['living', '2'], ['laundry', '3'], ['fridge', '1']];
  var FREQ = ['d', '3', '2', '1', 'h']; // h — раз в 2 недели
  var PER_WEEK = { d: 7, '3': 3, '2': 2, '1': 1, h: 1 };
  // Договорённости: группы и фразы (ag_<ключ> в строках листа). care — только если помощница с ребёнком,
  // nocare — только если без ребёнка, live — если живёт у вас, on — галочка по умолчанию.
  var AGREE = [
    { g: 'child', items: [{ k: 'sweets', on: 1, care: 1 }, { k: 'screen', on: 1, care: 1 }, { k: 'allergy', on: 1, auto: 1 }] },
    { g: 'contact', items: [{ k: 'ill', on: 1, care: 1 }, { k: 'urgent', on: 1, nocare: 1 }, { k: 'broken', on: 1 },
      { k: 'phone', on: 0, care: 1 }, { k: 'talk', on: 1 }] },
    { g: 'time', items: [{ k: 'names', on: 1 }, { k: 'rest', on: 1, live: 1 }, { k: 'evening', on: 0, live: 1 },
      { k: 'dayoff', on: 0, live: 1 }] },
    { g: 'private', items: [{ k: 'privacy', on: 1 }, { k: 'personal', on: 1 }] }
  ];
  var WEEK = ['home', 'kitchen', 'cleaning', 'alone', 'talk'];

  // ── состояние ──────────────────────────────────────────────────────────────────────────────────────────────
  function fresh() {
    var ag = {};
    AGREE.forEach(function (g) { g.items.forEach(function (i) { ag[i.k] = i.on; }); });
    return {
      v: 1, step: 0, lang: SHEET[PAGE_LANG] ? PAGE_LANG : 'en', hl: '', owner: '', helper: '', care: 1,
      kids: [{ name: '', age: '' }], day: null, dayTpl: '', meals: { breakfast: 0, lunch: 1, dinner: 1 }, kidsMeal: 0, noCook: 0,
      allergy: [], zones: ZONES.map(function (z) { return { k: z[0], f: z[1], on: 1 }; }),
      work: { days: [1, 2, 3, 4, 5, 6], from: '08:00', to: '17:00', bfrom: '13:00', bto: '14:00', live: 0 },
      first: nextMonday(), noWeek: 0, week: [1, 1, 1, 1, 1], ag: ag, minutes: '30', evening: '20:00', own: [], pair: 'own',
      moreLangs: 0
    };
  }
  function load() {
    try {
      var s = JSON.parse(localStorage.getItem(KEY) || 'null');
      if (s && s.v === 1) {
        var f = fresh(); for (var k in f) if (!(k in s)) s[k] = f[k];
        s.lang = cleanLang(s.lang, 'en'); s.hl = s.hl ? cleanLang(s.hl, '') : '';
        return s;
      }
    } catch (e) { /* битое — начинаем заново */ }
    return null;
  }
  var st = load() || fresh();
  var shared = null; // лист по ссылке от семьи: только смотреть и печатать, своё не трогаем
  var savedStep = 0;
  function save() { if (shared) return; try { localStorage.setItem(KEY, JSON.stringify(st)); } catch (e) { /* приватный режим */ } }

  // ── тексты ─────────────────────────────────────────────────────────────────────────────────────────────────
  function esc(s) {
    return String(s == null ? '' : s).replace(/[&<>"']/g, function (c) {
      return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
    });
  }
  function fill(s, vars) {
    return String(s).replace(/\{(\w+)\}/g, function (m, k) { return vars && vars[k] != null ? vars[k] : m; });
  }
  function T(k, vars) { return fill(UI[k] != null ? UI[k] : k, vars); }
  function L(lang, k, vars) {
    var d = SHEET[lang] || SHEET.en || {};
    var v = d[k] != null ? d[k] : (SHEET.en || {})[k];
    return fill(v != null ? v : k, vars);
  }
  function langName(l) { return L(l, 'lang_name'); }
  // Название внутри фразы: «Готовит: обед и ужин». В языках без регистра ничего не меняется.
  function low(lang, s) { try { return s.toLocaleLowerCase(lang === 'fil' ? 'tl' : lang); } catch (e) { return s.toLowerCase(); } }
  function list(lang, items) {
    if (items.length < 2) return items.join('');
    return items.slice(0, -1).join(L(lang, 'list_sep')) + L(lang, 'list_and') + items[items.length - 1];
  }

  // ── даты и дни ─────────────────────────────────────────────────────────────────────────────────────────────
  function pad(n) { return (n < 10 ? '0' : '') + n; }
  function ymd(d) { return d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()); }
  function parseDay(s) { var m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(s || ''); return m ? new Date(+m[1], +m[2] - 1, +m[3]) : null; }
  function iso(d) { return ((d.getDay() + 6) % 7) + 1; }
  function nextMonday() {
    var d = new Date(); d.setDate(d.getDate() + 1);
    while (iso(d) !== 1) d.setDate(d.getDate() + 1);
    return ymd(d);
  }
  function hm(t) { return (t || '').replace(/^0(\d:)/, '$1'); }
  function workdays() { return st.work.days.slice().sort(); }
  function daysOff() { return [1, 2, 3, 4, 5, 6, 7].filter(function (d) { return st.work.days.indexOf(d) < 0; }); }
  function wd(lang, d) { return L(lang, 'wd_' + d); }
  function wdShort(lang, d) { return L(lang, 'wds_' + d); }
  function dayRange(lang, days) {
    // Пн–Сб, если дни идут подряд, иначе через запятую.
    if (!days.length) return '';
    var run = days.every(function (d, i) { return i === 0 || d === days[i - 1] + 1; });
    if (run && days.length > 2) return wdShort(lang, days[0]) + '–' + wdShort(lang, days[days.length - 1]);
    return days.map(function (d) { return wdShort(lang, d); }).join(', ');
  }
  // Первая неделя: пять рабочих дней, начиная с первого рабочего дня.
  function weekDates() {
    var d = parseDay(st.first) || parseDay(nextMonday());
    var out = [], days = workdays();
    if (!days.length) return out;
    for (var i = 0; out.length < 5 && i < 21; i++) {
      if (days.indexOf(iso(d)) >= 0) out.push(new Date(d));
      d.setDate(d.getDate() + 1);
    }
    return out;
  }
  function dateLabel(lang, d) { return wdShort(lang, iso(d)) + ' ' + d.getDate(); }

  // ── день ребёнка ───────────────────────────────────────────────────────────────────────────────────────────
  function youngestAge() {
    var ages = st.kids.map(function (k) { return parseFloat(String(k.age).replace(',', '.')); }).filter(function (a) { return !isNaN(a); });
    return ages.length ? Math.min.apply(null, ages) : 3;
  }
  function dayTemplate() { var a = youngestAge(); return a < 1.5 ? 'baby' : a < 6.5 ? 'small' : 'school'; }
  function ensureDay() {
    var tpl = dayTemplate();
    if (st.day && st.dayTpl === tpl) return;
    var own = (st.day || []).filter(function (r) { return r.label; });
    st.day = DAY[tpl].map(function (r) { return { k: r[0], t: r[1], on: DAY_OFF[r[0]] ? 0 : 1 }; }).concat(own);
    st.dayTpl = tpl;
  }
  function dayLabel(lang, r) { return r.label || L(lang, 'day_' + r.k); }
  function kidNames() { return st.kids.map(function (k) { return k.name.trim(); }).filter(Boolean); }

  // ── уборка по дням: не больше трёх зон в день, кроме ежедневных ────────────────────────────────────────────
  function cleaningPlan() {
    var days = workdays(), load = {}, out = { daily: [], byDay: {}, biweekly: [] };
    days.forEach(function (d) { load[d] = 0; out.byDay[d] = []; });
    var zones = st.zones.filter(function (z) { return z.on; });
    zones.filter(function (z) { return z.f === 'd'; }).forEach(function (z) { out.daily.push(z); });
    var rest = zones.filter(function (z) { return z.f !== 'd'; })
      .sort(function (a, b) { return PER_WEEK[b.f] - PER_WEEK[a.f]; });
    rest.forEach(function (z, zi) {
      if (!days.length) return;
      var n = Math.min(PER_WEEK[z.f], days.length), picked = [];
      for (var k = 0; k < n; k++) {
        var ideal = Math.round(k * days.length / n + zi) % days.length;
        // ближайший к идеальному день, где меньше трёх зон и этой зоны ещё нет
        var best = -1;
        for (var s = 0; s < days.length; s++) {
          var cands = [(ideal + s) % days.length, (ideal - s + days.length) % days.length];
          for (var c = 0; c < 2; c++) {
            var d = days[cands[c]];
            if (picked.indexOf(d) < 0 && load[d] < 3) { best = d; break; }
          }
          if (best > 0) break;
        }
        if (best < 0) { // все дни заняты — на наименее загруженный
          best = days.filter(function (d) { return picked.indexOf(d) < 0; })
            .sort(function (a, b) { return load[a] - load[b]; })[0];
        }
        if (best == null) break;
        picked.push(best); load[best]++;
        out.byDay[best].push(z);
      }
      z._days = picked.sort();
      if (z.f === 'h') out.biweekly.push(z);
    });
    return out;
  }
  function zoneName(lang, z) { return z.label || L(lang, 'zone_' + z.k); }

  // ── договорённости ────────────────────────────────────────────────────────────────────────────────────────
  function agreeVisible(i) {
    if (i.care && !st.care) return false;
    if (i.nocare && st.care) return false;
    if (i.live && !st.work.live) return false;
    if (i.auto && !st.allergy.length) return false;
    return true;
  }
  function agreeText(lang, k) {
    var vars = {
      minutes: st.minutes || '30',
      time: hm(st.evening || '20:00'),
      names: st.owner.trim() || L(lang, 'names_blank'),
      allergens: list(lang, st.allergy.map(function (a) { return L(lang, 'alg_in_' + a); }))
    };
    return L(lang, 'ag_' + k, vars);
  }
  function chosenAgreements() {
    var out = [];
    AGREE.forEach(function (g) {
      var items = g.items.filter(function (i) { return agreeVisible(i) && (i.auto || st.ag[i.k]); });
      if (items.length) out.push({ g: g.g, items: items });
    });
    return out;
  }
  function ownLines() { return st.own.filter(function (o) { return o.text.trim(); }); }

  // ── пара языков листа ──────────────────────────────────────────────────────────────────────────────────────
  function pair() {
    var a = st.pair === 'en' ? 'en' : st.lang, b = st.hl || 'en';
    return a === b ? [a] : [a, b];
  }

  // ── лист A4 ───────────────────────────────────────────────────────────────────────────────────────────────
  function dir(l) { return RTL[l] ? ' dir="rtl"' : ''; }
  function cell(l, html, cls) { return '<div class="c ' + (cls || '') + '" lang="' + esc(l) + '"' + dir(l) + '>' + html + '</div>'; }
  function row(langs, fn, extra) {
    return '<div class="r' + (langs.length > 1 ? ' two' : '') + '">' + (extra || '') +
      langs.map(function (l) { return cell(l, fn(l)); }).join('') + '</div>';
  }
  function title(langs, key, vars) {
    return '<h2 class="sh">' + langs.map(function (l) {
      return '<span lang="' + esc(l) + '"' + dir(l) + '>' + esc(L(l, key, vars)) + '</span>';
    }).join('<span class="dot"> · </span>') + '</h2>';
  }
  function qr(big) {
    return '<img class="qr' + (big ? ' big' : '') + '" src="/site/tool/qr-sheet.svg" alt="QR: helperday.app/tool" width="' +
      (big ? 112 : 64) + '" height="' + (big ? 112 : 64) + '">';
  }
  function footer(langs, n) {
    return '<footer class="sf"><span>Helper\'s Day · helperday.app/tool</span><span>' + n + ' / 3</span></footer>';
  }
  function sheetHTML() {
    var P = pair(), A = P[0], name = st.helper.trim();
    var head = '<header class="shd"><div><b>' + esc(L(A, 'sheet_title')) + '</b>' + (P[1] ? '<span lang="' + esc(P[1]) + '"' + dir(P[1]) +
      '>' + esc(L(P[1], 'sheet_title')) + '</span>' : '') + '</div><span class="who">' +
      esc([st.owner.trim(), name].filter(Boolean).join(' · ')) + '</span></header>';

    // стр. 1: договорённости и телефоны
    var p1 = head + title(P, 'agreements');
    chosenAgreements().forEach(function (g) {
      p1 += '<h3 class="gh">' + P.map(function (l) { return '<span lang="' + esc(l) + '"' + dir(l) + '>' +
        esc(L(l, g.g === 'child' && !st.care ? 'grp_food' : 'grp_' + g.g)) + '</span>'; }).join('<span class="dot"> · </span>') + '</h3>';
      g.items.forEach(function (i) { p1 += row(P, function (l) { return esc(agreeText(l, i.k)); }); });
    });
    var own = ownLines();
    if (own.length) {
      p1 += '<h3 class="gh">' + P.map(function (l) { return '<span lang="' + esc(l) + '"' + dir(l) + '>' + esc(L(l, 'grp_own')) + '</span>'; })
        .join('<span class="dot"> · </span>') + '</h3>';
      own.forEach(function (o) {
        p1 += row(P, function (l) {
          if (l === st.lang) return esc(o.text);
          return o.tr && o.tr.trim() ? esc(o.tr) : '<span class="orig" lang="' + esc(st.lang) + '">' + esc(o.text) + '</span>';
        });
      });
    }
    p1 += title(P, 'phones') + '<div class="phones">' + ['ph_us', 'ph_backup', 'ph_doctor', 'ph_emergency'].filter(function (k) {
      return k !== 'ph_doctor' || st.care;
    }).map(function (k) {
      return '<div class="ph">' + P.map(function (l) { return '<span lang="' + esc(l) + '"' + dir(l) + '>' + esc(L(l, k)) + '</span>'; })
        .join(' · ') + '</div>';
    }).join('') + '</div>' + footer(P, 1);

    // стр. 2: распорядок
    var days = workdays(), off = daysOff();
    var p2 = head + title(P, 'routine');
    p2 += row(P, function (l) {
      var s = L(l, 'work_days', { days: dayRange(l, days) || '–' }) + ' ' +
        L(l, 'work_hours', { from: hm(st.work.from), to: hm(st.work.to) });
      if (st.work.bfrom && st.work.bto) s += ' ' + L(l, 'work_break', { from: hm(st.work.bfrom), to: hm(st.work.bto) });
      if (off.length) s += ' ' + L(l, off.length > 1 ? 'work_off_many' : 'work_off', { days: off.map(function (d) { return wd(l, d); }).join(', ') });
      s += ' ' + L(l, st.work.live ? 'work_live' : 'work_comes');
      return esc(s);
    });
    if (st.care && st.day) {
      var kids = kidNames();
      p2 += title(P, kids.length === 1 ? 'child_day_named' : 'child_day', { name: kids[0] || '' });
      p2 += '<div class="tbl">' + st.day.filter(function (r) { return r.on; }).map(function (r) {
        return row(P, function (l) { return esc(dayLabel(l, r)); }, '<div class="t">' + esc(hm(r.t)) + '</div>');
      }).join('') + '</div>';
    }
    var cooked = MEALS.filter(function (m) { return st.meals[m]; });
    p2 += title(P, 'food');
    p2 += row(P, function (l) {
      var s = st.noCook || !cooked.length ? L(l, 'cook_none') :
        L(l, 'cook_list', { meals: list(l, cooked.map(function (m) { return low(l, L(l, 'meal_' + m)); })) });
      if (st.kidsMeal && st.care) s += ' ' + L(l, 'kids_separately');
      if (st.allergy.length) s += ' ' + L(l, 'allergy_line', { list: list(l, st.allergy.map(function (a) { return low(l, L(l, 'alg_' + a)); })) });
      return esc(s);
    });
    var cp = cleaningPlan();
    if (st.zones.some(function (z) { return z.on; })) {
      p2 += title(P, 'cleaning');
      if (cp.daily.length) p2 += row(P, function (l) {
        return esc(L(l, 'clean_daily', { zones: list(l, cp.daily.map(function (z) { return z.label || low(l, zoneName(l, z)); })) }));
      });
      p2 += '<div class="tbl">' + days.filter(function (d) { return cp.byDay[d].length; }).map(function (d) {
        return row(P, function (l) {
          return esc(cp.byDay[d].map(function (z) {
            return zoneName(l, z) + (z.f === 'h' ? ' (' + L(l, 'freq_h') + ')' : '');
          }).join(', '));
        }, '<div class="t">' + esc(wdShort(P[0], d)) + '</div>');
      }).join('') + '</div>';
    }
    p2 += footer(P, 2);

    // стр. 3: первая неделя и QR
    var p3 = head;
    var dates = weekDates();
    if (!st.noWeek && dates.length) {
      p3 += title(P, 'week') + '<div class="tbl">' + WEEK.map(function (w, i) {
        if (!st.week[i] || !dates[i]) return '';
        return row(P, function (l) { return esc(L(l, 'wk_' + w + (st.care ? '_c' : ''))); },
          '<div class="t">' + esc(dateLabel(P[0], dates[i])) + '</div>');
      }).join('') + '</div>';
    }
    p3 += title(P, 'notes') + '<div class="lines"><i></i><i></i><i></i><i></i><i></i><i></i></div>';
    p3 += '<div class="qrcard">' + qr(true) + '<div><b>' + esc(L(A, 'plan_title')) + '</b>' + P.map(function (l) {
      return '<p lang="' + esc(l) + '"' + dir(l) + '>' + esc(L(l, 'plan_text')) + '</p>';
    }).join('') + '<span>helperday.app/tool</span></div></div>' + footer(P, 3);

    return [p1, p2, p3].map(function (p) { return '<section class="page">' + p + '</section>'; }).join('');
  }

  // ── экраны ────────────────────────────────────────────────────────────────────────────────────────────────
  var root = document.getElementById('tool');
  var intro = document.getElementById('intro');
  var print = document.getElementById('print');

  function chip(on, act, val, label, extra) {
    return '<button type="button" class="chip' + (on ? ' on' : '') + '" data-act="' + act + '" data-v="' + esc(val) + '"' +
      ' aria-pressed="' + (on ? 'true' : 'false') + '"' + (extra || '') + '>' + label + '</button>';
  }
  function field(label, model, value, attrs) {
    return '<label class="f"><span>' + esc(label) + '</span><input data-m="' + model + '" value="' + esc(value) + '" ' + (attrs || '') + '></label>';
  }
  function check(on, act, val, html) {
    return '<button type="button" class="ck' + (on ? ' on' : '') + '" role="checkbox" aria-checked="' + (on ? 'true' : 'false') +
      '" data-act="' + act + '" data-v="' + esc(val) + '"><span class="box" aria-hidden="true"></span><span class="lbl">' + html + '</span></button>';
  }
  function shell(n, body, next) {
    return '<div class="bar"><button type="button" class="back" data-act="back">' + esc(T('back')) + '</button><span>' +
      esc(T('step_of', { n: n, total: STEPS })) + '</span></div><div class="prog"><i style="width:' + (n / STEPS * 100) + '%"></i></div>' +
      body + '<div class="next">' + next + '</div>';
  }
  function nextBtn(label, disabled) {
    return '<button type="button" class="btn" data-act="next"' + (disabled ? ' disabled' : '') + '>' + esc(label || T('next')) + '</button>';
  }

  function step1() {
    var langs = st.moreLangs ? LANGS.slice().sort(function (a, b) {
      var ia = HELPER_FIRST.indexOf(a), ib = HELPER_FIRST.indexOf(b);
      return (ia < 0 ? 99 : ia) - (ib < 0 ? 99 : ib);
    }) : HELPER_FIRST;
    var b = '<h1>' + esc(T('s1_title')) + '</h1>' +
      field(T('your_name'), 'owner', st.owner, 'autocomplete="given-name" maxlength="40"') +
      field(T('helper_name'), 'helper', st.helper, 'maxlength="40"') +
      '<fieldset><legend>' + esc(T('helper_lang')) + '</legend><div class="chips">' +
      langs.map(function (l) { return chip(st.hl === l, 'hl', l, '<span lang="' + esc(l) + '">' + esc(langName(l)) + '</span>'); }).join('') +
      (st.moreLangs ? '' : '<button type="button" class="chip ghost" data-act="more">' + esc(T('more_langs', { n: LANGS.length - HELPER_FIRST.length })) + '</button>') +
      '</div></fieldset>' +
      '<div class="note">' + esc(T('your_lang')) + ' <select data-m="lang" aria-label="' + esc(T('your_lang')) + '">' +
      LANGS.map(function (l) { return '<option value="' + l + '"' + (st.lang === l ? ' selected' : '') + '>' + esc(langName(l)) + '</option>'; }).join('') +
      '</select></div>' +
      '<fieldset><legend>' + esc(T('care_q')) + '</legend><div class="chips">' + chip(st.care, 'care', '1', esc(T('yes'))) +
      chip(!st.care, 'care', '0', esc(T('care_no'))) + '</div></fieldset>';
    if (st.care) {
      b += st.kids.map(function (k, i) {
        return '<div class="kid">' + field(T('child_name'), 'kids.' + i + '.name', k.name, 'maxlength="30"') +
          field(T('child_age'), 'kids.' + i + '.age', k.age, 'inputmode="decimal" maxlength="4" class="age"') +
          (i ? '<button type="button" class="x" data-act="delkid" data-v="' + i + '" aria-label="' + esc(T('remove')) + '">×</button>' : '') + '</div>';
      }).join('') + (st.kids.length < 4 ? '<button type="button" class="link" data-act="addkid">+ ' + esc(T('add_child')) + '</button>' : '');
    }
    return shell(1, b, nextBtn(null, !st.hl));
  }

  function step2() {
    ensureDay();
    var b = '<h1>' + esc(T('s2_title')) + '</h1><p class="lead">' + esc(T('s2_hint')) + '</p><div class="rows">' +
      st.day.map(function (r, i) {
        return '<div class="dr' + (r.on ? '' : ' off') + '">' + check(r.on, 'dayon', i, esc(dayLabel(st.lang, r))) +
          '<input type="time" data-m="day.' + i + '.t" value="' + esc(r.t) + '" aria-label="' + esc(dayLabel(st.lang, r)) + '">' +
          (r.label ? '<button type="button" class="x" data-act="delday" data-v="' + i + '" aria-label="' + esc(T('remove')) + '">×</button>' : '') + '</div>';
      }).join('') + '</div><div class="add"><input data-m="_newday" placeholder="' + esc(T('day_add_ph')) + '" maxlength="60">' +
      '<button type="button" class="link" data-act="addday">+ ' + esc(T('add')) + '</button></div>';
    return shell(2, b, nextBtn());
  }

  function step3() {
    var b = '<h1>' + esc(T('s3_title')) + '</h1><fieldset><legend>' + esc(T('meals_q')) + '</legend><div class="chips">' +
      MEALS.map(function (m) { return chip(!st.noCook && st.meals[m], 'meal', m, esc(L(st.lang, 'meal_' + m))); }).join('') +
      (st.care ? chip(!st.noCook && st.kidsMeal, 'meal', 'kids', esc(T('meal_kids'))) : '') +
      chip(st.noCook, 'meal', 'none', esc(T('meal_none'))) + '</div></fieldset>' +
      '<fieldset><legend>' + esc(T('allergy_q')) + '</legend><div class="chips">' +
      ALLERGENS.map(function (a) { return chip(st.allergy.indexOf(a) >= 0, 'alg', a, esc(L(st.lang, 'alg_' + a))); }).join('') +
      '</div><p class="hint">' + esc(T('allergy_hint')) + '</p></fieldset>' +
      '<fieldset><legend>' + esc(T('zones_q')) + '</legend><div class="rows">' +
      st.zones.map(function (z, i) {
        return '<div class="zr' + (z.on ? '' : ' off') + '">' + check(z.on, 'zoneon', i, esc(zoneName(st.lang, z))) +
          '<select data-m="zones.' + i + '.f" aria-label="' + esc(T('how_often')) + '">' + FREQ.map(function (f) {
            return '<option value="' + f + '"' + (z.f === f ? ' selected' : '') + '>' + esc(L(st.lang, 'freq_' + f)) + '</option>';
          }).join('') + '</select>' +
          (z.label ? '<button type="button" class="x" data-act="delzone" data-v="' + i + '" aria-label="' + esc(T('remove')) + '">×</button>' : '') + '</div>';
      }).join('') + '</div><div class="add"><input data-m="_newzone" placeholder="' + esc(T('zone_add_ph')) + '" maxlength="40">' +
      '<button type="button" class="link" data-act="addzone">+ ' + esc(T('add')) + '</button></div>' +
      '<p class="hint">' + esc(T('zones_hint')) + '</p></fieldset>';
    return shell(3, b, nextBtn());
  }

  function step4() {
    var dates = weekDates();
    var b = '<h1>' + esc(T('s4_title')) + '</h1><fieldset><legend>' + esc(T('workdays')) + '</legend><div class="days">' +
      [1, 2, 3, 4, 5, 6, 7].map(function (d) {
        return chip(st.work.days.indexOf(d) >= 0, 'wday', d, esc(wdShort(st.lang, d)), ' aria-label="' + esc(wd(st.lang, d)) + '"');
      }).join('') + '</div></fieldset><div class="grid3">' +
      '<label class="f"><span>' + esc(T('from')) + '</span><input type="time" data-m="work.from" value="' + esc(st.work.from) + '"></label>' +
      '<label class="f"><span>' + esc(T('to')) + '</span><input type="time" data-m="work.to" value="' + esc(st.work.to) + '"></label>' +
      '<label class="f"><span>' + esc(T('break')) + '</span><span class="pair"><input type="time" data-m="work.bfrom" value="' + esc(st.work.bfrom) +
      '" aria-label="' + esc(T('break_from')) + '"><input type="time" data-m="work.bto" value="' + esc(st.work.bto) + '" aria-label="' +
      esc(T('break_to')) + '"></span></label></div>' +
      '<div class="chips">' + chip(!st.work.live, 'live', '0', esc(T('comes'))) + chip(st.work.live, 'live', '1', esc(T('lives'))) + '</div>' +
      '<label class="f"><span>' + esc(T('first_day')) + '</span><input type="date" data-m="first" value="' + esc(st.first) + '"></label>';
    if (!st.noWeek) {
      b += '<fieldset><legend>' + esc(T('week_title')) + '</legend><div class="rows">' + WEEK.map(function (w, i) {
        return '<div class="wr">' + check(st.week[i], 'weekon', i, '<b>' + esc(dates[i] ? dateLabel(st.lang, dates[i]) : '') + '</b> ' +
          esc(L(st.lang, 'wk_' + w + (st.care ? '_c' : '')))) + '</div>';
      }).join('') + '</div></fieldset>';
    }
    b += '<div class="note">' + esc(T('week_skip_q')) + ' ' + check(st.noWeek, 'noweek', '1', esc(T('week_skip'))) + '</div>';
    return shell(4, b, nextBtn(null, !st.work.days.length));
  }

  function step5() {
    var b = '<h1>' + esc(T('s5_title')) + '</h1><p class="lead">' + esc(T('s5_hint', { lang: st.hl ? langName(st.hl) : '' })) + '</p>';
    AGREE.forEach(function (g) {
      var items = g.items.filter(agreeVisible);
      if (!items.length) return;
      b += '<h2 class="g">' + esc(L(st.lang, g.g === 'child' && !st.care ? 'grp_food' : 'grp_' + g.g)) + '</h2><div class="rows">';
      items.forEach(function (i) {
        var on = i.auto ? 1 : st.ag[i.k];
        b += '<div class="ar">' + (i.auto ? check(1, 'noop', i.k, esc(agreeText(st.lang, i.k))) : check(on, 'agon', i.k, esc(agreeText(st.lang, i.k))));
        if (i.k === 'screen' && on) b += field(T('minutes'), 'minutes', st.minutes, 'inputmode="numeric" maxlength="3" class="age"');
        if (i.k === 'evening' && on) b += '<label class="f"><span>' + esc(T('evening_from')) + '</span><input type="time" data-m="evening" value="' + esc(st.evening) + '"></label>';
        if (i.k === 'names' && !st.owner.trim()) b += '<p class="hint">' + esc(T('names_hint')) + '</p>';
        b += '</div>';
      });
      b += '</div>';
    });
    b += '<h2 class="g">' + esc(L(st.lang, 'grp_own')) + '</h2><div class="rows">' + st.own.map(function (o, i) {
      var other = pair().filter(function (l) { return l !== st.lang; })[0];
      return '<div class="own"><div class="add"><input data-m="own.' + i + '.text" value="' + esc(o.text) + '" maxlength="200">' +
        '<button type="button" class="x" data-act="delown" data-v="' + i + '" aria-label="' + esc(T('remove')) + '">×</button></div>' +
        (other ? '<label class="f small"><span>' + esc(T('own_tr', { lang: langName(other) })) + '</span><input data-m="own.' + i + '.tr" value="' +
          esc(o.tr || '') + '" maxlength="300" lang="' + esc(other) + '"' + dir(other) + '></label><a class="link" target="_blank" rel="noopener" href="' +
          esc(gtranslate(o.text, other)) + '">' + esc(T('translate')) + '</a>' : '') + '</div>';
    }).join('') + '</div>' +
      (st.own.length < 6 ? '<div class="add"><input data-m="_newown" placeholder="' + esc(T('own_ph')) + '" maxlength="200">' +
        '<button type="button" class="link" data-act="addown">+ ' + esc(T('add')) + '</button></div>' : '') +
      '<p class="hint">' + esc(T('phones_note')) + '</p>';
    return shell(5, b, nextBtn(T('show_sheet')));
  }
  function gtranslate(text, to) {
    var code = { fil: 'tl', ne: 'ne', si: 'si' }[to] || to;
    return 'https://translate.google.com/?sl=' + encodeURIComponent(st.lang) + '&tl=' + encodeURIComponent(code) +
      '&text=' + encodeURIComponent(text) + '&op=translate';
  }

  function toggles() {
    var a = st.lang, h = st.hl || 'en';
    if (a === 'en' || a === h || h === 'en') return '';
    return '<div class="seg" role="group" aria-label="' + esc(T('sheet_langs')) + '">' +
      chip(st.pair !== 'en', 'pair', 'own', esc(langName(a) + ' + ' + langName(h))) +
      chip(st.pair === 'en', 'pair', 'en', esc('English + ' + langName(h))) + '</div>';
  }
  function result() {
    var b = '<div class="bar"><button type="button" class="back" data-act="edit">' + esc(T('edit')) + '</button></div>' +
      '<h1>' + esc(T('r_title')) + '</h1><p class="lead">' + esc(T('r_sub')) + '</p>' + toggles() +
      '<div class="preview" id="pv"><div class="pages">' + sheetHTML() + '</div></div>' +
      '<div class="actions"><button type="button" class="btn" data-act="pdf">' + esc(T('btn_pdf')) + '</button>' +
      '<button type="button" class="btn ghost" data-act="send">' + esc(T('btn_send')) + '</button>' +
      '<button type="button" class="btn ghost" data-act="print">' + esc(T('btn_print')) + '</button></div>' +
      '<p class="hint" id="sendhint" hidden>' + esc(T('send_hint')) + '</p><p class="hint">' + esc(T('pdf_hint')) + '</p>' +
      mailCard() +
      '<section class="card dark"><h2>' + esc(T('plan_title')) + '</h2><p>' + esc(T('plan_text')) + '</p>' +
      '<button type="button" class="btn gold" data-act="plan">' + esc(T('plan_btn')) + '</button><p class="small">' + esc(T('plan_note')) + '</p></section>';
    return b;
  }
  var mail = { email: '', consent: false, state: '' };
  function mailCard() {
    if (mail.state === 'done') return '<section class="card"><h2>' + esc(T('mail_title')) + '</h2><p role="status">' + esc(T('mail_done')) + '</p></section>';
    return '<section class="card"><h2>' + esc(T('mail_title')) + '</h2><p>' + esc(T('mail_text')) + '</p>' +
      '<label class="f"><span>' + esc(T('mail_label')) + '</span><input type="email" data-m="_mail" value="' + esc(mail.email) +
      '" autocomplete="email" maxlength="254"></label>' +
      check(mail.consent, 'consent', '1', esc(T('mail_consent'))) +
      '<button type="button" class="btn ghost" data-act="subscribe"' + (mail.consent && /@.+\./.test(mail.email) ? '' : ' disabled') + '>' +
      esc(T('mail_btn')) + '</button>' + (mail.state === 'error' ? '<p class="err" role="alert">' + esc(T('mail_error')) + '</p>' : '') +
      '<p class="small">' + T('mail_note') + '</p></section>';
  }

  function summary() {
    var name = st.helper.trim() || T('helper_word');
    var items = [];
    var off = daysOff();
    // Сводка на языке страницы (st.lang — язык семьи на листе, он может быть другим).
    items.push(T('sum_helper', { name: name, days: dayRange(PAGE_LANG, workdays()), off: off.length ? off.map(function (d) { return wd(PAGE_LANG, d); }).join(', ') : '–' }));
    if (st.care && st.day) items.push(T('sum_child', { n: st.day.filter(function (r) { return r.on; }).length }));
    var cooked = MEALS.filter(function (m) { return st.meals[m]; });
    if (!st.noCook && cooked.length) items.push(T('sum_food', { meals: list(PAGE_LANG, cooked.map(function (m) { return low(PAGE_LANG, L(PAGE_LANG, 'meal_' + m)); })) }));
    var zones = st.zones.filter(function (z) { return z.on; }).length;
    if (zones) items.push(T('sum_cleaning', { n: zones }));
    if (!st.noWeek && weekDates().length) items.push(T('sum_week', { n: st.week.filter(Boolean).length }));
    items.push(T('sum_agree'));
    return '<div class="bar"><button type="button" class="back" data-act="tosheet">' + esc(T('back_sheet')) + '</button></div>' +
      '<h1>' + esc(T('sum_title')) + '</h1><p class="lead">' + esc(T('sum_sub')) + '</p><ul class="sum">' +
      items.map(function (i) { return '<li>' + esc(i) + '</li>'; }).join('') + '</ul>' +
      '<button type="button" class="btn" data-act="go">' + esc(T('sum_btn')) + '</button><p class="small">' + esc(T('sum_note')) + '</p>';
  }

  function sharedView() {
    return '<h1>' + esc(T('shared_title')) + '</h1><p class="lead">' + esc(T('shared_sub')) + '</p>' + toggles() +
      '<div class="preview" id="pv"><div class="pages">' + sheetHTML() + '</div></div>' +
      '<div class="actions"><button type="button" class="btn" data-act="pdf">' + esc(T('btn_pdf')) + '</button>' +
      '<button type="button" class="btn ghost" data-act="print">' + esc(T('btn_print')) + '</button></div>' +
      '<p class="hint">' + esc(T('pdf_hint')) + '</p>' +
      '<section class="card dark"><h2>' + esc(T('shared_cta_title')) + '</h2><p>' + esc(T('shared_cta_text')) + '</p>' +
      '<a class="btn gold" href="' + (PAGE_LANG === 'en' ? '/tool/' : '/' + PAGE_LANG + '/tool/') + '">' + esc(T('start')) + '</a></section>';
  }

  function render() {
    var views = [null, step1, step2, step3, step4, step5, result, summary];
    if (shared) { root.innerHTML = sharedView(); }
    else if (!st.step) { root.hidden = true; intro.hidden = false; return; }
    else { root.innerHTML = views[st.step](); }
    root.hidden = false; intro.hidden = true;
    root.className = st.step >= 6 || shared ? 'wide' : '';
    print.innerHTML = '<div class="pages">' + (st.step >= 6 || shared ? sheetHTML() : '') + '</div>';
    fit();
  }
  // Предпросмотр листа: страницы A4 (794 px) уменьшаем по ширине экрана.
  function fit() {
    var pv = document.getElementById('pv');
    if (!pv) return;
    var pages = pv.firstChild, w = pv.clientWidth, k = Math.min(1, w / 794);
    pages.style.transform = 'scale(' + k + ')';
    pv.style.height = Math.ceil(pages.scrollHeight * k) + 'px';
  }
  window.addEventListener('resize', fit);

  function go(step) {
    st.step = step; save(); render();
    window.scrollTo(0, 0);
    var h = root.querySelector('h1');
    if (h) { h.setAttribute('tabindex', '-1'); h.focus({ preventScroll: true }); }
    if (!shared) history.replaceState(null, '', location.pathname + location.search + (step ? '#step-' + step : ''));
  }

  // ── черновик для приложения ────────────────────────────────────────────────────────────────────────────────
  function uuid() {
    if (window.crypto && crypto.randomUUID) return crypto.randomUUID();
    return 'tool-' + Date.now().toString(36) + Math.random().toString(36).slice(2, 10);
  }
  function draft() {
    var lang = st.lang, helperKey = st.care ? 'nanny' : 'housekeeper', days = workdays(), tasks = [];
    var cooked = st.noCook ? [] : MEALS.filter(function (m) { return st.meals[m]; });
    var mealDesc = [];
    if (st.allergy.length) mealDesc.push(agreeText(lang, 'allergy'));
    if (st.care && st.kidsMeal) mealDesc.push(L(lang, 'kids_separately'));
    // «Сладкое после обеда» — к обеду; не готовит обед — к договорённостям в первой задаче ребёнка.
    var sweets = st.care && st.ag.sweets ? agreeText(lang, 'sweets') : '';
    var sweetsAtLunch = sweets && cooked.indexOf('lunch') >= 0;
    var kidTimes = {};
    if (st.care && st.day) {
      var kidDesc = ['screen', 'ill', 'phone'].filter(function (k) { return st.ag[k]; }).map(function (k) { return agreeText(lang, k); });
      if (sweets && !sweetsAtLunch) kidDesc.unshift(sweets);
      var first = true;
      st.day.forEach(function (r, i) {
        if (!r.on) return;
        // Еда, которую готовит помощница, — задачей «Еда» со временем ребёнка, без второй такой же.
        if (cooked.indexOf(r.k) >= 0 && !r.label) { kidTimes[r.k] = r.t; return; }
        var t = { key: 'kid_' + (r.label ? 'own' + i : r.k), title: dayLabel(lang, r).slice(0, 120), kind: 'kid', weekdays: days, person: helperKey, on: true };
        if (r.t) t.time = r.t;
        if (first && kidDesc.length) { t.description = kidDesc.join('\n'); first = false; }
        tasks.push(t);
      });
    }
    cooked.forEach(function (m) {
      var t = { key: m, title: L(lang, 'meal_' + m), kind: 'food', time: kidTimes[m] || MEAL_TIME[m], weekdays: days, person: helperKey, on: true };
      var desc = m === 'lunch' && sweetsAtLunch ? mealDesc.concat([sweets]) : mealDesc;
      if (desc.length) t.description = desc.join('\n');
      tasks.push(t);
    });
    var cp = cleaningPlan();
    st.zones.forEach(function (z, i) {
      if (!z.on) return;
      var t = { key: 'zone_' + (z.label ? 'own' + i : z.k), title: zoneName(lang, z).slice(0, 120), kind: 'clean', person: helperKey, on: true };
      if (z.f === 'd') t.weekdays = days;
      else if (z.f === 'h') { t.weekdays = []; t.everyN = 14; }
      else t.weekdays = z._days && z._days.length ? z._days : days.slice(0, 1);
      if (t.weekdays.length || t.everyN) tasks.push(t);
    });
    // Разовые на том, кто заводит дом: первая неделя и «Как у нас заведено» в первый день.
    var oneOffs = [], today = ymd(new Date()), firstDay = st.first && st.first >= today ? st.first : '';
    var dates = weekDates();
    if (!st.noWeek && firstDay) WEEK.forEach(function (w, i) {
      if (st.week[i] && dates[i]) oneOffs.push({ date: ymd(dates[i]), title: L(lang, 'wk_' + w + (st.care ? '_c' : '')).slice(0, 120) });
    });
    var agreed = [];
    chosenAgreements().forEach(function (g) { g.items.forEach(function (i) { agreed.push('• ' + agreeText(lang, i.k)); }); });
    ownLines().forEach(function (o) { agreed.push('• ' + o.text.trim()); });
    if (agreed.length) {
      var d = parseDay(firstDay) || new Date(Date.now() + 86400000);
      oneOffs.unshift({ date: ymd(d), title: L(lang, 'rules_task'), description: agreed.join('\n').slice(0, 2000) });
    }
    return {
      id: uuid(), createdAt: Date.now(), people: [helperKey], solo: false, worries: [], worriesAnswered: true, worriesSkipped: true,
      tasks: tasks.slice(0, 40),
      tool: {
        helperKey: helperKey, helperName: (st.helper.trim() || L(lang, 'helper_word')).slice(0, 40), helperLang: st.hl || undefined,
        daysOff: daysOff(), firstDay: firstDay || undefined, oneOffs: oneOffs.slice(0, 10)
      }
    };
  }

  // ── ссылка для помощницы: ответы в части адреса после #, на сервер она не уходит ──────────────────────────────
  function b64(s) { return btoa(unescape(encodeURIComponent(s))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, ''); }
  function unb64(s) { return decodeURIComponent(escape(atob(s.replace(/-/g, '+').replace(/_/g, '/')))); }
  function shareLink() {
    var keep = {};
    ['lang', 'hl', 'owner', 'helper', 'care', 'kids', 'day', 'dayTpl', 'meals', 'kidsMeal', 'noCook', 'allergy', 'zones', 'work', 'first',
      'noWeek', 'week', 'ag', 'minutes', 'evening', 'own', 'pair'].forEach(function (k) { keep[k] = st[k]; });
    var page = st.hl && st.hl !== 'en' ? '/' + st.hl + '/tool/' : '/tool/';
    return location.origin + page + '#s=' + b64(JSON.stringify(keep));
  }
  function readShared() {
    var m = /^#s=([A-Za-z0-9_-]+)$/.exec(location.hash);
    if (!m) return null;
    try {
      var s = JSON.parse(unb64(m[1])); var f = fresh(); for (var k in s) if (k in f) f[k] = s[k];
      f.lang = cleanLang(f.lang, 'en'); f.hl = f.hl ? cleanLang(f.hl, '') : '';
      return f;
    } catch (e) { return null; }
  }

  // ── события ───────────────────────────────────────────────────────────────────────────────────────────────
  function setPath(path, value) {
    var parts = path.split('.'), o = st;
    for (var i = 0; i < parts.length - 1; i++) o = o[parts[i]];
    o[parts[parts.length - 1]] = value;
  }
  var pending = { _newday: '', _newzone: '', _newown: '' };
  root.addEventListener('input', function (e) {
    var m = e.target.getAttribute('data-m');
    if (!m) return;
    if (m in pending) { pending[m] = e.target.value; return; }
    if (m === '_mail') {
      mail.email = e.target.value.trim();
      var btn = root.querySelector('[data-act="subscribe"]');
      if (btn) btn.disabled = !(mail.consent && /@.+\./.test(mail.email));
      return;
    }
    setPath(m, e.target.value);
    if (m === 'helper' || m === 'owner') { /* имя меняет только текст, перерисовка не нужна */ }
    save();
  });
  root.addEventListener('change', function (e) {
    var m = e.target.getAttribute('data-m');
    if (!m || m in pending || m === '_mail') return;
    setPath(m, e.target.value);
    if (/^kids\.\d+\.age$/.test(m)) st.day = st.day && st.dayTpl === dayTemplate() ? st.day : null;
    save();
    if (e.target.tagName === 'SELECT' || e.target.type === 'date' || /^(minutes|evening)$/.test(m)) render();
  });
  root.addEventListener('keydown', function (e) {
    var m = e.target.getAttribute && e.target.getAttribute('data-m');
    if (e.key === 'Enter' && m in pending) { e.preventDefault(); act({ _newday: 'addday', _newzone: 'addzone', _newown: 'addown' }[m]); }
  });
  root.addEventListener('click', function (e) {
    var b = e.target.closest('[data-act]');
    if (!b || b.disabled) return;
    act(b.getAttribute('data-act'), b.getAttribute('data-v'));
  });
  function toggle(arr, v) { var i = arr.indexOf(v); if (i >= 0) arr.splice(i, 1); else arr.push(v); }

  function act(a, v) {
    switch (a) {
      // Без ребёнка шага «день ребёнка» нет.
      case 'next': return go(st.step + 1 === 2 && !st.care ? 3 : st.step + 1);
      case 'back': return go(st.step - 1 === 2 && !st.care ? 1 : st.step - 1);
      case 'edit': return go(5);
      case 'tosheet': return go(6);
      case 'hl': st.hl = v; break;
      case 'more': st.moreLangs = 1; break;
      case 'care': st.care = +v; break;
      case 'addkid': st.kids.push({ name: '', age: '' }); break;
      case 'delkid': st.kids.splice(+v, 1); break;
      case 'dayon': st.day[+v].on = st.day[+v].on ? 0 : 1; break;
      case 'delday': st.day.splice(+v, 1); break;
      case 'addday':
        if (!pending._newday.trim()) return;
        st.day.push({ k: 'own', t: '', on: 1, label: pending._newday.trim() }); pending._newday = ''; break;
      case 'meal':
        if (v === 'none') { st.noCook = st.noCook ? 0 : 1; break; }
        st.noCook = 0;
        if (v === 'kids') st.kidsMeal = st.kidsMeal ? 0 : 1; else st.meals[v] = st.meals[v] ? 0 : 1;
        break;
      case 'alg': toggle(st.allergy, v); break;
      case 'zoneon': st.zones[+v].on = st.zones[+v].on ? 0 : 1; break;
      case 'delzone': st.zones.splice(+v, 1); break;
      case 'addzone':
        if (!pending._newzone.trim()) return;
        st.zones.push({ k: 'own', f: '1', on: 1, label: pending._newzone.trim() }); pending._newzone = ''; break;
      case 'wday': toggle(st.work.days, +v); st.work.days.sort(); break;
      case 'live': st.work.live = +v; break;
      case 'weekon': st.week[+v] = st.week[+v] ? 0 : 1; break;
      case 'noweek': st.noWeek = st.noWeek ? 0 : 1; break;
      case 'agon': st.ag[v] = st.ag[v] ? 0 : 1; break;
      case 'addown':
        if (!pending._newown.trim()) return;
        st.own.push({ text: pending._newown.trim(), tr: '' }); pending._newown = ''; break;
      case 'delown': st.own.splice(+v, 1); break;
      case 'pair': st.pair = v; break;
      case 'pdf': case 'print': track(a); window.print(); return;
      case 'send': return send();
      case 'consent': mail.consent = !mail.consent; break;
      case 'subscribe': return subscribe();
      case 'plan': track('plan'); return go(7);
      case 'go': return toApp();
      default: return;
    }
    save(); render();
  }

  function send() {
    track('send');
    var url = shareLink(), text = T('send_text', { name: st.helper.trim() });
    var hint = document.getElementById('sendhint');
    if (navigator.share) {
      navigator.share({ title: T('r_title'), text: text, url: url }).catch(function () {});
    } else if (navigator.clipboard) {
      navigator.clipboard.writeText(url).then(function () { if (hint) { hint.textContent = T('send_copied'); hint.hidden = false; } });
      return;
    }
    if (hint) hint.hidden = false;
  }

  function subscribe() {
    mail.state = 'busy';
    fetch('/tool/subscribe', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ email: mail.email, lang: st.lang, consent: true })
    }).then(function (r) { mail.state = r.ok ? 'done' : 'error'; render(); })
      .catch(function () { mail.state = 'error'; render(); });
  }

  function toApp() {
    try { localStorage.setItem(DRAFT_KEY, JSON.stringify(draft())); } catch (e) { /* без хранилища перенести нечего */ }
    track('app');
    // Метка: пришли по QR с листа или листовки — её и несём (utm_content=tool), иначе tool/web.
    var q = new URLSearchParams(location.search), tag = [];
    if (/^[2-9bcdfghjkmnpqrstvwxz]{7}$/.test(q.get('c') || '')) tag.push('c=' + q.get('c')); // короткий код ссылки
    else if (q.get('utm_source')) {
      ['utm_source', 'utm_medium', 'utm_campaign'].forEach(function (k) { if (q.get(k)) tag.push(k + '=' + encodeURIComponent(q.get(k))); });
      tag.push('utm_content=tool');
    } else tag = ['utm_source=tool', 'utm_medium=web'];
    location.href = '/app/?lang=' + encodeURIComponent(st.lang) + '&' + tag.join('&');
  }

  // Счётчик нажатий без личных данных: что нажали и на каком языке страницы.
  function track(what) {
    try {
      var body = JSON.stringify({ event: what, lang: PAGE_LANG });
      if (navigator.sendBeacon) navigator.sendBeacon('/tool/event', new Blob([body], { type: 'application/json' }));
    } catch (e) { /* счётчик не важнее листа */ }
  }

  // ── старт ─────────────────────────────────────────────────────────────────────────────────────────────────
  document.querySelectorAll('[data-start]').forEach(function (b) {
    b.addEventListener('click', function () { track('start'); go(savedStep && savedStep < 8 ? savedStep : 1); });
  });
  window.addEventListener('beforeprint', function () {
    print.innerHTML = '<div class="pages">' + sheetHTML() + '</div>';
  });
  shared = readShared();
  if (shared) { st = shared; }
  else {
    // Открыли заново: сначала страница входа, «Начать» продолжит с того же шага. С #step-N (обновили) — сразу шаг.
    savedStep = st.step;
    var m = /^#step-(\d)$/.exec(location.hash);
    st.step = m && savedStep ? Math.min(+m[1], savedStep) : 0;
  }
  render();
})();
