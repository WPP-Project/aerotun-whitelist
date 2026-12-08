package io.openflux.app;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.res.ColorStateList;
import android.content.res.Configuration;
import android.graphics.Color;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.graphics.drawable.RippleDrawable;
import android.os.Build;
import android.view.View;
import android.widget.Button;
import android.widget.TextView;

// Palette and form controls shared by the full-screen flows opened from MainActivity.
final class FlowStyle {
    final int background, surface, text, secondary, border, accent, hint, selectedSurface;
    private final Activity activity;
    private final boolean dark;

    FlowStyle(Activity activity) {
        this.activity = activity;
        dark = activity.getSharedPreferences(MainActivity.SETTINGS_PREFS_NAME, Activity.MODE_PRIVATE)
                .getBoolean("dark_mode", true);
        background = dark ? Color.rgb(25, 31, 40) : Color.rgb(248, 249, 250);
        surface = dark ? Color.rgb(35, 42, 54) : Color.WHITE;
        text = dark ? Color.rgb(241, 245, 249) : Color.rgb(32, 33, 36);
        secondary = dark ? Color.rgb(148, 163, 184) : Color.rgb(95, 99, 104);
        border = dark ? Color.rgb(49, 59, 76) : Color.rgb(218, 220, 224);
        hint = dark ? Color.rgb(100, 116, 139) : Color.rgb(128, 134, 139);
        accent = Color.rgb(23, 153, 162);
        selectedSurface = dark ? Color.rgb(28, 56, 66) : Color.rgb(224, 242, 244);
    }

    void applyWindow() {
        activity.getWindow().setStatusBarColor(background);
        activity.getWindow().setNavigationBarColor(background);
        if (Build.VERSION.SDK_INT >= 29) activity.getWindow().setNavigationBarContrastEnforced(false);
        activity.getWindow().getDecorView().setSystemUiVisibility(dark ? 0
                : View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR | View.SYSTEM_UI_FLAG_LIGHT_NAVIGATION_BAR);
    }

    AlertDialog.Builder dialog() {
        return new AlertDialog.Builder(activity, dark
                ? android.R.style.Theme_DeviceDefault_Dialog_Alert
                : android.R.style.Theme_DeviceDefault_Light_Dialog_Alert);
    }

    GradientDrawable rounded(int color, int stroke, int radius) {
        GradientDrawable shape = new GradientDrawable();
        shape.setColor(color);
        shape.setCornerRadius(dp(radius));
        if (stroke != Color.TRANSPARENT) shape.setStroke(dp(1), stroke);
        return shape;
    }

    void heading(TextView view) {
        view.setTextColor(text);
        view.setTypeface(Typeface.DEFAULT_BOLD);
    }

    void body(TextView view) { view.setTextColor(secondary); }

    void primary(Button button) {
        button.setTextColor(Color.WHITE);
        button.setTextSize(15);
        button.setTypeface(Typeface.DEFAULT_BOLD);
        button.setStateListAnimator(null);
        button.setBackground(new RippleDrawable(ColorStateList.valueOf(Color.rgb(18, 122, 130)),
                rounded(accent, Color.TRANSPARENT, ThemedActivity.TILE_RADIUS), null));
    }

    void secondary(Button button) {
        button.setTextColor(accent);
        button.setTextSize(14);
        button.setStateListAnimator(null);
        button.setBackground(new RippleDrawable(ColorStateList.valueOf(Color.argb(45, 23, 153, 162)),
                rounded(surface, border, ThemedActivity.TILE_RADIUS), null));
    }

    int dp(int value) {
        return Math.round(value * activity.getResources().getDisplayMetrics().density);
    }
}
