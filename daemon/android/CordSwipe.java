import android.app.UiAutomation;
import android.graphics.Rect;
import android.os.SystemClock;
import android.view.InputDevice;
import android.view.MotionEvent;
import android.view.accessibility.AccessibilityWindowInfo;
import java.lang.reflect.Method;

// Only the default directional gesture on a named display uses this path.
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

    static String swipe(UiAutomation ui, int display, String direction) throws Exception {
        if (display <= 0) throw new IllegalArgumentException();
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
        float dx = 0, dy = 0;
        switch (direction) {
            case "up": dy = -0.4f * frame.height(); break;
            case "down": dy = 0.4f * frame.height(); break;
            case "left": dx = -0.6f * frame.width(); break;
            case "right": dx = 0.6f * frame.width(); break;
            default: throw new IllegalArgumentException();
        }
        float x = frame.exactCenterX() - dx / 2;
        float y = frame.exactCenterY() - dy / 2;
        long start = SystemClock.uptimeMillis();
        gesture.send(start, MotionEvent.ACTION_DOWN, x, y);
        try {
            // Slow to a stop so the list doesn't coast past the reported controls.
            float t;
            do {
                Thread.sleep(10);
                t = Math.min(1f, (SystemClock.uptimeMillis() - start) / 120f);
                float progress = 1 - (1 - t) * (1 - t) * (1 - t);
                gesture.send(start, MotionEvent.ACTION_MOVE, x + dx * progress, y + dy * progress);
            } while (t < 1);
            for (int i = 0; i < 6; i++) {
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
