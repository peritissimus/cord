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
- One script can use multiple displays, with one app per display. Device calls run in order. Independent MCP clients can operate different displays concurrently. Background actions can change keyboard focus. Never retry failed background actions on the main display.
- `s.snapshot()` returns the package, session and visible elements. Cord reuses the Android tree for up to 750 ms and invalidates it on accessibility events. Use `s.snapshot({fresh:true})` to bypass the cache. `s.screenshot()` attaches an image to the MCP response.
- `s.find(query, {exact, index, timeout})` matches a label or resource ID, ignoring case. It waits up to five seconds by default, with a 30-second maximum. Specify a zero-based index for ambiguous matches. Use `s.exists(query)` for a single check or `s.waitFor(query, {gone:true})` to wait for disappearance.
- `s.ref(row.ref)` and `s.find(...)` return objects with `read()` and `tap()`. References belong to the handle. A tap refreshes the Android node and checks the window, app and node identity before requesting the accessible click action. A missing or ambiguous reference stops the operation. Inspect a fresh snapshot before choosing a new target. Apps can reuse nodes with identical labels, so review consequential actions.
- `s.swipe("up")` scrolls. Other directions are `down`, `left` and `right`. After manual takeover, inspect the display with the standalone `ui_tree` or `screenshot` tool and create a new handle with `cord.current`.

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

Each connection runs one script at a time, with up to 32 device calls, three screenshots and 65,536 bytes of source per call. The default timeout is 30 seconds. Set `timeout_ms` up to 60,000. A device error blocks later device actions in that call, including inside a catch block. Earlier actions remain in effect. Inspect before retrying. A timeout resets the interpreter. Passing `{"reset":true}` discards variables, references and undo history while leaving displays open.

## Tests

```sh
make daemon
(cd daemon && go vet ./... && go test -race ./...)
python3 -B scripts/test-js.py build/cordd
# Optional on an idle phone with Settings closed
python3 -B scripts/test-js.py build/cordd --phone
```

The phone test uses temporary hidden Settings searches. It checks screenshots, reference reuse and rejection, Unicode, cursor placement, undo, cleanup and a single script that taps and edits. Timings include the local MCP round trip and phone work. Model response time is separate.
