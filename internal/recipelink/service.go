package recipelink

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/url"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/observability"
	"podlevskikh/awesomeProject/internal/recipeimport"
)

// Коды ответа, по ним приложение выбирает экран.
const (
	CodeBadURL     = "bad_url"         // это не ссылка
	CodeBadImage   = "bad_image"       // не картинка или слишком большая
	CodeScreenshot = "need_screenshot" // Reason: social, site, video
	CodeExists     = "exists"          // такая ссылка уже есть в доме: Recipe
	CodeNoRecipe   = "no_recipe"       // на снимке рецепта нет
	CodeWeek       = "week_limit"
	CodeReading    = "reading"     // модель ещё читает: приложение повторяет тот же запрос, это бесплатно
	CodeOff        = "unavailable" // выключено, общий потолок, наш сбой
)

// Problem — почему черновика нет.
type Problem struct {
	Code   string `json:"code"`
	Reason string `json:"reason,omitempty"`
	Recipe *Ref   `json:"recipe,omitempty"`
}

func (p *Problem) Error() string { return p.Code }

// Who — чей разбор: лимит считается и на дом, и на человека.
type Who struct{ Org, User uint }

// Shots — снимки. Из JSON читаем не больше MaxImages+1: миллионы пустых строк в списке не займут память, а лишний
// снимок Parse всё равно увидит и откажет.
type Shots [][]byte

func (s *Shots) UnmarshalJSON(b []byte) error {
	var a [MaxImages + 1][]byte
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	n := len(a)
	for n > 0 && a[n-1] == nil {
		n--
	}
	*s = a[:n:n]
	return nil
}

// Input — ссылка и, вторым шагом, снимки.
type Input struct {
	URL    string `json:"url"`
	Images Shots  `json:"images"` // base64 в JSON
	Again  bool   `json:"again"`  // «Прочитать заново»: такая ссылка в доме уже есть
}

// Kind — что прислали, для статистики: shots, video или site.
func (in Input) Kind() string {
	if len(in.Images) > 0 {
		return "shots"
	}
	if u, ok := parseURL(in.URL); ok && recipeimport.IsVideo(u.String()) {
		return "video"
	}
	return "site"
}

// Status — показывать ли «По ссылке» и сколько осталось.
type Status struct {
	Enabled  bool      `json:"enabled"`
	Left     int       `json:"left"`
	Limit    int       `json:"limit"`
	ResetsAt time.Time `json:"resets_at"`
}

// confirmFrom — аккаунтам, заведённым с этого дня, нужна подтверждённая почта.
var confirmFrom = time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)

// enabledFor — включено, и аккаунт не на чужую или выдуманную почту: иначе аккаунты, чтобы тратить наши деньги,
// заводились бы пачкой, в том числе впрок. Вход по коду, Google и Apple подтверждают почту сразу; кто завёл аккаунт по
// паролю до появления функции, мог её не подтверждать.
func enabledFor(db *gorm.DB, user uint) (Config, bool) {
	cfg, ok := FromEnv()
	if !ok {
		return cfg, false
	}
	var n int64
	err := db.Model(&models.User{}).Where("id = ? AND (email_verified_at IS NOT NULL OR created_at < ?)", user, confirmFrom).Count(&n).Error
	return cfg, err == nil && n == 1
}

// GetStatus — состояние для экрана.
func GetStatus(db *gorm.DB, who Who) Status {
	s := Status{Limit: WeekLimit, ResetsAt: weekStart().AddDate(0, 0, 7)}
	if _, ok := enabledFor(db, who.User); !ok {
		return s
	}
	n, err := left(db, who.Org, who.User)
	if err != nil {
		log.Printf("recipelink: остаток: %v", err)
		return s
	}
	s.Enabled, s.Left = true, n
	return s
}

// Одновременные разборы людей: каждый держит в памяти снимки или страницу.
var (
	busyMu sync.Mutex
	busy   = map[uint]int{}
)

// Enter — занять место для разбора до чтения тела запроса; false — у человека их уже atOnce.
func Enter(user uint) (leave func(), ok bool) {
	busyMu.Lock()
	defer busyMu.Unlock()
	if busy[user] >= atOnce {
		return nil, false
	}
	busy[user]++
	return func() {
		busyMu.Lock()
		defer busyMu.Unlock()
		if busy[user]--; busy[user] == 0 {
			delete(busy, user)
		}
	}, true
}

// Parse — черновики рецептов из источника. *Problem — ответ для человека.
func Parse(ctx context.Context, db *gorm.DB, who Who, in Input) ([]Draft, *Problem) {
	cfg, ok := enabledFor(db, who.User)
	if !ok {
		return nil, &Problem{Code: CodeOff}
	}
	u, ok := parseURL(in.URL)
	if !ok {
		return nil, &Problem{Code: CodeBadURL}
	}
	if len(in.Images) > MaxImages {
		return nil, &Problem{Code: CodeBadImage}
	}
	if !in.Again {
		ref, err := byLink(db, who.Org, u)
		if err != nil {
			return nil, off("поиск ссылки", err)
		}
		if ref != nil {
			return nil, &Problem{Code: CodeExists, Recipe: ref}
		}
	}
	lang := models.LangStr(models.AuthorLang(db, who.User))
	if lang == "" {
		lang = "en"
	}
	q := question{Lang: lang}
	var err error
	key := ""
	if len(in.Images) > 0 {
		// Повтор узнаём по присланным байтам, до распаковки: бесплатный повтор не должен стоить нам и процессора.
		h := sha256.New()
		for _, img := range in.Images {
			sum := sha256.Sum256(img)
			h.Write(sum[:])
		}
		key = callKey(who.Org, lang, "img", hex.EncodeToString(h.Sum(nil)))
	} else {
		if social(u) {
			return nil, &Problem{Code: CodeScreenshot, Reason: "social"}
		}
		if isYouTube(u) && (cfg.YouTubeKey == "" || videoID(u) == "") {
			return nil, &Problem{Code: CodeScreenshot, Reason: "site"}
		}
		key = callKey(who.Org, lang, "url", canonical(u))
	}
	same, err := sameCall(db, who.Org, key)
	if err != nil {
		return nil, off("повтор", err)
	}
	var done <-chan struct{} // наш разбор закончился; nil — его ведёт другой запрос
	if same == nil {
		// Лимит — до загрузки страницы: исчерпавший его не гоняет сервер по чужим сайтам.
		if n, err := left(db, who.Org, who.User); err != nil {
			return nil, off("остаток", err)
		} else if n == 0 {
			return nil, &Problem{Code: CodeWeek}
		}
		// Денег на сегодня нет — страницу не качаем.
		if ok, err := affordable(db, cfg, cost(cfg.Model, 0, maxTokens)); err != nil {
			return nil, off("потолок", err)
		} else if !ok {
			return nil, &Problem{Code: CodeOff}
		}
		if p := q.read(ctx, cfg, u, in.Images); p != nil {
			return nil, p
		}
		if q.DishTypes, q.Products, err = home(db, who.Org); err != nil {
			return nil, off("рецепты дома", err)
		}
		q.fit()
		t, joined, err := reserve(db, cfg, who.Org, who.User, key, q.worst(cfg.Model), len(q.Images))
		switch {
		case errors.Is(err, errWeek):
			return nil, &Problem{Code: CodeWeek}
		case errors.Is(err, errBudget):
			log.Printf("recipelink: потолок расходов или обращений")
			return nil, &Problem{Code: CodeOff}
		case err != nil:
			return nil, off("резерв", err)
		}
		if !joined {
			finished := make(chan struct{})
			done = finished
			go func() {
				defer close(finished)
				if err := run(db, cfg, t, q); err != nil {
					log.Printf("recipelink: модель: %v", err)
				}
			}()
		}
	}
	drafts, err := wait(ctx, db, who.Org, key, done)
	if errors.Is(err, errReading) {
		return nil, &Problem{Code: CodeReading}
	}
	if err != nil {
		return nil, off("ответ", err)
	}
	if len(drafts) == 0 {
		switch {
		case len(in.Images) > 0:
			return nil, &Problem{Code: CodeNoRecipe}
		case isYouTube(u):
			return nil, &Problem{Code: CodeScreenshot, Reason: "video"}
		}
		return nil, &Problem{Code: CodeScreenshot, Reason: "site"}
	}
	link := u.String()
	for i := range drafts {
		if recipeimport.IsVideo(link) {
			drafts[i].VideoURL = link
		} else {
			drafts[i].SourceURL = link
		}
	}
	if err := match(db, who.Org, drafts); err != nil {
		return nil, off("типы блюд", err)
	}
	return drafts, nil
}

func off(what string, err error) *Problem {
	log.Printf("recipelink: %s: %v", what, err)
	return &Problem{Code: CodeOff}
}

func callKey(org uint, parts ...string) string {
	b, _ := json.Marshal([]any{"v1", org, parts})
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// read — источник: снимки, описание ролика или страница.
func (q *question) read(ctx context.Context, cfg Config, u *url.URL, images [][]byte) *Problem {
	for _, img := range images {
		j, err := normalize(ctx, img)
		if ctx.Err() != nil {
			return off("снимок", ctx.Err())
		}
		if err != nil {
			return &Problem{Code: CodeBadImage}
		}
		q.Images = append(q.Images, j)
	}
	if len(images) > 0 {
		return nil
	}
	if isYouTube(u) {
		return q.readVideo(ctx, cfg, u)
	}
	page, err := fetchPage(ctx, u)
	if v := (*toVideo)(nil); errors.As(err, &v) {
		return q.readVideo(ctx, cfg, v.u)
	}
	if errors.Is(err, errSocial) {
		return &Problem{Code: CodeScreenshot, Reason: "social"}
	}
	if err == nil {
		select {
		case pageSlots <- struct{}{}:
			q.Text = func() string { defer func() { <-pageSlots }(); return pageText(page) }()
		case <-ctx.Done():
			return off("страница", ctx.Err())
		}
	}
	if q.Text == "" {
		return &Problem{Code: CodeScreenshot, Reason: "site"}
	}
	return nil
}

// readVideo — описание ролика. «Под видео рецепта нет» говорим, только когда описание прочитали.
func (q *question) readVideo(ctx context.Context, cfg Config, u *url.URL) *Problem {
	id := videoID(u)
	if cfg.YouTubeKey == "" || id == "" {
		return &Problem{Code: CodeScreenshot, Reason: "site"}
	}
	text, err := videoText(ctx, cfg.YouTubeKey, id)
	if err != nil {
		log.Printf("recipelink: %v", err)
		return &Problem{Code: CodeScreenshot, Reason: "site"}
	}
	if text == "" {
		return &Problem{Code: CodeScreenshot, Reason: "video"}
	}
	q.Text = text
	return nil
}

// run — обращение к модели и запись итога. Идёт отдельно от запроса человека: закрыл экран — доводим до конца, он уже
// оплачен, а повтор за сутки возьмёт готовый ответ.
func run(db *gorm.DB, cfg Config, t ticket, q question) (err error) {
	ctx, cancel := context.WithTimeout(context.Background(), modelTimeout)
	defer cancel()
	state, result := models.RecipeLinkFailed, ""
	var u usage
	defer func() {
		if r := recover(); r != nil {
			err = errors.New("panic")
			// Горутину Recovery сервера не видит. В Sentry — только место: в самом значении мог бы быть текст рецепта.
			observability.CaptureMessage("recipelink: panic in run\n" + string(debug.Stack()))
		}
		if e := settle(db, t, cfg, u, state, result); e != nil && err == nil {
			err = e
		}
	}()
	var raw []rawRecipe
	if raw, u, err = ask(ctx, cfg, q); err != nil {
		if errors.Is(err, errAnswered) {
			state = models.RecipeLinkSpent
		}
		return err
	}
	var known map[string]bool
	if len(q.Images) == 0 {
		known = numbers(q.Text)
	}
	drafts := []Draft{}
	for _, r := range raw {
		if d, ok := draft(r, q.Lang, known); ok && len(drafts) < maxDrafts {
			drafts = append(drafts, d)
		}
	}
	b, err := json.Marshal(drafts)
	if err != nil {
		return err
	}
	state, result = models.RecipeLinkDone, string(b)
	return nil
}

var (
	waitEvery = 500 * time.Millisecond
	// waitFor — дольше ответ не держим: iOS и прокси рвут запрос на 60-й секунде, а до ожидания была загрузка страницы.
	waitFor    = 35 * time.Second
	errReading = errors.New("ещё читает")
)

func wait(ctx context.Context, db *gorm.DB, org uint, key string, done <-chan struct{}) ([]Draft, error) {
	ctx, cancel := context.WithTimeout(ctx, waitFor)
	defer cancel()
	for {
		c, err := sameCall(db, org, key)
		if err != nil {
			return nil, err
		}
		if c == nil {
			return nil, errors.New("такой же разбор не удался")
		}
		if c.State == models.RecipeLinkDone {
			var out []Draft
			return out, json.Unmarshal([]byte(c.Result), &out)
		}
		select {
		case <-ctx.Done():
			return nil, errReading
		case <-done:
			done = nil
		case <-time.After(waitEvery):
		}
	}
}

// home — типы блюд дома и самые частые названия продуктов его рецептов.
func home(db *gorm.DB, org uint) (types, products []string, err error) {
	if err = db.Model(&models.DishType{}).Where("organization_id = ?", org).Order("position, id").Limit(40).Pluck("name", &types).Error; err != nil {
		return
	}
	for i := range types {
		types[i] = clean(types[i], 60)
	}
	var texts []string
	if err = db.Model(&models.Recipe{}).Where("organization_id = ? AND is_active", org).Order("id DESC").Limit(500).Pluck("ingredients", &texts).Error; err != nil {
		return
	}
	h := recipeimport.NewHomeProducts()
	for _, t := range texts {
		h.AddRecipe(t)
	}
	for _, p := range h.Common(200) {
		if p = clean(p, 60); p != "" {
			products = append(products, p)
		}
	}
	// Названия дома пишут люди: сколько бы их ни было, запрос дешёвый.
	types, products = atMost(types, 4000), atMost(products, 12000)
	return
}

// atMost — начало списка, пока в нём не больше n байт.
func atMost(list []string, n int) []string {
	for i, s := range list {
		if n -= len(s); n < 0 {
			return list[:i]
		}
	}
	return list
}

// match — тип блюда и одноимённый рецепт дома.
func match(db *gorm.DB, org uint, drafts []Draft) error {
	var types []models.DishType
	if err := db.Where("organization_id = ?", org).Order("position, id").Find(&types).Error; err != nil {
		return err
	}
	var recipes []models.Recipe
	if err := db.Select("id", "name").Where("organization_id = ?", org).Order("id").Find(&recipes).Error; err != nil {
		return err
	}
	for i := range drafts {
		d := &drafts[i]
		k := recipeimport.NormalizeName(d.DishType)
		if j := slices.IndexFunc(types, func(t models.DishType) bool { return k != "" && recipeimport.NormalizeName(t.Name) == k }); j >= 0 {
			d.DishTypeID = &types[j].ID
		}
		n := recipeimport.NormalizeName(d.Name)
		if j := slices.IndexFunc(recipes, func(r models.Recipe) bool { return recipeimport.NormalizeName(r.Name) == n }); j >= 0 {
			d.DuplicateOf = &Ref{recipes[j].ID, recipes[j].Name}
		}
	}
	return nil
}

// byLink — рецепт дома с той же ссылкой; nil — нет.
func byLink(db *gorm.DB, org uint, u *url.URL) (*Ref, error) {
	var list []models.Recipe
	if err := db.Select("id", "name", "source_url", "video_url").Where("organization_id = ? AND (source_url <> '' OR video_url <> '')", org).
		Order("is_active DESC, id DESC").Find(&list).Error; err != nil {
		return nil, err
	}
	want := canonical(u)
	for _, r := range list {
		for _, s := range []string{r.SourceURL, r.VideoURL} {
			if o, ok := parseURL(s); ok && canonical(o) == want {
				return &Ref{r.ID, r.Name}, nil
			}
		}
	}
	return nil, nil
}

// canonical — ссылка для сравнения: без http/https, www, меток рекламы и хвостового «/»; ролик YouTube — по номеру.
func canonical(u *url.URL) string {
	if isYouTube(u) {
		if id := videoID(u); id != "" {
			return "youtube:" + id
		}
	}
	h := strings.TrimPrefix(strings.TrimPrefix(host(u), "www."), "m.")
	q := u.Query()
	if social(u) {
		q = url.Values{} // у рилса и ролика TikTok всё важное в пути
	}
	for k := range q {
		switch l := strings.ToLower(k); {
		case strings.HasPrefix(l, "utm_"), l == "fbclid", l == "gclid", l == "igsh", l == "igshid", l == "yclid", l == "si":
			q.Del(k)
		}
	}
	s := h + strings.TrimRight(u.EscapedPath(), "/")
	if e := q.Encode(); e != "" {
		s += "?" + e
	}
	return s
}
