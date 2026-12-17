package features

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestParseHomes(t *testing.T) {
	cases := map[string][]uint{
		"":            nil,
		"7":           {7},
		" 1, 2 ,3":    {1, 2, 3},
		"1,,x,-4,0,5": {1, 5},
	}
	for in, want := range cases {
		got := ParseHomes(in)
		if len(got) != len(want) {
			t.Fatalf("%q: got %v, want %v", in, got, want)
		}
		for _, id := range want {
			if !got[id] {
				t.Fatalf("%q: no %d in %v", in, id, got)
			}
		}
	}
}

func TestPrepLinkOverride(t *testing.T) {
	restore := SetPrepLinkHomes(3)
	defer restore()
	if !PrepLink(3) || PrepLink(4) {
		t.Fatal("flag must be on for 3 only")
	}
}

func TestClientHas(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/", nil)
	if ClientHas(c, ConfirmOrphan) || ClientVersion(c) != "" {
		t.Fatal("no headers: nothing")
	}
	c.Request.Header.Set("X-App-Features", "foo, Confirm_Orphan")
	c.Request.Header.Set("X-App-Version", " 1.9.0 ")
	if !ClientHas(c, ConfirmOrphan) || ClientHas(c, "bar") || ClientVersion(c) != "1.9.0" {
		t.Fatal("header parsing")
	}
	if ClientHas(nil, ConfirmOrphan) {
		t.Fatal("nil context")
	}
}
