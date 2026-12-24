// Service worker Helper's Day: уведомления в браузере (web push) и открытие сайта без интернета.
// Страницы всегда берутся с сервера; сохранённая — только если сервер не ответил, поэтому застрять на старой сборке нельзя.
// Хранит лишь файлы сборки (код, шрифты, картинки): ни данных дома, ни ответов сервера здесь нет.
// Регистрируют src/core/lib/offline.web.ts и src/core/features/notifications/push.web.ts, шлёт internal/notify/webpush.go.
const SCOPE = self.registration.scope; // https://…/app/
const at = (path) => new URL(path, SCOPE).href;

self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));

const windows = () => self.clients.matchAll({ type: "window", includeUncontrolled: true });

// ── Без интернета ────────────────────────────────────────────────────────────
const STORE = "build-"; // хранилище на каждую сборку: build-<коммит>
/** Сколько ждём сервер, если сохранённая страница есть: «сеть есть, но не отвечает» — как без сети. */
const PAGE_MS = 8_000;
/** Документы — отдельные страницы, а не экраны приложения: вместо них приложение не показываем. */
const DOCS = /^(privacy|terms|support|mcp)(\/|\.html|$)/;
const HASHED = /^(_expo\/static\/|(assets|fonts)\/.*\.[0-9a-f]{20,}\.)/;
const ICONS = /^(site-icon\.png|manifest\.webmanifest|favicon\.ico)$/;

/** Скачать и сохранить файлы сборки (чужие адреса и данные пропускаем). false — какой-то не скачался. */
async function save(cache, files) {
  const done = await Promise.all(
    files.map(async (path) => {
      const url = new URL(path, SCOPE).href;
      const own = url.slice(SCOPE.length);
      if (!url.startsWith(SCOPE) || !(HASHED.test(own) || ICONS.test(own)) || (await cache.match(url))) return true;
      const res = await fetch(url).catch(() => null);
      if (!res || !res.ok) return false;
      await cache.put(url, res);
      return true;
    }),
  );
  return done.every(Boolean);
}

/** Страница прислала файлы своей сборки. Старая вкладка новую сборку не портит: её файла входа в свежей странице нет. */
async function keep({ build, entry, files }) {
  if (!/^[\w-]{1,40}$/.test(build) || !Array.isArray(files)) return;
  const name = STORE + build;
  const cache = await caches.open(name);
  // Именно страница, а не само хранилище: браузер мог остановить службу на полпути.
  const known = await cache.match(SCOPE);
  if (!known) {
    const res = await fetch(SCOPE, { cache: "no-cache" });
    const html = res.ok ? await res.clone().text() : "";
    if (!html.includes(entry)) return void (await caches.delete(name));
    // Страница без своих файлов не откроется: человек мог войти через «Вход» и файла главной ещё не скачивать.
    const own = [...html.matchAll(/<script[^>]* src="([^"]+)"/g)].map((m) => m[1]);
    if (!(await save(cache, own))) return; // связь пропала — докачаем при следующем открытии
    await cache.put(SCOPE, res);
  }
  await save(cache, files);
  // Прежние сборки больше не нужны.
  if (!known) await Promise.all((await caches.keys()).filter((k) => k.startsWith(STORE) && k !== name).map((k) => caches.delete(k)));
}

let queue = Promise.resolve(); // сообщения по одному: два сразу мешали бы друг другу сохранить страницу
self.addEventListener("message", (e) => {
  if (e.data && e.data.type === "keep") e.waitUntil((queue = queue.then(() => keep(e.data)).catch(() => {})));
});

async function openPage(request) {
  const saved = await caches.match(SCOPE);
  if (!saved) return fetch(request);
  let timer;
  const late = new Promise((resolve) => {
    timer = setTimeout(() => resolve(saved), PAGE_MS);
  });
  try {
    return await Promise.race([fetch(request), late]);
  } catch {
    return saved;
  } finally {
    clearTimeout(timer);
  }
}

self.addEventListener("fetch", (e) => {
  const { request } = e;
  const url = new URL(request.url);
  if (request.method !== "GET" || !url.href.startsWith(SCOPE)) return;
  const own = url.pathname.slice(new URL(SCOPE).pathname.length);
  if (request.mode === "navigate") {
    if (!DOCS.test(own)) e.respondWith(openPage(request));
  } else if (HASHED.test(own)) {
    e.respondWith(caches.match(url.origin + url.pathname).then((hit) => hit || fetch(request)));
  } else if (ICONS.test(own)) {
    e.respondWith(fetch(request).catch(async (err) => (await caches.match(url.origin + url.pathname)) || Promise.reject(err)));
  }
});

// ── Уведомления ──────────────────────────────────────────────────────────────
self.addEventListener("push", (e) => {
  let msg = {};
  try {
    msg = e.data ? e.data.json() : {};
  } catch {
    // не наш формат — всё равно показываем: браузер требует видимое уведомление на каждый push
  }
  const data = msg.data || {};
  e.waitUntil(
    Promise.all([
      self.registration.showNotification(msg.title || "Helper's Day", {
        body: msg.body || "",
        tag: msg.tag || undefined,
        renotify: !!msg.tag,
        icon: at("icons/icon-192.png"),
        badge: at("icons/badge-96.png"),
        data,
        // «Да, готово» / «Уже готово» (docs/отметка-задач, Д): где браузер умеет кнопки; иначе нажатие откроет задачу.
        actions: Array.isArray(msg.actions) ? msg.actions.slice(0, 2) : [],
      }),
      // Открытое приложение перечитывает то, что изменилось.
      windows().then((list) => list.forEach((c) => c.postMessage({ type: "push", data }))),
    ]),
  );
});

/** Адрес экрана из уведомления ("/task/5?date=…") → адрес внутри приложения. Чужой сайт открыть нельзя. */
function target(url) {
  if (typeof url !== "string" || !url.startsWith("/")) return SCOPE;
  const full = new URL(url.replace(/^\/+/, ""), SCOPE).href;
  return full.startsWith(SCOPE) ? full : SCOPE;
}

/** Приложение закрыто: адрес его начала с уведомлением — оно само откроет нужный дом, потом экран. Без дома — сразу экран. */
function start(data) {
  if (typeof data.org_id !== "number") return target(data.url);
  const url = new URL(SCOPE);
  url.searchParams.set("push", JSON.stringify({ org_id: data.org_id, url: data.url }));
  return url.href;
}

/** Открытое приложение отвечает само; страница документа или экран входа молчат. */
function ask(client, message) {
  return new Promise((resolve) => {
    const { port1, port2 } = new MessageChannel();
    port1.onmessage = () => resolve(true);
    setTimeout(() => resolve(false), 1000);
    client.postMessage(message, [port2]);
  });
}

/**
 * Кнопка «Да, готово»: отметить задачу на сервере одноразовой подписью из пуша, окна не открывая. Вход не нужен.
 * true — отмечено (или уже было); false — не вышло (истёк срок, нет связи): тогда откроем задачу, пусть отметят сами.
 */
async function markDone(data) {
  if (typeof data.done_token !== "string") return false;
  try {
    const res = await fetch(new URL("/notify/done", self.location.origin).href, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ token: data.done_token }),
    });
    if (!res.ok) return false;
    // Открытое приложение перечитывает день.
    (await windows()).forEach((c) => c.postMessage({ type: "push", data: { invalidate: ["schedule"] } }));
    return true;
  } catch {
    return false;
  }
}

self.addEventListener("notificationclick", (e) => {
  e.notification.close();
  const data = e.notification.data || {};
  e.waitUntil(
    (async () => {
      if (e.action === "done" && (await markDone(data))) return;
      const open = (await windows()).filter((c) => c.url.startsWith(SCOPE));
      const client = open.find((c) => c.focused) || open.find((c) => c.visibilityState === "visible") || open[0];
      if (client) {
        try {
          await client.focus();
          // Экран открывает само приложение: без перезагрузки, недописанное не пропадает.
          if (await ask(client, { type: "push-open", data })) return;
        } catch {
          // окно уже закрывается — откроем новое
        }
      }
      await self.clients.openWindow(start(data));
    })(),
  );
});
