package notify

import (
	"fmt"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
)

// KindMealTimeKept — основному админу: время еды в «Распорядке» сменили, а еду держит готовка «на два раза» (часть или
// сама готовка). Партию молча не отменяем (PRD автоплана 6.6): еда переехала на новое время, готовку стоит проверить.
// До плана недели (задача 09) — так; потом это пометка «нужно пересобрать». Не выключается, канал «Задачи».
const KindMealTimeKept Kind = "meal_time_kept"

// MealTimeKept — еда meal теперь в at, count задач с готовкой «на два раза» переехали (taskID — первая из них).
// lang — язык названия еды (models/lang.go, "" — неизвестен).
func MealTimeKept(db *gorm.DB, orgID, actor uint, meal, lang, at string, taskID uint, count int) {
	var t models.ScheduleTask
	if db.Select("id", "schedule_id").First(&t, taskID).Error != nil {
		return
	}
	day := taskDay(db, &t)
	for _, m := range activeMembers(db, orgID, models.RoleOwner) {
		if m.UserID == actor {
			continue
		}
		Enqueue(db, Item{OrgID: orgID, UserID: m.UserID, Kind: KindMealTimeKept,
			DedupKey: fmt.Sprintf("meal-time-kept:%d:%d:%s:%d", taskID, m.UserID, at, Now().Unix()/60),
			Params:   Params{Meal: models.MealTitle(meal), Lang: lang, Time: at, Count: count}, URL: taskURL(taskID, day)})
	}
}

// Тексты — на всех языках. Отдельным файлом и в конце (init после texts_*).
func init() {
	for l, t := range map[string][2]string{
		"en":  {"{meal} is now at {time}", "Dishes cooked for several meals stayed as they were. Check that cooking still fits."},
		"ru":  {"{meal} теперь в {time}", "Блюда «на несколько раз» остались как были. Проверьте, что готовка успевает."},
		"uk":  {"{meal} тепер о {time}", "Страви «на кілька разів» залишилися як були. Перевірте, що готування встигає."},
		"es":  {"{meal} ahora es a las {time}", "Los platos para varias comidas se quedaron igual. Revise que la cocina llegue a tiempo."},
		"el":  {"{meal} τώρα στις {time}", "Τα φαγητά για πολλά γεύματα έμειναν ως είχαν. Ελέγξτε ότι το μαγείρεμα προλαβαίνει."},
		"ar":  {"{meal} الآن في {time}", "بقيت الأطباق المطبوخة لأكثر من وجبة كما هي. تأكد أن الطبخ يلحق بالوقت."},
		"id":  {"{meal} sekarang pukul {time}", "Masakan untuk beberapa kali makan tetap seperti semula. Periksa apakah waktu masaknya masih cukup."},
		"fil": {"{meal} ay {time} na ngayon", "Hindi binago ang mga lutong pang-ilang kainan. Tingnan po kung aabot pa ang pagluluto."},
		"ne":  {"{meal} अब {time} मा", "धेरै पटकका लागि पकाएका परिकार जस्ताको तस्तै छन्। पकाउने समय पुग्छ कि हेर्नुहोस्।"},
		"si":  {"{meal} දැන් {time} ට", "වේල් කිහිපයකට උයන කෑම එලෙසම තිබේ. ඉවීමට කාලය මදිද බලන්න."},
	} {
		catalogs[l]["meal_time.title"], catalogs[l]["meal_time.body"] = t[0], t[1]
	}
}
