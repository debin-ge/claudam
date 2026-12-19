# A host enrolled before the rename to claudam, for the layout migration
# test (04 §15.5, M11-06): Debian 13 with systemd as PID 1, sshd for the
# control plane's key, perl with JSON::PP as on PVE, the old layout's units
# and scripts as the enroller installed them (testdata/legacy-layout), a
# fake agent program and a fake pvesh. Built by layout_test.go.
FROM debian:trixie-slim
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
 && apt-get install -y --no-install-recommends systemd systemd-sysv dbus openssh-server perl util-linux procps \
 && rm -rf /var/lib/apt/lists/*
RUN systemctl mask getty.target console-getty.service systemd-logind.service systemd-firstboot.service \
      systemd-udevd.service systemd-udev-trigger.service systemd-networkd-wait-online.service
COPY legacy/agent-rollback.sh legacy/fw-rollback.sh /usr/local/lib/cc-agent/
COPY legacy/cc-agent.service legacy/cc-agent-rollback.service legacy/cc-fw-guard.service /etc/systemd/system/
COPY pve-cluster.service /etc/systemd/system/
COPY fake-agent /usr/local/lib/fake/fake-agent
COPY pvesh.pl /usr/local/lib/fake/pvesh.pl
COPY pvesh /usr/bin/pvesh
COPY agent.yaml /etc/cc-agent/agent.yaml
# The old layout as an enrolled host has it; the token and the fake PVE's
# state are written by the test, which then enables cc-agent.service.
RUN chmod 0755 /usr/local/lib/cc-agent /usr/local/lib/cc-agent/agent-rollback.sh /usr/local/lib/cc-agent/fw-rollback.sh \
      /usr/local/lib/fake/fake-agent /usr/local/lib/fake/pvesh.pl /usr/bin/pvesh \
 && chmod 0644 /etc/systemd/system/cc-*.service \
 && chmod 0700 /etc/cc-agent && chmod 0600 /etc/cc-agent/agent.yaml \
 && mkdir -p -m 0700 /var/lib/cc-agent/fw-tx /var/lib/cc-agent/upgrade \
 && printf store-1 > /var/lib/cc-agent/agent.db \
 && mkdir -p /opt/cc-agent/releases/1.0.0 \
 && install -m 0755 /usr/local/lib/fake/fake-agent /opt/cc-agent/releases/1.0.0/cc-agent \
 && echo sig-1.0.0 > /opt/cc-agent/releases/1.0.0/cc-agent.sig \
 && ln -s /opt/cc-agent/releases/1.0.0 /opt/cc-agent/current \
 && ln -s /opt/cc-agent/releases/1.0.0 /opt/cc-agent/last-confirmed \
 && mkdir -p /etc/pve /srv/pmxcfs /var/lib/fakepve /root/.ssh && chmod 0700 /root/.ssh \
 && systemctl enable pve-cluster.service ssh.service cc-fw-guard.service
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
