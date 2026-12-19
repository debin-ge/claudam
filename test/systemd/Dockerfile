# Linux test environment (10 §6): Debian 13 with systemd as PID 1. The
# agent's units and rollback scripts are installed as the enroller does;
# PVE and the agent binary are placeholders. Built by systemd_test.go.
FROM debian:trixie-slim
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
 && apt-get install -y --no-install-recommends systemd systemd-sysv dbus openssh-server rpcbind util-linux procps \
 && rm -rf /var/lib/apt/lists/*
# Not needed in a container and slow or noisy at boot.
RUN systemctl mask getty.target console-getty.service systemd-logind.service systemd-firstboot.service \
      systemd-udevd.service systemd-udev-trigger.service systemd-networkd-wait-online.service
COPY agent/ /tmp/agent/
COPY install.list /tmp/install.list
RUN set -e; while read -r name path mode; do \
      mkdir -p "$(dirname "$path")"; install -m "$mode" "/tmp/agent/$name" "$path"; \
    done < /tmp/install.list; rm -rf /tmp/agent /tmp/install.list
COPY files/pve-cluster.service files/pve-firewall.service /etc/systemd/system/
COPY files/claudam-agent.service.d/ /etc/systemd/system/claudam-agent.service.d/
COPY files/claudam-agent-rollback.service.d/ /etc/systemd/system/claudam-agent-rollback.service.d/
COPY files/claudam-test-stamp files/claudam-test-snapshot files/claudam-test-onfailure /usr/local/sbin/
COPY files/pve-firewall /usr/sbin/pve-firewall
RUN chmod 0755 /usr/local/sbin/claudam-test-stamp /usr/local/sbin/claudam-test-snapshot /usr/local/sbin/claudam-test-onfailure /usr/sbin/pve-firewall \
 && mkdir -p /etc/pve /srv/pmxcfs /etc/claudam-agent /var/lib/claudam-agent/fw-tx \
 && systemctl enable pve-cluster.service pve-firewall.service claudam-fw-guard.service claudam-agent.service ssh.service
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
