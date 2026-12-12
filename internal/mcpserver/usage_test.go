package mcpserver

import (
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gorm.io/gorm"
)

// ANL-34: вызовы MCP — сводкой на человека и дом; неудача — mcp_tool_failed с кодом, не больше 10 одинаковых в день.
func TestToolUsage(t *testing.T) {
	type ev struct {
		user, org uint
		name      string
		props     map[string]any
	}
	var got []ev
	was := TrackEvent
	TrackEvent = func(_ *gorm.DB, user, org uint, name string, props map[string]any) {
		got = append(got, ev{user, org, name, props})
	}
	t.Cleanup(func() { TrackEvent = was })

	var u usage
	w := &who{userID: 1, orgID: 2}
	now := time.Now()
	ok := &mcp.CallToolResult{}
	fail := errResult(toolError{Code: "server_error", Message: "Something went wrong"})
	u.record(nil, w, "get_menu", false, ok, now)
	u.record(nil, w, "swap_dish", true, ok, now)
	for range 12 {
		u.record(nil, w, "edit_week_plan", true, fail, now)
	}
	u.record(nil, nil, "get_menu", false, ok, now) // без человека не считаем
	fails := 0
	for _, e := range got {
		if e.name != "mcp_tool_failed" || e.props["tool"] != "edit_week_plan" || e.props["code"] != "server_error" || e.user != 1 || e.org != 2 {
			t.Fatalf("событие: %+v", e)
		}
		fails++
	}
	if fails != usageMaxFails {
		t.Errorf("mcp_tool_failed: %d, ждали %d", fails, usageMaxFails)
	}
	got = nil
	u.flush(nil)
	if len(got) != 1 || got[0].name != "mcp_summary" || got[0].props["calls"] != 14 || got[0].props["writes"] != 13 || got[0].props["failed"] != 12 {
		t.Errorf("mcp_summary: %+v", got)
	}
	got = nil
	u.flush(nil)
	if len(got) != 0 {
		t.Errorf("второй flush без вызовов: %+v", got)
	}
	if c := failCode(&mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "boom"}}}); c != "unknown" {
		t.Errorf("failCode: %q", c)
	}
}
