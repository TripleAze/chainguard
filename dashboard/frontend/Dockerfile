# Chainguard Node publishes amd64 and arm64 variants. Buildx selects the
# target platform so npm installs the matching Next.js/SWC native packages.
FROM cgr.dev/chainguard/node:latest AS builder
WORKDIR /app

COPY --chown=node:node package*.json ./
RUN npm ci

COPY --chown=node:node . .
RUN npm run build

FROM cgr.dev/chainguard/node:latest AS runner
WORKDIR /app

# The standalone Next.js server needs Node but not npm or node-gyp. These
# globally installed tools bring tar@7.5.24 into the runtime image; keep them
# in the builder, and remove them from the final image.
USER root
RUN rm -rf \
    /usr/lib/node_modules/npm \
    /usr/lib/node_modules/node-gyp \
    /usr/bin/npm \
    /usr/bin/npx \
    /usr/bin/node-gyp

COPY --from=builder --chown=node:node /app/public ./public
COPY --from=builder --chown=node:node /app/.next/standalone ./
COPY --from=builder --chown=node:node /app/.next/static ./.next/static

ENV NODE_ENV=production HOSTNAME=0.0.0.0
EXPOSE 3000
USER node
CMD ["server.js"]
