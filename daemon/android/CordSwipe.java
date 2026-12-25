import android.app.UiAutomation;
import android.graphics.Rect;
import android.os.SystemClock;
import android.view.InputDevice;
import android.view.MotionEvent;
import android.view.accessibility.AccessibilityWindowInfo;
import java.lang.reflect.Method;

// Only the default directional gesture and flicks use this path.
// Keep coordinates and explicit durations on the existing adb input path.
final class CordSwipe {
    private final Method setDisplay = MotionEvent.class.getMethod("setDisplayId", int.class);
    private final Method getDisplay = MotionEvent.class.getMethod("getDisplayId");
    private final UiAutomation ui;
    private final int display;

    private CordSwipe(UiAutomation ui, int display) throws ReflectiveOperationException {
        this.ui = ui;
        this.display = display;
    }

    private void send(long start, int action, float x, float y) throws Exception {
        MotionEvent event = MotionEvent.obtain(start, SystemClock.uptimeMillis(), action, x, y, 0);
        try {
            event.setSource(InputDevice.SOURCE_TOUCHSCREEN);
            setDisplay.invoke(event, display);
            if ((int) getDisplay.invoke(event) != display || !ui.injectInputEvent(event, true))
                throw new IllegalStateException("gesture rejected");
        } finally {
            event.recycle();
        }
    }

    // "up" scrolls and stops. "flick up" lifts at full speed, for games, pagers
    // and cards that need a fling. "flick up 300 400" centres it on a point.
    static String swipe(UiAutomation ui, int display, String value) throws Exception {
        if (display < 0) throw new IllegalArgumentException();
        String[] args = value.split(" ");
        boolean flick = "flick".equals(args[0]);
        String direction = flick ? args[1] : value;
        CordSwipe gesture;
        try {
            gesture = new CordSwipe(ui, display);
        } catch (ReflectiveOperationException unavailable) {
            return "unsupported"; // Safe to fall back only before the first event.
        }
        AccessibilityWindowInfo window = CordField.window(ui, display);
        if (window == null || window.getDisplayId() != display) throw new IllegalStateException();
        Rect frame = new Rect();
        window.getBoundsInScreen(frame);
        if (frame.isEmpty()) throw new IllegalStateException();
        float side = 0.35f * Math.min(frame.width(), frame.height());
        float across = flick ? side : 0.6f * frame.width(), along = flick ? side : 0.4f * frame.height();
        float dx = 0, dy = 0;
        switch (direction) {
            case "up": dy = -along; break;
            case "down": dy = along; break;
            case "left": dx = -across; break;
            case "right": dx = across; break;
            default: throw new IllegalArgumentException();
        }
        float cx = frame.exactCenterX(), cy = frame.exactCenterY();
        if (args.length == 4) {
            cx = Integer.parseInt(args[2]);
            cy = Integer.parseInt(args[3]);
            if (!frame.contains((int) cx, (int) cy)) throw new IllegalArgumentException();
        }
        float x = Math.max(frame.left, Math.min(frame.right - 1, cx - dx / 2));
        float y = Math.max(frame.top, Math.min(frame.bottom - 1, cy - dy / 2));
        int duration = flick ? 70 : 120;
        long start = SystemClock.uptimeMillis();
        gesture.send(start, MotionEvent.ACTION_DOWN, x, y);
        try {
            // Slow to a stop so the list doesn't coast past the reported controls.
            float t;
            do {
                Thread.sleep(10);
                t = Math.min(1f, (SystemClock.uptimeMillis() - start) / (float) duration);
                float progress = flick ? t : 1 - (1 - t) * (1 - t) * (1 - t);
                gesture.send(start, MotionEvent.ACTION_MOVE, x + dx * progress, y + dy * progress);
            } while (t < 1);
            for (int i = 0; !flick && i < 6; i++) {
                Thread.sleep(12);
                gesture.send(start, MotionEvent.ACTION_MOVE, x + dx, y + dy);
            }
            gesture.send(start, MotionEvent.ACTION_UP, x + dx, y + dy);
        } catch (Exception interrupted) {
            gesture.send(start, MotionEvent.ACTION_CANCEL, x, y);
            throw interrupted;
        }
        return "OK";
    }
}
