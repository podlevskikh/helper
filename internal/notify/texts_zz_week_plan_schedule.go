package notify

import (
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
)

// Уведомления сборки и утверждения плана недели по расписанию (задача 10 автоплана, PRD С0, 6.6). Основному админу,
// не выключаются, канал «Задачи». Повтор с тем же ключом не уходит: два экземпляра сервера пришлют одно.
const (
	// KindPlanReady — черновик недели собрался сам: итог «дней заготовки, готовок в днях, минут в обычный день».
	KindPlanReady Kind = "plan_ready"
	// KindPlanAuto — владелица не утвердила к дню утверждения: план встал сам, «Изменилось: …» с черновика.
	KindPlanAuto Kind = "plan_auto"
	// KindPrepEve — накануне дня заготовки утверждённого плана: проверить покупки (покупки ручные, SHOP-48).
	KindPrepEve Kind = "prep_eve"
	// KindPlanGuests — порций стало больше после утверждения, а продукты дня уже в списке: список сам не растёт.
	KindPlanGuests Kind = "plan_guests"
)

// PlanSummary — итог черновика для «План готов».
type PlanSummary struct {
	PrepDays int // дней заготовки
	Cooks    int // готовок в днях (в еде)
	DayMin   int // минут готовки в обычный день (0 — не считали)
	Warnings int
	Manual   bool // «Утверждать автоматически» выключено: не обещаем, что план встанет сам
}

// PlanReady — черновик недели week (понедельник) собрался сам.
func PlanReady(db *gorm.DB, orgID uint, week time.Time, s PlanSummary) {
	day := week.Format("2006-01-02")
	for _, m := range activeMembers(db, orgID, models.RoleOwner) {
		Enqueue(db, Item{OrgID: orgID, UserID: m.UserID, Kind: KindPlanReady, DedupKey: fmt.Sprintf("plan-ready:%d:%d:%s", orgID, m.UserID, day),
			Params: Params{PrepDays: s.PrepDays, Cooks: s.Cooks, DayMin: s.DayMin, Warnings: s.Warnings, Manual: s.Manual}, URL: "/week?week=" + day})
	}
}

// PlanAuto — план недели week встал сам; changed — сколько блюд изменилось с черновика, dishes — их новые названия,
// langs — языки этих названий (models/lang.go, "" — неизвестен).
func PlanAuto(db *gorm.DB, orgID uint, week time.Time, changed int, dishes, langs []string) {
	day := week.Format("2006-01-02")
	for _, m := range activeMembers(db, orgID, models.RoleOwner) {
		Enqueue(db, Item{OrgID: orgID, UserID: m.UserID, Kind: KindPlanAuto, DedupKey: fmt.Sprintf("plan-auto:%d:%d:%s", orgID, m.UserID, day),
			Params: Params{Count: changed, Items: dishes, ItemLangs: langs}, URL: "/week?week=" + day})
	}
}

// PrepEve — завтра (date, ГГГГ-ММ-ДД) день заготовки: проверить покупки к нему.
func PrepEve(db *gorm.DB, orgID uint, date string) {
	for _, m := range activeMembers(db, orgID, models.RoleOwner) {
		Enqueue(db, Item{OrgID: orgID, UserID: m.UserID, Kind: KindPrepEve, DedupKey: fmt.Sprintf("prep-eve:%d:%d:%s", orgID, m.UserID, date),
			Params: Params{Day: "tomorrow"}, URL: "/shopping-menu"})
	}
}

// PlanGuests — порций в дне date стало больше, продукты на них нужно добавить «Взять из меню». Не чаще раза в час на день.
func PlanGuests(db *gorm.DB, orgID uint, date string) {
	for _, m := range activeMembers(db, orgID, models.RoleOwner) {
		Enqueue(db, Item{OrgID: orgID, UserID: m.UserID, Kind: KindPlanGuests,
			DedupKey: fmt.Sprintf("plan-guests:%d:%d:%s:%d", orgID, m.UserID, date, Now().Unix()/3600), URL: "/shopping-menu"})
	}
}

// renderSchedule — заголовок и текст уведомлений задачи 10 (ok=false — вид не отсюда). p — только блюда на языке
// получателя, extra — сколько скрыто (texts_zz_hidden.go).
func renderSchedule(kind Kind, l string, p Params, extra int) (title, body string, ok bool) {
	menu := quote(l, raw(l, "plan.menu"))
	switch kind {
	case KindPlanReady:
		parts := []string{tr(l, "plan_ready.prep", "n", p.PrepDays), tr(l, "plan_ready.cooks", "n", p.Cooks)}
		if p.DayMin > 0 {
			parts = append(parts, tr(l, "plan_ready.minutes", "n", p.DayMin))
		}
		if p.Warnings > 0 {
			parts = append(parts, tr(l, "plan_ready.warnings", "n", p.Warnings))
		}
		tail := tr(l, "plan_ready.tail")
		if p.Manual {
			tail = firstSentence(tail) // «Посмотрите.» — без «план встанет сам»
		}
		return tr(l, "plan_ready.title"), strings.Join(parts, " · ") + ". " + tail, true
	case KindPlanAuto:
		switch {
		case len(p.Items) > 0:
			body = tr(l, "plan_auto.changed", "list", quoteListN(p.Items, extra, 2, l))
		case p.Count > 0 || extra > 0:
			body = tr(l, "plan_auto.changed_n", "n", p.Count)
		default:
			body = tr(l, "plan_auto.same")
		}
		return tr(l, "plan_auto.title"), body, true
	case KindPrepEve:
		if p.Count > 0 { // дом пачки (CR-17): позиции и минуты
			title, body = prepEveLink(l, p)
			return title, body, true
		}
		return tr(l, "prep_eve.title"), tr(l, "prep_eve.body", "menu", menu), true
	case KindPlanGuests:
		return tr(l, "plan_guests.title"), tr(l, "plan_guests.body", "menu", menu), true
	}
	return "", "", false
}

// firstSentence — первое предложение (точка или данда непальского).
func firstSentence(s string) string {
	for i, r := range s {
		if r == '.' || r == '।' {
			return s[:i] + string(r)
		}
	}
	return s
}

// Тексты — на всех языках. «Взять из меню» — как кнопка в приложении (src/i18n фронта, "Add from the menu").
func init() {
	keys := []string{"plan.menu", "plan_ready.title", "plan_ready.prep", "plan_ready.cooks", "plan_ready.minutes",
		"plan_ready.warnings", "plan_ready.tail", "plan_auto.title", "plan_auto.changed", "plan_auto.changed_n", "plan_auto.same",
		"prep_eve.title", "prep_eve.body", "plan_guests.title", "plan_guests.body"}
	for l, t := range map[string][15]string{
		"en": {"Add from the menu", "The week plan is ready", "Prep days: {n}", "cooking in meals: {n}", "about {n} min on a usual day",
			"warnings: {n}", "Take a look. If you do nothing, it will be approved by itself.",
			"The week plan was approved by itself", "Changed since the draft: {list}.", "Dishes changed since the draft: {n}.",
			"Nothing changed since the draft.",
			"Prep day tomorrow", "Check the shopping for it: {menu} shows what to buy.",
			"More servings now", "The shopping list does not change by itself. Add the products with {menu}."},
		"ru": {"Взять из меню", "План недели готов", "Дней заготовки: {n}", "готовок в днях: {n}", "~{n} мин в обычный день",
			"предупреждений: {n}", "Посмотрите. Если ничего не делать, план встанет сам.",
			"План на неделю встал сам", "Изменилось с черновика: {list}.", "Изменилось блюд с черновика: {n}.",
			"С черновика ничего не изменилось.",
			"Завтра день заготовки", "Проверьте покупки к нему: {menu} покажет, что купить.",
			"Порций стало больше", "Список покупок сам не меняется. Добавьте продукты через {menu}."},
		"uk": {"Узяти з меню", "План тижня готовий", "Днів заготовок: {n}", "готувань у днях: {n}", "~{n} хв у звичайний день",
			"попереджень: {n}", "Перегляньте. Якщо нічого не робити, план затвердиться сам.",
			"План на тиждень затвердився сам", "Змінилося з чернетки: {list}.", "Змінилося страв з чернетки: {n}.",
			"З чернетки нічого не змінилося.",
			"Завтра день заготовок", "Перевірте покупки до нього: {menu} покаже, що купити.",
			"Порцій стало більше", "Список покупок сам не змінюється. Додайте продукти через {menu}."},
		"es": {"Añadir del menú", "El plan de la semana está listo", "Días de preparación: {n}", "cocinados en comidas: {n}",
			"unos {n} min en un día normal", "avisos: {n}", "Échele un vistazo. Si no hace nada, se aprobará solo.",
			"El plan de la semana se aprobó solo", "Cambió desde el borrador: {list}.", "Platos cambiados desde el borrador: {n}.",
			"Nada cambió desde el borrador.",
			"Mañana es día de preparación", "Revise las compras para ese día: {menu} muestra qué comprar.",
			"Ahora hay más porciones", "La lista de compras no cambia sola. Añada los productos con {menu}."},
		"el": {"Από το μενού", "Το πλάνο της εβδομάδας είναι έτοιμο", "Μέρες προετοιμασίας: {n}", "μαγειρέματα στα γεύματα: {n}",
			"περίπου {n} λεπτά σε μια συνηθισμένη μέρα", "προειδοποιήσεις: {n}",
			"Ρίξτε μια ματιά. Αν δεν κάνετε τίποτα, θα εγκριθεί μόνο του.",
			"Το πλάνο της εβδομάδας εγκρίθηκε μόνο του", "Άλλαξαν από το προσχέδιο: {list}.", "Πιάτα που άλλαξαν από το προσχέδιο: {n}.",
			"Τίποτα δεν άλλαξε από το προσχέδιο.",
			"Αύριο είναι μέρα προετοιμασίας", "Ελέγξτε τα ψώνια για αυτήν: το {menu} δείχνει τι να αγοράσετε.",
			"Περισσότερες μερίδες τώρα", "Η λίστα αγορών δεν αλλάζει μόνη της. Προσθέστε τα προϊόντα με το {menu}."},
		"ar": {"أضف من قائمة الطعام", "خطة الأسبوع جاهزة", "أيام التحضير: {n}", "الطبخ في الوجبات: {n}", "نحو {n} دقيقة في اليوم العادي",
			"تنبيهات: {n}", "ألقِ نظرة. إن لم تفعل شيئًا، ستُعتمد الخطة تلقائيًا.",
			"اعتُمدت خطة الأسبوع تلقائيًا", "تغيّر منذ المسودة: {list}.", "أطباق تغيّرت منذ المسودة: {n}.",
			"لم يتغيّر شيء منذ المسودة.",
			"غدًا يوم التحضير", "راجع المشتريات له: {menu} يبيّن ما يجب شراؤه.",
			"زادت الحصص", "قائمة المشتريات لا تتغيّر وحدها. أضف المنتجات عبر {menu}."},
		"id": {"Ambil dari menu", "Rencana minggu ini sudah siap", "Hari persiapan: {n}", "masakan di jam makan: {n}",
			"sekitar {n} menit di hari biasa", "peringatan: {n}", "Silakan lihat. Jika tidak ada tindakan, rencana disetujui otomatis.",
			"Rencana minggu ini disetujui otomatis", "Berubah sejak draf: {list}.", "Hidangan yang berubah sejak draf: {n}.",
			"Tidak ada yang berubah sejak draf.",
			"Besok hari persiapan", "Periksa belanjaan untuk hari itu: {menu} menunjukkan apa yang perlu dibeli.",
			"Porsinya bertambah", "Daftar belanja tidak berubah sendiri. Tambahkan bahannya lewat {menu}."},
		"fil": {"Kunin mula sa menu", "Handa na ang plano ng linggo", "Araw ng paghahanda: {n}", "lulutuin sa mga kainan: {n}",
			"mga {n} min sa karaniwang araw", "babala: {n}", "Tingnan po ito. Kung walang gagawin, kusa itong maaaprubahan.",
			"Kusang naaprubahan ang plano ng linggo", "Nagbago mula sa draft: {list}.", "Mga ulam na nagbago mula sa draft: {n}.",
			"Walang nagbago mula sa draft.",
			"Bukas ang araw ng paghahanda", "Tingnan po ang pamimili para rito: ipinapakita ng {menu} ang bibilhin.",
			"Mas marami na ang serving", "Hindi kusang nagbabago ang listahan ng bibilhin. Idagdag po ang mga sangkap gamit ang {menu}."},
		"ne": {"मेनुबाट थप्नुहोस्", "हप्ताको योजना तयार छ", "तयारीका दिन: {n}", "खानामा पकाउने: {n}", "सामान्य दिनमा करिब {n} मिनेट",
			"चेतावनी: {n}", "हेर्नुहोस्। केही नगरे योजना आफैं स्वीकृत हुन्छ।",
			"हप्ताको योजना आफैं स्वीकृत भयो", "ड्राफ्टपछि बदलियो: {list}।", "ड्राफ्टपछि बदलिएका परिकार: {n}।",
			"ड्राफ्टपछि केही बदलिएन।",
			"भोलि तयारीको दिन", "त्यसका लागि किनमेल जाँच्नुहोस्: {menu} ले के किन्ने देखाउँछ।",
			"सर्भिङ बढ्यो", "किनमेल सूची आफैं बदलिँदैन। {menu} बाट सामान थप्नुहोस्।"},
		"si": {"මෙනුවෙන් ගන්න", "සතියේ සැලැස්ම සූදානම්", "සූදානම් කිරීමේ දින: {n}", "ආහාර වේලවල ඉවීම්: {n}",
			"සාමාන්‍ය දිනයක මිනිත්තු {n} පමණ", "අනතුරු ඇඟවීම්: {n}", "බලන්න. කිසිවක් නොකළොත් සැලැස්ම ඉබේම අනුමත වේ.",
			"සතියේ සැලැස්ම ඉබේම අනුමත විය", "කෙටුම්පතෙන් පසු වෙනස් විය: {list}.", "කෙටුම්පතෙන් පසු වෙනස් වූ කෑම: {n}.",
			"කෙටුම්පතෙන් පසු කිසිවක් වෙනස් නොවීය.",
			"හෙට සූදානම් කිරීමේ දිනය", "ඒ සඳහා සාප්පු ලැයිස්තුව පරීක්ෂා කරන්න: {menu} මිලදී ගත යුතු දේ පෙන්වයි.",
			"කොටස් වැඩි විය", "සාප්පු ලැයිස්තුව ඉබේ වෙනස් නොවේ. {menu} මගින් නිෂ්පාදන එක් කරන්න."},
	} {
		c := catalogs[l]
		for i, k := range keys {
			c[k] = t[i]
		}
	}
}
