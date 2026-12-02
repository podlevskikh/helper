// Service worker Helper's Day — только уведомления в браузере (web push).
// Нет ни обработчика fetch, ни кэша: страницы всегда берутся с сервера, застрять на старой сборке нельзя.
// Регистрирует src/core/features/notifications/push.web.ts, шлёт internal/notify/webpush.go бэкенда.
const SCOPE = self.registration.scope; // https://…/app/
const at = (path) => new URL(path, SCOPE).href;

self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));

const windows = () => self.clients.matchAll({ type: "window", includeUncontrolled: true });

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

self.addEventListener("notificationclick", (e) => {
  e.notification.close();
  const data = e.notification.data || {};
  e.waitUntil(
    (async () => {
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
