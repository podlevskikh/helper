# Build stage
FROM golang:1.25-alpine AS builder

WORKDIR /app

# Copy go mod files
COPY go.mod go.sum ./

# Download dependencies
RUN go mod download

# Copy source code
COPY . .

# Build the application
ENV CGO_ENABLED=0
ENV GOOS=linux
RUN go build -o server ./cmd/server/main.go

# Веб-версия: рядом с каждым скриптом и стилем — сжатая копия .br (раздаёт internal/handlers/webapp.go)
FROM alpine:latest AS webapp
RUN apk add --no-cache brotli
COPY webapp /webapp
RUN find /webapp/_expo -type f \( -name '*.js' -o -name '*.css' \) -exec brotli -q 11 -k {} +

# Runtime stage
FROM alpine:latest

# Install runtime dependencies
RUN apk add --no-cache ca-certificates

WORKDIR /app

# Gin без отладочного режима (меньше лишнего в логах и на каждом запросе)
ENV GIN_MODE=release

# Copy binary from builder
COPY --from=builder /app/server .

# Copy web assets
COPY web ./web
COPY web2 ./web2
# Веб-версия приложения (Expo), раздаётся по /app — собирается во фронте scripts/build-for-backend.sh
COPY --from=webapp /webapp ./webapp
# Главная страница сайта (лендинг): / и /en/, картинки на /site/
COPY landing ./landing
# Запечатанные секреты (пароль почты) — расшифровывает только сам сервер, см. scripts/seal-mail.sh
COPY secrets.sealed.json ./

# Expose port
EXPOSE 8080

# Запуск не от root: отдельный непривилегированный пользователь (порт 8080 непривилегированный, файлы читаемы).
RUN addgroup -S app && adduser -S -G app app
USER app

# Run the application
CMD ["./server"]

