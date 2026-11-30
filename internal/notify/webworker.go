package notify

import (
	"errors"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// Доставка в браузеры: часть SendDue, идёт после телефонов.

const (
	webParallel = 8                // сколько устройств обслуживаем одновременно
	webStage    = 45 * time.Second // дольше за один проход не шлём: телефоны других домов ждать не должны
	webMaxTries = 6                // 30 с, 1, 2, 4, 8 мин — потом уведомление уже не новость
)

// splitWeb — телефоны (Expo) отдельно от браузеров; порядок сохраняется.
func splitWeb(all []outgoing) (phones, web []outgoing) {
	for _, o := range all {
		if o.device.Platform == PlatformWeb {
			web = append(web, o)
		} else {
			phones = append(phones, o)
		}
	}
	return phones, web
}

// sendWeb шлёт в браузеры и дописывает итог. Уведомление доставлено, если дошло хотя бы на одно устройство
// человека; повторяем, только если не дошло никуда и телефон не ответил отказом. Expo не ответил — ждём вместе
// с телефоном, иначе уведомление ушло бы в браузер и считалось бы доставленным.
func (w *Worker) sendWeb(web []outgoing, ok map[uint]bool, failed map[uint]string, unanswered map[uint]bool) {
	if len(web) == 0 || w.Web == nil {
		return
	}
	phoneFailed := maps.Clone(failed)
	byDevice := map[uint][]outgoing{}
	for _, o := range web {
		if !slices.ContainsFunc(o.notifs, func(n models.Notification) bool { return unanswered[n.ID] && !ok[n.ID] }) {
			byDevice[o.device.ID] = append(byDevice[o.device.ID], o)
		}
	}

	type outcome struct {
		res WebResult
		err error
	}
	results := map[uint][]outcome{}
	deadline := time.Now().Add(webStage)
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, webParallel)
	for id, list := range byDevice {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			out := make([]outcome, len(list))
			for i, o := range list {
				// Устройство не ответило или прошло время прохода — остальное ему сейчас не шлём.
				if i > 0 && out[i-1].res != WebSent {
					out[i] = outcome{out[i-1].res, out[i-1].err}
				} else if time.Now().After(deadline) {
					out[i] = outcome{WebRetry, errors.New("web push: out of time")}
				} else {
					out[i].res, out[i].err = w.trySendWeb(o)
				}
			}
			mu.Lock()
			results[id] = out
			mu.Unlock()
		}()
	}
	wg.Wait()

	retry, delivered := map[uint]bool{}, map[uint]bool{}
	for id, list := range byDevice {
		for i, o := range list {
			r := results[id][i]
			if r.err != nil && (i == 0 || results[id][i-1].res == WebSent) {
				log.Printf("notify: device %d: %v", id, r.err)
				if r.res == WebGone {
					w.dropWebDevice(id)
				}
			}
			for _, n := range o.notifs {
				switch r.res {
				case WebSent:
					delivered[n.ID] = true
				case WebRetry:
					retry[n.ID] = true
				default:
					failed[n.ID] = r.err.Error()
				}
			}
		}
	}
	for id := range delivered {
		ok[id] = true
	}
	for id := range retry {
		if ok[id] {
			continue
		}
		if e := phoneFailed[id]; e != "" && !strings.HasPrefix(e, "DeviceNotRegistered") {
			continue // телефону отказали — как и раньше, не повторяем (отвязанный телефон уже выключен)
		}
		if w.postponeWeb(id) {
			delete(failed, id)
		} else if failed[id] == "" {
			failed[id] = "web push: no answer"
		}
	}
	for id := range w.webTries {
		if ok[id] || failed[id] != "" {
			delete(w.webTries, id)
		}
	}
}

// trySendWeb: паника в отдельной горутине уронила бы весь сервер.
func (w *Worker) trySendWeb(o outgoing) (res WebResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("notify: web push panic: %v", r)
			res, err = WebFailed, errors.New("web push: panic")
		}
	}()
	return w.Web.SendWeb(o.device, o.msg)
}

// postponeWeb откладывает уведомление (иначе недоставленные заняли бы очередь и задержали остальных).
// false — попытки кончились.
func (w *Worker) postponeWeb(id uint) bool {
	if w.webTries == nil {
		w.webTries = map[uint]int{}
	}
	w.webTries[id]++
	if w.webTries[id] >= webMaxTries {
		return false
	}
	at := Now().Add(30 * time.Second << (w.webTries[id] - 1))
	if w.DB != nil {
		w.DB.Model(&models.Notification{}).Where("id = ? AND status = ?", id, models.NotificationQueued).Update("scheduled_for", at)
	}
	return true
}

// dropWebDevice — подписка погасла, она больше не нужна.
func (w *Worker) dropWebDevice(id uint) {
	if w.DB != nil {
		w.DB.Where("id = ? AND platform = ?", id, PlatformWeb).Delete(&models.PushDevice{})
	}
}
