package server

import (
	"testing"

	"podlevskikh/awesomeProject/internal/features"
)

// SVC-04 (PL-01): флаг пачки «еда без лишнего» виден приложению в правилах «Кухни» — и админу, и помощнице; в JSON
// правил не хранится.
func TestKitchenRulesPrepLink(t *testing.T) {
	s := newTwice(t, "preplink")
	if r := s.api(s.h, "GET", "/kitchen-rules", nil); r["_code"] != 200 || r["prep_link"] != false {
		t.Fatalf("без флага: %v", r)
	}
	restore := features.SetPrepLinkHomes(s.o.Org)
	defer restore()
	for _, a := range []acct{s.o, s.h} {
		if r := s.api(a, "GET", "/kitchen-rules", nil); r["prep_link"] != true {
			t.Fatalf("с флагом: %v", r)
		}
	}
	if r := s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true, "prep_link": false}); r["prep_link"] != true {
		t.Fatalf("PUT не меняет флаг: %v", r)
	}
}
