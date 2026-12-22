import android.accessibilityservice.AccessibilityServiceInfo;
import android.app.UiAutomation;
import android.graphics.Rect;
import android.os.Bundle;
import android.os.HandlerThread;
import android.os.Looper;
import android.util.Base64;
import android.view.accessibility.AccessibilityNodeInfo;
import android.view.accessibility.AccessibilityWindowInfo;
import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.util.List;
import java.util.Map;
import org.json.JSONArray;
import org.json.JSONObject;

// Runs as adb shell via app_process. No APK, keyboard, clipboard or
// simulated key events. Never fall back to the globally focused window.
public final class CordField {
    public static void main(String[] args) {
        try {
            boolean serve = "serve".equals(args[0]);
            BufferedReader input = new BufferedReader(new InputStreamReader(System.in, "UTF-8"));
            if (serve) {
                // The dex is mapped. Remove it before a possible USB disconnect.
                String path = System.getenv("CLASSPATH");
                if (path != null && path.matches("/data/local/tmp/cord-field[.][a-zA-Z0-9]+/field[.]dex")) {
                    java.io.File dex = new java.io.File(path);
                    if (dex.delete()) dex.getParentFile().delete();
                }
            }
            Looper.prepareMainLooper();
            HandlerThread thread = new HandlerThread("CordField");
            thread.start();
            // UiAutomation's shell connection is not exposed in android.jar.
            Object connection = Class.forName("android.app.UiAutomationConnection").getConstructor().newInstance();
            UiAutomation ui = UiAutomation.class.getConstructor(Looper.class,
                    Class.forName("android.app.IUiAutomationConnection")).newInstance(thread.getLooper(), connection);
            UiAutomation.class.getMethod("connect", int.class)
                    .invoke(ui, UiAutomation.FLAG_DONT_SUPPRESS_ACCESSIBILITY_SERVICES);
            try {
                AccessibilityServiceInfo info = ui.getServiceInfo();
                info.flags |= AccessibilityServiceInfo.FLAG_RETRIEVE_INTERACTIVE_WINDOWS
                        | AccessibilityServiceInfo.FLAG_REPORT_VIEW_IDS
                        | AccessibilityServiceInfo.FLAG_INCLUDE_NOT_IMPORTANT_VIEWS;
                info.notificationTimeout = 0;
                ui.setServiceInfo(info);
                if (serve) {
                    new CordUI(ui).serve(input);
                    return;
                }
                int display = Integer.parseInt(args[0]);
                if (display < 0) throw new IllegalArgumentException();
                String text = new String(Base64.decode(input.readLine(), Base64.DEFAULT), "UTF-8");
                if ("tree".equals(args[2])) {
                    System.out.println(tree(ui, display));
                } else {
                    System.out.println(edit(ui, display, args[1], text, args[2]));
                }
            } finally {
                UiAutomation.class.getMethod("disconnect").invoke(ui);
                thread.quitSafely();
            }
        } catch (Throwable e) {
            System.out.println("field helper unavailable: " + e.getClass().getSimpleName());
        }
        System.exit(0);
    }

    // uiautomator waits for every display to go idle. Read a single window
    // instead so scrolling the phone does not stall a background session.
    private static JSONObject tree(UiAutomation ui, int display) throws Exception {
        for (int attempt = 0; attempt < 10; attempt++) {
            AccessibilityWindowInfo window = window(ui, display);
            JSONObject root = window == null ? null : root(window);
            if (root != null) return new JSONObject().put("display", display).put("root", root);
            android.os.SystemClock.sleep(100);
        }
        throw new IllegalStateException();
    }

    static AccessibilityWindowInfo window(UiAutomation ui, int display) {
        List<AccessibilityWindowInfo> windows = ui.getWindowsOnAllDisplays().get(display);
        if (windows == null) return null;
        AccessibilityWindowInfo app = null;
        for (AccessibilityWindowInfo window : windows) {
            if (window.getDisplayId() != display) continue;
            if (window.isActive() || window.isFocused()) return window;
            if (app == null && window.getType() == AccessibilityWindowInfo.TYPE_APPLICATION) app = window;
        }
        return app;
    }

    private static final int PREFETCH = AccessibilityNodeInfo.FLAG_PREFETCH_DESCENDANTS_HYBRID
            | AccessibilityNodeInfo.FLAG_PREFETCH_UNINTERRUPTIBLE;

    static JSONObject root(AccessibilityWindowInfo window) throws Exception {
        return root(window, null);
    }

    static JSONObject root(AccessibilityWindowInfo window, Map<String, AccessibilityNodeInfo> refs) throws Exception {
        AccessibilityNodeInfo root = android.os.Build.VERSION.SDK_INT >= 33
                ? window.getRoot(PREFETCH) : window.getRoot();
        if (root == null || root.getWindowId() != window.getId()) return null;
        Rect frame = new Rect();
        window.getBoundsInScreen(frame);
        return node(root, frame, 0, refs);
    }

    // Identity comes from the Android window and accessibility node. Include
    // role, resource ID and visible label to detect recycled list entries.
    static String key(AccessibilityNodeInfo n) {
        int signature = java.util.Objects.hash(String.valueOf(n.getPackageName()), String.valueOf(n.getClassName()),
                n.getViewIdResourceName(), n.isEditable(), n.isEditable() ? "" : String.valueOf(n.getText()),
                n.isEditable() ? "" : String.valueOf(n.getContentDescription()));
        return n.getWindowId() + "/" + n.hashCode() + "/" + signature;
    }

    static String click(UiAutomation ui, int display, String pkg, String key, AccessibilityNodeInfo n) {
        AccessibilityWindowInfo w = window(ui,display);
        if (w == null || n == null || w.getId()!=n.getWindowId() || !n.refresh()
                || !key.equals(key(n)) || !n.isVisibleToUser() || n.isPassword()
                || !pkg.contentEquals(n.getPackageName())) return "stale element, inspect a fresh snapshot";
        for (int i=0; i<32 && n!=null; i++, n=n.getParent()) {
            if (!n.isEnabled() || n.getWindowId()!=w.getId() || !pkg.contentEquals(n.getPackageName()))
                return "element disabled or outside app";
            if (n.isClickable()) return n.performAction(AccessibilityNodeInfo.ACTION_CLICK) ?
                    "OK" : "app rejected click";
        }
        return "element has no accessible click action";
    }

    private static JSONObject node(AccessibilityNodeInfo n, Rect frame, int depth, Map<String, AccessibilityNodeInfo> refs) throws Exception {
        if (depth > 128) throw new IllegalStateException();
        JSONObject out = new JSONObject();
        if (n.getPackageName() != null) out.put("Pkg", n.getPackageName().toString());
        if (n.getClassName() != null) out.put("Class", n.getClassName().toString());
        out.put("ID", n.getViewIdResourceName());
        Rect rect = new Rect();
        n.getBoundsInScreen(rect);
        if (rect.intersect(frame)) out.put("Bounds", rect.toShortString());
        if (n.isClickable()) out.put("Clickable", "true");
        if (n.isChecked()) out.put("Checked", "true");
        if (n.isFocused()) out.put("Focused", "true");
        if (n.isPassword()) {
            out.put("Password", "true");
            return out;
        }
        if (refs != null) {
            String id = key(n);
            out.put("NodeKey", id);
            if (n.isEditable()) out.put("Editable", true);
            if (refs.containsKey(id)) refs.put(id,null);
            else refs.put(id,n);
        }
        if (n.getText() != null) out.put("Text", n.getText().toString());
        if (n.getContentDescription() != null) out.put("Desc", n.getContentDescription().toString());
        JSONArray children = new JSONArray();
        for (int i = 0; i < n.getChildCount(); i++) {
            AccessibilityNodeInfo child = android.os.Build.VERSION.SDK_INT >= 33
                    ? n.getChild(i, PREFETCH) : n.getChild(i);
            if (child != null && child.isVisibleToUser())
                children.put(node(child, frame, depth + 1, refs));
        }
        if (children.length() > 0) out.put("Children", children);
        return out;
    }

    static String edit(UiAutomation ui, int display, String pkg, String text, String action) {
        // Android can publish the keyboard before the app window when the
        // automation client connects. Only retry discovery, never the edit.
        for (int attempt = 0; attempt < 10; attempt++) {
            List<AccessibilityWindowInfo> windows = ui.getWindowsOnAllDisplays().get(display);
            if (windows != null) {
                for (AccessibilityWindowInfo window : windows) {
                    if (window.getType() == AccessibilityWindowInfo.TYPE_APPLICATION)
                        return update(ui, window, display, pkg, text, action);
                }
            }
            android.os.SystemClock.sleep(100);
        }
        return "no application window on this display";
    }

    private static String update(UiAutomation ui, AccessibilityWindowInfo window, int display,
                                 String pkg, String text, String action) {
        AccessibilityNodeInfo root = window.getRoot();
        if (window.getDisplayId() != display || root == null || !pkg.contentEquals(root.getPackageName()))
            return "the foreground app changed";
        AccessibilityNodeInfo field = root.findFocus(AccessibilityNodeInfo.FOCUS_INPUT);
        if (field == null || !field.refresh() || !field.isFocused() || !field.isEditable()
                || !field.isEnabled() || !field.isVisibleToUser() || field.getWindowId() != window.getId()
                || !pkg.contentEquals(field.getPackageName()))
            return "tap an editable field on this display first";
        if (field.isPassword()) return "cannot edit a password field";
        if (text.contains("\n") && !field.isMultiLine()) return "this is a single-line field";
        String value;
        if ("clear".equals(action)) value = "";
        else if ("replace".equals(action)) value = text;
        else if ("insert".equals(action)) {
            String old = contents(field);
            int start = field.getTextSelectionStart(), end = field.getTextSelectionEnd();
            if (old.isEmpty()) start = end = 0;
            if (start < 0 || end < 0 || Math.max(start, end) > old.length())
                return "cannot identify the selection in this field";
            value = old.substring(0, Math.min(start, end)) + text + old.substring(Math.max(start, end));
        } else return "unknown field action";
        Bundle args = new Bundle();
        args.putCharSequence(AccessibilityNodeInfo.ACTION_ARGUMENT_SET_TEXT_CHARSEQUENCE, value);
        // Android may focus the activity as a side effect of SET_TEXT.
        // A field can retain its selection even after another window takes
        // focus. Check the window again immediately before dispatch.
        if (!stillFocused(ui, display, window.getId()) || !field.refresh() || !field.isFocused()
                || field.isPassword() || !field.isEditable() || !field.isVisibleToUser())
            return "keyboard focus moved to another window, no edit sent";
        if (!field.performAction(AccessibilityNodeInfo.ACTION_SET_TEXT, args))
            return "app rejected direct text editing";
        for (int i = 0; i < 6; i++) {
            android.os.SystemClock.sleep(80);
            if (field.refresh() && !field.isPassword() && value.equals(contents(field))) return "OK";
        }
        return "edit sent but not verified, check ui_tree before retrying";
    }

    static boolean stillFocused(UiAutomation ui, int display, int windowId) {
        android.util.SparseArray<List<AccessibilityWindowInfo>> all = ui.getWindowsOnAllDisplays();
        boolean target = false;
        for (int i = 0; i < all.size(); i++) {
            for (AccessibilityWindowInfo window : all.valueAt(i)) {
                if (!window.isFocused()) continue;
                if (window.getDisplayId() != display || window.getId() != windowId) return false;
                target = true;
            }
        }
        return target;
    }

    private static String contents(AccessibilityNodeInfo field) {
        return field.isShowingHintText() || field.getText() == null ? "" : field.getText().toString();
    }
}
