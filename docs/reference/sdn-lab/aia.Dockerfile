# proxmox-auto-install-assistant in an amd64 Debian 13 container (it is only in
# the Proxmox repository). lab.sh copies the keyring next to this file first;
# its sha256 is checked against the PVE wiki in "lab.sh fetch".
FROM debian:trixie
COPY proxmox-archive-keyring.gpg /usr/share/keyrings/proxmox-archive-keyring.gpg
RUN printf 'Types: deb\nURIs: http://download.proxmox.com/debian/pve\nSuites: trixie\nComponents: pve-no-subscription\nSigned-By: /usr/share/keyrings/proxmox-archive-keyring.gpg\n' >/etc/apt/sources.list.d/pve.sources \
 && apt-get update -qq \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends proxmox-auto-install-assistant xorriso ca-certificates >/dev/null \
 && dpkg-query -W proxmox-auto-install-assistant xorriso
