package kitchen

// PickPacks — какие заготовки основы взять на need порций. Одна функция для сверки в базе и для подбора недели, иначе
// они разойдутся. packs — порции свободных заготовок, уже по порядку «срок, номер»; ответ — их индексы по возрастанию.
//
// Набираем с начала, пока не хватит, потом с конца выкидываем лишние. Поэтому излишек всегда меньше самой маленькой
// взятой. Не хватает на все порции — nil: частично основу не берём. Тип любой: половинки models, weekplan или Halves.
func PickPacks[T ~int](packs []T, need T) []int {
	if need <= 0 {
		return nil
	}
	var picked []int
	var sum T
	for i, p := range packs {
		if sum >= need {
			break
		}
		if p > 0 {
			picked = append(picked, i)
			sum += p
		}
	}
	if sum < need {
		return nil
	}
	for i := len(picked) - 1; i >= 0; i-- {
		if p := packs[picked[i]]; sum-p >= need {
			sum -= p
			picked = append(picked[:i], picked[i+1:]...)
		}
	}
	return picked
}
