package middleware

import "context"

// Внутренний вызов: ИИ-приложение (internal/mcpserver) меняет дом теми же обработчиками, что и само приложение, —
// запросом внутри процесса, без сети. Кто действует, лежит в context.Context запроса: снаружи его не подставить
// (заголовки и тело туда не попадают). Дом, членство и роль проверяются дальше как у обычного запроса (OrgContext, Require).
type internalActor struct{}

// WithInternalActor — запрос от имени человека, чей токен ИИ-приложения уже проверен.
func WithInternalActor(ctx context.Context, userID uint) context.Context {
	return context.WithValue(ctx, internalActor{}, userID)
}

func internalActorFrom(ctx context.Context) (uint, bool) {
	id, ok := ctx.Value(internalActor{}).(uint)
	return id, ok && id != 0
}

// InternalCall — запрос пришёл из ИИ-приложения (MCP), а не из приложения или сайта: источник отметки «mcp».
func InternalCall(ctx context.Context) bool {
	_, ok := internalActorFrom(ctx)
	return ok
}
