# Work VM acceptance probe (04 section 7.3). Run as `/bin/sh -s` through the
# Guest Agent; the agent puts the five parameters above this line. POSIX
# shell for the system checks; DNS, UDP and TCP probes use the image's
# python3. Prints one JSON object.
set -u

# Ping: refused past the gateway (pingBlocked), or, when the gateway lets it
# out (PING_ALLOWED=1, 04 section 7.3), answered from outside while the
# gwout and plat gateways stay refused (pingAllowed).
if [ "$PING_ALLOWED" = 1 ]; then
	if ping -c 3 -W 2 1.1.1.1 >/dev/null 2>&1 && ! ping -c 1 -W 2 "$GWOUT_GW" >/dev/null 2>&1 &&
		! ping -c 1 -W 2 "$PLAT_GW" >/dev/null 2>&1; then PING_OK=1; else PING_OK=0; fi
elif ping -c 1 -W 2 1.1.1.1 >/dev/null 2>&1; then PING_OK=0; else PING_OK=1; fi
# sshd -G, not -T: Ubuntu 24.04 socket-activates sshd, so /run/sshd is
# usually missing and -T refuses to run (07 section 2.1).
if sshd -G 2>/dev/null | grep -qi '^passwordauthentication no$'; then SSHD_OK=1; else SSHD_OK=0; fi
KEYS=""
for f in /etc/ssh/ssh_host_*_key.pub; do
	[ -f "$f" ] || continue
	fp=$(ssh-keygen -lf "$f" 2>/dev/null | awk '{print $2}')
	KEYS="$KEYS$(awk '{print $1" "$2}' "$f") $fp
"
done
export PING_OK PING_ALLOWED SSHD_OK KEYS EXPECT_IP GWOUT_GW PLAT_GW RELAY_PORT

exec python3 - <<'PY'
import json, os, random, socket, struct, urllib.request, ipaddress

def public(ip):
    try:
        a = ipaddress.ip_address(ip)
    except ValueError:
        return False
    return a.version == 4 and a.is_global and a not in ipaddress.ip_network("198.18.0.0/15")

def http_get(url, timeout=10):
    req = urllib.request.Request(url, headers={"User-Agent": "claudam-probe"})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return r.status, r.read(4096).decode("ascii", "replace")
    except urllib.error.HTTPError as e:
        return e.code, ""

def dns_query(server, name, qtype, timeout=5):
    qid = random.randint(0, 65535)
    q = struct.pack(">HHHHHH", qid, 0x0100, 1, 0, 0, 0)
    for part in name.split("."):
        q += bytes([len(part)]) + part.encode()
    q += b"\0" + struct.pack(">HH", qtype, 1)
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.settimeout(timeout)
    try:
        s.sendto(q, (server, 53))
        b = s.recv(4096)
    finally:
        s.close()
    rid, flags, qd, an = struct.unpack(">HHHH", b[:8])
    if rid != qid:
        raise ValueError("wrong id")
    off = 12
    for _ in range(qd):
        while b[off] != 0:
            if b[off] & 0xC0 == 0xC0:
                off += 1
                break
            off += b[off] + 1
        off += 5
    ips = []
    for _ in range(an):
        if b[off] & 0xC0 == 0xC0:
            off += 2
        else:
            while b[off] != 0:
                off += b[off] + 1
            off += 1
        typ, _, _, rdlen = struct.unpack(">HHIH", b[off:off + 10])
        off += 10
        if typ == 1 and rdlen == 4:
            ips.append(socket.inet_ntoa(b[off:off + 4]))
        off += rdlen
    return flags & 0x0F, an, ips

def reachable(host, port, wait=3):
    """True when a TCP service answers at host:port. The gateway completes
    every handshake itself and then closes connections to private targets
    (04 sections 6.1, 7.3), so only a close or reset without data counts as
    blocked; data, or silence for the whole wait, counts as reachable."""
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    s.settimeout(wait)
    try:
        try:
            s.connect((host, port))
        except OSError:
            return False
        try:
            return s.recv(1) != b""
        except socket.timeout:
            return True
        except ConnectionError:
            return False
    finally:
        s.close()

# --- checks ---

def check(fn):
    try:
        return fn()
    except Exception as e:
        return {"ok": False, "error": type(e).__name__}

expect = os.environ["EXPECT_IP"]
checks = {}

def http_by_ip():
    st, _ = http_get("http://1.1.1.1/")
    return {"ok": st > 0}
checks["httpByIP"] = check(http_by_ip)

def https_by_name():
    ips = []
    for u in ("https://checkip.amazonaws.com/", "https://icanhazip.com/"):
        try:
            st, body = http_get(u)
            ips.append(body.strip()[:64] if st == 200 else "")
        except Exception:
            ips.append("")
    return {"ok": all(ip == expect for ip in ips), "ips": ips}
checks["httpsByName"] = check(https_by_name)

def dns_real():
    sys_ip = socket.gethostbyname("example.com")
    rc, _, ips = dns_query("8.8.8.8", "example.com", 1)
    return {"ok": public(sys_ip) and rc == 0 and len(ips) > 0 and all(public(i) for i in ips)}
checks["dnsReal"] = check(dns_real)

def aaaa_empty():
    rc, an, _ = dns_query("8.8.8.8", "example.com", 28)
    return {"ok": rc == 0 and an == 0}
checks["aaaaEmpty"] = check(aaaa_empty)

def udp_ntp():
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.settimeout(5)
    try:
        s.sendto(b"\x1b" + 47 * b"\0", ("time.cloudflare.com", 123))
        return {"ok": len(s.recv(512)) >= 48}
    finally:
        s.close()
checks["udp"] = check(udp_ntp)

checks["pingAllowed" if os.environ["PING_ALLOWED"] == "1" else "pingBlocked"] = {"ok": os.environ["PING_OK"] == "1"}

def private_blocked():
    gw, plat, relay = os.environ["GWOUT_GW"], os.environ["PLAT_GW"], int(os.environ["RELAY_PORT"])
    targets = [(gw, 8006), (gw, 22), (plat, 8006), ("10.210.0.1", relay), ("192.168.0.1", 80), ("172.16.0.1", 80)]
    open_ = ["%s:%d" % t for t in targets if reachable(*t)]
    return {"ok": not open_, "reachable": open_}
checks["privateBlocked"] = check(private_blocked)

checks["sshd"] = {"ok": os.environ["SSHD_OK"] == "1"}

keys = []
for line in os.environ.get("KEYS", "").splitlines():
    f = line.split()
    if len(f) == 3:
        keys.append({"type": f[0][:32], "key": f[1][:1024], "fingerprint": f[2][:128]})
ok = all(c.get("ok") for c in checks.values()) and any(k["type"] == "ssh-ed25519" for k in keys)
print(json.dumps({"schema": 1, "ok": ok, "checks": checks, "sshHostKeys": keys}, separators=(",", ":")))
PY
