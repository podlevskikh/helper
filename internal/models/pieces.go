package models

import "math"

// Штучные блюда (NEW-05 PRD «еда без лишнего»): вафли, котлеты, сырники считают штуками, план — порциями.
// recipes.pieces_per_serving — штук в порции; cooks.pieces — сколько штук вышло.

// PiecesOf — сколько штук в h порциях блюда по pps штук на порцию (округление до штуки).
func PiecesOf(h Halves, pps int) int {
	if pps <= 0 || h <= 0 {
		return 0
	}
	return int(math.Round(float64(h) * float64(pps) / 2))
}

// HalvesOfPieces — n штук в порциях (до половинки); хоть одна штука — не меньше ½.
func HalvesOfPieces(n, pps int) Halves {
	if pps <= 0 || n <= 0 {
		return 0
	}
	return Halves(max(1, int(math.Round(float64(n)*2/float64(pps)))))
}

// Pieces — штук на порцию у рецепта; 0 — не штучное.
func (r Recipe) Pieces() int {
	if r.PiecesPerServing == nil || *r.PiecesPerServing <= 0 {
		return 0
	}
	return *r.PiecesPerServing
}

// HalvesOfPiecesLeft — «Осталось N штук» в порциях: 0 штук — 0 порций (закончилось).
func HalvesOfPiecesLeft(n, pps int) Halves {
	if n <= 0 {
		return 0
	}
	return HalvesOfPieces(n, pps)
}
