# Background session benchmark

On a realme RMX3241 running Android 13, five native displays and their apps used about 418 MiB less available memory than the same workload with scrcpy. At five sessions, CPU usage was high for both backends. Start with one or two sessions for everyday use.

| Open apps | scrcpy memory delta | Native memory delta | scrcpy CPU | Native CPU |
|---:|---:|---:|---:|---:|
| 0 | 0 MiB | 0 MiB | 6.54% | 2.82% |
| 1 | 256 MiB | 99 MiB | 5.22% | 8.96% |
| 3 | 646 MiB | 380 MiB | 3.79% | 3.37% |
| 5 | 1,010 MiB | 592 MiB | 53.24% | 52.87% |

These are short whole-phone observations from a warm repeat run. The main screen reported off at the start and end of every measurement. Each app had its own MCP connection and resumed activity. The test opened Settings, Calculator, two clock apps and Compass in order, with no taps or manual previews. The last two apps and the display count changed together, so this run cannot isolate what drove CPU use. A preliminary run with different screen activity was excluded.

At each step the script waits four seconds, then samples at roughly one-second intervals for 15 intervals. Memory is the change in median `MemAvailable` from that backend’s baseline. CPU is the busy fraction across all cores from `/proc/stat`, excluding idle and I/O wait. Other processes and Android caching affect both measures. The USB-powered phone held at 100% with a fixed charge counter of 5,000,000. Neither battery drain nor battery savings could be measured.

## Repeat the comparison

Use one authorized phone. Replace the packages with five distinct launcher apps installed on the device. Avoid using the phone during a run. Launching a secondary app can shift keyboard focus. The script closes its temporary sessions on exit.

```sh
make daemon
for backend in scrcpy native; do
  CORD_DISPLAY_BACKEND="$backend" python3 scripts/bench-sessions.py build/cordd \
    com.android.settings com.coloros.calculator com.coloros.alarmclock \
    com.google.android.deskclock com.coloros.compass2
done
```

Check that `resumed` equals `sessions` and compare runs with the same main screen state. Raw battery readings are included in each JSON sample.

## UI latency on native displays

On 20 December 2026, we measured Cord over USB on the same realme RMX3241 running Android 13. Each app had its own MCP client and 720 × 1600 display. These are short runs on one device. The earlier 1.5 run used a separate harness with the same workload. Times include the MCP round trip and exclude client initialization.

| Operation | MCP 1.5 | MCP 1.6 |
|---|---:|---:|
| Open Settings and return controls | 4,413 ms | 2,334 ms |
| Repeated Settings read | 690 ms | 11 ms |
| Fresh read after a swipe | 674 ms | 186 ms |
| Swipe and return controls | 1,956 ms | 905 ms |
| Read three displays together | 2,252 ms | 128 ms |
| Read five displays together | 3,757 ms | 98 ms |

Launch is one observation. Other rows show medians. Six repeated reads 300 ms apart included cache hits and refreshes. Four alternating vertical swipes took 478–1,693 ms in 1.6. All four changed the screen and returned the same controls and coordinates as a fresh read 250 ms later. Scrolling back to the top took longer while the list settled.

Parallel times measure three rounds from the first request to the last reply, including any cache hits. All 9 reads at three displays and all 15 at five returned controls from the expected app. The small samples and cache timing can change the ordering of these medians.

To measure latency separately, use Settings first and four other installed apps. This mode scrolls only in the background Settings session. It checks the foreground apps between stages and prints timings and match counts without recording the contents of the screens.

```sh
make daemon
CORD_DISPLAY_BACKEND=native python3 scripts/bench-sessions.py --ui build/cordd \
  com.android.settings com.coloros.calculator com.coloros.alarmclock \
  com.google.android.deskclock com.coloros.compass2
```
