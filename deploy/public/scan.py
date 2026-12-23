"""Generic part of deploy/public/check.sh: globally routable IPv4
addresses and e-mail addresses that are not known placeholders."""
import ipaddress
import re
import sys

# Public addresses the repository uses on purpose: test proxies (1.2.3.0/24
# and neighbours), public resolvers and NTP, example.com, Cloudflare.
ALLOWED_NETS = [ipaddress.ip_network(n) for n in (
    "1.2.3.0/24", "1.2.4.0/24", "1.2.5.0/24", "1.2.6.0/24", "1.2.7.0/24",
    "1.1.1.1/32", "1.0.0.1/32", "8.8.8.8/32", "8.8.4.4/32", "9.9.9.9/32",
    "104.16.0.0/13", "162.159.0.0/16", "93.184.215.14/32", "192.88.99.0/24",
)]
ALLOWED_MAIL = re.compile(
    r"@(example\.(com|net|org)|[a-z0-9-]+\.example|users\.noreply\.github\.com|"
    r"anthropic\.com|openssh\.com|github\.com|pve|pam)$", re.I)
# Cloudflare's published ranges (09 §15); mail addresses are still checked.
ADDRESSES_OK = {"deploy/host/cloudflare-ips.caddy"}
NOT_TLD = {"service", "socket", "timer", "target", "mount", "path", "slice"}
IP = re.compile(rb"(?<![\d.])(\d{1,3}(?:\.\d{1,3}){3})(?![\d.])")
MAIL = re.compile(rb"[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*")

bad = 0
for path in sys.argv[1:]:
    if path.endswith("pnpm-lock.yaml"):
        continue
    try:
        data = open(path, "rb").read()
    except OSError:
        continue
    if b"\0" in data[:8192]:
        continue
    for n, line in enumerate(data.splitlines(), 1):
        for m in IP.finditer(line):
            try:
                a = ipaddress.ip_address(m.group(1).decode())
            except ValueError:
                continue
            if path not in ADDRESSES_OK and a.is_global and not a.is_multicast and not any(a in net for net in ALLOWED_NETS):
                print(f"{path}:{n}: public address {a}")
                bad = 1
        for m in MAIL.finditer(line):
            s = m.group(0).decode(errors="replace")
            labels = s.split("@", 1)[1].split(".")
            # user@IP (ssh targets), pkg@1.2.3, unit@x.service and
            # unit@x.service.d (a drop-in directory) are not mail.
            if len(labels) < 2 or not labels[-1].isalpha() or len(labels[-1]) < 2 or labels[-1] in NOT_TLD:
                continue
            if not ALLOWED_MAIL.search(s):
                print(f"{path}:{n}: e-mail address {s}")
                bad = 1
sys.exit(bad)
