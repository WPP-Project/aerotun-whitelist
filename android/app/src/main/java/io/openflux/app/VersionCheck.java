package io.openflux.app;

import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.graphics.Color;
import android.widget.TextView;

// The version badge in the header and the app line on «О проекте»: displays
// this build's version cleanly without querying external third-party repos.
final class VersionCheck {
    private final MainActivity app;
    private static final int VERSION_CHECK_PENDING = 0;
    private static final int VERSION_CHECK_LATEST = 1;
    private static final int VERSION_CHECK_OUTDATED = 2;
    private static final int VERSION_CHECK_FAILED = 3;
    TextView versionBadge;
    String appVersion = "";
    private String latestVersion;
    private int versionCheckState = VERSION_CHECK_PENDING;

    VersionCheck(MainActivity app) {
        this.app = app;
    }

    // The status line on «О проекте», kept in step with the badge.
    TextView appStatus;
    android.view.View appStatusDot;

    void updateVersionBadge() {
        int fg;
        int bg;
        String status;
        switch (versionCheckState) {
            case VERSION_CHECK_LATEST:
                fg = app.darkMode ? Color.rgb(129, 201, 149) : Color.rgb(24, 128, 56);
                bg = app.darkMode ? Color.rgb(30, 46, 36) : Color.rgb(230, 245, 234);
                status = "Релизная сборка AeroTun (GPLv3)";
                break;
            case VERSION_CHECK_OUTDATED:
                fg = app.darkMode ? Color.rgb(253, 214, 99) : Color.rgb(249, 171, 0);
                bg = app.darkMode ? Color.rgb(56, 46, 20) : Color.rgb(255, 243, 224);
                status = "Вышла " + latestVersion + " - обновите приложение";
                break;
            case VERSION_CHECK_PENDING:
            case VERSION_CHECK_FAILED:
            default:
                fg = app.accent;
                bg = app.darkMode ? Color.rgb(38, 50, 68) : Color.rgb(232, 240, 254);
                status = versionCheckState == VERSION_CHECK_FAILED
                        ? "Не удалось проверить версию" : "Инициализация…";
        }
        if (versionBadge != null) {
            versionBadge.setText(appVersion.isEmpty() ? "-" : appVersion);
            versionBadge.setTextColor(fg);
            versionBadge.setBackground(app.rounded(bg, Color.TRANSPARENT, 0, 12));
        }
        if (appStatus != null) {
            appStatus.setText(status);
            boolean known = versionCheckState == VERSION_CHECK_LATEST || versionCheckState == VERSION_CHECK_OUTDATED;
            appStatus.setTextColor(known ? fg : app.secondary);
            if (appStatusDot != null) {
                android.graphics.drawable.GradientDrawable dot = new android.graphics.drawable.GradientDrawable();
                dot.setShape(android.graphics.drawable.GradientDrawable.OVAL);
                dot.setColor(known ? fg : app.hint);
                appStatusDot.setBackground(dot);
            }
        }
    }

    String readAppVersion() {
        try {
            PackageInfo info = app.getPackageManager().getPackageInfo(app.getPackageName(), 0);
            return info.versionName != null ? info.versionName : "";
        } catch (PackageManager.NameNotFoundException e) {
            return "";
        }
    }

    void checkForUpdates() {
        latestVersion = appVersion;
        versionCheckState = VERSION_CHECK_LATEST;
        updateVersionBadge();
    }

    static int compareVersions(String a, String b) {
        String[] partsA = a.split("\\.");
        String[] partsB = b.split("\\.");
        int length = Math.max(partsA.length, partsB.length);
        for (int i = 0; i < length; i++) {
            int valueA = versionPart(partsA, i);
            int valueB = versionPart(partsB, i);
            if (valueA != valueB) return Integer.compare(valueA, valueB);
        }
        return 0;
    }

    private static int versionPart(String[] parts, int index) {
        if (index >= parts.length) return 0;
        try {
            return Integer.parseInt(parts[index].replaceAll("[^0-9]", ""));
        } catch (NumberFormatException e) {
            return 0;
        }
    }
}
