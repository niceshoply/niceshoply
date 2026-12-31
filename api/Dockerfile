# NiceShoply API/Worker/Migrate/Seed 统一镜像（TASK-M1-09 本地部署基线）。
# 构建上下文：api（独立仓库 niceshoply 的 api/ 目录；共享仓库 deploy/compose.yaml 使用 ../../niceshoply/api）
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/api ./cmd/api \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/worker ./cmd/worker \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/seed ./cmd/seed \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/sandbox-pay ./cmd/sandbox-pay

FROM alpine:3.22
RUN apk add --no-cache ca-certificates wget && adduser -D -u 10001 app \
 && mkdir -p /data/media /data/extensions/registry /data/extensions/sources \
 && chown -R app:app /data
USER app
WORKDIR /app
COPY --from=build /out/ /app/
EXPOSE 8080
ENTRYPOINT ["/app/api"]
