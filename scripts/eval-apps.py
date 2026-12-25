#!/usr/bin/env python3
"""Run small read-only tasks in real apps and record the time and result.

Each task is one script, as an agent would send it. Tasks use hidden displays,
or the main screen with --main. They open links and scroll, and never post,
buy, install or change a setting. Searches can appear in the account history.
"""
import argparse
import json
import re
import statistics
import subprocess
import sys
import time
from pathlib import Path

sys.dont_write_bytecode = True
from importlib import util

ROOT = Path(__file__).resolve().parent.parent
spec = util.spec_from_file_location("bench", ROOT / "scripts/bench-sessions.py")
bench = util.module_from_spec(spec)
spec.loader.exec_module(bench)

# name, package, script after the app opens, pattern the result must match
TASKS = [
    ("song-length", "com.google.android.youtube", """
        a.open("https://www.youtube.com/results?search_query=bairi+piya+devdas"); a.waitFor("views", {timeout:10});
        return a.snapshot().elements.map(e => e.label).find(l => /bairi piya/i.test(l) && /minutes?/.test(l))""",
     r"(?i)bairi piya.*\d+ minutes?"),
    ("place-rating", "com.google.android.apps.maps", """
        a.open("https://www.google.com/maps/search/?api=1&query=Gateway+of+India+Mumbai");
        for (let i = 0; i < 20 && !a.exists("stars ("); i++)
          if (a.exists("Maps is now faster")) a.find("Close", {index:0}).tap(); else a.snapshot({fresh:true});
        a.waitFor("stars (", {timeout:10});
        return a.snapshot().elements.map(e => e.label).find(l => /stars \\(/.test(l))""",
     r"^\d\.\d stars \([\d,]+\)"),
    ("store-rating", "com.android.vending", """
        a.open("market://search?q=vlc&c=apps"); a.waitFor("Install", {timeout:10});
        // An ad for another app comes first, with its own rating. In landscape it fills the screen.
        for (let i = 0; i < 6; i++) {
          const s = a.snapshot({fresh:true}).elements.map(e => e.label), at = s.findIndex(l => l.startsWith("VLC for Android\\n"));
          const rating = at < 0 ? "" : s.slice(at, at + 6).find(l => l.startsWith("Average rating"));
          if (rating) return rating;
          a.swipe("up");
        }
        return "no result" """,
     r"^Average rating \d\.\d stars"),
    ("profile-posts", "com.twitter.android", """
        a.open("https://x.com/mitchellh"); a.waitFor("Joined", {timeout:10}); a.swipe("up"); a.waitFor("K posts", {timeout:5});
        return a.snapshot().elements.map(e => e.label).find(l => /^[\\d.,]+K posts$/.test(l))""",
     r"^[\d.,]+K posts$"),
    ("android-version", "com.android.settings", """
        a.scrollTo("About device").tap({expect:"Android version"});
        const s = a.snapshot().elements.map(e => e.label); return s[s.indexOf("Android version") + 1]""",
     r"^\d+$"),
    ("flick-game", "org.secuso.privacyfriendly2048", """
        for (let i = 0; i < 20 && !a.exists("Points") && !a.exists("CONTINUE GAME"); i++) a.snapshot({fresh:true});
        if (!a.exists("Points")) a.find("CONTINUE GAME").tap({expect:"Points"});
        const board = () => JSON.stringify(a.snapshot({fresh:true}).elements.filter(e => /^\\d+$/.test(e.label)).map(e => [e.label, e.x, e.y]));
        const before = board(); let moved = false;
        for (const d of ["left", "up", "right"]) { a.flick(d); for (let i = 0; i < 8 && !moved; i++) moved = board() !== before; if (moved) break }
        return moved ? "moved" : "stuck" """,
     r"^moved$"),
]


def run(request, task, session):
    name, app, code, pattern = task
    options = json.dumps({"session": session} if session else {})
    script = f"await (async () => {{ const a = cord.app({json.dumps(app)}, {options}); try {{ {code} }} finally {{ {'a.close()' if session else ''} }} }})()"
    start = time.monotonic()
    try:
        result = request("tools/call", dict(name="js", arguments=dict(code=script, timeout_ms=40000)))
        value = result["content"][0]["text"].strip()
        status = "pass" if re.search(pattern, value) else "FAIL"
    except RuntimeError as error:
        value = str(error)
        status = "skip" if "already open on display" in value or "screen reader" in value else "FAIL"
    return status, time.monotonic() - start, value


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", nargs="?", default=str(ROOT / "build/cordd"))
    parser.add_argument("--main", action="store_true", help="use the main screen, to watch")
    parser.add_argument("--runs", type=int, default=1)
    parser.add_argument("--only", help="comma-separated task names")
    args = parser.parse_args()
    names = [t[0] for t in TASKS]
    only = args.only.split(",") if args.only else names
    if unknown := set(only) - set(names):
        parser.error(f"unknown tasks {sorted(unknown)}, choose from {names}")

    log = ROOT / "build/evals.jsonl"
    past = [json.loads(line) for line in log.read_text().splitlines()] if log.exists() else []
    failed = False
    for turn in range(args.runs):
        with bench.client(args.binary, "eval") as request:
            for task in (t for t in TASKS if t[0] in only):
                subprocess.run(["adb", "shell", "input", "keyevent", "KEYCODE_WAKEUP"], check=True, timeout=10)
                status, seconds, value = run(request, task, None if args.main else f"eval-{task[0]}"[:31])
                old = [p["seconds"] for p in past if p["task"] == task[0] and p["status"] == "pass" and p["main"] == args.main]
                usual = f"usual {statistics.median(old):.1f}s" if old else "first pass" if status == "pass" else ""
                print(f"{status:4} {task[0]:16} {seconds:5.1f}s  {usual:12} {' '.join(value.split())[:110]}", flush=True)
                failed |= status == "FAIL"
                row = dict(time=int(time.time()), task=task[0], status=status, seconds=round(seconds, 2), main=args.main)
                with log.open("a") as f:
                    f.write(json.dumps(row) + "\n")
    sys.exit(failed)


if __name__ == "__main__":
    main()
