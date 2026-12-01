package server

import (
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/routines"
)

// MCP-45: разовая через ИИ на выходной — намеренная, автор — человек подключения; дали выходной — переходит, решение по ней через ИИ.
func TestMCPOneOffDayOff(t *testing.T) {
	x := newMCPHome(t, "mcpOneOff", "tasks")
	task := func(title string) (m models.ScheduleTask) {
		x.db.Where("organization_id = ? AND title = ?", x.o.Org, title).First(&m)
		return m
	}
	x.dayOff(x.h, 2)
	x.confirm("create_tasks", map[string]any{"request_id": "a", "tasks": []map[string]any{{"title": "Намеренно", "date": x.day(2), "person_id": x.h.UserID}}})
	x.ok("create_tasks", map[string]any{"request_id": "b", "tasks": []map[string]any{{"title": "Обычная", "date": x.day(3), "person_id": x.h.UserID}}})
	if m := task("Намеренно"); !m.RestKept || m.CreatedBy == nil || *m.CreatedBy != x.o.UserID || *m.AssignedToUserID != x.h.UserID {
		t.Fatalf("на выходной: %+v", m)
	}
	if m := task("Обычная"); m.RestKept || m.CreatedBy == nil || *m.CreatedBy != x.o.UserID {
		t.Fatalf("обычная: %+v", m)
	}
	// Выходной дали позже: задача — у поставившего; ИИ видит её в плане и решает; «передать» и «не делать» и обратно.
	x.dayOff(x.h, 3)
	if m := task("Обычная"); *m.AssignedToUserID != x.o.UserID || m.RestFromUserID == nil || *m.RestFromUserID != x.h.UserID {
		t.Fatalf("перешла: %+v", m)
	}
	if u := x.find(x.day(3), "Обычная")["usually"].(map[string]any); u["id"] != float64(x.h.UserID) {
		t.Fatalf("чья обычно: %v", u)
	}
	off := str(x.ok("get_day_off", map[string]any{"date": x.day(3)}))
	if !strings.Contains(off, "Обычная") || strings.Contains(off, "@") {
		t.Fatalf("план выходного: %s", off)
	}
	id := task("Обычная").ID
	x.ok("decide_day_off", map[string]any{"task_id": id, "date": x.day(3), "action": "user", "person_id": x.h2.UserID})
	if m := task("Обычная"); *m.AssignedToUserID != x.h2.UserID {
		t.Fatalf("передать: %+v", m)
	}
	x.ok("decide_day_off", map[string]any{"task_id": id, "date": x.day(3), "action": "skip"})
	if x.find(x.day(3), "Обычная") != nil {
		t.Fatal("не делать: осталась")
	}
	x.ok("decide_day_off", map[string]any{"task_id": id, "date": x.day(3), "action": "me"})
	if m := task("Обычная"); m.ID != id || *m.AssignedToUserID != x.o.UserID {
		t.Fatalf("передумали: %+v", m)
	}
	// Явно назначили отдыхающего через ИИ — намеренно, назад не уходит.
	m := x.find(x.day(3), "Обычная")
	x.confirm("update_task", map[string]any{"id": m["id"], "version": m["version"], "person_id": x.h.UserID})
	x.find(x.day(3), "Обычная")
	if m := task("Обычная"); !m.RestKept || *m.AssignedToUserID != x.h.UserID || m.RestFromUserID != nil {
		t.Fatalf("назначили на выходной: %+v", m)
	}
	// Правка не исполнителя его не меняет.
	m = x.find(x.day(3), "Обычная")
	x.ok("update_task", map[string]any{"id": m["id"], "version": m["version"], "comment": "тихо"})
	if m := task("Обычная"); !m.RestKept || *m.AssignedToUserID != x.h.UserID {
		t.Fatalf("правка слов: %+v", m)
	}
}

// MCP-46: «на два раза» через ИИ: блюдо партии не меняется и не удаляется молча; партия и «Достать» отменяются вместе.
func TestMCPTwice(t *testing.T) {
	s := newTwice(t, "mcpTwice")
	t.Setenv("MCP_RIGHTS", allRights)
	_, tok, _ := s.consent(s.o, s.o.Org, "", []string{"kitchen", "tasks"})
	x := &mcpHome{env: s.env, o: s.o, h: s.h, tok: tok}
	beef, soup, fish := s.recipe("Говядина", "Говядина — 200 г"), s.recipe("Суп", "Овощи — 50 г"), s.recipe("Рыба", "Рыба — 100 г")
	mon, fri := s.meal(0, "Ужин", beef, 2), s.meal(4, "Ужин", soup, 2)
	s.set(mon.ID, beef, fri.ID)
	menu := func() map[uint]map[string]any {
		out := map[uint]map[string]any{}
		for _, r := range x.ok("get_menu", map[string]any{"from": "2026-11-16", "days": 7})["meals"].([]any) {
			m := r.(map[string]any)
			out[uint(m["task_id"].(float64))] = m
		}
		return out
	}
	thaw := func() map[string]any {
		for _, r := range x.ok("get_day", map[string]any{"date": "2026-11-19"})["tasks"].([]any) {
			if m := r.(map[string]any); m["kind"] == "thaw" {
				return m
			}
		}
		return nil
	}
	ms := menu()
	if a, b := str(ms[mon.ID]["dishes"]), str(ms[fri.ID]["dishes"]); !strings.Contains(a, `"role":"cook"`) || !strings.Contains(b, `"role":"ready"`) || !strings.Contains(b, `"cook_on":"2026-11-16"`) {
		t.Fatalf("партия в меню: %s / %s", a, b)
	}
	// «Достать из морозилки»: видно, через ИИ не правится и не удаляется, передать можно, перенести нельзя.
	th := thaw()
	if th == nil {
		t.Fatal("нет «Достать из морозилки»")
	}
	for name, a := range map[string]map[string]any{"delete_task": {}, "update_task": {"title": "x"}} {
		a["id"], a["version"] = th["id"], th["version"]
		x.fail("is_thaw", name, a)
	}
	x.fail("is_thaw", "update_task", map[string]any{"id": th["id"], "version": th["version"], "person_id": s.m.UserID, "time": "10:00"})
	x.fail("is_thaw", "decide_day_off", map[string]any{"task_id": th["id"], "date": "2026-11-19", "action": "move"})
	if m := x.ok("update_task", map[string]any{"id": th["id"], "version": th["version"], "person_id": s.m.UserID}); m["person"].(map[string]any)["id"] != float64(s.m.UserID) {
		t.Fatalf("передать: %v", m)
	}
	// Без права на меню названия блюда в «Достать» нет, и по нему не найти.
	_, only, _ := s.consent(s.o, s.o.Org, "", []string{"tasks"})
	if txt, _ := s.tool(only, "get_day", map[string]any{"date": "2026-11-19"}); strings.Contains(txt, "Говядина") || !strings.Contains(txt, "thaw") {
		t.Fatalf("без меню: %s", txt)
	}
	if txt, _ := s.tool(only, "find_tasks", map[string]any{"from": "2026-11-16", "to": "2026-11-22", "query": "говядина"}); strings.Contains(txt, `"id"`) {
		t.Fatalf("поиск без меню: %s", txt)
	}

	// Порции второй еды — партия пересчиталась.
	ms = menu()
	x.ok("set_servings", map[string]any{"task_id": fri.ID, "version": ms[fri.ID]["version"], "servings": 5})
	if b := s.batch(mon.ID); b["total"] != 7.0 {
		t.Fatalf("порции партии: %v", b)
	}
	// Заменить первое: сначала предупреждение, ничего не изменилось; по коду — партия отменена, второй день вернул прежнее.
	ms = menu()
	first, _ := x.confirm("swap_dish", map[string]any{"task_id": mon.ID, "version": ms[mon.ID]["version"], "from_recipe_id": beef, "to_recipe_id": fish})
	if !strings.Contains(str(first["warnings"]), "cooked_for_two_times") {
		t.Fatalf("предупреждение: %v", first)
	}
	if s.batch(mon.ID) != nil || s.dishes(fri.ID) != "Суп" || thaw() != nil {
		t.Fatalf("партия после замены: %v, %s", s.batch(mon.ID), s.dishes(fri.ID))
	}

	// Меню руками в готовом месте: предупреждение; по коду — ровно то, что просили, без вернувшегося прежнего.
	s.set(mon.ID, fish, fri.ID)
	ms = menu()
	args := map[string]any{"meals": []any{map[string]any{"task_id": fri.ID, "version": ms[fri.ID]["version"], "recipe_ids": []uint{beef}}}}
	if f := x.ok("set_menu", args); f["status"] != "needs_confirmation" || s.batch(fri.ID) == nil {
		t.Fatalf("меню в готовом месте: %v", f)
	}
	_, res := x.confirm("set_menu", args)
	if strings.Contains(str(res), "failed") || s.dishes(fri.ID) != "Говядина" || s.batch(mon.ID) != nil || thaw() != nil {
		t.Fatalf("меню по коду: %v, %s, %v", res, s.dishes(fri.ID), s.batch(mon.ID))
	}
	// Добавить блюдо рядом с готовым — без предупреждения, партия цела.
	s.set(mon.ID, fish, fri.ID)
	ms = menu()
	eat := []uint{}
	for _, d := range ms[mon.ID]["dishes"].([]any) {
		eat = append(eat, uint(d.(map[string]any)["recipe_id"].(float64)))
	}
	res = x.ok("set_menu", map[string]any{"meals": []any{map[string]any{"task_id": mon.ID, "version": ms[mon.ID]["version"], "recipe_ids": append(eat, soup)}}})
	if strings.Contains(str(res), "failed") || s.batch(mon.ID) == nil {
		t.Fatalf("добавили рядом: %v, %v", res, s.batch(mon.ID))
	}
	// Удалить рецепт: первый шаг называет готовку на два раза; по коду партия ушла.
	rec := x.ok("get_recipe", map[string]any{"id": fish})
	f, _ := x.confirm("delete_recipe", map[string]any{"id": fish, "version": rec["version"]})
	if len(f["cooked_for_two_times"].([]any)) != 1 || s.batch(mon.ID) != nil || s.batch(fri.ID) != nil || thaw() != nil {
		t.Fatalf("удаление рецепта: %v, %v", f, s.batch(mon.ID))
	}
}

// TWICE-15: «Достать из морозилки» в выходной: сверка разовых и сверка партий не гоняют её туда-сюда.
func TestThawAndDayOffSync(t *testing.T) {
	for _, order := range []string{"партии первыми", "разовые первыми"} {
		t.Run(order, func(t *testing.T) {
			s := newTwice(t, "thawSync"+uniq())
			beef, soup := s.recipe("Говядина", "Говядина — 200 г"), s.recipe("Суп", "Овощи — 50 г")
			mon, fri := s.meal(0, "Ужин", beef, 2), s.meal(4, "Ужин", soup, 2)
			s.db.Model(&models.ScheduleTask{}).Where("id IN ?", []uint{mon.ID, fri.ID}).Update("assigned_to_user_id", s.h.UserID)
			s.set(mon.ID, beef, fri.ID)
			get := func() (m models.ScheduleTask) {
				if s.db.Where("organization_id = ? AND thaw_batch_id IS NOT NULL", s.o.Org).First(&m).Error != nil {
					t.Fatal("«Достать» пропала")
				}
				return m
			}
			from, to := mustDay("2026-11-16"), mustDay("2026-11-22")
			cycle := func() {
				if order == "партии первыми" {
					batches.SyncNow(s.db, s.o.Org)
					routines.SyncTasks(s.db, s.o.Org, from, to)
				} else {
					routines.SyncTasks(s.db, s.o.Org, from, to)
					batches.SyncNow(s.db, s.o.Org)
				}
			}
			stable := func(when string, want uint) models.ScheduleTask {
				t.Helper()
				cycle()
				var pushes int64
				count := func() (n int64) {
					s.db.Model(&models.Notification{}).Where("organization_id = ?", s.o.Org).Count(&n)
					return n
				}
				pushes = count()
				for i := 0; i < 4; i++ {
					cycle()
					s.dayTasks(s.o, "2026-11-19")
					if m := get(); m.AssignedToUserID == nil || *m.AssignedToUserID != want {
						t.Fatalf("%s, круг %d: на %v, ждали %d", when, i, m.AssignedToUserID, want)
					}
				}
				if n := count(); n != pushes {
					t.Errorf("%s: сверки слали пуши: %d → %d", when, pushes, n)
				}
				return get()
			}
			first := stable("рабочий день", s.h.UserID)
			// Отгул вечером накануне: у того, кто поставил; отгул сняли — снова у помощника, задача та же.
			w := s.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/members/%d/day-overrides", s.o.Org, s.h.UserID), token: s.o.Token, org: s.o.Org,
				body: map[string]any{"kind": "day_off", "start_date": "2026-11-19"}})
			s.expect("отгул", w, 201)
			off := s.json(w)["id"]
			stable("отгул", s.o.UserID)
			// Порции поменяли в выходной: слова новые, исполнитель тот же.
			s.servings(fri.ID, 5)
			if m := stable("порции в выходной", s.o.UserID); !strings.Contains(m.Description, "5") {
				t.Errorf("слова: %q", m.Description)
			}
			s.expect("отгул сняли", s.do(req{method: "DELETE", path: fmt.Sprintf("/orgs/%d/members/%d/day-overrides/%.0f", s.o.Org, s.h.UserID, off), token: s.o.Token, org: s.o.Org}), 200)
			if m := stable("снова работает", s.h.UserID); m.ID != first.ID || m.RestFromUserID != nil {
				t.Errorf("снова работает: %+v", m)
			}
			// Еду отдали другому, у него в этот вечер рабочий день.
			s.db.Model(&models.ScheduleTask{}).Where("id = ?", fri.ID).Update("assigned_to_user_id", s.m.UserID)
			stable("еду отдали", s.m.UserID)
		})
	}
}

// TWICE-16: «Достать из морозилки» в выходной не переносим (она встала бы после самой еды); остальные ответы — как у разовых.
func TestThawCannotMove(t *testing.T) {
	s := newTwice(t, "thawMove"+uniq())
	const day = "2026-11-19"
	beef, soup := s.recipe("Говядина", "Говядина — 200 г"), s.recipe("Суп", "Овощи — 50 г")
	mon, fri := s.meal(0, "Ужин", beef, 2), s.meal(4, "Ужин", soup, 2)
	s.db.Model(&models.ScheduleTask{}).Where("id IN ?", []uint{mon.ID, fri.ID}).Update("assigned_to_user_id", s.h.UserID)
	s.set(mon.ID, beef, fri.ID)
	var th models.ScheduleTask
	if s.db.Where("organization_id = ? AND thaw_batch_id IS NOT NULL", s.o.Org).First(&th).Error != nil {
		t.Fatal("нет «Достать»")
	}
	id := float64(th.ID)
	plain := s.oneOff(s.o, day, "Почта", s.h.UserID)
	s.dayOff(s.o, s.h.UserID, day)
	plan := func(when string, id float64, action string, canMove bool) {
		t.Helper()
		for _, v := range s.dayPlan(s.o, day)["tasks"].([]any) {
			if x := v.(map[string]any); x["task_id"] == id {
				if x["action"] != action || x["can_move"] != canMove || (x["move_date"] != nil) != canMove {
					t.Errorf("%s: %v", when, x)
				}
				return
			}
		}
		t.Errorf("%s: нет в плане", when)
	}
	refuse := func(when string) {
		t.Helper()
		if r := s.oneDecide(s.o, id, day, "move", 0, 400); r["code"] != "cannot_move_meal" {
			t.Errorf("%s: %v", when, r)
		}
	}
	plan("перешла", id, "me", false)
	plan("обычная переносится", plain, "me", true)
	refuse("перенести")
	s.on("осталась", s.o, day, th.Title, id, s.o.UserID)
	s.oneDecide(s.o, id, day, "user", s.m.UserID, 200)
	plan("отдали", id, "user", false)
	refuse("перенести отданную")
	s.on("у другого", s.o, day, th.Title, id, s.m.UserID)
	s.oneDecide(s.o, id, day, "skip", 0, 200)
	plan("не делаем", id, "skip", false)
	refuse("перенести убранную")
	plan("всё ещё не делаем", id, "skip", false)
	s.oneDecide(s.o, id, day, "me", 0, 200)
	s.on("снова у того, кто поставил", s.o, day, th.Title, id, s.o.UserID)
}

// thawSkipped — «Достать» на четверг: помощник отдыхает, задачу отметили «не делаем». Отвечает задачу, партию и выходной.
func thawSkipped(t *testing.T, s *twice) (th models.ScheduleTask, b models.Batch, mon, fri models.ScheduleTask, beef uint, off int) {
	t.Helper()
	var soup uint
	beef, soup = s.recipe("Говядина", "Говядина — 200 г"), s.recipe("Суп", "Овощи — 50 г")
	mon, fri = s.meal(0, "Ужин", beef, 2), s.meal(4, "Ужин", soup, 2)
	s.db.Model(&models.ScheduleTask{}).Where("id IN ?", []uint{mon.ID, fri.ID}).Update("assigned_to_user_id", s.h.UserID)
	s.set(mon.ID, beef, fri.ID)
	if s.db.Where("organization_id = ? AND thaw_batch_id IS NOT NULL", s.o.Org).First(&th).Error != nil ||
		s.db.First(&b, *th.ThawBatchID).Error != nil {
		t.Fatal("нет «Достать»")
	}
	off = int(s.dayOff(s.o, s.h.UserID, "2026-11-19")["id"].(float64))
	s.oneDecide(s.o, float64(th.ID), "2026-11-19", "skip", 0, 200)
	return
}

// TWICE-17: партию отменили — решение «не делаем» по её «Достать» и слепок уходят, после отмены выходного задача не вернулась.
func TestThawDecisionGoesWithBatch(t *testing.T) {
	for _, how := range []string{"отмена", "нет, не приготовили", "сверка: вторую еду заменили", "рецепт удалён", "партия держится"} {
		t.Run(how, func(t *testing.T) {
			s := newTwice(t, "thawGone"+uniq())
			th, b, _, fri, beef, off := thawSkipped(t, s)
			alive := func() (tasks, decs int64) {
				s.db.Model(&models.ScheduleTask{}).Where("id = ?", th.ID).Count(&tasks)
				s.db.Model(&models.TaskDayDecision{}).Where("task_id = ?", th.ID).Count(&decs)
				return
			}
			if n, d := alive(); n != 0 || d != 1 {
				t.Fatalf("«не делаем»: задач %d, решений %d", n, d)
			}
			gone := int64(0)
			switch how {
			case "отмена":
				s.expect(how, s.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/batches/%d", b.ID), token: s.o.Token, org: s.o.Org}), 200)
			case "нет, не приготовили":
				s.expect(how, s.do(req{method: "POST", path: fmt.Sprintf("/admin/api/batches/%d/answer", b.ID), token: s.o.Token, org: s.o.Org,
					body: map[string]any{"cooked": false}}), 200)
			case "сверка: вторую еду заменили":
				s.db.Exec("DELETE FROM meal_recipes WHERE schedule_task_id = ?", fri.ID)
				s.db.Model(&models.ScheduleTask{}).Where("id = ?", fri.ID).Update("recipe_id", nil)
				batches.SyncNow(s.db, s.o.Org)
			case "рецепт удалён":
				if err := s.db.Transaction(func(tx *gorm.DB) error { return batches.DropRecipe(tx, beef) }); err != nil {
					t.Fatal(err)
				}
			default:
				batches.SyncNow(s.db, s.o.Org)
				gone = 1
			}
			if n, d := alive(); n != 0 || d != gone {
				t.Errorf("после: задач %d, решений %d, ждали 0 и %d", n, d, gone)
			}
			s.dropOverride(s.o, s.h.UserID, off)
			s.dayTasks(s.o, "2026-11-19")
			batches.SyncNow(s.db, s.o.Org)
			if n, _ := alive(); n != gone {
				t.Errorf("выходной сняли: задач %d, ждали %d", n, gone)
			}
		})
	}
}

// TWICE-18: «Достать» правкой на другой день не переносится; правка без даты и смена исполнителя работают.
func TestThawEditKeepsDay(t *testing.T) {
	s := newTwice(t, "thawEdit"+uniq())
	th, _, _, _, _, off := thawSkipped(t, s)
	s.dropOverride(s.o, s.h.UserID, off)
	put := func(want int, body map[string]any) map[string]any {
		t.Helper()
		body["title"], body["time"] = th.Title, th.Time
		w := s.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/tasks/%d", th.ID), token: s.o.Token, org: s.o.Org, body: body})
		s.expect("правка", w, want)
		return s.json(w)
	}
	for _, d := range []string{"2026-11-18", "2026-11-22"} {
		if r := put(400, map[string]any{"date": d, "assigned_to_user_id": s.h.UserID, "assignee_set": true}); r["code"] != "not_movable" {
			t.Errorf("перенос на %s: %v", d, r)
		}
	}
	var now models.ScheduleTask
	if s.db.First(&now, th.ID).Error != nil || now.ScheduleID != th.ScheduleID {
		t.Errorf("день сменился: %d → %d", th.ScheduleID, now.ScheduleID)
	}
	put(200, map[string]any{"assigned_to_user_id": s.m.UserID, "assignee_set": true})
	s.on("передали", s.o, "2026-11-19", th.Title, float64(th.ID), s.m.UserID)
}
