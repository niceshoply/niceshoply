# admin 镜像（Next.js standalone 输出）。构建上下文为仓库根（niceshoply/）：
#   docker build -f admin/Dockerfile --build-arg NEXT_PUBLIC_API_BASE_URL=http://<服务器IP或域名>:8080 -t niceshoply-admin .
# 可选：--build-arg NEXT_PUBLIC_MEDIA_MAX_BYTES=<字节>（前端媒体上传上限，默认 10485760 = 10 MiB，应与后端 MEDIA_MAX_BYTES 一致）。
FROM node:24-alpine AS build
ARG NPM_REGISTRY=https://registry.npmmirror.com
ARG NEXT_PUBLIC_API_BASE_URL=http://localhost:8080
ARG NEXT_PUBLIC_MEDIA_MAX_BYTES=10485760
WORKDIR /repo
ENV NEXT_TELEMETRY_DISABLED=1 \
    NEXT_PUBLIC_API_BASE_URL=${NEXT_PUBLIC_API_BASE_URL} \
    NEXT_PUBLIC_MEDIA_MAX_BYTES=${NEXT_PUBLIC_MEDIA_MAX_BYTES}
RUN npm install -g pnpm@12.21.0 --registry=${NPM_REGISTRY}
COPY pnpm-workspace.yaml pnpm-lock.yaml ./
COPY admin/package.json admin/package.json
COPY storefront/package.json storefront/package.json
RUN pnpm config set registry ${NPM_REGISTRY} && pnpm install --frozen-lockfile --filter @niceshoply/admin...
COPY admin ./admin
RUN pnpm --filter @niceshoply/admin build

FROM node:24-alpine AS runner
WORKDIR /app
ENV NODE_ENV=production HOSTNAME=0.0.0.0 PORT=3001 NEXT_TELEMETRY_DISABLED=1
RUN addgroup -S -g 10001 nodeapp && adduser -S -u 10001 -G nodeapp nodeapp
COPY --from=build --chown=nodeapp:nodeapp /repo/admin/.next/standalone /app
COPY --from=build --chown=nodeapp:nodeapp /repo/admin/.next/static /app/admin/.next/static
USER nodeapp
EXPOSE 3001
CMD ["node", "/app/admin/server.js"]
