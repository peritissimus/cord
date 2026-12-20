#!/usr/bin/env python3
"""Compare Cord builds on one attached Android device. Opens apps without tapping."""
import argparse
import json
import re
import statistics
import subprocess
import time
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack, contextmanager


def adb(*args):
    return subprocess.check_output(["adb", *args], text=True, timeout=15)


@contextmanager
def client(binary, number):
    proc = subprocess.Popen([binary, "mcp"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
    def request(method, params):
        msg = dict(jsonrpc="2.0", method=method, params=params)
        if not method.startswith("notifications/"):
            msg["id"] = 1
        print(json.dumps(msg), file=proc.stdin, flush=True)
        if "id" in msg:
            reply = json.loads(proc.stdout.readline())
            if "error" in reply:
                raise RuntimeError(reply["error"])
            result = reply["result"]
            if result.get("isError"):
                raise RuntimeError(result["content"][0]["text"])
            return result

    try:
        request("initialize", dict(protocolVersion="2025-06-18", capabilities={},
                                   clientInfo=dict(name=f"bench-{number}", version="1")))
        request("notifications/initialized", {})
        yield request
    finally:
        proc.stdin.close()
        proc.wait(timeout=15)


def sample(device):
    data = adb("-s", device, "shell", """head -1 /proc/stat
grep MemAvailable /proc/meminfo
cat /sys/class/power_supply/battery/current_now 2>/dev/null || echo unknown
dumpsys battery | grep -E 'USB powered:|level:|Charge counter:'""").splitlines()
    cpu = list(map(int, data[0].split()[1:9]))
    return (sum(cpu), cpu[3] + cpu[4], int(data[1].split()[1]), data[2], data[3:])


def benchmark_ui(args, active):
    """Measure observed actions and validate the package and controls on every reply."""
    initial = active()
    clients = []

    def check_apps():
        if active() != initial.union(args.packages[:len(clients)]):
            raise RuntimeError("foreground apps changed during benchmark")

    def timed(i, op="ui_tree", **kw):
        start = time.perf_counter()
        result = clients[i]("tools/call", dict(name=op, arguments=dict(session=f"bench-{i+1}", **kw)))
        elapsed = (time.perf_counter() - start) * 1000
        text = result["content"][0]["text"]
        tree = text[text.find("app: "):]
        if tree.splitlines()[0] != "app: " + args.packages[i] or not re.search(r"\(\d+,\d+\)", tree):
            raise RuntimeError(f"missing controls or wrong app in session {i+1} after {op}")
        return elapsed, tree

    def report(name, times, **extra):
        print(json.dumps(dict(operation=name, sessions=len(clients),
                              median_ms=round(statistics.median(times), 1),
                              samples_ms=[round(t, 1) for t in times], **extra)), flush=True)

    with ExitStack() as stack:
        for i, pkg in enumerate(args.packages):
            check_apps()
            clients.append(stack.enter_context(client(args.binary, i+1)))
            report("open_app", [timed(i, "open_app", app=pkg)[0]])
            time.sleep(1.4)
            check_apps()
            if i == 0:
                reads, swipes, followups = [], [], []
                for _ in range(6):
                    ms, previous = timed(0)
                    reads.append(ms)
                    time.sleep(0.3)
                report("ui_tree", reads)
                stable = changed = 0
                for direction in ("up", "down") * 2:
                    check_apps()
                    ms, observed = timed(0, "swipe", direction=direction)
                    swipes.append(ms)
                    time.sleep(0.25)
                    ms, fresh = timed(0)
                    followups.append(ms)
                    stable += observed == fresh
                    changed += previous != fresh
                    previous = fresh
                report("swipe", swipes, stable=stable, changed=changed)
                report("fresh_ui_tree", followups)
            elif i in (2, 4):
                batches = []
                for _ in range(3):
                    start = time.perf_counter()
                    with ThreadPoolExecutor(max_workers=i+1) as pool:
                        list(pool.map(timed, range(i+1)))
                    batches.append((time.perf_counter() - start) * 1000)
                    time.sleep(0.3)
                report("parallel_ui_tree", batches)
            check_apps()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary")
    parser.add_argument("packages", nargs=5, help="five distinct launcher packages in order")
    parser.add_argument("--seconds", type=int, default=15)
    parser.add_argument("--ui", action="store_true",
                        help="measure UI latency instead of resources, swiping only in Settings")
    args = parser.parse_args()
    devices = [line.split()[0] for line in adb("devices").splitlines() if line.endswith("\tdevice")]
    if len(devices) != 1 or len(set(args.packages)) != 5:
        parser.error("use one authorized phone and five distinct apps")
    sn = devices[0]
    def active():
        output = adb("-s", sn, "shell", "dumpsys activity activities | grep topResumedActivity= || true")
        return set(re.findall(r"\bu\d+\s+([\w.]+)/", output))

    if active().intersection(args.packages):
        parser.error("a benchmark app is already open")
    if args.ui:
        if args.packages[0] != "com.android.settings":
            parser.error("--ui requires com.android.settings first")
        return benchmark_ui(args, active)
    with ExitStack() as stack:
        for n in range(6):
            if n:
                request = stack.enter_context(client(args.binary, n))
                result = request("tools/call", dict(name="open_app", arguments=dict(
                    session=f"bench-{n}", app=args.packages[n-1], no_observe=True)))
                print(result["content"][-1]["text"], flush=True)
            if n not in (0, 1, 3, 5):
                continue
            time.sleep(4)
            def screen_state():
                return adb("-s",sn,"shell","cmd display get-displays | grep 'Display id 0:' | grep -oE 'state [A-Z]+' | head -1").strip()
            start_state = screen_state()
            samples = [sample(sn)]
            for _ in range(args.seconds):
                time.sleep(1)
                samples.append(sample(sn))
            first, last = samples[0], samples[-1]
            cpu = 100 * (1 - (last[1] - first[1]) / (last[0] - first[0]))
            mem = statistics.median(s[2] for s in samples) / 1024
            if n == 0:
                baseline = mem
            print(json.dumps(dict(sessions=n, cpu_pct=round(cpu, 2), available_MiB=round(mem),
                                  used_delta_MiB=round(baseline - mem),
                                  current_now=sorted({s[3] for s in samples}),
                                  battery_start=first[4], battery_end=last[4],
                                  primary_start=start_state, primary_end=screen_state(),
                                  resumed=len(active().intersection(args.packages)))), flush=True)


if __name__ == "__main__":
    main()
