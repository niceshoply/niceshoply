# storefront 镜像（Next.js standalone 输出）。构建上下文为仓库根（niceshoply/）：
#   docker build -f storefront/Dockerfile --build-arg NEXT_PUBLIC_API_BASE_URL=http://<服务器IP或域名>:8080 -t niceshoply-storefront .
FROM node:24-alpine AS build
ARG NPM_REGISTRY=https://registry.npmmirror.com
ARG NEXT_PUBLIC_API_BASE_URL=http://localhost:8080
WORKDIR /repo
ENV NEXT_TELEMETRY_DISABLED=1 \
    NEXT_PUBLIC_API_BASE_URL=${NEXT_PUBLIC_API_BASE_URL}
RUN npm install -g pnpm@12.21.0 --registry=${NPM_REGISTRY}
COPY pnpm-workspace.yaml pnpm-lock.yaml ./
COPY admin/package.json admin/package.json
COPY storefront/package.json storefront/package.json
RUN pnpm config set registry ${NPM_REGISTRY} && pnpm install --frozen-lockfile --filter @niceshoply/storefront...
COPY storefront ./storefront
RUN pnpm --filter @niceshoply/storefront build

FROM node:24-alpine AS runner
WORKDIR /app
ENV NODE_ENV=production HOSTNAME=0.0.0.0 PORT=3000 NEXT_TELEMETRY_DISABLED=1
RUN addgroup -S -g 10001 nodeapp && adduser -S -u 10001 -G nodeapp nodeapp
COPY --from=build --chown=nodeapp:nodeapp /repo/storefront/.next/standalone /app
COPY --from=build --chown=nodeapp:nodeapp /repo/storefront/.next/static /app/storefront/.next/static
USER nodeapp
EXPOSE 3000
CMD ["node", "/app/storefront/server.js"]
