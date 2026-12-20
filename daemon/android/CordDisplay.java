import android.content.Context;
import android.graphics.PixelFormat;
import android.hardware.HardwareBuffer;
import android.hardware.display.DisplayManager;
import android.hardware.display.VirtualDisplay;
import android.media.Image;
import android.media.ImageReader;
import android.os.Handler;
import android.os.HandlerThread;
import android.os.Looper;

// adb shell app_process owns the display until its stdin closes. Drain frames
// on the phone. No video codec, recording, or per-frame traffic over USB.
public final class CordDisplay {
    public static void main(String[] args) throws Exception {
        // ART has already opened the dex. Remove it now so a USB disconnect
        // cannot strand a copy if the remote shell skips its exit trap.
        String path = System.getenv("CLASSPATH");
        if (path != null && path.matches("/data/local/tmp/cord-display[.][a-zA-Z0-9]+/display[.]dex")) {
            java.io.File dex = new java.io.File(path);
            if (dex.delete()) dex.getParentFile().delete();
        }
        Looper.prepareMainLooper();
        Class<?> activityThread = Class.forName("android.app.ActivityThread");
        Object thread = activityThread.getMethod("systemMain").invoke(null);
        Context system = (Context) activityThread.getMethod("getSystemContext").invoke(thread);
        Context shell = system.createPackageContext("com.android.shell", 0);
        DisplayManager dm = shell.getSystemService(DisplayManager.class);
        HandlerThread frames = new HandlerThread("CordFrames");
        frames.start();
        Handler handler = new Handler(frames.getLooper());
        try (ImageReader sink = ImageReader.newInstance(720, 1600, PixelFormat.RGBA_8888, 2,
                HardwareBuffer.USAGE_GPU_SAMPLED_IMAGE)) {
            sink.setOnImageAvailableListener(reader -> {
                try (Image image = reader.acquireLatestImage()) { /* release immediately */ }
            }, handler);
            // Android framework flags not exposed in android.jar.
            int touch = 1 << 6, destroyOnRemoval = 1 << 8, trusted = 1 << 10;
            int flags = DisplayManager.VIRTUAL_DISPLAY_FLAG_PUBLIC
                    | DisplayManager.VIRTUAL_DISPLAY_FLAG_OWN_CONTENT_ONLY | touch | destroyOnRemoval | trusted;
            VirtualDisplay display = dm.createVirtualDisplay("Cord", 720, 1600, 320, sink.getSurface(), flags);
            if (display == null) throw new IllegalStateException("no virtual display");
            try {
                int id = display.getDisplay().getDisplayId();
                Object wm = Class.forName("android.view.WindowManagerGlobal")
                        .getMethod("getWindowManagerService").invoke(null);
                Class.forName("android.view.IWindowManager")
                        .getMethod("setDisplayImePolicy", int.class, int.class).invoke(wm, id, 0);
                System.out.println("New display: 720x1600/320 (id=" + id + ")");
                while (System.in.read() >= 0) { }
            } finally {
                display.release();
            }
        } finally {
            frames.quitSafely();
        }
        System.exit(0);
    }
}
