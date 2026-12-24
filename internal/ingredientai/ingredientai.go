// Package ingredientai — подсказки «chiken → Chicken?» к продуктам, которые правила не узнали (check_product при импорте).
//
// Выключено, пока не заданы все три: INGREDIENT_AI=on, ANTHROPIC_API_KEY и INGREDIENT_AI_MONTHLY_USD > 0 — ключ и
// расходы только с согласия владелицы (09.12.2026). Подсказка — не правка: рецепт сохраняется как написан. Модель не
// ответила, лимит за месяц исчерпан — подсказок просто нет, импорт не ломается. Ответы кэшируются (models.IngredientFix),
// каждый запрос с ценой пишется в models.IngredientAICall. В журнал — только числа, ни ключа, ни текста строк.
package ingredientai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

const (
	// Model — дешёвая модель: $0,10 за 1 млн входных токенов, $0,50 за 1 млн выходных.
	Model    = "claude-haiku-5-5"
	inUSD    = 0.10 / 1e6
	outUSD   = 0.50 / 1e6
	chunk    = 50               // строк в одном запросе
	maxLine  = 200              // длиннее — это не название продукта, не спрашиваем
	maxNames = 100              // неизвестных названий за один импорт: больше модели не шлём (цена и защита от исчерпания бюджета)
	timeout  = 20 * time.Second // на все запросы одной загрузки вместе: дольше импорт не ждёт
)

// Config — ключ и лимит в долларах за календарный месяц (UTC).
type Config struct {
	Key        string
	MonthlyUSD float64
}

// FromEnv — настройки из окружения; false — выключено.
func FromEnv() (Config, bool) {
	if !strings.EqualFold(strings.TrimSpace(os.Getenv("INGREDIENT_AI")), "on") {
		return Config{}, false
	}
	c := Config{Key: strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY"))}
	if v := strings.TrimSpace(os.Getenv("INGREDIENT_AI_MONTHLY_USD")); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			log.Printf("ingredientai: INGREDIENT_AI_MONTHLY_USD не число — выключено")
			return Config{}, false
		}
		c.MonthlyUSD = f
	}
	return c, c.Key != "" && c.MonthlyUSD > 0
}

// Asker — один запрос к модели: по строке на вход, по названию на выход в том же порядке; токены — для цены.
type Asker func(ctx context.Context, key string, lines []string) (fixes []string, in, out int64, err error)

// Ask — настоящий вызов модели; в тестах подменяется.
var Ask Asker = askClaude

// Suggest — подсказки к названиям: название → исправленное. Выключено или нечего подсказать — пусто.
func Suggest(ctx context.Context, db *gorm.DB, names []string) map[string]string {
	cfg, ok := FromEnv()
	if !ok || len(names) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return suggest(ctx, db, cfg, names)
}

func suggest(ctx context.Context, db *gorm.DB, cfg Config, names []string) map[string]string {
	db = db.WithContext(ctx)
	seen := map[string]bool{}
	var lines []string
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" && len(n) <= maxLine && !seen[n] {
			seen[n] = true
			lines = append(lines, n)
		}
	}
	if len(lines) == 0 {
		return nil
	}
	if len(lines) > maxNames { // ограничиваем цену одного импорта и защищаемся от исчерпания месячного бюджета для всех
		lines = lines[:maxNames]
	}
	out := map[string]string{}
	var cached []models.IngredientFix
	if err := db.Where("line IN ?", lines).Find(&cached).Error; err != nil {
		log.Printf("ingredientai: кэш: %v", err)
		return nil
	}
	known := map[string]bool{}
	for _, f := range cached {
		known[f.Line] = true
		put(out, f.Line, f.Fix)
	}
	var todo []string
	for _, l := range lines {
		if !known[l] {
			todo = append(todo, l)
		}
	}
	for len(todo) > 0 && ctx.Err() == nil {
		part := todo[:min(chunk, len(todo))]
		todo = todo[len(part):]
		spent, err := monthSpent(db)
		if err != nil {
			log.Printf("ingredientai: расход за месяц: %v", err)
			break
		}
		if spent >= cfg.MonthlyUSD {
			log.Printf("ingredientai: лимит $%.2f за месяц исчерпан ($%.4f), подсказок нет", cfg.MonthlyUSD, spent)
			break
		}
		fixes, in, o, err := Ask(ctx, cfg.Key, part)
		if in > 0 || o > 0 {
			call := models.IngredientAICall{Lines: len(part), InputTokens: in, OutputTokens: o, USD: float64(in)*inUSD + float64(o)*outUSD}
			if e := db.Create(&call).Error; e != nil {
				log.Printf("ingredientai: запись расхода: %v", e)
			}
		}
		if err == nil && len(fixes) != len(part) {
			err = fmt.Errorf("ответов %d, строк %d", len(fixes), len(part))
		}
		if err != nil {
			log.Printf("ingredientai: модель: %v", err)
			break
		}
		rows := make([]models.IngredientFix, 0, len(part))
		for i, l := range part {
			f := clean(fixes[i], l)
			rows = append(rows, models.IngredientFix{Line: l, Fix: f, Model: Model})
			put(out, l, f)
		}
		if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error; err != nil {
			log.Printf("ingredientai: кэш: %v", err)
		}
	}
	return out
}

// put — подсказка, только если она что-то меняет (не регистр).
func put(out map[string]string, line, fix string) {
	if fix != "" && !strings.EqualFold(fix, line) {
		out[line] = fix
	}
}

// clean — ответ модели в одну строку разумной длины; пусто или мусор — без подсказки.
//
// Подсказка показывается другим людям (предпросмотр импорта), а кэш общий, поэтому ответ модели — недоверенные
// данные: мы приводим его к виду «название продукта» и отвергаем всё, что похоже на ссылку, разметку или
// инструкцию (защита от подмены подсказки/prompt injection между домами). Иначе подсказки нет (берём строку как есть).
func clean(fix, line string) string {
	fix = strings.Join(strings.Fields(fix), " ")
	if fix == "" || len(fix) > maxLine || len(fix) > len(line)+20 {
		return line
	}
	if strings.ContainsAny(fix, "<>{}|`\\\"") || strings.ContainsRune(fix, ':') ||
		strings.Contains(strings.ToLower(fix), "http") {
		return line
	}
	return fix
}

func monthSpent(db *gorm.DB) (float64, error) {
	now := clock.Now().UTC()
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	var s float64
	err := db.Model(&models.IngredientAICall{}).Where("created_at >= ?", start).Select("COALESCE(SUM(usd), 0)").Scan(&s).Error
	return s, err
}

const instructions = `You clean product names from recipe ingredient lists for a shopping list.
For each input line return the product name as a shopper looks for it in a store: fix typos, keep the language
and the wording of the line, drop amounts, preparation and serving notes. If the line is not a food or kitchen
product, or you are not sure, return it unchanged. Reply with only a JSON array of strings: one per input line,
in the same order.`

func askClaude(ctx context.Context, key string, lines []string) ([]string, int64, int64, error) {
	in, err := json.Marshal(lines)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("строки в JSON: %w", err)
	}
	c := anthropic.NewClient(option.WithAPIKey(key), option.WithMaxRetries(1))
	resp, err := c.Messages.New(ctx, anthropic.MessageNewParams{
		Model:     Model,
		MaxTokens: 4096,
		System:    []anthropic.TextBlockParam{{Text: instructions}},
		// Простая задача: без размышлений — дешевле и быстрее.
		Thinking: anthropic.ThinkingConfigParamUnion{OfDisabled: &anthropic.ThinkingConfigDisabledParam{}},
		Messages: []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(string(in)))},
	})
	if err != nil {
		return nil, 0, 0, fmt.Errorf("запрос к %s: %w", Model, err)
	}
	u := resp.Usage
	if resp.StopReason != anthropic.StopReasonEndTurn {
		return nil, u.InputTokens, u.OutputTokens, fmt.Errorf("ответ оборван: %s", resp.StopReason)
	}
	var text strings.Builder
	for _, b := range resp.Content {
		if t, ok := b.AsAny().(anthropic.TextBlock); ok {
			text.WriteString(t.Text)
		}
	}
	fixes, err := parseFixes(text.String(), len(lines))
	return fixes, u.InputTokens, u.OutputTokens, err
}

// parseFixes — JSON-массив строк из ответа; число строк должно совпасть.
func parseFixes(text string, n int) ([]string, error) {
	i, j := strings.Index(text, "["), strings.LastIndex(text, "]")
	if i < 0 || j < i {
		return nil, errors.New("в ответе нет JSON-массива")
	}
	var out []string
	if err := json.Unmarshal([]byte(text[i:j+1]), &out); err != nil {
		return nil, fmt.Errorf("ответ не JSON-массив строк: %w", err)
	}
	if len(out) != n {
		return nil, fmt.Errorf("строк в ответе %d, ждали %d", len(out), n)
	}
	return out, nil
}
