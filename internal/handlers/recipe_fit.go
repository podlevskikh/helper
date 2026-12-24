package handlers

import (
	"github.com/gin-gonic/gin"

	"podlevskikh/awesomeProject/internal/models"
)

// Рецепт под кухню дома — задача B3 (контракт §4.1, §14.23). Пока заглушки: при слиянии верен файл B3.

// GetRecipeFit — GET /admin/api/recipes/:id/fit: войдёт ли партия в посуду дома.
func (h *AdminHandler) GetRecipeFit(c *gin.Context) { notReadyFor(c, h.db.Model(&models.Recipe{})) }

// SuggestRecipeNeeds — POST /admin/api/recipes/needs-suggest {name, instructions}: подсказка «Что нужно».
func (h *AdminHandler) SuggestRecipeNeeds(c *gin.Context) { notReady(c) }
