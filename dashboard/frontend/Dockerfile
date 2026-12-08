# Chainguard Node publishes amd64 and arm64 variants. Buildx selects the
# target platform so npm installs the matching Next.js/SWC native packages.
FROM cgr.dev/chainguard/node:latest AS builder
WORKDIR /app

ARG NEXT_PUBLIC_API_URL
ENV NEXT_PUBLIC_API_URL=${NEXT_PUBLIC_API_URL}

COPY --chown=node:node package*.json ./
RUN npm ci

COPY --chown=node:node . .
RUN npm run build

FROM cgr.dev/chainguard/node:latest AS runner
WORKDIR /app

COPY --from=builder --chown=node:node /app/public ./public
COPY --from=builder --chown=node:node /app/.next/standalone ./
COPY --from=builder --chown=node:node /app/.next/static ./.next/static

ENV NODE_ENV=production
EXPOSE 3000
CMD ["node", "server.js"]
