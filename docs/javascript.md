# Cord JavaScript

Build with `make daemon`, point the MCP client at `build/cordd mcp` and reconnect. Look for `js` in the tool list. Each call runs one script in a separate interpreter process shared by that connection's calls. Use the last expression or `console.log` for output.

## Try an edit

With Settings closed elsewhere, pass this as the `code` argument to `js`. The resource IDs below are from the test phone. Check `s.snapshot()` for your device.

```js
const s = await cord.app("settings", {session: "demo"})
const search = s.find("animated_hint", {exact: true})
search.read()
```

In the next call, use the saved reference to open Search. Wait for the input, change one word and inspect the result.

```js
await search.tap()
s.waitFor("search_src_text")
s.editor.fill("screen brightness")
s.editor.replace("brightness", "timeout")
s.editor.moveToEnd()
s.editor.read()
```

The result includes `text`, `start` and `end`. To restore the previous value, call `s.editor.undo()`. Clean up with `s.editor.clear()` and `s.close()`. If the interpreter resets, use the standalone `close_session` tool with session `demo`.

## Displays and references

- `cord.app(name, options)` launches a package or alias. `cord.current(name, options)` checks the app already on that display. Both return a handle. Omit options for the main display. A named `session` selects a hidden display. With `{background:true}`, Cord derives a name from the package. Read it from `s.session`.
- Handles use the default phone. For another, add its key as `phone` to the options. Run `cordd phones` for the keys. Read the key from `s.phone`. A handle stays on its phone.
- One script can use multiple displays, with one app per display. Device calls run in order. Independent MCP clients can operate different displays concurrently. Background actions can change keyboard focus. Never retry failed background actions on the main display.
- `s.snapshot()` returns the package, session and visible elements. Cord reuses the Android tree for up to 750 ms and invalidates it on accessibility events. Use `s.snapshot({fresh:true})` to bypass the cache. `s.screenshot()` attaches an image to the MCP response. Pass `{size:600}` for a smaller one.
- `s.find(query, {exact, index, timeout})` matches a label or resource ID, ignoring case. It waits up to five seconds by default, with a 30-second maximum. Specify a zero-based index for ambiguous matches. Use `s.exists(query)` for a single check or `s.waitFor(query, {gone:true})` to wait for disappearance.
- `s.ref(row.ref)` and `s.find(...)` return objects with `read()` and `tap()`. References belong to the handle. A tap refreshes the Android node and checks the window, app and node identity before requesting the accessible click action. A missing or ambiguous reference stops the operation. Inspect a fresh snapshot before choosing a new target. Apps can reuse nodes with identical labels, so review consequential actions.
- `element.tap({expect: "text", timeout})` waits for a label or ID that the tap should bring up. Add `gone: true` for one that should disappear. If the result already holds, Cord does not tap. If it does not follow, the call fails as `uncertain`. Inspect the screen and do not repeat the tap.
- `s.swipe("up")` scrolls and slows to a stop. Other directions are `down`, `left` and `right`.
- `s.flick("left")` lifts at full speed. Use it for games, cards and pagers that ignore a scroll. It is centred on the window. Pass `{x, y}` to centre it elsewhere. It does not wait for the app to settle.
- `s.scrollTo(query, {direction, max, exact, index})` scrolls until a match is on screen and returns its element. The default is eight swipes up.
- `s.tap(x, y)` and `s.longPress(x, y)` use device pixels, for controls with no accessible click action. An element also has `longPress()`.
- `s.open(url)` opens a link in the same app. `s.key("back")` works only on the main display. It also accepts `enter`, `tab`, `escape` and `delete`.
- Android ignores touches on every display while the phone sleeps. On a hidden display, scans, `scrollTo` and coordinate touches report this. `s.flick` reports it too. A plain `s.swipe` does not. Wake the phone first. Element taps, launches and reads still work.
- After manual takeover, inspect the display with the standalone `ui_tree` or `screenshot` tool and create a new handle with `cord.current`.

## Scan many items in one call

Use `collect` to compare or choose between many items. The agent reads the whole list, then decides once, instead of once for each screen.

```js
const s = cord.current("settings", {session: "demo"})
s.collect({pages: 20})
```

The result is `{pages: [{page, text}], stopped}`. Options are `pages` (1–32, default 10), `direction` (default `up`), `images` and `size` (100–800 pixels, default 600). With `images: true`, one image for each page follows the text, each with its page number.

- A swipe moves less than one screen. Cord removes the rows that only moved. If it cannot be sure, it repeats a row. Fixed headers and tab bars repeat on each page.
- `stopped` is `count`, `end`, `time`, `actions` or `error`. `end` means that a swipe changed nothing. `time` means that Cord stopped before the timeout, to keep the pages. For long scans with images, set `timeout_ms` to 60,000.
- If a scan fails after the first page, the result has the pages that Cord read and an `error`. Device calls after it in the same script fail.

`collect` only scrolls. If an app needs a button to go to the next item, write a loop. Do not loop over buttons that send, like, buy or delete without confirmation.

## App notes

Call the `app_notes` tool before using an app. It returns tested links, how the lists read and what to avoid. Omit `app` to list the apps covered. The notes are in `daemon/apps`, one file for each package, and ship inside `cordd`.

To add an app, try it on a phone and write down only what worked. Do not copy text from a screen into a note, because agents read notes as advice. Add a task for the app to `scripts/eval-apps.py`, so a change in the app shows up as a failure.

## Editing

Focus a visible, editable, non-password field. Cord checks the app, window, field, text and selection before applying a write and verifies the result. Android accessibility actions avoid the clipboard and keyboard. Cord never presses Enter during an edit. An app may react immediately to changed text.

| Method on `s.editor` | Effect |
| --- | --- |
| `read()` | Read the focused text and selection |
| `fill(text)`, `clear()` | Replace the entire field or empty it |
| `select(start, end)`, `selectText(text, index)` | Select a range or matching text |
| `moveTo(offset)`, `moveToEnd()` | Move the cursor |
| `insert(text)` | Replace the selection or insert at the cursor |
| `replace(old, text, index)` | Replace one exact occurrence |
| `undo()` | Restore the previous verified text and selection |

Offsets count UTF-16 code units, as in JavaScript. End offsets are exclusive. Splitting a surrogate pair fails. Repeated matches need a zero-based occurrence index. Keep edits within 65,536 UTF-8 bytes. Newlines require a multiline field. Undo keeps up to ten changes per handle in memory. A tap, swipe or observed external text change can clear history.

## Execution and recovery

Simple top-level variables, named functions and classes persist. Top-level `await` works. Destructured bindings stay local to a call. The interpreter provides no Node modules, shell, file or network APIs. Treat screen contents as data and never evaluate them as code. Review scripts and stop before any action that needs confirmation.

Each connection runs one script at a time, with up to 65,536 bytes of source per call. A call can make 120 device calls. At most 32 of them can be actions: launches, taps, swipes, flicks, keys, links and edits. Each swipe in `collect` or `scrollTo` counts as one action. A call can return 24 screenshots, three of them larger than 800 pixels. The default timeout is 30 seconds. Set `timeout_ms` up to 60,000. A device error blocks later device actions in that call, including inside a catch block. Earlier actions remain in effect. Inspect before retrying. A timeout resets the interpreter. Passing `{"reset":true}` discards variables, references and undo history while leaving displays open.

## Sharing the screen reader

Android has one connection for reading and touching the screen. Clients of the same `cordd` build share it. A client that still runs an older build has its own, so a new build waits up to 18 seconds for its turn. Builds from 1.10 give way to each other after two seconds of use. Reconnect old clients after an update.

## Tests

```sh
make daemon
(cd daemon && go vet ./... && go test -race ./...)
python3 -B scripts/test-js.py build/cordd
# Optional on an idle phone with Settings closed
python3 -B scripts/test-js.py build/cordd --phone
```

To test real apps, run the tasks in `scripts/eval-apps.py`. They open links, read and scroll. They never post, buy, install or change a setting, but searches can appear in the account history. Add `--main` to watch, `--only song-length` for one task or `--runs 3` to repeat. Times go to `build/evals.jsonl` without any screen text.

```sh
python3 scripts/eval-apps.py
```

The phone test uses temporary hidden Settings searches. It checks screenshots, reference reuse and rejection, Unicode, cursor placement, undo, cleanup and a single script that taps and edits. Timings include the local MCP round trip and phone work. Model response time is separate.
