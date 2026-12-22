import android.app.UiAutomation;
import android.os.Bundle;
import android.os.SystemClock;
import android.view.accessibility.AccessibilityNodeInfo;
import android.view.accessibility.AccessibilityWindowInfo;
import org.json.JSONObject;

// The first request reads the focused field. The second is a guarded write:
// refuse a changed field, selection or value, even within the same window.
final class CordEditor {
    private static String text(AccessibilityNodeInfo n) {
        return n.isShowingHintText() || n.getText() == null ? "" : n.getText().toString();
    }

    private static boolean valid(AccessibilityNodeInfo n, AccessibilityWindowInfo w, String pkg) {
        return n != null && n.refresh() && n.isFocused() && n.isEditable() && n.isEnabled()
                && n.isVisibleToUser() && !n.isPassword() && w.getId() == n.getWindowId()
                && pkg.contentEquals(n.getPackageName());
    }

    private static JSONObject state(AccessibilityNodeInfo n) throws Exception {
        String value = text(n);
        return new JSONObject().put("key", CordField.key(n))
                .put("text", value)
                .put("start", value.isEmpty() ? 0 : n.getTextSelectionStart())
                .put("end", value.isEmpty() ? 0 : n.getTextSelectionEnd());
    }

    private static boolean matches(AccessibilityNodeInfo n, JSONObject expected) throws Exception {
        return CordField.key(n).equals(expected.getString("key")) && text(n).equals(expected.getString("text"))
                && (text(n).isEmpty() || (n.getTextSelectionStart() == expected.getInt("start")
                                       && n.getTextSelectionEnd() == expected.getInt("end")));
    }

    static String apply(UiAutomation ui, int display, String pkg, JSONObject req, JSONObject reply) throws Exception {
        AccessibilityWindowInfo w = CordField.window(ui, display);
        if (w == null || w.getType() != AccessibilityWindowInfo.TYPE_APPLICATION || !w.isFocused()
                || !CordField.stillFocused(ui, display, w.getId())) return "app window lost focus";
        AccessibilityNodeInfo root = w.getRoot();
        if (root == null || !pkg.contentEquals(root.getPackageName())) return "foreground app changed";
        AccessibilityNodeInfo field = root.findFocus(AccessibilityNodeInfo.FOCUS_INPUT);
        if (!valid(field, w, pkg)) return "focus a visible, editable, non-password field first";
        if (text(field).length() > 65536) return "field too long";
        if (!req.has("before")) {
            reply.put("field", state(field));
            return "OK";
        }
        JSONObject before = req.getJSONObject("before"), after = req.getJSONObject("after");
        String desired = after.getString("text");
        int start = after.getInt("start"), end = after.getInt("end");
        if (desired.length() > 65536 || Math.min(start,end) < 0 || Math.max(start,end) > desired.length())
            return "invalid edit range";
        if (desired.contains("\n") && !field.isMultiLine()) return "this is a single-line field";
        if (!matches(field, before) || !CordField.stillFocused(ui, display, w.getId()))
            return "field or selection changed before edit";
        if (!desired.equals(text(field))) {
            Bundle args = new Bundle();
            args.putCharSequence(AccessibilityNodeInfo.ACTION_ARGUMENT_SET_TEXT_CHARSEQUENCE, desired);
            if (!field.performAction(AccessibilityNodeInfo.ACTION_SET_TEXT, args)) return "app rejected edit";
            for (int i = 0; ; i++) {
                if (valid(field,w,pkg) && desired.equals(text(field))) break;
                if (i == 9) return "edit unverified, inspect before retrying";
                SystemClock.sleep(25);
            }
        }
        if (!CordField.stillFocused(ui, display, w.getId()))
            return "edit unverified, inspect before retrying";
        if (matches(field, after)) return "OK";
        Bundle selection = new Bundle();
        selection.putInt(AccessibilityNodeInfo.ACTION_ARGUMENT_SELECTION_START_INT, start);
        selection.putInt(AccessibilityNodeInfo.ACTION_ARGUMENT_SELECTION_END_INT, end);
        if (!field.performAction(AccessibilityNodeInfo.ACTION_SET_SELECTION, selection))
            return "app rejected cursor placement, inspect the field before retrying";
        for (int i = 0; i < 10; i++) {
            if (valid(field,w,pkg) && matches(field, after) && CordField.stillFocused(ui,display,w.getId()))
                return "OK";
            SystemClock.sleep(25);
        }
        return "edit or cursor unverified, inspect before retrying";
    }
}
