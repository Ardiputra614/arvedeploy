#!/usr/bin/env python3
"""Checks deploy/firewall/arvedeploy.nft with real connections.

Run as root in its own network namespace (security-test.sh does that):
  unshare -n python3 firewall_test.py RULES_FILE EXTRA_ALLOWED_PORT
"""
import fcntl
import os
import signal
import socket
import struct
import subprocess
import sys

APP_A, APP_B = 61500, 62500  # systemd dynamic users
PANEL, NGINX, POSTGRES = 990, 33, 110  # any fixed service users
signal.alarm(60)

rules, extra = sys.argv[1], int(sys.argv[2])
with open("/proc/sys/net/ipv4/ip_unprivileged_port_start", "w") as f:
    f.write("0")
fcntl.ioctl(socket.socket(), 0x8914, struct.pack("16sH14s", b"lo", 0x41, b""))  # lo up
for _ in range(2):  # loading twice must work: updates reload the file
    subprocess.run(["nft", "-f", rules], check=True)

children, failures = [], 0


def become(uid):
    if uid:
        os.setgid(uid)
        os.setuid(uid)


def serve(uid, port):
    r, w = os.pipe()
    pid = os.fork()
    if pid == 0:
        signal.alarm(55)
        become(uid)
        s = socket.socket()
        s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        s.bind(("0.0.0.0", port))
        s.listen()
        os.write(w, b"x")
        while True:
            c, _ = s.accept()
            try:
                c.sendall(b"open")
                c.close()
            except OSError:
                pass
    os.read(r, 1)
    children.append(pid)


def connect(uid, port, source_port=0, timeout=5):
    r, w = os.pipe()
    pid = os.fork()
    if pid == 0:
        become(uid)
        s = socket.socket()
        s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        s.settimeout(timeout)
        try:
            if source_port:
                s.bind(("0.0.0.0", source_port))
            s.connect(("127.0.0.1", port))
            result = s.recv(9)
        except TimeoutError:
            result = b"timeout"
        except OSError:
            result = b"refused"
        os.write(w, result)
        os._exit(0)
    os.waitpid(pid, 0)
    return os.read(r, 99).decode()


def check(name, got, want):
    global failures
    failures += got != want
    print(f"{'ok  ' if got == want else 'FAIL'} {name}: {got}")


def udp(uid):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.bind(("127.0.0.1", 9999))
    s.settimeout(1)
    pid = os.fork()
    if pid == 0:
        become(uid)
        try:
            socket.socket(socket.AF_INET, socket.SOCK_DGRAM).sendto(b"a", ("127.0.0.1", 9999))
        except OSError:
            pass
        os._exit(0)
    os.waitpid(pid, 0)
    try:
        s.recv(9)
        return "open"
    except TimeoutError:
        return "refused"
    finally:
        s.close()


for uid, port in ((PANEL, 8080), (0, 22), (APP_A, 30001), (APP_B, 30002), (APP_A, 2019), (0, 9100),
                  (POSTGRES, 5432), (NGINX, 443), (PANEL, extra)):
    serve(uid, port)

check("app to the panel API", connect(APP_A, 8080), "refused")
check("app to SSH", connect(APP_A, 22), "refused")
check("app to another app", connect(APP_B, 30001), "refused")
check("app to an unknown local service", connect(APP_A, 9100), "refused")
check("app to a closed port", connect(APP_A, 4444), "refused")
check("app to its own port", connect(APP_A, 30001), "open")
check("app to its own admin port", connect(APP_A, 2019), "open")
check("app to PostgreSQL", connect(APP_A, 5432), "open")
check("app to nginx", connect(APP_A, 443), "open")
check("app to an allowed port", connect(APP_A, extra), "open")
check("nginx to an app", connect(NGINX, 30001), "open")
check("panel to an app", connect(PANEL, 30002), "open")
check("nginx to the panel API", connect(NGINX, 8080), "open")
check("blocked app, fixed source port", connect(APP_B, 30001, 45000, 0.5), "timeout")
check("nginx on that same port pair", connect(NGINX, 30001, 45000), "open")
check("app UDP to a local service", udp(APP_A), "refused")
check("other UDP", udp(PANEL), "open")

for pid in children:
    os.kill(pid, signal.SIGKILL)
sys.exit(1 if failures else 0)
