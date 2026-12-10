package plans

import "testing"

// Обход планов (Tick) не роняет сервер паникой на данных одного дома и идёт к следующему (проверка безопасности выкатки 17).
func TestSafelyRecoversPanic(t *testing.T) {
	ran := 0
	for _, f := range []func(){func() { panic("bad plan") }, func() { ran++ }} {
		safely("test", f)
	}
	if ran != 1 {
		t.Fatalf("after a panic the next plan must still run, ran=%d", ran)
	}
}
