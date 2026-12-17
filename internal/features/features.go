// Package features — флаги на дом и возможности клиента (PRD «еда без лишнего», SVC-04).
//
// PREP_LINK_HOMES=<id,id,…> включает пачку «еда без лишнего» домам из списка. Без флага поведение прежнее (REG-00).
// Клиент сообщает версию (X-App-Version) и возможности (X-App-Features: confirm_orphan,…): новые ответы с выбором
// (409) получает только клиент, который их умеет.
package features

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
)

// EnvPrepLinkHomes — переменная окружения со списком домов пачки.
const EnvPrepLinkHomes = "PREP_LINK_HOMES"

// ConfirmOrphan — клиент умеет ответ 409 с выбором для готового без еды.
const ConfirmOrphan = "confirm_orphan"

var (
	prepOnce  sync.Once
	prepHomes map[uint]bool
)

// ParseHomes — id домов из строки «1, 2,3»; мусор пропускается.
func ParseHomes(s string) map[uint]bool {
	out := map[uint]bool{}
	for _, part := range strings.Split(s, ",") {
		id, err := strconv.ParseUint(strings.TrimSpace(part), 10, 32)
		if err == nil && id > 0 {
			out[uint(id)] = true
		}
	}
	return out
}

// PrepLink — дому включена пачка «еда без лишнего» (PREP_LINK_HOMES, читается один раз за процесс).
func PrepLink(org uint) bool {
	prepOnce.Do(func() { prepHomes = ParseHomes(os.Getenv(EnvPrepLinkHomes)) })
	return prepHomes[org]
}

// PrepLinkHomes — дома с пачкой «еда без лишнего», по возрастанию id (ночная проверка готового, NEW-02).
func PrepLinkHomes() []uint {
	prepOnce.Do(func() { prepHomes = ParseHomes(os.Getenv(EnvPrepLinkHomes)) })
	out := make([]uint, 0, len(prepHomes))
	for id, on := range prepHomes {
		if on {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// SetPrepLinkHomes — подменить список домов (тесты); возвращает функцию отката.
func SetPrepLinkHomes(ids ...uint) (restore func()) {
	prepOnce.Do(func() { prepHomes = ParseHomes(os.Getenv(EnvPrepLinkHomes)) })
	old := prepHomes
	next := map[uint]bool{}
	for _, id := range ids {
		next[id] = true
	}
	prepHomes = next
	return func() { prepHomes = old }
}

// ClientVersion — версия приложения из X-App-Version («» — не прислал, например старый клиент или MCP).
func ClientVersion(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	return strings.TrimSpace(c.GetHeader("X-App-Version"))
}

// ClientHas — клиент заявил возможность в X-App-Features (список через запятую, регистр не важен).
func ClientHas(c *gin.Context, feature string) bool {
	if c == nil || c.Request == nil {
		return false
	}
	for _, f := range strings.Split(c.GetHeader("X-App-Features"), ",") {
		if strings.EqualFold(strings.TrimSpace(f), feature) {
			return true
		}
	}
	return false
}
