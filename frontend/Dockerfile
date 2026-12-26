FROM node:24-alpine AS build
WORKDIR /src/frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY internal/web/static /src/internal/web/static
COPY frontend/ ./
RUN --network=none npm run build

FROM nginx:stable-alpine
COPY --from=build /src/frontend/dist /srv/ui
COPY frontend/nginx.conf.template frontend/nginx-start.sh /etc/nginx/
USER 65532:65532
ENTRYPOINT ["/bin/sh", "/etc/nginx/nginx-start.sh"]
