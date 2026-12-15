#!/usr/bin/env python3
"""Minimal Stratum v1 Scrypt CPU miner for tests (follows cpuminer's work
construction exactly). Not for real mining: it is slow on purpose-free CPU.

  python3 contrib/testminer.py -o 127.0.0.1:3334 -u <address>.rig1 [--duty 0.5] [--seconds 60]

--duty 0.5 hashes half of the time (a "slower" miner for PPLNS tests).
Prints one JSON line at the end: shares accepted/rejected, blocks.
"""
import argparse, hashlib, json, socket, struct, sys, threading, time

DIFF1 = 0xFFFF << 208


def sha256d(b):
    return hashlib.sha256(hashlib.sha256(b).digest()).digest()


def rev4(b):  # reverse the bytes of every 32-bit word
    return b"".join(b[i:i + 4][::-1] for i in range(0, len(b), 4))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("-o", required=True)
    ap.add_argument("-u", required=True)
    ap.add_argument("--duty", type=float, default=1.0)
    ap.add_argument("--seconds", type=float, default=60)
    ap.add_argument("--hps", type=float, default=150, help="hashes per second cap at full duty")
    a = ap.parse_args()
    host, port = a.o.replace("stratum+tcp://", "").rsplit(":", 1)
    s = socket.create_connection((host, int(port)))
    f = s.makefile("rwb")
    lock = threading.Lock()
    state = {"job": None, "diff": 0.01, "en1": b"", "en2len": 4, "ok": 0, "bad": 0, "blocks": 0, "auth": None}
    msgid = [10]

    def send(o):
        with lock:
            f.write((json.dumps(o) + "\n").encode())
            f.flush()

    def reader():
        for line in f:
            m = json.loads(line)
            if m.get("method") == "mining.notify":
                state["job"] = (m["params"], state["diff"])  # a job keeps the difficulty it was sent with
            elif m.get("method") == "mining.set_difficulty":
                state["diff"] = float(m["params"][0])
            elif m.get("id") == 1:
                r = m["result"]
                state["en1"], state["en2len"] = bytes.fromhex(r[1]), r[2]
            elif m.get("id") == 2:
                state["auth"] = m.get("result")
            elif isinstance(m.get("id"), int) and m["id"] >= 10:
                if m.get("result") is True:
                    state["ok"] += 1
                else:
                    state["bad"] += 1

    threading.Thread(target=reader, daemon=True).start()
    send({"id": 1, "method": "mining.subscribe", "params": ["testminer/1.0"]})
    send({"id": 2, "method": "mining.authorize", "params": [a.u, "x"]})
    t0 = time.time()
    while state["auth"] is None and time.time() - t0 < 10:
        time.sleep(0.05)
    if not state["auth"]:
        print(json.dumps({"error": "not authorized"}))
        sys.exit(1)
    en2 = 0
    end = time.time() + a.seconds
    while time.time() < end:
        job = state["job"]
        if not job:
            time.sleep(0.05)
            continue
        (jid, prevh, cb1, cb2, branch, ver, nbits, ntime, _clean), jdiff = job
        en2 += 1
        en2b = en2.to_bytes(state["en2len"], "big")
        cb = bytes.fromhex(cb1) + state["en1"] + en2b + bytes.fromhex(cb2)
        root = sha256d(cb)
        for br in branch:
            root = sha256d(root + bytes.fromhex(br))
        head = rev4(bytes.fromhex(ver)) + rev4(bytes.fromhex(prevh)) + root + rev4(bytes.fromhex(ntime)) + rev4(bytes.fromhex(nbits))
        target = DIFF1 * 65536 / jdiff
        gap = 1.0 / (a.hps * a.duty)
        n = 0
        while state["job"] is job and time.time() < end:
            time.sleep(gap)
            hdr = head + struct.pack(">I", n)
            h = hashlib.scrypt(hdr, salt=hdr, n=1024, r=1, p=1, dklen=32)
            if int.from_bytes(h, "little") <= target:
                msgid[0] += 1
                send({"id": msgid[0], "method": "mining.submit",
                      "params": [a.u, jid, en2b.hex(), ntime, struct.pack("<I", n).hex()]})
                bits = int(nbits, 16)
                btarget = (bits & 0xFFFFFF) << (8 * ((bits >> 24) - 3))
                if int.from_bytes(h, "little") <= btarget:
                    state["blocks"] += 1
            n += 1
            if n >= 1 << 32:
                break
    time.sleep(1)
    print(json.dumps({"worker": a.u, "accepted": state["ok"], "rejected": state["bad"], "blocks": state["blocks"]}))


if __name__ == "__main__":
    main()
