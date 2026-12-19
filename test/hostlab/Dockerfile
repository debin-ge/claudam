# The host of test/hostlab (06 M12): Debian 13 with systemd as PID 1 and
# sshd, like the PVE host's base system; no PVE. postgresql-17 and its
# dependencies are downloaded into apt's cache here so that each lab
# container installs them quickly, still through apt-get. Built by
# hostlab_test.go.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
ENV DEBIAN_FRONTEND=noninteractive
RUN rm -f /etc/apt/apt.conf.d/docker-clean \
 && apt-get update \
 && apt-get install -y --no-install-recommends systemd systemd-sysv dbus openssh-server ca-certificates curl \
      openssl iproute2 procps iptables less util-linux \
 && apt-get install -y --no-install-recommends --download-only postgresql-17
# Not needed in a container and slow or noisy at boot.
RUN systemctl mask getty.target console-getty.service systemd-logind.service systemd-firstboot.service \
      systemd-udevd.service systemd-udev-trigger.service systemd-networkd-wait-online.service \
      systemd-modules-load.service
# One host key, so its fingerprint is the one the deployer pins.
RUN rm -f /etc/ssh/ssh_host_*key* && ssh-keygen -q -t ed25519 -N '' -f /etc/ssh/ssh_host_ed25519_key \
 && printf 'HostKey /etc/ssh/ssh_host_ed25519_key\nPasswordAuthentication no\n' >/etc/ssh/sshd_config.d/hostlab.conf \
 && install -d -m 700 /root/.ssh
# Fault injection (hostlab_test.go): wrappers ahead of the real commands
# in PATH, each failing once while its flag file exists in /run/hostlab.
COPY files/apt-get files/systemctl files/useradd /usr/local/sbin/
COPY files/psql files/timedatectl files/hostlab-sampler /usr/local/bin/
COPY files/claudam-agent.service files/hostlab-run.service /etc/systemd/system/
RUN chmod 0755 /usr/local/sbin/apt-get /usr/local/sbin/systemctl /usr/local/sbin/useradd /usr/local/bin/psql /usr/local/bin/timedatectl /usr/local/bin/hostlab-sampler \
 && systemctl enable ssh.service claudam-agent.service hostlab-run.service
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
