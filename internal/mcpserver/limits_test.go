package mcpserver

import (
	"testing"
	"time"
)

// MCP-31: лимиты подключения — не прошло по одному, не засчитано ни по какому; у другого подключения свои; окна заканчиваются.
func TestLimits(t *testing.T) {
	t.Setenv("RATE_LIMIT_SCALE", "")
	l, now := newLimits(), time.Now()
	short, long := limit{"s", 2, time.Minute}, limit{"d", 3, time.Hour}
	take := func(g uint, at time.Time) bool { _, ok := l.take(g, at, short, long); return ok }
	if !take(1, now) || !take(1, now) || take(1, now) {
		t.Fatal("короткое окно: пускаем два, третье — нет")
	}
	if !take(2, now) {
		t.Fatal("у другого подключения свой счёт")
	}
	later := now.Add(61 * time.Second)
	if !take(1, later) {
		t.Fatal("окно кончилось — снова можно; отказ в прошлый раз в длинное окно не попал")
	}
	wait, ok := l.take(1, later, short, long)
	if ok || wait <= 0 || wait > time.Hour {
		t.Fatalf("длинное окно: %v %v", wait, ok)
	}
	if !take(1, now.Add(2*time.Hour)) {
		t.Fatal("длинное окно кончилось")
	}
	if len(l.m) > 2 {
		t.Fatalf("закончившиеся окна копятся: %d", len(l.m))
	}
}
