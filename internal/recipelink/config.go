// Package recipelink — «Рецепт по ссылке»: страница сайта, описание YouTube или скриншоты → заполненный черновик
// рецепта на 1 порцию (docs/рецепты-из-соцсетей/требования.md). Сам ничего не сохраняет.
//
// Выключено, пока не заданы все три: RECIPE_LINK=on, ANTHROPIC_API_KEY и RECIPE_LINK_MONTHLY_USD > 0.
//
// Три правила, которые нельзя ослаблять:
//   - Instagram и TikTok сервер не открывает никогда (условия площадок) — в том числе через короткие ссылки (fetch.go).
//   - Деньги: лимит недели на дом и на человека, потолок месяца и суток на весь сервер. Резерв по худшему случаю —
//     до обращения к модели и под общим замком, поэтому пачка одновременных запросов потолок не пробивает (limits.go).
//   - Текст страниц и картинок — данные: инструментов у модели нет, ответ проверяет и чистит сервер (draft.go).
//
// В журнал — только коды и числа: ни ссылок, ни текста, ни картинок.
package recipelink

import (
	"log"
	"math"
	"os"
	"strconv"
	"strings"
)

// Лимиты (решение владелицы 24.12.2026).
const (
	WeekLimit = 20 // ответов модели в неделю: на дом и на человека во всех его домах
	// weekCalls — обращений на дом в неделю вместе с нашими сбоями: сбой попытку не тратит, но и бесконечно
	// повторять его (и платить за оборванные ответы) нельзя.
	weekCalls = 40
	// dayShare — доля месячного потолка на одни сутки: один человек не съедает месяц за вечер.
	dayShare = 0.15
	// weekShare — доля месячного потолка на дом и на человека за неделю: 20 самых дорогих разборов не съедят общие деньги.
	// Но не меньше minCalls разборов по худшей цене, иначе на маленьком потолке функция не работала бы ни у кого.
	weekShare = 0.03
	minCalls  = 5

	// maxPrompt — байт запроса вместе с правилами. Токенов не больше, чем байт, поэтому запрос не доходит до
	// longPrompt, где Haiku впятеро дороже.
	maxPrompt = 60_000
	// atOnce — разборов одного человека одновременно, с загрузкой страниц и снимков.
	atOnce = 3

	MaxImages     = 5
	maxImageBytes = 1536 * 1024
	// MaxBody — тело запроса: пять снимков в base64 (приложение ужимает их до ~400 КБ).
	MaxBody = 9 << 20
)

type price struct {
	in, out float64 // долларов за токен
	long    float64 // во сколько раз дороже запрос длиннее longPrompt
}

const longPrompt = 100_000 // токенов

// Модели, которые можно выбрать в RECIPE_LINK_MODEL. Цена известна у каждой: без неё потолок не посчитать.
var prices = map[string]price{
	"claude-haiku-5-5":  {0.10 / 1e6, 0.50 / 1e6, 5},
	"claude-sonnet-5-6": {2.0 / 1e6, 10.0 / 1e6, 1},
}

func cost(model string, in, out int64) float64 {
	p := prices[model]
	usd := float64(in)*p.in + float64(out)*p.out
	if in > longPrompt {
		usd *= p.long
	}
	return usd
}

const defaultModel = "claude-haiku-5-5"

// Config — ключи, модель и потолок в долларах за календарный месяц (UTC).
type Config struct {
	Key        string
	YouTubeKey string // пусто — YouTube по скриншоту
	Model      string
	MonthlyUSD float64
}

// FromEnv — настройки из окружения; false — выключено.
func FromEnv() (Config, bool) {
	env := func(k string) string { return strings.TrimSpace(os.Getenv(k)) }
	if !strings.EqualFold(env("RECIPE_LINK"), "on") {
		return Config{}, false
	}
	c := Config{Key: env("ANTHROPIC_API_KEY"), YouTubeKey: env("YOUTUBE_API_KEY"), Model: env("RECIPE_LINK_MODEL")}
	if c.Model == "" {
		c.Model = defaultModel
	}
	if _, ok := prices[c.Model]; !ok {
		log.Printf("recipelink: RECIPE_LINK_MODEL не из списка — выключено")
		return Config{}, false
	}
	usd, err := strconv.ParseFloat(env("RECIPE_LINK_MONTHLY_USD"), 64)
	if err != nil || math.IsNaN(usd) || math.IsInf(usd, 0) {
		return Config{}, false // нет конечного потолка — нет функции
	}
	c.MonthlyUSD = usd
	return c, c.Key != "" && usd > 0
}
