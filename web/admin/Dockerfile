# syntax=docker/dockerfile:1
#
# The web admin (11 §2, §4.2, §7). The build context is web/admin/ only.
#
#   tools  Node and pnpm; `make web-check` runs every npm step in it with
#          only web/admin/ mounted, and without network after the install.
#   build  installs by the lockfile, then builds without network.
#   final  Caddy serving dist/ and passing /api/ to claudam-control; the
#          site is site.caddy, shared with deploy/host/Caddyfile.
#
# Images are pinned by digest (11 §4.2); see 08 §2.14 for the versions.

FROM node:26-alpine@sha256:df75aada7d777a1df91caffb68473c444bd6c9704280d878e6d66b4f638a58d3 AS tools
# pnpm fetches its native binary on the first run: do it here, not later
# in a container without network.
RUN npm install -g pnpm@12.29.0 && pnpm --version
ENV PNPM_CONFIG_STORE_DIR=/pnpm-store
WORKDIR /w

FROM tools AS build
COPY package.json pnpm-lock.yaml pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
COPY . .
ARG VERSION=dev
RUN --network=none CLAUDAM_VERSION=${VERSION} pnpm run build

FROM caddy:2-alpine@sha256:003a97808e781aa9f7e75cc2f43d34d461099031faf5e20faefb9f61126836f0
COPY Caddyfile site.caddy /etc/caddy/
COPY --from=build /w/dist /srv
USER 10002:10002
EXPOSE 8080
ENTRYPOINT ["caddy", "run", "--config", "/etc/caddy/Caddyfile", "--adapter", "caddyfile"]
