"""SDN steps of the lab, through the nested PVE's HTTP API from the Mac, the way
the agent talks to PVE (JSON bodies, lock-token on every write, docs/04
section 4.2), with the agent's old identity cc-agent@pve!agent (guest/identity.sh;
the secret is kept in the cache directory by "lab.sh old-family").

  python3 -I sdn.py old-family [--ipam]   build the OLD family SDN (as on the real host)
  python3 -I sdn.py migrate [--rollback]  the SDN segment of proposals/rename-claudam.md 5.4
  python3 -I sdn.py ip-add VNET IP MAC     register an address in the VNet zone's IPAM
  python3 -I sdn.py reapply               lock and apply with no changes (one more node reload)
  python3 -I sdn.py dump                  zones, VNets, subnets (running and pending), ACL as JSON

old-family: simple zone cczone with no other options, VNets ccplat and gwout
(isolate-ports) with SNAT subnets, tenant VNets tn<id> with the cc: marker in
the alias and no subnet (docs/04 sections 4.3, 4.5; the agent's hostconfig and
tenant controllers). On the real host these were separate transactions; the
resulting config is the same. --ipam adds ipam=pve to the zone (open row of the
proposal's section 6).

migrate: one transaction. interfaces.new must be absent; lock; zone claudam with
cczone's options; for each VNet: delete its subnets, change the zone (and the
cc: marker in the alias to claudam:), recreate the subnets with the same
properties; ccplat is deleted and plat created instead; delete cczone; dry-run;
apply (or roll back with --rollback); wait for the node's reload.
"""
import json
import os
import ssl
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

LAB = os.environ.get("CLAUDAM_SDN_LAB", os.path.expanduser("~/Library/Caches/claudam-sdn-lab"))
PORT = os.environ.get("SDNLAB_API_PORT", "18006")
BASE = "https://127.0.0.1:%s/api2/json" % PORT
NODE = "pve01"
TENANTS = ("HqxNsP", "Upt65v", "dJjB9n")
OLD_ZONE, NEW_ZONE = "cczone", "claudam"
OLD_PLAT, NEW_PLAT = "ccplat", "plat"
SUBNET_KEYS = ("gateway", "snat", "dnszoneprefix", "dhcp-dns-server")
ZONE_META = ("zone", "digest", "pending", "state", "type")

# SDNLAB_TOKEN picks the token file in the cache's secrets/: "cc-agent-token"
# (the agent's old identity, what the real host has) or "api-token" (root@pam).
with open(os.path.join(LAB, "secrets", os.environ.get("SDNLAB_TOKEN", "cc-agent-token"))) as f:
    TOKEN = f.read().strip()
# The lab's PVE has a self-signed certificate and is only reachable on loopback.
CTX = ssl._create_unverified_context()


class APIError(Exception):
    pass


def call(method, path, params=None, quiet=False):
    params = params or {}
    url = BASE + path
    data = None
    headers = {"Authorization": "PVEAPIToken=" + TOKEN}
    if method in ("GET", "DELETE"):
        if params:
            url += "?" + urllib.parse.urlencode(params)
    else:
        data = json.dumps(params).encode()
        headers["Content-Type"] = "application/json"
    shown = {k: ("<token>" if k == "lock-token" else v) for k, v in params.items()}
    if not quiet:
        print("+ %s %s %s" % (method, path, json.dumps(shown, sort_keys=True) if shown else ""), flush=True)
    t0 = time.monotonic()
    req = urllib.request.Request(url, data=data, method=method, headers=headers)
    try:
        with urllib.request.urlopen(req, context=CTX, timeout=600) as r:
            body = r.read()
    except urllib.error.HTTPError as e:
        msg = "%d %s %s" % (e.code, e.reason, e.read().decode(errors="replace").strip())
        print("  FAILED after %.1f s: %s" % (time.monotonic() - t0, msg), flush=True)
        raise APIError(msg)
    if not quiet:
        print("  ok (%.1f s)" % (time.monotonic() - t0), flush=True)
    return json.loads(body).get("data")


def task_status(upid):
    return call("GET", "/nodes/%s/tasks/%s/status" % (NODE, urllib.parse.quote(upid, safe="")), quiet=True)


def wait_task(upid):
    while True:
        st = task_status(upid)
        if st["status"] == "stopped":
            return st.get("exitstatus")
        time.sleep(1)


def task_log(upid):
    for line in call("GET", "/nodes/%s/tasks/%s/log" % (NODE, urllib.parse.quote(upid, safe="")), {"limit": 500}, quiet=True):
        print("    " + line["t"])


def apply(token):
    """docs/04 section 4.2 steps 6 and 7."""
    since = int(time.time()) - 1  # PVE's clock is the Mac's (QEMU RTC); one second of slack
    t0 = time.monotonic()
    upid = call("PUT", "/cluster/sdn", {"lock-token": token, "release-lock": 1})
    print("  apply task %s (returned after %.1f s)" % (upid, time.monotonic() - t0))
    print("  reloadnetworkall: %s" % wait_task(upid))
    task_log(upid)
    reload = None
    for _ in range(120):
        tasks = call("GET", "/nodes/%s/tasks" % NODE, {"typefilter": "srvreload", "since": since}, quiet=True)
        if tasks:
            reload = tasks[0]["upid"]
            break
        time.sleep(1)
    if not reload:
        raise APIError("no srvreload task")
    print("  srvreload %s: %s" % (reload, wait_task(reload)))
    task_log(reload)
    print("  apply and reload took %.1f s" % (time.monotonic() - t0))


def old_family(ipam):
    token = call("POST", "/cluster/sdn/lock")
    try:
        zone = {"zone": OLD_ZONE, "type": "simple", "lock-token": token}
        if ipam:
            zone["ipam"] = "pve"
        call("POST", "/cluster/sdn/zones", zone)
        call("POST", "/cluster/sdn/vnets", {"vnet": OLD_PLAT, "zone": OLD_ZONE, "lock-token": token})
        call("POST", "/cluster/sdn/vnets", {"vnet": "gwout", "zone": OLD_ZONE, "isolate-ports": 1, "lock-token": token})
        for vnet, net in ((OLD_PLAT, "10.221.1"), ("gwout", "10.200.1")):
            call("POST", "/cluster/sdn/vnets/%s/subnets" % vnet,
                 {"subnet": net + ".0/24", "type": "subnet", "gateway": net + ".1", "snat": 1, "lock-token": token})
        for t in TENANTS:
            call("POST", "/cluster/sdn/vnets", {"vnet": "tn" + t, "zone": OLD_ZONE, "alias": "cc:tenant=" + t, "lock-token": token})
    except APIError:
        call("POST", "/cluster/sdn/rollback", {"lock-token": token, "release-lock": 1})
        raise
    apply(token)


def migrate(rollback):
    # Step 1 of docs/04 section 4.2 is a local check on the node; the agent
    # runs there. Here it is read over the lab's ssh by the caller (lab.sh).
    zone = call("GET", "/cluster/sdn/zones/" + OLD_ZONE, quiet=True)
    print("old zone: " + json.dumps(zone, sort_keys=True))
    vnets = [v for v in call("GET", "/cluster/sdn/vnets", quiet=True) if v.get("zone") == OLD_ZONE]
    print("old VNets: " + ", ".join(v["vnet"] for v in vnets))

    token = call("POST", "/cluster/sdn/lock")
    try:
        opts = {k: v for k, v in zone.items() if k not in ZONE_META}
        call("POST", "/cluster/sdn/zones", dict(opts, zone=NEW_ZONE, type=zone["type"], **{"lock-token": token}))
        for v in vnets:
            name = v["vnet"]
            subs = call("GET", "/cluster/sdn/vnets/%s/subnets" % name, quiet=True)
            for s in subs:
                if s.get("dhcp-range"):
                    raise APIError("subnet %s has dhcp-range; not handled here" % s["subnet"])
                call("DELETE", "/cluster/sdn/vnets/%s/subnets/%s" % (name, s["subnet"]), {"lock-token": token})
            alias = v.get("alias", "")
            new_alias = "claudam:" + alias[3:] if alias.startswith("cc:") else alias
            if name == OLD_PLAT:
                call("DELETE", "/cluster/sdn/vnets/" + name, {"lock-token": token})
                p = {"vnet": NEW_PLAT, "zone": NEW_ZONE, "lock-token": token}
                if v.get("isolate-ports"):
                    p["isolate-ports"] = 1
                if new_alias:
                    p["alias"] = new_alias
                call("POST", "/cluster/sdn/vnets", p)
                name = NEW_PLAT
            else:
                p = {"zone": NEW_ZONE, "lock-token": token}
                if new_alias != alias:
                    p["alias"] = new_alias
                call("PUT", "/cluster/sdn/vnets/" + name, p)
            for s in subs:
                p = {"subnet": s["cidr"], "type": "subnet", "lock-token": token}
                for k in SUBNET_KEYS:
                    if k in s:
                        p[k] = s[k]
                call("POST", "/cluster/sdn/vnets/%s/subnets" % name, p)
        call("DELETE", "/cluster/sdn/zones/" + OLD_ZONE, {"lock-token": token})

        dry = call("GET", "/cluster/sdn/dry-run", {"node": NODE})
        print("---- dry-run interfaces-diff")
        print(dry.get("interfaces-diff") or "(empty)")
        print("---- dry-run frr-diff")
        print(dry.get("frr-diff") or "(empty)")
        changed = [l for l in (dry.get("interfaces-diff") or "").splitlines()
                   if l[:1] in "+-" and not l.startswith(("+++", "---"))]
        hit = [l for l in changed if "vmbr0" in l[1:].split()]
        print("---- changed lines naming vmbr0 (docs/04 4.2 step 5 rejects these unless shell-equivalent pairs): %d" % len(hit))
        for l in hit:
            print("  " + l)
    except APIError:
        print("rolling back")
        call("POST", "/cluster/sdn/rollback", {"lock-token": token, "release-lock": 1})
        raise

    if rollback:
        call("POST", "/cluster/sdn/rollback", {"lock-token": token, "release-lock": 1})
        print("rolled back (--rollback)")
        return
    apply(token)


def main():
    args = sys.argv[1:]
    if not args:
        print(__doc__)
        sys.exit(2)
    try:
        if args[0] == "old-family":
            old_family("--ipam" in args)
        elif args[0] == "migrate":
            migrate("--rollback" in args)
        elif args[0] == "reapply":
            apply(call("POST", "/cluster/sdn/lock"))
        elif args[0] == "dump":
            out = {}
            for pending in (0, 1):
                key = "pending" if pending else "running"
                q = {"pending": 1} if pending else {}
                out[key] = {"zones": call("GET", "/cluster/sdn/zones", q, quiet=True),
                            "vnets": call("GET", "/cluster/sdn/vnets", q, quiet=True), "subnets": {}}
                for v in out[key]["vnets"]:
                    out[key]["subnets"][v["vnet"]] = call("GET", "/cluster/sdn/vnets/%s/subnets" % v["vnet"], q, quiet=True)
            out["acl"] = call("GET", "/access/acl", quiet=True)
            out["bridges"] = call("GET", "/nodes/%s/network" % NODE, {"type": "any_bridge"}, quiet=True)
            print(json.dumps(out, indent=1, sort_keys=True))
        elif args[0] == "ip-add":
            vnet, ip, mac = args[1:4]
            call("POST", "/cluster/sdn/vnets/%s/ips" % vnet, {"ip": ip, "mac": mac})
        else:
            print(__doc__)
            sys.exit(2)
    except APIError as e:
        print("error: %s" % e)
        sys.exit(1)


main()
