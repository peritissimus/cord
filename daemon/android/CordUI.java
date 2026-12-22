import android.app.UiAutomation;
import android.os.Build;
import android.os.SystemClock;
import android.view.accessibility.AccessibilityEvent;
import android.view.accessibility.AccessibilityNodeInfo;
import android.view.accessibility.AccessibilityWindowInfo;
import java.io.BufferedReader;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import org.json.JSONObject;

// One adb stdio connection per phone. Only operations on independent displays
// may overlap. The Mac serializes access to each named session.
final class CordUI {
    private final UiAutomation ui;
    private final Map<Integer, Screen> screens = new HashMap<>();

    private static final class Screen {
        int window = -1;
        long changed, scrolled, generation, saved, lastUse;
        JSONObject tree;
        Map<String, AccessibilityNodeInfo> refs = new HashMap<>();

        synchronized void invalidate() {
            tree = null;
            generation++;
            changed = SystemClock.uptimeMillis();
            notifyAll();
        }

        // Wait for this window to go quiet, with a bound for clocks and video.
        synchronized void settle(boolean launch) throws InterruptedException {
            long start = SystemClock.uptimeMillis();
            // Some Android widgets coalesce scroll events over 100 ms.
            long minimum = start + (launch ? 160 : 100);
            while (true) {
                // A list rebounding at an edge can send scroll events for
                // 800 ms. Extend the bound only while scrolling continues.
                long deadline = start + (launch ? 1200 : 600);
                if (scrolled >= start) deadline = Math.max(deadline, Math.min(start + 1000, scrolled + 150));
                long until = Math.min(deadline, Math.max(minimum, changed + 125));
                long remaining = until - SystemClock.uptimeMillis();
                if (remaining <= 0) return;
                wait(remaining);
            }
        }
    }

    CordUI(UiAutomation ui) {
        this.ui = ui;
        ui.setOnAccessibilityEventListener(event -> {
            int window = event.getWindowId();
            synchronized (screens) {
                for (Screen screen : screens.values()) {
                    synchronized (screen) {
                        if (window < 0 || screen.window == window
                                || event.getEventType() == AccessibilityEvent.TYPE_WINDOWS_CHANGED) {
                            screen.invalidate();
                            if (event.getEventType() == AccessibilityEvent.TYPE_VIEW_SCROLLED)
                                screen.scrolled = screen.changed;
                        }
                    }
                }
            }
        });
    }

    // A long-lived UiAutomation connection has its own framework cache.
    // Fresh reads must bypass that too, even when an app missed an event.
    private void clearFrameworkCache() throws Exception {
        if (Build.VERSION.SDK_INT >= 34) {
            if (!ui.clearCache()) throw new IllegalStateException("cache");
        } else {
            Class<?> type = Class.forName("android.view.accessibility.AccessibilityInteractionClient");
            Object client = type.getMethod("getInstance").invoke(null);
            if (Build.VERSION.SDK_INT >= 33) {
                Object id = UiAutomation.class.getMethod("getConnectionId").invoke(ui);
                type.getMethod("clearCache", int.class).invoke(client, id);
            } else {
                type.getMethod("clearCache").invoke(client);
            }
        }
    }

    private JSONObject read(Screen screen, int display, String op) throws Exception {
        if ("peek".equals(op)) {
            synchronized (screen) {
                if (screen.tree != null && SystemClock.uptimeMillis() - screen.saved < 750)
                    return screen.tree;
            }
        }
        boolean launch = "launch".equals(op);
        boolean settle = launch || "after".equals(op);
        long deadline = SystemClock.uptimeMillis() + (launch ? 1900 : settle ? 1200 : 750);
        do {
            if (settle) screen.settle(launch);
            clearFrameworkCache();
            AccessibilityWindowInfo window = CordField.window(ui, display);
            if (window != null) {
                long generation;
                synchronized (screen) {
                    screen.window = window.getId();
                    screen.tree = null;
                    generation = screen.generation;
                }
                Map<String, AccessibilityNodeInfo> refs = new HashMap<>();
                JSONObject root = CordField.root(window, refs);
                if (root != null && (!launch || root.has("Children") || root.has("Text"))) {
                    synchronized (screen) {
                        screen.refs = refs;
                        if (generation == screen.generation) {
                            screen.saved = SystemClock.uptimeMillis();
                            screen.tree = root;
                        } else if (settle && SystemClock.uptimeMillis() < deadline) {
                            continue;
                        }
                    }
                    return root;
                }
            }
            Thread.sleep(50);
        } while (SystemClock.uptimeMillis() < deadline);
        throw new IllegalStateException("no window");
    }

    private void handle(JSONObject request) {
        JSONObject reply = new JSONObject();
        try {
            int display = request.getInt("display");
            String op = request.getString("op");
            reply.put("id", request.getLong("id"));
            reply.put("display", display);
            if (display < 0) throw new IllegalArgumentException();
            Screen screen;
            synchronized (screens) {
                // Drop expired entries for closed displays as new sessions arrive.
                long cutoff = SystemClock.uptimeMillis() - 5000;
                screens.entrySet().removeIf(entry -> entry.getValue().lastUse < cutoff);
                screen = screens.computeIfAbsent(display, key -> new Screen());
                screen.lastUse = SystemClock.uptimeMillis();
            }
            switch (op) {
                case "peek": case "tree": case "after": case "launch":
                    reply.put("root", read(screen, display, op));
                    break;
                case "click":
                    String id = request.getString("value");
                    AccessibilityNodeInfo node;
                    synchronized (screen) { node = screen.refs.get(id); }
                    screen.invalidate();
                    clearFrameworkCache();
                    reply.put("result", CordField.click(ui, display, request.getString("pkg"), id, node));
                    break;
                case "editor":
                    if (request.has("before")) screen.invalidate();
                    clearFrameworkCache();
                    reply.put("result", CordEditor.apply(ui,display,request.getString("pkg"),request,reply));
                    break;
                case "swipe":
                    screen.invalidate();
                    clearFrameworkCache();
                    reply.put("result", CordSwipe.swipe(ui, display, request.getString("value")));
                    break;
                case "insert": case "clear": case "replace":
                    screen.invalidate();
                    clearFrameworkCache();
                    reply.put("result", CordField.edit(ui, display, request.getString("pkg"),
                            request.optString("value", ""), op));
                    break;
                default: throw new IllegalArgumentException();
            }
        } catch (Throwable error) {
            try { reply.put("error", error.getClass().getSimpleName()); }
            catch (Exception ignored) {}
        }
        System.out.println(reply.toString());
    }

    void serve(BufferedReader input) throws Exception {
        clearFrameworkCache();
        ExecutorService workers = Executors.newFixedThreadPool(5);
        try {
            System.out.println("CORD_UI_1");
            String line;
            while ((line = input.readLine()) != null) {
                JSONObject request = new JSONObject(line);
                workers.execute(() -> handle(request));
            }
        } finally {
            workers.shutdownNow();
        }
    }
}
