# syntax=docker/dockerfile:1
#
# The web image: the web admin (11 §2, §4.2, §7) and the user portal
# (12 §8), each built on its own. The build context is web/ only.
#
#   tools   Node and pnpm; `make web-check` and `make tenant-check` run every
#           npm step in it with only their own directory mounted, and without
#           network after the install.
#   admin   installs web/admin by its lockfile, then builds without network.
#   tenant  the same for web/tenant.
#   final   Caddy with both, one port each; the sites are in site.caddy,
#           shared with deploy/host/.
#
# Images are pinned by digest (11 §4.2); see 08 §2.14 for the versions.

FROM node:26-alpine@sha256:df75aada7d777a1df91caffb68473c444bd6c9704280d878e6d66b4f638a58d3 AS tools
# pnpm fetches its native binary on the first run: do it here, not later
# in a container without network.
RUN npm install -g pnpm@12.29.0 && pnpm --version
ENV PNPM_CONFIG_STORE_DIR=/pnpm-store
WORKDIR /w

FROM tools AS admin
COPY admin/package.json admin/pnpm-lock.yaml admin/pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
COPY admin/ .
ARG VERSION=dev
RUN --network=none CLAUDAM_VERSION=${VERSION} pnpm run build

FROM tools AS tenant
COPY tenant/package.json tenant/pnpm-lock.yaml tenant/pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
COPY tenant/ .
RUN --network=none pnpm run build

# Only the pages: deploy/release/package.sh takes them from here.
FROM scratch AS pages
COPY --from=admin /w/dist /web
COPY --from=tenant /w/dist /portal

FROM caddy:2-alpine@sha256:003a97808e781aa9f7e75cc2f43d34d461099031faf5e20faefb9f61126836f0
COPY Caddyfile site.caddy /etc/caddy/
COPY --from=pages /web /srv/admin
COPY --from=pages /portal /srv/portal
USER 10002:10002
EXPOSE 8080 8081
ENTRYPOINT ["caddy", "run", "--config", "/etc/caddy/Caddyfile", "--adapter", "caddyfile"]
