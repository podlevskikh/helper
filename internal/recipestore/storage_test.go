package recipestore

import (
	"testing"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipeimport"
)

// ST-02: «не морозить», сказанное в загрузке или через ИИ, справочник не перебивает — ни у нового рецепта, ни у старого
// без сроков; без такого ответа пустые сроки дополняются («примерно»).
func TestSaidNoFreezer(t *testing.T) {
	no, yes := false, true
	beef := func() *models.Recipe { return &models.Recipe{Name: "Котлеты куриные"} }

	r := beef()
	SaidNoFreezer(r, recipeimport.Plan{FreezerOK: &no})
	SettleStorage(r, nil, "")
	if r.FreezerOK || r.FreezerMonths != nil || r.StorageSource != StorageManual {
		t.Errorf("новый, «не морозить»: %+v", r)
	}

	old := beef()
	prev := *old
	SaidNoFreezer(old, recipeimport.Plan{FreezerOK: &no})
	SettleStorage(old, &prev, "")
	if old.FreezerOK || old.StorageSource != StorageManual {
		t.Errorf("старый без сроков, «не морозить»: %+v", old)
	}

	for _, p := range []recipeimport.Plan{{}, {FreezerOK: &yes}} {
		r := beef()
		SaidNoFreezer(r, p)
		SettleStorage(r, nil, "")
		if !r.FreezerOK || r.FreezerMonths == nil || *r.FreezerMonths != 2 || r.StorageSource != StorageEstimated {
			t.Errorf("без «не морозить» %+v: %+v", p, r)
		}
	}
}
