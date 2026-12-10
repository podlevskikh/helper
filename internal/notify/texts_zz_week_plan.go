package notify

import (
	"fmt"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
)

// KindPlanRebuild — основному админу: сверка плана недели нашла расхождение, которое сама не решает (время еды сменили,
// рутину сняли, блюдо — часть готовки — заменили руками, день заготовки не состоялся). Готовки молча не отменяются
// (PRD автоплана 6.1, 6.6): план помечен «нужно пересобрать». Не выключается, канал «Задачи».
const KindPlanRebuild Kind = "plan_rebuild"

// PlanRebuild — план недели week (понедельник) нужно пересобрать.
func PlanRebuild(db *gorm.DB, orgID uint, week time.Time) {
	day := week.Format("2006-01-02")
	for _, m := range activeMembers(db, orgID, models.RoleOwner) {
		Enqueue(db, Item{OrgID: orgID, UserID: m.UserID, Kind: KindPlanRebuild,
			DedupKey: fmt.Sprintf("plan-rebuild:%d:%d:%s:%d", orgID, m.UserID, day, Now().Unix()/3600),
			Params:   Params{}, URL: "/week?week=" + day})
	}
}

// KindPrepMissed — основному админу: день заготовки не состоялся (С5). Без ответа через 2 часа приложение перенесёт его
// само, если можно, иначе пересоберёт затронутые еды.
const KindPrepMissed Kind = "prep_missed"

// PrepMissed — день заготовки date не состоялся; moveTo — куда можно перенести ("" — некуда, только пересборка).
func PrepMissed(db *gorm.DB, orgID uint, date, moveTo string) {
	for _, m := range activeMembers(db, orgID, models.RoleOwner) {
		Enqueue(db, Item{OrgID: orgID, UserID: m.UserID, Kind: KindPrepMissed,
			DedupKey: fmt.Sprintf("prep-missed:%d:%d:%s", orgID, m.UserID, date),
			Params:   Params{Day: date, Time: moveTo}, URL: "/week?week=" + date})
	}
}

// Тексты — на всех языках. Отдельным файлом и в конце (init после texts_*).
func init() {
	for l, t := range map[string][4]string{
		"en": {"The week plan needs a rebuild", "Something changed in the days. Cooking stayed as it was. Open the week and rebuild it.",
			"The prep day did not happen", "Move it or rebuild the week. If you do not answer in 2 hours, the app will do it."},
		"ru": {"План недели нужно пересобрать", "В днях что-то поменялось. Готовки остались как были. Откройте неделю и пересоберите её.",
			"День заготовки не состоялся", "Перенесите его или пересоберите неделю. Если не ответите за 2 часа, приложение сделает это само."},
		"uk": {"План тижня треба перебудувати", "У днях щось змінилося. Готування залишилися як були. Відкрийте тиждень і перебудуйте його.",
			"День заготовок не відбувся", "Перенесіть його або перебудуйте тиждень. Якщо не відповісте за 2 години, застосунок зробить це сам."},
		"es": {"Hay que rehacer el plan de la semana", "Algo cambió en los días. Lo que se iba a cocinar sigue igual. Abra la semana y rehágala.",
			"El día de preparación no se hizo", "Muévalo o rehaga la semana. Si no responde en 2 horas, la app lo hará sola."},
		"el": {"Το πλάνο της εβδομάδας θέλει ανασύνταξη", "Κάτι άλλαξε στις μέρες. Τα μαγειρέματα έμειναν ως είχαν. Ανοίξτε την εβδομάδα και ανασυντάξτε την.",
			"Η μέρα προετοιμασίας δεν έγινε", "Μεταφέρετέ την ή ανασυντάξτε την εβδομάδα. Αν δεν απαντήσετε σε 2 ώρες, η εφαρμογή θα το κάνει μόνη της."},
		"ar": {"خطة الأسبوع تحتاج إلى إعادة بناء", "تغيّر شيء في الأيام. بقي الطبخ كما هو. افتح الأسبوع وأعد بناءه.",
			"يوم التحضير لم يتم", "انقله أو أعد بناء الأسبوع. إن لم ترد خلال ساعتين، سيقوم التطبيق بذلك بنفسه."},
		"id": {"Rencana minggu ini perlu disusun ulang", "Ada yang berubah di hari-harinya. Masakan tetap seperti semula. Buka minggu ini dan susun ulang.",
			"Hari persiapan tidak jadi", "Pindahkan atau susun ulang minggu ini. Jika tidak dijawab dalam 2 jam, aplikasi akan melakukannya sendiri."},
		"fil": {"Kailangang buuin muli ang plano ng linggo", "May nagbago sa mga araw. Hindi binago ang mga lulutuin. Buksan po ang linggo at buuin muli.",
			"Hindi natuloy ang araw ng paghahanda", "Ilipat po ito o buuin muli ang linggo. Kung walang sagot sa loob ng 2 oras, ang app na ang gagawa."},
		"ne": {"हप्ताको योजना फेरि बनाउनुपर्छ", "दिनहरूमा केही बदलियो। पकाउने काम जस्ताको तस्तै छ। हप्ता खोलेर फेरि बनाउनुहोस्।",
			"तयारीको दिन भएन", "यसलाई सार्नुहोस् वा हप्ता फेरि बनाउनुहोस्। २ घण्टामा जवाफ नदिए एपले आफैं गर्छ।"},
		"si": {"සතියේ සැලැස්ම නැවත සකස් කළ යුතුයි", "දිනවල යමක් වෙනස් විය. ඉවීම් එලෙසම තිබේ. සතිය විවෘත කර නැවත සකස් කරන්න.",
			"සූදානම් කිරීමේ දිනය සිදු නොවීය", "එය ගෙන යන්න හෝ සතිය නැවත සකස් කරන්න. පැය 2 කින් පිළිතුරු නොදුන්නොත් යෙදුම එය ම කරයි."},
	} {
		c := catalogs[l]
		c["plan_rebuild.title"], c["plan_rebuild.body"], c["prep_missed.title"], c["prep_missed.body"] = t[0], t[1], t[2], t[3]
	}
}
