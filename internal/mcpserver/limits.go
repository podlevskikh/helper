package mcpserver

import (
	"os"
	"strconv"
	"sync"
	"time"
)

// Лимиты на одно подключение: ИИ-приложение не заваливает сервер и не меняет дом пачками.
// Счётчики в памяти (один экземпляр сервера), как у middleware.RateLimit; перезапуск их обнуляет.
type limit struct {
	name string // что считаем
	max  int
	per  time.Duration
}

var (
	limitRequests = limit{"request", 240, time.Minute} // любые обращения к /mcp
	limitReads    = limit{"read", 60, time.Minute}
	limitWrites   = []limit{{"write", 30, 10 * time.Minute}, {"write-day", 200, 24 * time.Hour}}
	// Необратимое и то, что двигает дела людей, — ещё и по счёту в сутки.
	limitDeletes   = limit{"delete-day", 10, 24 * time.Hour}
	limitTasksGone = limit{"tasks-gone-day", 50, 24 * time.Hour}
	limitTeam      = limit{"team-day", 20, 24 * time.Hour}
	// Сборка и утверждение плана недели — по вызову, сколько бы еды они ни меняли (PRD 9): сборка — работа ядра.
	limitPlans = limit{"plans-day", 30, 24 * time.Hour}
)

type bucket struct {
	start time.Time
	per   time.Duration
	n     int
}

type limits struct {
	mu    sync.Mutex
	m     map[string]*bucket
	sweep time.Time
}

func newLimits() *limits { return &limits{m: map[string]*bucket{}} }

// limitScale — множитель для локальных прогонов (RATE_LIMIT_SCALE), как у остальных лимитов.
func limitScale() int {
	if n, err := strconv.Atoi(os.Getenv("RATE_LIMIT_SCALE")); err == nil && n > 1 {
		return n
	}
	return 1
}

// take засчитывает обращение подключения по всем лимитам сразу. Не прошло хоть по одному — не засчитано ни по какому,
// wait — когда повторить.
func (l *limits) take(grant uint, now time.Time, ls ...limit) (wait time.Duration, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.sweep) > time.Minute { // закончившиеся окна не копим
		l.sweep = now
		for k, b := range l.m {
			if now.Sub(b.start) >= b.per {
				delete(l.m, k)
			}
		}
	}
	key := func(x limit) string { return strconv.FormatUint(uint64(grant), 10) + ":" + x.name }
	for _, x := range ls {
		if b := l.m[key(x)]; b != nil && now.Sub(b.start) < x.per && b.n >= x.max*limitScale() {
			if w := x.per - now.Sub(b.start); w > wait {
				wait = w
			}
		}
	}
	if wait > 0 {
		return wait, false
	}
	for _, x := range ls {
		b := l.m[key(x)]
		if b == nil || now.Sub(b.start) >= x.per {
			b = &bucket{start: now, per: x.per}
			l.m[key(x)] = b
		}
		b.n++
	}
	return 0, true
}
