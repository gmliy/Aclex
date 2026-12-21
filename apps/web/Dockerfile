FROM node:20.18.0-alpine3.20 AS deps
WORKDIR /app
COPY apps/web/package.json apps/web/package-lock.json* ./
RUN npm ci || npm install --no-audit --no-fund

FROM node:20.18.0-alpine3.20 AS builder
WORKDIR /app
ARG NEXT_PUBLIC_API_URL=http://localhost:8080
ARG API_INTERNAL_URL=http://api:8080
ENV NEXT_PUBLIC_API_URL=${NEXT_PUBLIC_API_URL}
ENV API_INTERNAL_URL=${API_INTERNAL_URL}
COPY --from=deps /app/node_modules ./node_modules
COPY apps/web/ ./
RUN apk add --no-cache python3 py3-pillow \
 && python3 scripts/generate-icons.py
RUN npm run build

FROM node:20.18.0-alpine3.20 AS runner
WORKDIR /app
ENV NODE_ENV=production
ENV HOSTNAME="0.0.0.0"
ENV PORT=3000
RUN addgroup -S -g 10001 aclex && adduser -S -G aclex -u 10001 aclex
COPY --from=builder --chown=aclex:aclex /app/.next/standalone ./
COPY --from=builder --chown=aclex:aclex /app/.next/static ./.next/static
COPY --from=builder --chown=aclex:aclex /app/public ./public
USER aclex
EXPOSE 3000
HEALTHCHECK --interval=20s --timeout=5s --retries=5 CMD wget -qO- http://127.0.0.1:3000/ || exit 1
CMD ["node", "server.js"]
