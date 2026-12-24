package handlers

import (
	"errors"
	"net/http"
	"time"

	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/recipelink"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/recipestore"

	"github.com/gin-gonic/gin"
)

// «Рецепт по ссылке» — internal/recipelink. Разбор ничего не сохраняет: один рецепт сохраняет обычная форма
// (POST /recipes), несколько отмеченных — SaveRecipeLinks.

func linkWho(c *gin.Context) recipelink.Who {
	m := middleware.MustMembership(c)
	return recipelink.Who{Org: m.OrganizationID, User: m.UserID}
}

// RecipeLinkStatus — GET /admin/api/recipe-links: включено ли и сколько раз осталось на неделе.
func (h *AdminHandler) RecipeLinkStatus(c *gin.Context) {
	c.JSON(http.StatusOK, recipelink.GetStatus(h.db, linkWho(c)))
}

// linkTime — на чтение снимков со слабой связью и ответ: дольше общих 30 и 60 секунд сервера.
const linkTime = 90 * time.Second

// ParseRecipeLink — POST /admin/api/recipe-links {"url", "images": [base64], "again"}. Ответ всегда 200 со status:
// ok и recipes — или код, по которому приложение покажет, что делать дальше.
func (h *AdminHandler) ParseRecipeLink(c *gin.Context) {
	who := linkWho(c)
	kind := "" // что прислали; пусто — тело не читали
	reply := func(p *recipelink.Problem) {
		if p.Code != recipelink.CodeReading { // итог посчитаем, когда он будет
			recipeLinkParsed(c, h.db, who.Org, kind, p.Code, 0)
		}
		c.JSON(http.StatusOK, gin.H{"status": p.Code, "reason": p.Reason, "recipe": p.Recipe, "left": recipelink.GetStatus(h.db, who).Left})
	}
	// Большое тело читаем только у того, кому функция открыта.
	if !recipelink.GetStatus(h.db, who).Enabled {
		reply(&recipelink.Problem{Code: recipelink.CodeOff})
		return
	}
	leave, ok := recipelink.Enter(who.User)
	if !ok {
		reply(&recipelink.Problem{Code: recipelink.CodeOff})
		return
	}
	defer leave()
	rc := http.NewResponseController(c.Writer)
	_ = rc.SetReadDeadline(time.Now().Add(linkTime))
	_ = rc.SetWriteDeadline(time.Now().Add(2 * linkTime))
	var in recipelink.Input
	if err := c.ShouldBindJSON(&in); err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			reply(&recipelink.Problem{Code: recipelink.CodeBadImage})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": "bad request", "code": "bad_request"})
		return
	}
	kind = in.Kind()
	drafts, p := recipelink.Parse(c.Request.Context(), h.db, who, in)
	if p != nil {
		reply(p)
		return
	}
	recipeLinkParsed(c, h.db, who.Org, kind, "ok", len(drafts))
	c.JSON(http.StatusOK, gin.H{"status": "ok", "recipes": drafts, "left": recipelink.GetStatus(h.db, who).Left})
}

// SaveRecipeLinks — POST /admin/api/recipe-links/save {"recipes": […]}: несколько рецептов одной загрузкой.
func (h *AdminHandler) SaveRecipeLinks(c *gin.Context) {
	var in struct {
		Recipes []recipestore.LinkRecipe `json:"recipes"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "bad request", "code": "bad_request"})
		return
	}
	r, e := recipestore.SaveLink(h.rdb(c, recipelog.CauseRecipeEdit), h.orgID(c), h.actor(c), in.Recipes)
	if e != nil {
		storeError(c, e)
		return
	}
	recipesImported(c, h.db, h.orgID(c), r.Created, "link")
	c.JSON(http.StatusCreated, r)
}
