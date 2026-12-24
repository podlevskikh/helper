package handlers

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/database"
	"podlevskikh/awesomeProject/internal/models"
)

// DEL-07: политика обещает, что удаление стирает всё. Тест берёт список таблиц из самой базы: новая таблица,
// которую не вписали сюда и в удаление, роняет его.

// homeTables — данные дома: условие, какие строки таблицы относятся к дому $org. После удаления дома — ноль.
var homeTables = map[string]string{
	"organizations":           "id = @org",
	"memberships":             "organization_id = @org",
	"invites":                 "organization_id = @org",
	"invite_events":           "organization_id = @org",
	"recipes":                 "organization_id = @org",
	"meal_times":              "organization_id = @org",
	"cleaning_zones":          "organization_id = @org",
	"childcare_schedules":     "organization_id = @org",
	"daily_schedules":         "organization_id = @org",
	"task_categories":         "organization_id = @org",
	"schedule_tasks":          "organization_id = @org",
	"meal_swaps":              "organization_id = @org",
	"task_day_decisions":      "organization_id = @org",
	"batches":                 "organization_id = @org",
	"cooks":                   "organization_id = @org",
	"ready_notes":             "organization_id = @org",
	"ready_checks":            "organization_id = @org",
	"pantry_items":            "organization_id = @org",
	"pantry_uses":             "organization_id = @org",
	"week_plans":              "organization_id = @org",
	"week_plan_slots":         "week_plan_id IN (SELECT id FROM week_plans WHERE organization_id = @org)",
	"week_plan_cooks":         "week_plan_id IN (SELECT id FROM week_plans WHERE organization_id = @org)",
	"kitchen_rules":           "organization_id = @org",
	"kid_refusals":            "organization_id = @org",
	"recurring_tasks":         "organization_id = @org",
	"recurring_task_skips":    "recurring_task_id IN (SELECT id FROM recurring_tasks WHERE organization_id = @org)",
	"shopping_lists":          "organization_id = @org",
	"shopping_list_items":     "organization_id = @org",
	"shopping_trips":          "organization_id = @org",
	"shopping_ops":            "organization_id = @org",
	"shopping_events":         "organization_id = @org",
	"shopping_menu_dishes":    "organization_id = @org",
	"shopping_needs":          "organization_id = @org",
	"shopping_memories":       "organization_id = @org",
	"settings":                "organization_id = @org",
	"staff_day_overrides":     "organization_id = @org",
	"staff_days":              "organization_id = @org",
	"staff_day_events":        "organization_id = @org",
	"staff_formers":           "organization_id = @org",
	"staff_former_days":       "organization_id = @org",
	"recipe_comments":         "organization_id = @org",
	"recipe_photos":           "organization_id = @org",
	"recipe_photo_uploads":    "organization_id = @org",
	"meal_pins":               "organization_id = @org",
	"mcp_ops":                 "organization_id = @org",
	"task_marks":              "organization_id = @org",
	"home_day_summaries":      "organization_id = @org",
	"app_events":              "organization_id = @org",
	"dish_types":              "organization_id = @org",
	"routines":                "organization_id = @org",
	"routine_dishes":          "routine_id IN (SELECT id FROM routines WHERE organization_id = @org)",
	"routine_checklist_items": "routine_id IN (SELECT id FROM routines WHERE organization_id = @org)",
	"routine_skips":           "routine_id IN (SELECT id FROM routines WHERE organization_id = @org)",
	"routine_day_decisions":   "routine_id IN (SELECT id FROM routines WHERE organization_id = @org)",
	"task_dishes":             "task_id IN (SELECT id FROM schedule_tasks WHERE organization_id = @org)",
	"recipe_imports":          "organization_id = @org",
	"recipe_changes":          "organization_id = @org",
	"onboarding_plans":        "organization_id = @org",
	"o_auth_codes":            "org_id = @org",
	"o_auth_grants":           "org_id = @org",
	"o_auth_tokens":           "grant_id IN (SELECT id FROM o_auth_grants WHERE org_id = @org)",
	"notification_prefs":      "organization_id = @org",
	"notifications":           "organization_id = @org",
	"push_tickets":            "notification_id IN (SELECT id FROM notifications WHERE organization_id = @org)",
	"meal_recipes":            "schedule_task_id IN (SELECT id FROM schedule_tasks WHERE organization_id = @org)",
	"task_zones":              "schedule_task_id IN (SELECT id FROM schedule_tasks WHERE organization_id = @org)",
	"recipe_meal_times":       "recipe_id IN (SELECT id FROM recipes WHERE organization_id = @org)",
}

// personTables — личное: после удаления аккаунта строк человека нет.
var personTables = map[string]string{
	"users":                 "id = @user",
	"memberships":           "user_id = @user",
	"refresh_tokens":        "user_id = @user",
	"password_resets":       "user_id = @user",
	"qr_logins":             "user_id = @user",
	"email_changes":         "user_id = @user",
	"user_identities":       "user_id = @user",
	"auth_tickets":          "user_id = @user OR email = @email",
	"email_codes":           "email = @email",
	"tool_subscribers":      "email = @email", // подписка с анкеты /tool на ту же почту
	"staff_day_overrides":   "user_id = @user",
	"staff_days":            "user_id = @user",
	"staff_day_events":      "user_id = @user",
	"push_devices":          "user_id = @user",
	"notification_prefs":    "user_id = @user",
	"notifications":         "user_id = @user",
	"push_tickets":          "device_id IN (SELECT id FROM push_devices WHERE user_id = @user)",
	"o_auth_requests":       "user_id = @user",
	"o_auth_codes":          "user_id = @user",
	"o_auth_grants":         "user_id = @user",
	"o_auth_tokens":         "grant_id IN (SELECT id FROM o_auth_grants WHERE user_id = @user)",
	"recipe_imports":        "user_id = @user",
	"recipe_changes":        "actor_user_id = @user",
	"mcp_ops":               "user_id = @user",
	"task_marks":            "user_id = @user",
	"app_events":            "user_id = @user",
	"routine_day_decisions": "user_id = @user",
	"shopping_trips":        "user_id = @user",
	"shopping_ops":          "user_id = @user",
	"support_threads":       "user_id = @user",
	"support_messages":      "thread_id IN (SELECT id FROM support_threads WHERE user_id = @user)",
	"support_photos":        "thread_id IN (SELECT id FROM support_threads WHERE user_id = @user)",
	"support_refs":          "thread_id IN (SELECT id FROM support_threads WHERE user_id = @user)",
}

// otherTables — не про людей и не про дома: почему можно не трогать.
var otherTables = map[string]string{
	"schema_migrations":   "список выполненных миграций",
	"public_holidays":     "общий справочник праздников",
	"holiday_syncs":       "когда обновляли праздники",
	"o_auth_clients":      "программы (Claude), не люди",
	"auth_nonces":         "случайное число без связи с человеком, живёт 10 минут",
	"apple_revocations":   "зашифрованный токен без связи с человеком: нужен, чтобы отозвать доступ у Apple; удаляется после отзыва",
	"ingredient_fixes":    "общий кэш подсказок «название продукта → исправленное», без дома и человека (ingredientai)",
	"support_agents":      "кто отвечает в чате поддержки: наша команда, не пользователи",
	"support_jobs":        "очередь бота: номера и служебные тексты; дела удалённой переписки стирает support.DeleteUser, остаются номер темы и случайная папка — чтобы удалить их",
	"support_ai_calls":    "токены и цена перевода, без человека и текста",
	"ingredient_ai_calls": "число строк, токенов и цена запроса к модели, без дома и человека (ingredientai)",
}

// Колонки с номером человека. Новая колонка под это имя попадает в проверку сама.
var userColumn = regexp.MustCompile(`(^|_)(user_id|by_id)$|_by$`)

func TestAccountDeletionCoversEveryTable(t *testing.T) {
	db := deletionDB(t)
	var tables []string
	db.Raw(`SELECT table_name FROM information_schema.tables WHERE table_schema = 'public' AND table_type = 'BASE TABLE' ORDER BY 1`).Scan(&tables)
	seen := map[string]bool{}
	for _, name := range tables {
		seen[name] = true
		_, home := homeTables[name]
		_, person := personTables[name]
		_, other := otherTables[name]
		if !home && !person && !other {
			t.Errorf("таблица %s не описана: добавьте её в удаление (account.go) и сюда", name)
		}
		var cols []string
		db.Raw(`SELECT column_name FROM information_schema.columns WHERE table_schema = 'public' AND table_name = ?`, name).Scan(&cols)
		for _, c := range cols {
			if (c == "organization_id" || c == "org_id") && !home {
				t.Errorf("%s.%s: данные дома, а таблицы нет в homeTables", name, c)
			}
			if (c == "user_id" || strings.HasSuffix(c, "email")) && other {
				t.Errorf("%s.%s: личное, а таблица в otherTables", name, c)
			}
		}
	}
	for _, m := range []map[string]string{homeTables, personTables, otherTables} {
		for name := range m {
			if !seen[name] {
				t.Errorf("таблицы %s больше нет в базе", name)
			}
		}
	}
}

// Дом удаляется вместе с единственным основным админом; соседний дом не меняется.
func TestDeleteHomeLeavesNothing(t *testing.T) {
	db := deletionDB(t)
	owner := mkPerson(t, db, "gone")
	helper := mkPerson(t, db, "stays")
	neighbour := mkPerson(t, db, "neighbour")
	home := mkHome(t, db, owner, helper)
	other := mkHome(t, db, neighbour, helper)
	before := homeRows(t, db, other)
	requireSeeded(t, homeRows(t, db, home))
	orphans := orphanRows(t, db)

	must(t, db.Transaction(func(tx *gorm.DB) error { return DeleteAccount(tx, owner.ID) }))

	for table, n := range homeRows(t, db, home) {
		if n != 0 {
			t.Errorf("%s: у удалённого дома осталось строк: %d", table, n)
		}
	}
	sameRows(t, orphans, orphanRows(t, db), nil)
	requireForgotten(t, db, owner)
	sameRows(t, before, homeRows(t, db, other), nil)
	if count(db, &models.User{}, "id = ?", helper.ID) != 1 {
		t.Error("вместе с домом пропал аккаунт помощника")
	}
}

// Человек удаляет аккаунт, а дом чужой: дом цел и работает, имени и номера человека в нём нет.
func TestDeleteAccountInSomeoneElsesHome(t *testing.T) {
	for _, role := range []models.Role{models.RoleAdmin, models.RoleHelper} {
		t.Run(string(role), func(t *testing.T) {
			db := deletionDB(t)
			owner := mkPerson(t, db, "owner")
			gone := mkPerson(t, db, "gone")
			home := mkHome(t, db, owner, gone)
			must(t, db.Model(&models.Membership{}).Where("organization_id = ? AND user_id = ?", home, gone.ID).Update("role", role).Error)
			must(t, db.Model(&models.User{}).Where("id = ?", gone.ID).Update("email_verified_at", time.Now()).Error)
			// В доме уже несколько дней: дни до вступления в историю не входят.
			must(t, db.Model(&models.Membership{}).Where("organization_id = ? AND user_id = ?", home, gone.ID).UpdateColumn("created_at", time.Now().AddDate(0, 0, -5)).Error)
			mkPersonal(t, db, gone, home)
			// Всё, что можно, сделал он сам.
			authored(t, db, home, gone, owner)
			before := homeRows(t, db, home)
			requireSeeded(t, before)
			for table, where := range personTables {
				if rows(t, db, table, where, gone, 0) == 0 {
					t.Errorf("%s: проверять нечего — добавьте строку в mkPersonal", table)
				}
			}

			must(t, db.Transaction(func(tx *gorm.DB) error { return DeleteAccount(tx, gone.ID) }))

			requireForgotten(t, db, gone)
			var inPlan int64
			must(t, db.Raw(`SELECT count(*) FROM week_plans WHERE minutes || warnings LIKE ?`, fmt.Sprintf(`%%"person_id":%d%%`, gone.ID)).Scan(&inPlan).Error)
			if inPlan != 0 {
				t.Errorf("week_plans: номер удалённого в минутах или предупреждениях, строк %d", inPlan)
			}
			// Пропало только его личное; остальное у дома на месте.
			// Его дни ещё месяц остаются без имени: на одного ушедшего больше (TestHistoryAfterAccountDeletion).
			after := homeRows(t, db, home)
			if after["staff_formers"] != before["staff_formers"]+1 || after["staff_former_days"] <= before["staff_former_days"] {
				t.Errorf("дни удалённого не остались: %d, %d", after["staff_formers"], after["staff_former_days"])
			}
			after["staff_formers"], after["staff_former_days"] = before["staff_formers"], before["staff_former_days"]
			sameRows(t, before, after, map[string]bool{
				"shopping_trips": true, "shopping_ops": true, "mcp_ops": true,
				"memberships": true, "staff_day_overrides": true, "staff_days": true, "staff_day_events": true, "notification_prefs": true, "notifications": true, "push_tickets": true,
				"o_auth_codes": true, "o_auth_grants": true, "o_auth_tokens": true,
				"routine_day_decisions": true, // решение «сделает он»
				"app_events":            true, // его события в этом доме (план аналитики, §6)
			})
			var r models.Routine
			must(t, db.Where("organization_id = ?", home).First(&r).Error)
			if r.AssignedToUserID != owner.ID || r.CreatedBy != owner.ID {
				t.Errorf("регулярная задача осталась без хозяина: исполнитель %d, поставил %d", r.AssignedToUserID, r.CreatedBy)
			}
			var tasks []models.ScheduleTask
			db.Where("organization_id = ?", home).Order("id").Find(&tasks)
			for _, task := range tasks {
				switch {
				case task.Completed && task.AssignedToUserID != nil:
					t.Errorf("у сделанной задачи остался исполнитель %d", *task.AssignedToUserID)
				case !task.Completed && task.RoutineID != nil && (task.AssignedToUserID == nil || *task.AssignedToUserID != owner.ID):
					t.Error("несделанная регулярная задача не перешла к основному админу")
				}
			}
			var rec models.Recipe
			must(t, db.Where("organization_id = ?", home).First(&rec).Error)
			if rec.UpdatedByName != "" || rec.Name != "Борщ" {
				t.Errorf("рецепт: %+v", rec)
			}
			if time.Since(rec.UpdatedAt) < time.Hour {
				t.Error("у рецепта сдвинулась дата правки")
			}
			// Приглашения на его почту: ожидающее не превратилось в ссылку «для любого», чужое цело.
			// Его ссылка отозвана, без автора, имени и почты; обе отозванные — в журнале с причиной account_deleted (INV-34).
			var inv []models.Invite
			db.Where("organization_id = ?", home).Order("id").Find(&inv)
			for _, i := range inv {
				switch i.Token[:strings.IndexByte(i.Token, '-')] {
				case "tohim":
					if i.Status != models.InviteRevoked || i.Email != "" {
						t.Errorf("приглашение на его почту: %+v", i)
					}
				case "other":
					if i.Status != models.InvitePending || i.Email == "" {
						t.Errorf("чужое приглашение задето: %+v", i)
					}
				case "byhim":
					if i.Status != models.InviteRevoked || i.InvitedBy != 0 || i.Email != "" || i.Name != "" {
						t.Errorf("ссылка удалённого человека: %+v", i)
					}
				}
				if i.Status == models.InviteRevoked {
					var ev models.InviteEvent
					must(t, db.Where("invite_id = ? AND event = ?", i.ID, models.InviteEventRevoked).First(&ev).Error)
					if ev.Reason != models.InviteRevokeAccountDeleted || ev.ActorUserID != nil {
						t.Errorf("журнал отзыва %s: %+v", i.Token[:5], ev)
					}
				}
			}
		})
	}
}

// Человек в двух чужих домах: дела в каждом переходят к своему основному админу, а решение «сделает он» на собранный
// день — к тому, кто поставил задачу. Вступившему позже ссылка не ломается из-за чужого удаления.
func TestDeleteAccountInTwoHomes(t *testing.T) {
	db := deletionDB(t)
	gone := mkPerson(t, db, "gone")
	var homes []uint
	var owners []person
	for i := 0; i < 2; i++ {
		o := mkPerson(t, db, "owner")
		h := mkHome(t, db, o, gone)
		must(t, db.Exec("UPDATE routines SET assigned_to_user_id = ? WHERE organization_id = ?", gone.ID, h).Error,
			db.Exec("UPDATE schedule_tasks SET assigned_to_user_id = ? WHERE organization_id = ?", gone.ID, h).Error)
		homes, owners = append(homes, h), append(owners, o)
	}
	// В первом доме регулярная задача не его, но на этот день её отдали ему.
	must(t, db.Exec("UPDATE routines SET assigned_to_user_id = ? WHERE organization_id = ?", owners[0].ID, homes[0]).Error)
	removed := models.Membership{UserID: owners[1].ID, OrganizationID: homes[0], Role: models.RoleHelper, Status: models.MembershipDisabled, InvitedBy: &gone.ID}
	must(t, db.Create(&removed).Error)
	stamp := time.Now().AddDate(0, 0, -5).Truncate(time.Second)
	must(t, db.Model(&removed).UpdateColumn("updated_at", stamp).Error)

	must(t, db.Transaction(func(tx *gorm.DB) error { return DeleteAccount(tx, gone.ID) }))

	requireForgotten(t, db, gone)
	for i, h := range homes {
		var task models.ScheduleTask
		must(t, db.Where("organization_id = ? AND routine_id IS NOT NULL", h).First(&task).Error)
		if task.AssignedToUserID == nil || *task.AssignedToUserID != owners[i].ID {
			t.Errorf("дом %d: задача не у своего основного админа: %v", i+1, task.AssignedToUserID)
		}
	}
	db.First(&removed, removed.ID)
	if !removed.UpdatedAt.Equal(stamp) {
		t.Error("чужое удаление сдвинуло updated_at членства — ссылка убранного перестала бы работать")
	}
}

// Зарегистрироваться на чужую почту и удалить аккаунт — не способ погасить чужое приглашение.
func TestDeleteUnverifiedKeepsInvites(t *testing.T) {
	db := deletionDB(t)
	stranger := mkPerson(t, db, "stranger")
	owner := mkPerson(t, db, "owner")
	home := mkHome(t, db, owner, mkPerson(t, db, "helper"))
	inv := models.Invite{OrganizationID: home, Email: stranger.Email, Name: "Мария", Role: models.RoleHelper, Token: "v-" + uniqueSuffix(), Status: models.InvitePending, ExpiresAt: time.Now().Add(time.Hour), InvitedBy: owner.ID}
	must(t, db.Create(&inv).Error)
	must(t, db.Transaction(func(tx *gorm.DB) error { return DeleteAccount(tx, stranger.ID) }))
	db.First(&inv, inv.ID)
	if inv.Status != models.InvitePending || inv.Email == "" {
		t.Errorf("чужое приглашение погашено: %+v", inv)
	}
}

// Дом передан перед удалением: новый основной админ записан везде, «Ритм дома» не указывает на удалённого.
func TestDeleteAfterTransferMovesTheHome(t *testing.T) {
	db := deletionDB(t)
	owner := mkPerson(t, db, "gone")
	heir := mkPerson(t, db, "heir")
	home := mkHome(t, db, owner, heir)
	must(t, db.Model(&models.Membership{}).Where("organization_id = ? AND user_id = ?", home, heir.ID).Update("role", models.RoleAdmin).Error)
	must(t, db.Transaction(func(tx *gorm.DB) error {
		if err := transferOwnership(tx, home, owner.ID, heir.ID); err != nil {
			return err
		}
		return DeleteAccount(tx, owner.ID)
	}))
	requireForgotten(t, db, owner)
	var org models.Organization
	must(t, db.First(&org, home).Error)
	if org.OwnerUserID != heir.ID {
		t.Errorf("owner_user_id = %d, ждали %d", org.OwnerUserID, heir.ID)
	}
}

// Отработавшее уходит само: приглашения, журнал пушей, квитанции, неудавшийся отзыв Apple.
func TestRetention(t *testing.T) {
	db := deletionDB(t)
	owner := mkPerson(t, db, "keeper")
	home := mkHome(t, db, owner, mkPerson(t, db, "helper"))
	old := time.Now().AddDate(0, 0, -retentionDays-1)
	u := uniqueSuffix()
	stale := models.Invite{OrganizationID: home, Email: "x" + u + "@example.test", Role: models.RoleHelper, Token: "stale-" + u, ExpiresAt: old}
	sent := models.Notification{OrganizationID: home, UserID: owner.ID, Kind: "x", DedupKey: "old-" + u, Status: models.NotificationSent, ScheduledFor: old, CreatedAt: old}
	queued := models.Notification{OrganizationID: home, UserID: owner.ID, Kind: "x", DedupKey: "queued-" + u, Status: models.NotificationQueued, ScheduledFor: old, CreatedAt: old}
	ticket := models.PushTicket{TicketID: "old-" + u, CreatedAt: old}
	apple := models.AppleRevocation{ClientID: "old-" + u, TokenEnc: "t", NextAt: old, CreatedAt: old}
	fresh := models.AppleRevocation{ClientID: "new-" + u, TokenEnc: "t", NextAt: time.Now()}
	must(t, db.Create(&stale).Error)
	must(t, db.Create(&models.InviteEvent{InviteID: stale.ID, OrganizationID: home, Event: models.InviteEventCreated}).Error, db.Create(&sent).Error, db.Create(&queued).Error, db.Create(&ticket).Error, db.Create(&apple).Error, db.Create(&fresh).Error)
	before := homeRows(t, db, home)
	RunRetention(db)
	for what, n := range map[string]int64{
		"приглашение": count(db, &models.Invite{}, "id = ?", stale.ID), "пуш": count(db, &models.Notification{}, "id = ?", sent.ID),
		"квитанция": count(db, &models.PushTicket{}, "id = ?", ticket.ID), "отзыв Apple": count(db, &models.AppleRevocation{}, "id = ?", apple.ID),
	} {
		if n != 0 {
			t.Errorf("%s: не удалено", what)
		}
	}
	if count(db, &models.Notification{}, "id = ?", queued.ID) != 1 || count(db, &models.AppleRevocation{}, "id = ?", fresh.ID) != 1 {
		t.Error("удалено нужное: пуш в очереди или свежий отзыв Apple")
	}
	after := homeRows(t, db, home)
	before["invites"]--
	before["invite_events"]-- // журнал удалённого приглашения
	before["notifications"]--
	sameRows(t, before, after, nil)
	db.Delete(&models.AppleRevocation{}, fresh.ID)
}

// ── Помощники ───────────────────────────────────────────────────────────────

func deletionDB(t *testing.T) *gorm.DB {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("REQUIRE_DB") == "1" {
			t.Fatal("TEST_DATABASE_URL не задан, а REQUIRE_DB=1")
		}
		t.Skip("TEST_DATABASE_URL не задан")
	}
	must(t, database.Initialize(url))
	db := database.DB
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return db
}

func uniqueSuffix() string { return fmt.Sprint(time.Now().UnixNano()) }

// person — человек с приметой: её ищем во всех текстовых полях базы после удаления.
type person struct {
	models.User
	mark string
}

func mkPerson(t *testing.T, db *gorm.DB, name string) person {
	t.Helper()
	mark := name + uniqueSuffix()
	p := person{mark: mark, User: models.User{Email: mark + "@example.test", PasswordHash: "x", Name: "Name " + mark}}
	must(t, db.Create(&p.User).Error)
	return p
}

// mkHome — дом основного админа с помощником: хотя бы одна строка в каждой таблице дома.
func mkHome(t *testing.T, db *gorm.DB, owner, helper person) uint {
	t.Helper()
	u := uniqueSuffix()
	long := time.Now().AddDate(0, 0, -3)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	create := func(v any) { t.Helper(); must(t, db.Create(v).Error) }
	org := models.Organization{Name: "Home " + u, OwnerUserID: owner.ID}
	create(&org)
	id := org.ID
	create(&models.Membership{UserID: owner.ID, OrganizationID: id, Role: models.RoleOwner, Status: models.MembershipActive})
	create(&models.Membership{UserID: helper.ID, OrganizationID: id, Role: models.RoleHelper, Status: models.MembershipActive, DisplayName: "Name " + helper.mark, InvitedBy: &owner.ID})
	database.EnsureDefaultCategories(db, id)
	dt := models.DishType{OrganizationID: id, Name: "Обед"}
	create(&dt)
	imp := models.RecipeImport{OrganizationID: id, UserID: owner.ID, UserName: owner.Name}
	create(&imp)
	create(&models.OnboardingPlan{OrganizationID: id, DraftID: "d-" + u, Result: "{}"})
	recipe := models.Recipe{OrganizationID: id, Name: "Борщ", UpdatedByID: &owner.ID, UpdatedByName: owner.Name, DishTypeID: &dt.ID, ImportID: &imp.ID, UpdatedAt: long}
	create(&recipe)
	mt := models.MealTime{OrganizationID: id, Name: "lunch", DefaultTime: "13:00"}
	create(&mt)
	must(t, db.Model(&recipe).Association("MealTimes").Append(&mt))
	db.Model(&recipe).UpdateColumn("updated_at", long)
	zone := models.CleaningZone{OrganizationID: id, Name: "Кухня"}
	create(&zone)
	create(&models.ChildcareSchedule{OrganizationID: id, Date: today, StartTime: "10:00", EndTime: "11:00", Notes: "прогулка"})
	day := models.DailySchedule{OrganizationID: id, Date: today}
	create(&day)
	rt := models.Routine{OrganizationID: id, Kind: models.RoutineFood, Title: "Обед", RepeatKind: models.RepeatWeekdays, Weekdays: "1",
		StartDate: today, AnchorDate: today, AssignedToUserID: owner.ID, CreatedBy: owner.ID,
		Dishes:    []models.RoutineDish{{Position: 1, DishTypeID: dt.ID}},
		Checklist: []models.RoutineChecklistItem{{Position: 1, Text: "Плита"}}}
	create(&rt)
	create(&models.RoutineSkip{RoutineID: rt.ID, Date: today.AddDate(0, 0, -7)})
	create(&models.RoutineDayDecision{RoutineID: rt.ID, Date: today.AddDate(0, 0, 7), Action: models.DecisionSkip, DecidedBy: owner.ID})
	task := models.ScheduleTask{OrganizationID: id, ScheduleID: day.ID, TaskType: "meal", Title: "Обед", RoutineID: &rt.ID, AssignedToUserID: &owner.ID}
	create(&task)
	must(t, db.Model(&task).Association("Recipes").Append(&recipe), db.Model(&task).Association("Zones").Append(&zone))
	create(&models.TaskDish{TaskID: task.ID, Position: 1, RecipeID: &recipe.ID, DishTypeID: &dt.ID})
	create(&models.TaskDayDecision{OrganizationID: id, TaskID: task.ID, FromUserID: owner.ID, FromDate: time.Now(), Action: "move", DecidedBy: owner.ID})
	cook := models.Cook{OrganizationID: id, RecipeID: recipe.ID, RecipeName: recipe.Name, TaskID: task.ID, Date: time.Now(),
		State: models.CookPlanned, CreatedByUserID: &owner.ID}
	create(&cook)
	create(&models.Batch{OrganizationID: id, CookID: cook.ID, RecipeID: recipe.ID, EatTaskID: task.ID, EatDate: time.Now(),
		Place: models.PlaceFridge, State: models.BatchPlanned, ThawUserID: &owner.ID, CreatedByUserID: &owner.ID})
	create(&models.MealSwap{OrganizationID: id, TaskID: task.ID, OriginalRecipeID: recipe.ID, CurrentRecipeID: recipe.ID, CreatedByUserID: &owner.ID})
	pantryItem := models.PantryItem{OrganizationID: id, Product: "Шампиньоны", Key: "шампиньон", Unit: "g", Source: models.PantryManual}
	create(&pantryItem)
	create(&models.PantryUse{OrganizationID: id, TaskID: task.ID, ItemID: pantryItem.ID})
	// План недели (09): кто утвердил, чьи минуты и готовки, кто отметил «Не ела».
	plan := models.WeekPlan{OrganizationID: id, Week: today, State: models.PlanApproved, Version: 1, BuiltAt: time.Now(),
		ApprovedByUserID: &owner.ID, Minutes: fmt.Sprintf(`[{"person_id":%d}]`, owner.ID), Warnings: "[]", Rebuild: "[]", Pending: "[]"}
	create(&plan)
	create(&models.WeekPlanSlot{WeekPlanID: plan.ID, RoutineID: 1, Date: today, Time: "13:00", Position: 1, Source: "cook", Reasons: "[]"})
	create(&models.WeekPlanCook{WeekPlanID: plan.ID, Key: "m:1", RecipeID: recipe.ID, Mode: "regular", Date: today, PersonID: owner.ID,
		Parts: "[]", Packs: "[]", Reasons: "[]"})
	create(&models.KitchenRules{OrganizationID: id, Rules: "{}"})
	create(&models.KidRefusal{OrganizationID: id, RecipeID: recipe.ID, TaskID: task.ID, Date: today, ByUserID: &owner.ID})
	rec := models.RecurringTask{OrganizationID: id, Title: "Пыль", Weekdays: "1", StartDate: today, AssignedToUserID: &owner.ID}
	create(&rec)
	create(&models.RecurringTaskSkip{RecurringTaskID: rec.ID, Date: today})
	list := models.ShoppingList{OrganizationID: id, ListDate: "2026-11-30", CreatedByUserID: owner.ID, ClosedByUserID: &owner.ID}
	create(&list)
	item := models.ShoppingListItem{OrganizationID: id, ListID: &list.ID, Item: "Молоко", AddedByUserID: &owner.ID, PurchasedByUserID: &owner.ID, RemovedByUserID: &owner.ID}
	create(&item)
	create(&models.ShoppingTrip{OrganizationID: id, UserID: helper.ID, StartedAt: today, LastMarkAt: today, LastSeenAt: today})
	create(&models.ShoppingOp{OrganizationID: id, UserID: helper.ID, OpID: "op-" + u, Kind: "tick", ItemID: &item.ID})
	create(&models.ShoppingEvent{OrganizationID: id, ItemID: item.ID, UserID: &owner.ID, PrevQuantity: "1 л", CreatedAt: today})
	dish := models.ShoppingMenuDish{OrganizationID: id, Date: "2026-11-30", Meal: "Обед", RecipeID: recipe.ID, Recipe: "Борщ", Servings: 2, AddedByUserID: &owner.ID}
	create(&dish)
	create(&models.ShoppingNeed{OrganizationID: id, DishID: dish.ID, Name: "Молоко", ItemID: &item.ID})
	create(&models.ShoppingMemory{OrganizationID: id, Key: "молоко", Mode: models.ShoppingBuy})
	create(&models.Settings{OrganizationID: id, Key: "k", Value: "v"})
	create(&models.MealPin{OrganizationID: id, TaskID: task.ID})
	create(&models.MCPOp{OrganizationID: id, UserID: owner.ID, OpID: "mcp:" + u, Result: "{}"})
	create(&models.MCPOp{OrganizationID: id, UserID: helper.ID, OpID: "mcp:h" + u, Result: "{}"})
	create(&models.TaskMark{OrganizationID: id, TaskID: 1, UserID: owner.ID, Role: "owner", Source: "app", Done: true})
	create(&models.AppEvent{Name: "translate_used", OrganizationID: &id, UserID: &owner.ID, Role: "owner"})
	create(&models.HomeDaySummary{OrganizationID: id, Day: time.Now().UTC().Truncate(24 * time.Hour)})
	create(&models.ReadyCheck{OrganizationID: id, Day: time.Now().UTC().Truncate(24 * time.Hour)})
	create(&models.ReadyNote{OrganizationID: id, Code: models.NoteOrphan, CookID: &cook.ID, TaskID: &task.ID})
	create(&models.StaffDayOverride{OrganizationID: id, UserID: helper.ID, Kind: models.DayOverrideDayOff, StartDate: today, EndDate: today, CreatedBy: owner.ID})
	create(&models.StaffDay{OrganizationID: id, UserID: helper.ID, Date: today.AddDate(0, 0, -1)})
	create(&models.StaffDayEvent{OrganizationID: id, UserID: helper.ID, CreatedBy: owner.ID, Action: models.DayEventAdded, Kind: models.DayOverrideDayOff,
		StartDate: &today, EndDate: &today, Note: "к врачу"})
	former := models.StaffFormer{OrganizationID: id, FirstDate: today, LastDate: today, DeleteAfter: time.Now().AddDate(0, 0, 5)}
	create(&former)
	create(&models.StaffFormerDay{FormerID: former.ID, OrganizationID: id, Date: today})
	create(&models.RecipeComment{OrganizationID: id, RecipeID: recipe.ID, Comment: "вкусно"})
	create(&models.RecipePhoto{OrganizationID: id, RecipeID: recipe.ID, Key: "org/k-" + u + ".jpg", ThumbKey: "org/k-" + u + "_thumb.jpg", CreatedByID: &owner.ID})
	create(&models.RecipePhotoUpload{ID: "up-" + u, OrganizationID: id, RecipeID: recipe.ID, Key: "org/u-" + u + ".jpg", ThumbKey: "org/u-" + u + "_thumb.jpg", Bytes: 1, ThumbBytes: 1, CreatedByID: &owner.ID})
	guest := models.Invite{OrganizationID: id, Email: "guest" + u + "@example.test", Name: "Guest", Role: models.RoleHelper, Token: "other-" + u, Status: models.InvitePending, ExpiresAt: time.Now().Add(time.Hour), InvitedBy: owner.ID}
	create(&guest)
	create(&models.InviteEvent{InviteID: guest.ID, OrganizationID: id, ActorUserID: &owner.ID, Event: models.InviteEventCreated})
	create(&models.NotificationPref{UserID: helper.ID, OrganizationID: id})
	n := models.Notification{OrganizationID: id, UserID: helper.ID, Kind: "x", DedupKey: "n-" + u, ScheduledFor: time.Now(), Status: models.NotificationSent}
	create(&n)
	create(&models.PushTicket{TicketID: "t-" + u, NotificationID: n.ID})
	g := models.OAuthGrant{ClientID: "c", UserID: owner.ID, OrgID: id}
	create(&g)
	create(&models.OAuthCode{CodeHash: "c-" + u, ClientID: "c", RedirectURI: "x", CodeChallenge: "x", UserID: owner.ID, OrgID: id, GrantID: g.ID, ExpiresAt: time.Now()})
	create(&models.OAuthToken{TokenHash: "t-" + u, Kind: models.OAuthAccess, GrantID: g.ID, ExpiresAt: time.Now()})
	return id
}

// mkPersonal — строка в каждой личной таблице человека.
func mkPersonal(t *testing.T, db *gorm.DB, p person, home uint) {
	t.Helper()
	u := uniqueSuffix()
	soon := time.Now().Add(time.Hour)
	create := func(v any) { t.Helper(); must(t, db.Create(v).Error) }
	chat := models.SupportThread{UserID: p.ID, Folder: "f-" + u, TopicID: time.Now().UnixNano(), LastMessageAt: time.Now()}
	create(&chat)
	said := models.SupportMessage{ThreadID: chat.ID, Author: models.SupportByUser, Text: "Привет от " + p.mark, State: models.SupportSent}
	create(&said)
	create(&models.SupportPhoto{ThreadID: chat.ID, MessageID: &said.ID, Token: "s-" + u, Key: "support/f-" + u + "/a.jpg"})
	create(&models.SupportRef{ChatID: -1, TGMessageID: time.Now().UnixNano(), ThreadID: chat.ID, MessageID: said.ID})
	create(&models.RefreshToken{UserID: p.ID, TokenHash: "r-" + u, ExpiresAt: soon})
	create(&models.TaskMark{OrganizationID: home, TaskID: 1, UserID: p.ID, Role: "helper", Source: "web", Done: true})
	create(&models.AppEvent{Name: "usage_summary", OrganizationID: &home, UserID: &p.ID, Role: "helper"})
	create(&models.PasswordReset{UserID: p.ID, TokenHash: "p-" + u, ExpiresAt: soon})
	create(&models.QRLogin{ID: "qr-" + u, CodeHash: "qc-" + u, PollHash: "qp-" + u, Status: models.QRScanned, UserID: &p.ID, Browser: "Chrome", OS: "macOS", IP: "192.0.2.1", ExpiresAt: soon})
	create(&models.EmailChange{UserID: p.ID, NewEmail: "new" + p.Email, OldEmail: p.Email, TokenHash: "e-" + u, CancelTokenHash: "ec-" + u, ExpiresAt: soon, SentAt: time.Now()})
	create(&models.UserIdentity{UserID: p.ID, Provider: "apple", Subject: "sub-" + p.mark, Email: p.Email, ClientID: "app", RefreshTokenEnc: "enc-" + u})
	create(&models.AuthTicket{TokenHash: "a-" + u, Kind: models.TicketLink, UserID: p.ID, Email: p.Email, Name: p.Name, ExpiresAt: soon})
	create(&models.EmailCode{RequestHash: "q-" + u, Email: p.Email, Purpose: models.CodeSignin, CodeHash: "x", ExpiresAt: soon})
	create(&models.ToolSubscriber{Email: strings.ToLower(p.Email), Lang: "en", Token: "t-" + u})
	d := models.PushDevice{UserID: p.ID, Token: "ExponentPushToken[" + u + "]", DeviceName: "iPhone " + p.mark, LastSeenAt: time.Now()}
	create(&d)
	create(&models.PushTicket{TicketID: "d-" + u, DeviceID: d.ID})
	create(&models.OAuthRequest{ID: "o-" + u, ClientID: "c", RedirectURI: "x", CodeChallenge: "x", UserID: &p.ID, ExpiresAt: soon})
	g := models.OAuthGrant{ClientID: "c", UserID: p.ID, OrgID: home}
	create(&g)
	create(&models.OAuthCode{CodeHash: "pc-" + u, ClientID: "c", RedirectURI: "x", CodeChallenge: "x", UserID: p.ID, OrgID: home, GrantID: g.ID, ExpiresAt: soon})
	create(&models.OAuthToken{TokenHash: "pt-" + u, Kind: models.OAuthRefresh, GrantID: g.ID, ExpiresAt: soon})
}

// authored — всё, что можно, в доме сделал p.
func authored(t *testing.T, db *gorm.DB, home uint, p, owner person) {
	t.Helper()
	u := uniqueSuffix()
	for _, q := range []string{
		"UPDATE recipes SET updated_by_id = @user, updated_by_name = @name WHERE organization_id = @org",
		"UPDATE recipe_photos SET created_by_id = @user WHERE organization_id = @org",
		"UPDATE recipe_photo_uploads SET created_by_id = @user WHERE organization_id = @org",
		"UPDATE recipe_imports SET user_id = @user, user_name = @name WHERE organization_id = @org",
		"UPDATE meal_swaps SET created_by_user_id = @user WHERE organization_id = @org",
		"UPDATE recipe_changes SET actor_user_id = @user WHERE organization_id = @org", // строки пишет триггер на рецепты дома
		"UPDATE staff_day_overrides SET created_by = @user WHERE organization_id = @org",
		"UPDATE staff_day_events SET created_by = @user WHERE organization_id = @org",
		"UPDATE routines SET created_by = @user, assigned_to_user_id = @user WHERE organization_id = @org",
		"UPDATE routine_day_decisions SET decided_by = @user WHERE routine_id IN (SELECT id FROM routines WHERE organization_id = @org)",
		"UPDATE schedule_tasks SET assigned_to_user_id = @user WHERE organization_id = @org",
		"UPDATE recurring_tasks SET assigned_to_user_id = @user WHERE organization_id = @org",
		"UPDATE shopping_lists SET created_by_user_id = @user, closed_by_user_id = @user WHERE organization_id = @org",
		"UPDATE shopping_list_items SET added_by_user_id = @user, purchased_by_user_id = @user, removed_by_user_id = @user WHERE organization_id = @org",
		"UPDATE shopping_events SET user_id = @user WHERE organization_id = @org",
		"UPDATE shopping_menu_dishes SET added_by_user_id = @user WHERE organization_id = @org",
		"UPDATE memberships SET invited_by = @user WHERE organization_id = @org AND user_id <> @user",
		"UPDATE organizations SET owner_user_id = @user WHERE id = @org", // так бывало после передачи роли
		`UPDATE week_plans SET approved_by_user_id = @user, minutes = '[{"person_id":' || @sid || '}]',
			warnings = '[{"code":"over_budget","params":{"person_id":' || @sid || '}}]' WHERE organization_id = @org`,
		"UPDATE week_plan_cooks SET person_id = @user WHERE week_plan_id IN (SELECT id FROM week_plans WHERE organization_id = @org)",
		"UPDATE kid_refusals SET by_user_id = @user WHERE organization_id = @org",
	} {
		must(t, db.Exec(q, map[string]any{"user": p.ID, "sid": fmt.Sprint(p.ID), "name": p.Name, "org": home}).Error)
	}
	var day models.DailySchedule
	must(t, db.Where("organization_id = ?", home).First(&day).Error)
	now := time.Now()
	var r models.Routine
	must(t, db.Where("organization_id = ?", home).First(&r).Error)
	must(t,
		db.Create(&models.ScheduleTask{OrganizationID: home, ScheduleID: day.ID, TaskType: "custom", Title: "Сделано", Completed: true, CompletedAt: &now, AssignedToUserID: &p.ID}).Error,
		db.Create(&models.RoutineDayDecision{RoutineID: r.ID, Date: day.Date.AddDate(0, 0, 14), Action: models.DecisionUser, UserID: &p.ID, DecidedBy: owner.ID}).Error,
		db.Create(&models.Invite{OrganizationID: home, Role: models.RoleHelper, Token: "byhim-" + u, Status: models.InvitePending, ExpiresAt: now.Add(time.Hour), InvitedBy: p.ID}).Error,
		db.Create(&models.Invite{OrganizationID: home, Role: models.RoleHelper, Token: "used-" + u, Status: models.InviteAccepted, ExpiresAt: now, InvitedBy: p.ID, RoleSetBy: p.ID}).Error,
		db.Create(&models.Invite{OrganizationID: home, Email: strings.ToUpper(p.Email), Name: p.Name, Role: models.RoleHelper, Token: "tohim-" + u, Status: models.InvitePending, ExpiresAt: now.Add(time.Hour), InvitedBy: owner.ID}).Error,
		// Он поправил чужое приглашение: в журнале его номер.
		db.Exec("INSERT INTO invite_events (invite_id, organization_id, actor_user_id, event, reason, created_at) SELECT id, organization_id, ?, 'updated', 'name', now() FROM invites WHERE token LIKE 'other-%' AND organization_id = ?", p.ID, home).Error,
	)
}

func rows(t *testing.T, db *gorm.DB, table, where string, p person, org uint) int64 {
	t.Helper()
	var n int64
	args := []any{}
	if strings.Contains(where, "@") {
		args = append(args, map[string]any{"user": p.ID, "email": p.Email, "org": org})
	}
	must(t, db.Raw(`SELECT count(*) FROM "`+table+`" WHERE `+where, args...).Scan(&n).Error)
	return n
}

func homeRows(t *testing.T, db *gorm.DB, org uint) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for table, where := range homeTables {
		out[table] = rows(t, db, table, where, person{}, org)
	}
	return out
}

// orphanRows — дочерние строки без родителя (дом удалён, а они остались). Сравниваем «до» и «после»:
// в общей тестовой базе могли намусорить другие тесты.
func orphanRows(t *testing.T, db *gorm.DB) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for table, where := range map[string]string{
		"routine_dishes":          "routine_id NOT IN (SELECT id FROM routines)",
		"routine_checklist_items": "routine_id NOT IN (SELECT id FROM routines)",
		"routine_skips":           "routine_id NOT IN (SELECT id FROM routines)",
		"routine_day_decisions":   "routine_id NOT IN (SELECT id FROM routines)",
		"task_dishes":             "task_id NOT IN (SELECT id FROM schedule_tasks)",
		"recurring_task_skips":    "recurring_task_id NOT IN (SELECT id FROM recurring_tasks)",
		"o_auth_tokens":           "grant_id NOT IN (SELECT id FROM o_auth_grants)",
		"push_tickets":            "notification_id <> 0 AND notification_id NOT IN (SELECT id FROM notifications)",
		"meal_recipes":            "schedule_task_id NOT IN (SELECT id FROM schedule_tasks)",
		"task_zones":              "schedule_task_id NOT IN (SELECT id FROM schedule_tasks)",
		"recipe_meal_times":       "recipe_id NOT IN (SELECT id FROM recipes)",
	} {
		out[table] = rows(t, db, table, where, person{}, 0)
	}
	return out
}

func requireSeeded(t *testing.T, got map[string]int64) {
	t.Helper()
	for table, n := range got {
		if n == 0 {
			t.Errorf("%s: проверять нечего — добавьте строку в mkHome", table)
		}
	}
}

func sameRows(t *testing.T, before, after map[string]int64, less map[string]bool) {
	t.Helper()
	var names []string
	for name := range before {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		b, a := before[name], after[name]
		if name == "invite_events" && less != nil {
			b += 2 // отзыв его ссылки и ссылки на его почту
		}
		if a != b && !(less[name] && a < b) {
			t.Errorf("%s: чужой дом изменился — было %d, стало %d", name, before[name], a)
		}
	}
}

// requireForgotten — ни приметы человека (имя, почта) в одном текстовом поле, ни его номера в колонке «кто».
func requireForgotten(t *testing.T, db *gorm.DB, p person) {
	t.Helper()
	type col struct{ TableName, ColumnName string }
	var cols []col
	db.Raw(`SELECT c.table_name, c.column_name FROM information_schema.columns c
		JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE c.table_schema = 'public' AND t.table_type = 'BASE TABLE'`).Scan(&cols)
	tables := map[string]bool{}
	for _, c := range cols {
		tables[c.TableName] = true
		if !userColumn.MatchString(c.ColumnName) {
			continue
		}
		var n int64
		must(t, db.Raw(fmt.Sprintf(`SELECT count(*) FROM %q WHERE %q::text = ?`, c.TableName, c.ColumnName), fmt.Sprint(p.ID)).Scan(&n).Error)
		if n != 0 {
			t.Errorf("%s.%s: номер удалённого человека, строк %d", c.TableName, c.ColumnName, n)
		}
	}
	for table := range tables {
		var n int64
		must(t, db.Raw(fmt.Sprintf(`SELECT count(*) FROM %q x WHERE x::text ILIKE ?`, table), "%"+p.mark+"%").Scan(&n).Error)
		if n != 0 {
			t.Errorf("%s: имя или почта удалённого человека, строк %d", table, n)
		}
	}
	for table, where := range personTables {
		if n := rows(t, db, table, where, p, 0); n != 0 {
			t.Errorf("%s: личного осталось %d", table, n)
		}
	}
}
