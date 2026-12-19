import subprocess, os, time, sys, socket
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from qga import QGA
Q = '/sessions/practical-great-carson94ae0d/q'; LAB = Q + '/lab'
ENV = dict(os.environ, LD_LIBRARY_PATH=f'{Q}/root/usr/lib/aarch64-linux-gnu:{Q}/root/lib/aarch64-linux-gnu',
           QEMU_MODULE_DIR=f'{Q}/root/usr/lib/aarch64-linux-gnu/qemu')
QEMU = f'{Q}/root/usr/bin/qemu-system-x86_64'; QIMG = f'{Q}/root/usr/bin/qemu-img'
SB_ARM = f'{Q}/sb/sing-box-1.14.8-linux-arm64/sing-box'
LINK = 37001
procs = []

def sh(cmd, **kw):
    return subprocess.run(cmd, shell=True, env=ENV, cwd=LAB, capture_output=True, text=True, **kw)

def qemu(name, disk, mem, nets):
    for ext in ('qga', 'ser', 'mon', 'pid'):
        try: os.unlink(f'{LAB}/{name}.{ext}')
        except FileNotFoundError: pass
    args = [QEMU, '-L', f'{Q}/root/usr/share/qemu', '-L', f'{Q}/root/usr/share/seabios', '-L', f'{Q}/root/usr/lib/ipxe/qemu',
            '-machine', 'pc', '-accel', 'tcg,thread=single', '-cpu', 'max', '-smp', '1', '-m', str(mem),
            '-drive', f'if=none,id=d0,file={disk},format=qcow2,discard=unmap', '-device', 'virtio-scsi-pci,id=scsi0',
            '-device', 'scsi-hd,drive=d0,bus=scsi0.0'] + nets + [
            '-chardev', f'socket,path={name}.qga,server=on,wait=off,id=qga0', '-device', 'virtio-serial-pci',
            '-device', 'virtserialport,chardev=qga0,name=org.qemu.guest_agent.0',
            '-chardev', f'socket,id=ser0,path={name}.ser,server=on,wait=off,logfile={name}.console.log,logappend=on',
            '-serial', 'chardev:ser0', '-display', 'none', '-monitor', f'unix:{name}.mon,server=on,wait=off',
            '-daemonize', '-pidfile', f'{name}.pid']
    r = subprocess.run(args, env=ENV, cwd=LAB, capture_output=True, text=True)
    if r.returncode != 0: raise RuntimeError(r.stderr)
    return QGA(f'{LAB}/{name}.qga', timeout=5)

GW_NETS = ['-netdev', 'user,id=n0,net=10.0.2.0/24', '-device', 'virtio-net-pci,netdev=n0,mac=52:54:00:12:34:56,romfile=',
           '-netdev', f'socket,id=n1,listen=127.0.0.1:{LINK}', '-device', 'virtio-net-pci,netdev=n1,mac=52:54:00:12:34:57,romfile=']
WORK_NETS = ['-netdev', f'socket,id=n0,connect=127.0.0.1:{LINK}', '-device', 'virtio-net-pci,netdev=n0,mac=52:54:00:aa:bb:01,romfile=']

def stop(name, q=None):
    try:
        s = socket.socket(socket.AF_UNIX); s.settimeout(3); s.connect(f'{LAB}/{name}.qga')
        s.sendall(b'{"execute":"guest-shutdown","arguments":{"mode":"powerdown"}}\n'); s.close()
    except Exception: pass
    pidf = f'{LAB}/{name}.pid'
    for _ in range(45):
        try:
            pid = int(open(pidf).read()); os.kill(pid, 0)
        except Exception: return
        time.sleep(1)
    try: os.kill(int(open(pidf).read()), 9)
    except Exception: pass

def run(q, script, timeout=300, stdin=None, show=True, tag=''):
    rc, out, err = q.sh(script, timeout=timeout, stdin=stdin)
    if show:
        txt = (out + (('\n[stderr] ' + err) if err.strip() else '')).rstrip()
        print(f'--- {tag} rc={rc}\n{txt}' if tag else txt, flush=True)
    return rc, out, err

def put(q, path, content, mode='644'):
    rc, out, err = q.sh(f'mkdir -p $(dirname {path}) && cat > {path} && chmod {mode} {path}', stdin=content)
    if rc != 0: raise RuntimeError(f'put {path}: {err}')

def bg(cmd, log):
    p = subprocess.Popen(cmd, shell=True, env=ENV, cwd=LAB, stdout=open(f'{LAB}/{log}', 'w'), stderr=subprocess.STDOUT)
    procs.append(p); return p

def cleanup():
    for p in procs:
        try: p.terminate()
        except Exception: pass

def upstream(password):
    cfg = '''{"log":{"level":"warn"},
 "inbounds":[{"type":"socks","tag":"in","listen":"0.0.0.0","listen_port":31080,"users":[{"username":"labuser","password":"%s"}]}],
 "outbounds":[{"type":"direct","tag":"direct"}],
 "route":{"rules":[{"ip_cidr":["203.0.113.0/24"],"action":"route-options","override_address":"127.0.0.1","override_port":39000}]}}''' % password
    open(f'{LAB}/upstream.json', 'w').write(cfg)
    return bg(f'{SB_ARM} run -c upstream.json', 'upstream.log')
