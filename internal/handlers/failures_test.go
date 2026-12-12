package handlers

import "testing"

// ANL-34: ключ маршрута — метод и путь без номеров и приставки, до 24 символов.
func TestFailureRoute(t *testing.T) {
	for _, tc := range []struct{ method, path, want string }{
		{"POST", "/admin/api/week-plans/:id/edit", "post_week_plans_edit"},
		{"PATCH", "/helper/api/shopping/items/:id", "patch_shopping_items"},
		{"POST", "/orgs/:orgId/members/:userId/day-overrides", "post_members_day_overrid"},
		{"POST", "/auth/qr/approve", "post_approve"},
		{"GET", "/me/", "get"},
	} {
		if got := failureRoute(tc.method, tc.path); got != tc.want {
			t.Errorf("%s %s: %q, ждали %q", tc.method, tc.path, got, tc.want)
		}
	}
}
