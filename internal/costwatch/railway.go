package costwatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Расход Railway — те же запросы, что у официального CLI (`railway usage`, src/commands/usage.rs в railwayapp/cli):
// счёт — на уровне рабочего пространства (workspace), поэтому сначала узнаём его по проекту.
// Токен — рабочего пространства или аккаунта (Authorization: Bearer); токен проекта usage не читает.
const (
	projectWorkspaceQuery = `query CostWatchProject($id: String!) { project(id: $id) { workspaceId } }`

	// currentUsage — расход за текущий период в долларах, как на странице Usage.
	workspaceUsageQuery = `query CostWatchWorkspace($workspaceId: String!) {
  workspace(workspaceId: $workspaceId) { customer { currentUsage billingPeriod { start end } } }
}`

	// Запасной путь, если currentUsage пуст: измерения за период и цены Railway (как в CLI).
	measurementsQuery = `query CostWatchUsage($workspaceId: String!, $measurements: [MetricMeasurement!]!, $startDate: DateTime!, $endDate: DateTime!) {
  usage(workspaceId: $workspaceId, measurements: $measurements, groupBy: [PROJECT_ID], startDate: $startDate, endDate: $endDate, includeDeleted: true) {
    measurement value
  }
}`
)

// Цены Railway (docs.railway.com/pricing/plans и константы CLI): измерения — в ГБ-минутах и vCPU-минутах, трафик — в ГБ.
const minutesInMonth = 43200.0

var pricePerUnit = map[string]float64{
	"MEMORY_USAGE_GB": 10.0 / minutesInMonth,
	"CPU_USAGE":       20.0 / minutesInMonth,
	"NETWORK_TX_GB":   0.05,
	"DISK_USAGE_GB":   0.15 / minutesInMonth,
	"BACKUP_USAGE_GB": 0.15 / minutesInMonth,
}

var measurements = []string{"MEMORY_USAGE_GB", "CPU_USAGE", "NETWORK_TX_GB", "DISK_USAGE_GB", "BACKUP_USAGE_GB"}

// railwaySpend — расход в долларах за текущий период счёта.
func (w *Watcher) railwaySpend(ctx context.Context) (float64, error) {
	if w.cfg.WorkspaceID == "" {
		var p struct {
			Project *struct {
				WorkspaceID string `json:"workspaceId"`
			} `json:"project"`
		}
		if err := w.gql(ctx, projectWorkspaceQuery, map[string]any{"id": w.cfg.ProjectID}, &p); err != nil {
			return 0, err
		}
		if p.Project == nil || p.Project.WorkspaceID == "" {
			return 0, errors.New("проект без workspaceId (токен не видит проект?)")
		}
		w.cfg.WorkspaceID = p.Project.WorkspaceID // не меняется — второй раз не спрашиваем
	}
	var ws struct {
		Workspace *struct {
			Customer *struct {
				CurrentUsage  *float64 `json:"currentUsage"`
				BillingPeriod struct {
					Start string `json:"start"`
					End   string `json:"end"`
				} `json:"billingPeriod"`
			} `json:"customer"`
		} `json:"workspace"`
	}
	if err := w.gql(ctx, workspaceUsageQuery, map[string]any{"workspaceId": w.cfg.WorkspaceID}, &ws); err != nil {
		return 0, err
	}
	if ws.Workspace == nil || ws.Workspace.Customer == nil {
		return 0, errors.New("нет данных о счёте (токен без доступа к workspace?)")
	}
	c := ws.Workspace.Customer
	if c.CurrentUsage != nil {
		return *c.CurrentUsage, nil
	}
	if c.BillingPeriod.Start == "" || c.BillingPeriod.End == "" {
		return 0, errors.New("нет currentUsage и периода счёта")
	}
	var u struct {
		Usage []struct {
			Measurement string  `json:"measurement"`
			Value       float64 `json:"value"`
		} `json:"usage"`
	}
	vars := map[string]any{"workspaceId": w.cfg.WorkspaceID, "measurements": measurements,
		"startDate": c.BillingPeriod.Start, "endDate": c.BillingPeriod.End}
	if err := w.gql(ctx, measurementsQuery, vars, &u); err != nil {
		return 0, err
	}
	total := 0.0
	for _, m := range u.Usage {
		total += m.Value * pricePerUnit[m.Measurement]
	}
	return total, nil
}

// gql — запрос к API Railway. Ошибка — без токена (он только в заголовке).
func (w *Watcher) gql(ctx context.Context, query string, vars map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.RailwayURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+w.cfg.RailwayToken)
	req.Header.Set("Content-Type", "application/json")
	res, err := w.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("ответ не JSON")
	}
	if len(env.Errors) > 0 {
		var msgs []string
		for _, e := range env.Errors {
			msgs = append(msgs, e.Message)
		}
		return fmt.Errorf("graphql: %s", strings.Join(msgs, "; "))
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return errors.New("пустой ответ")
	}
	return json.Unmarshal(env.Data, out)
}
