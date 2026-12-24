package handlers

import "github.com/gin-gonic/gin"

// Количество, выбор посуды и пересчёт готовок впрок — задача B5 (контракт §4.2, §4.4). Пока заглушки.

// ChangePrepCook — PUT /admin/api/prep-cooks/:id: «Изменить количество».
func (h *AdminHandler) ChangePrepCook(c *gin.Context) { h.notReadyPrepCook(c) }

// SetPrepCookFit — PUT /admin/api/prep-cooks/:id/fit: «Что можно сделать», когда партия не помещается.
func (h *AdminHandler) SetPrepCookFit(c *gin.Context) { h.notReadyPrepCook(c) }

// RecalculateKitchen — POST /admin/api/kitchen-equipment/recalculate {cook_ids}: «Пересчитать готовку впрок?».
func (h *AdminHandler) RecalculateKitchen(c *gin.Context) { notReady(c) }
