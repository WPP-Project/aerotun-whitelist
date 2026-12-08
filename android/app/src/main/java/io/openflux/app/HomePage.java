package io.openflux.app;

import android.animation.ObjectAnimator;
import android.animation.PropertyValuesHolder;
import android.animation.ValueAnimator;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.res.ColorStateList;
import android.graphics.BitmapFactory;
import android.graphics.Color;
import android.graphics.drawable.GradientDrawable;
import android.graphics.drawable.RippleDrawable;
import android.os.Build;
import android.os.PowerManager;
import android.view.Gravity;
import android.view.View;
import android.view.animation.LinearInterpolator;
import android.view.animation.OvershootInterpolator;
import android.widget.Button;
import android.widget.FrameLayout;
import android.widget.ImageButton;
import android.widget.ImageView;
import android.widget.LinearLayout;
import android.widget.TextView;
import android.widget.Toast;
import io.openflux.bridge.mobile.Mobile;

// AeroTun WhiteList Home screen: unified status & connection card,
// single access-key card (no QR clutter, no OpenFlux double-rings/table),
// and starter battery optimization prompt until granted.
final class HomePage {
    private final MainActivity app;
    private LinearLayout heroCard;
    private LinearLayout tunnelButton;
    private ImageView tunnelPowerIcon;
    private TextView tunnelButtonText;
    private TextView uptimeView;
    private TextView speedView;
    private TextView heroStatusTitle;
    private TextView heroStatusDetail;
    private View ringWave;
    private View batteryHintCard;

    private LinearLayout exitShareCard;
    private String exitShareShown;
    private ObjectAnimator ringPulse;
    private int lastTunnelButtonFill = -1;
    private int lastTunnelPressed = -1;
    private int lastTunnelStroke = -1;
    private String lastAnnouncedState = "";

    HomePage(MainActivity app) {
        this.app = app;
    }

    View buildHomePage() {
        if (ringPulse != null) {
            ringPulse.cancel();
            ringPulse = null;
        }
        lastTunnelButtonFill = -1;
        lastTunnelPressed = -1;
        lastTunnelStroke = -1;

        LinearLayout page = app.page();

        // 1. Unified Connection Hero Card (replaces OpenFlux bare double-ring layout)
        heroCard = new LinearLayout(app);
        heroCard.setOrientation(LinearLayout.VERTICAL);
        heroCard.setGravity(Gravity.CENTER_HORIZONTAL);
        heroCard.setPadding(app.dp(20), app.dp(26), app.dp(20), app.dp(22));
        heroCard.setBackground(app.rounded(app.surface, app.border, 1, 24));

        FrameLayout buttonStack = new FrameLayout(app);
        buttonStack.setClipChildren(false);
        ringWave = new View(app);
        ringWave.setBackground(app.rounded(Color.TRANSPARENT, Color.rgb(45, 206, 214), 2, 84));
        buttonStack.addView(ringWave, new FrameLayout.LayoutParams(app.dp(152), app.dp(152), Gravity.CENTER));

        tunnelButton = new LinearLayout(app);
        tunnelButton.setOrientation(LinearLayout.VERTICAL);
        tunnelButton.setGravity(Gravity.CENTER);
        tunnelButton.setPadding(app.dp(14), app.dp(8), app.dp(14), app.dp(8));
        tunnelButton.setClickable(true);
        tunnelButton.setFocusable(true);
        tunnelButton.setElevation(app.dp(3));
        tunnelPowerIcon = app.icon(R.drawable.ic_power, app.text);
        tunnelButton.addView(tunnelPowerIcon, new LinearLayout.LayoutParams(app.dp(28), app.dp(28)));
        tunnelButtonText = app.text("Подключиться", 12, app.text, true);
        tunnelButtonText.setSingleLine(true);
        tunnelButtonText.setGravity(Gravity.CENTER);
        LinearLayout.LayoutParams statusTextParams = app.matchWrap();
        statusTextParams.topMargin = app.dp(6);
        tunnelButton.addView(tunnelButtonText, statusTextParams);
        uptimeView = app.text("", 11, Color.WHITE, true);
        uptimeView.setAlpha(0.92f);
        uptimeView.setGravity(Gravity.CENTER);
        LinearLayout.LayoutParams uptimeParams = app.matchWrap();
        uptimeParams.topMargin = app.dp(2);
        tunnelButton.addView(uptimeView, uptimeParams);
        tunnelButton.setOnClickListener(v -> {
            app.bounce(v);
            app.toggleConnection();
        });
        buttonStack.addView(tunnelButton, new FrameLayout.LayoutParams(app.dp(152), app.dp(152), Gravity.CENTER));

        LinearLayout.LayoutParams stackParams = new LinearLayout.LayoutParams(app.dp(184), app.dp(184));
        stackParams.gravity = Gravity.CENTER_HORIZONTAL;
        heroCard.addView(buttonStack, stackParams);

        ringWave.setAlpha(0f);
        ringPulse = ObjectAnimator.ofPropertyValuesHolder(ringWave,
                PropertyValuesHolder.ofFloat(View.SCALE_X, 1f, 1.30f),
                PropertyValuesHolder.ofFloat(View.SCALE_Y, 1f, 1.30f),
                PropertyValuesHolder.ofFloat(View.ALPHA, 0.55f, 0f));
        ringPulse.setDuration(2400);
        ringPulse.setRepeatCount(ValueAnimator.INFINITE);
        ringPulse.setInterpolator(new LinearInterpolator());

        heroStatusTitle = app.text("Подключение остановлено", 16, app.text, true);
        heroStatusTitle.setGravity(Gravity.CENTER);
        LinearLayout.LayoutParams heroTitleParams = app.matchWrap();
        heroTitleParams.topMargin = app.dp(8);
        heroCard.addView(heroStatusTitle, heroTitleParams);

        heroStatusDetail = app.text("Нажмите кнопку выше, чтобы подключиться", 12, app.secondary, false);
        heroStatusDetail.setGravity(Gravity.CENTER);
        LinearLayout.LayoutParams heroDetailParams = app.matchWrap();
        heroDetailParams.topMargin = app.dp(4);
        heroCard.addView(heroStatusDetail, heroDetailParams);

        speedView = app.text("", 12, app.secondary, false);
        speedView.setGravity(Gravity.CENTER);
        LinearLayout.LayoutParams speedParams = app.matchWrap();
        speedParams.topMargin = app.dp(6);
        heroCard.addView(speedView, speedParams);

        LinearLayout.LayoutParams heroCardParams = app.matchWrap();
        heroCardParams.topMargin = app.dp(6);
        page.addView(heroCard, heroCardParams);
        app.staggerIn(heroCard, 30);

        // 2. Unified Key Management Card (no QR clutter on Home)
        LinearLayout keyCard = buildKeyCard();
        LinearLayout.LayoutParams keyCardParams = app.matchWrap();
        keyCardParams.topMargin = app.dp(14);
        page.addView(keyCard, keyCardParams);
        app.staggerIn(keyCard, 80);

        // 3. Starter Battery Optimization Recommendation (auto-hides once granted)
        batteryHintCard = buildBatteryHintCard();
        if (batteryHintCard != null) {
            LinearLayout.LayoutParams batteryParams = app.matchWrap();
            batteryParams.topMargin = app.dp(14);
            page.addView(batteryHintCard, batteryParams);
            app.staggerIn(batteryHintCard, 120);
        }

        exitShareCard = null;
        exitShareShown = null;
        if (MainActivity.MODE_EXIT.equals(app.connectionMode)) {
            exitShareCard = new LinearLayout(app);
            exitShareCard.setOrientation(LinearLayout.VERTICAL);
            exitShareCard.setGravity(Gravity.CENTER_HORIZONTAL);
            exitShareCard.setPadding(app.dp(16), app.dp(14), app.dp(16), app.dp(14));
            exitShareCard.setBackground(app.rounded(app.surface, app.border, 1, ThemedActivity.TILE_RADIUS));
            exitShareCard.setVisibility(View.GONE);
            LinearLayout.LayoutParams shareParams = app.matchWrap();
            shareParams.topMargin = app.dp(14);
            page.addView(exitShareCard, shareParams);
            refreshExitShareCard();
        }
        return app.wrapScroll(page);
    }

    private LinearLayout buildKeyCard() {
        Profile p = app.selectedProfile();
        LinearLayout card = new LinearLayout(app);
        card.setOrientation(LinearLayout.VERTICAL);
        card.setPadding(app.dp(16), app.dp(14), app.dp(16), app.dp(16));
        card.setBackground(app.rounded(app.surface, app.border, 1, 20));

        card.addView(app.label("КЛЮЧ ПОДКЛЮЧЕНИЯ"), app.matchWrap());

        LinearLayout row = new LinearLayout(app);
        row.setGravity(Gravity.CENTER_VERTICAL);
        row.setPadding(0, app.dp(10), 0, app.dp(4));
        if (p != null && app.profiles.size() > 1) {
            row.setClickable(true);
            row.setFocusable(true);
            row.setOnClickListener(v -> {
                app.tap(v);
                if (app.isConnectionRunning()) {
                    Toast.makeText(app, "Сначала отключитесь, затем меняйте ключ", Toast.LENGTH_SHORT).show();
                } else {
                    app.profilesPage.showProfileDropdown(v);
                }
            });
        }

        row.addView(app.iconBubble(p != null ? app.profileTransportIcon(p) : R.drawable.ic_key, p != null),
                new LinearLayout.LayoutParams(app.dp(40), app.dp(40)));
        LinearLayout copy = new LinearLayout(app);
        copy.setOrientation(LinearLayout.VERTICAL);
        LinearLayout.LayoutParams copyParams = new LinearLayout.LayoutParams(0, -2, 1f);
        copyParams.leftMargin = app.dp(12);
        copy.addView(app.text(p != null ? p.name : "Ключ не добавлен", 15, app.text, true));
        copy.addView(app.text(p != null ? app.profileTransportSummary(p) : "Получите ссылку в @AeroTunVPN_Bot",
                12, app.secondary, false));
        row.addView(copy, copyParams);

        if (p != null) {
            ImageButton deleteBtn = app.iconButton(R.drawable.ic_delete, "Удалить профиль «" + p.name + "»");
            deleteBtn.setOnClickListener(v -> {
                app.tap(v);
                app.deleteProfile(p);
            });
            row.addView(deleteBtn, new LinearLayout.LayoutParams(app.dp(38), app.dp(38)));
        }
        if (app.profiles.size() > 1) {
            row.addView(app.icon(R.drawable.ic_chevron_right, app.hint),
                    new LinearLayout.LayoutParams(app.dp(20), app.dp(20)));
        }
        card.addView(row, app.matchWrap());

        View actionBtn = p == null
                ? app.primaryButton("Вставить ключ подключения", app.shareLinks::importFromClipboard)
                : app.tonalButton(R.drawable.ic_link, "Заменить ключ подключения", app.shareLinks::importFromClipboard);
        LinearLayout.LayoutParams btnParams = new LinearLayout.LayoutParams(-1, app.dp(48));
        btnParams.topMargin = app.dp(12);
        card.addView(actionBtn, btnParams);
        return card;
    }

    private View buildBatteryHintCard() {
        PowerManager pm = app.getSystemService(PowerManager.class);
        if (pm == null || pm.isIgnoringBatteryOptimizations(app.getPackageName())) {
            return null;
        }
        LinearLayout card = new LinearLayout(app);
        card.setOrientation(LinearLayout.VERTICAL);
        card.setPadding(app.dp(16), app.dp(14), app.dp(16), app.dp(16));
        card.setBackground(app.rounded(app.surface, app.border, 1, 20));

        LinearLayout heading = new LinearLayout(app);
        heading.setGravity(Gravity.CENTER_VERTICAL);
        heading.addView(app.iconBubble(R.drawable.ic_power), new LinearLayout.LayoutParams(app.dp(36), app.dp(36)));
        LinearLayout copy = new LinearLayout(app);
        copy.setOrientation(LinearLayout.VERTICAL);
        LinearLayout.LayoutParams copyParams = new LinearLayout.LayoutParams(0, -2, 1f);
        copyParams.leftMargin = app.dp(12);
        copy.addView(app.text("Отключите экономию батареи", 14, app.text, true));
        copy.addView(app.text("Чтобы Android не прерывал подключение при выключенном экране",
                12, app.secondary, false));
        heading.addView(copy, copyParams);
        card.addView(heading, app.matchWrap());

        LinearLayout.LayoutParams btnParams = new LinearLayout.LayoutParams(-1, app.dp(48));
        btnParams.topMargin = app.dp(12);
        card.addView(app.tonalButton(R.drawable.ic_power, "Разрешить фоновую работу",
                app.settingsPage::requestIgnoreBatteryOptimizations), btnParams);
        return card;
    }

    private void refreshExitShareCard() {
        if (exitShareCard == null) return;
        String link = null;
        String error = null;
        if (OpenFluxExitService.isRunning()) {
            String ip = app.getLocalIpAddress();
            try {
                link = Mobile.exitShareLink(ip != null ? ip : "", "AeroTun " + Build.MODEL);
            } catch (Exception e) {
                error = e.getMessage();
            }
        }
        String shown = link != null ? link : error;
        if (java.util.Objects.equals(shown, exitShareShown)) return;
        exitShareShown = shown;
        exitShareCard.removeAllViews();
        if (shown == null) {
            exitShareCard.setVisibility(View.GONE);
            return;
        }
        exitShareCard.addView(app.text("ПОДКЛЮЧЕНИЕ ПО QR", 11, app.secondary, true));
        if (link == null) {
            TextView problem = app.text("QR недоступен: " + error, 13, app.text, false);
            LinearLayout.LayoutParams problemParams = app.matchWrap();
            problemParams.topMargin = app.dp(6);
            exitShareCard.addView(problem, problemParams);
        } else {
            try {
                byte[] png = Mobile.shareQRPNG(link, app.dp(220));
                ImageView qrView = new ImageView(app);
                qrView.setImageBitmap(BitmapFactory.decodeByteArray(png, 0, png.length));
                qrView.setBackground(app.rounded(Color.WHITE, Color.WHITE, 0, 12));
                qrView.setPadding(app.dp(6), app.dp(6), app.dp(6), app.dp(6));
                LinearLayout.LayoutParams qrParams = new LinearLayout.LayoutParams(app.dp(232), app.dp(232));
                qrParams.topMargin = app.dp(10);
                exitShareCard.addView(qrView, qrParams);
            } catch (Exception e) {
                exitShareCard.addView(app.text("QR недоступен: " + e.getMessage(), 13, app.text, false), app.matchWrap());
            }
            String copied = link;
            LinearLayout.LayoutParams copyBtnParams = app.buttonParams();
            exitShareCard.addView(app.tonalButton(R.drawable.ic_copy, "Копировать ссылку", () -> {
                ClipboardManager clipboard = (ClipboardManager) app.getSystemService(app.CLIPBOARD_SERVICE);
                if (clipboard != null) clipboard.setPrimaryClip(ClipData.newPlainText("AeroTun WhiteList", copied));
                Toast.makeText(app, "Ссылка скопирована", Toast.LENGTH_SHORT).show();
            }), copyBtnParams);
        }
        if (exitShareCard.getVisibility() != View.VISIBLE) {
            exitShareCard.setVisibility(View.VISIBLE);
            exitShareCard.setScaleX(0.9f);
            exitShareCard.setScaleY(0.9f);
            exitShareCard.setAlpha(0f);
            exitShareCard.animate().scaleX(1f).scaleY(1f).alpha(1f).setDuration(320)
                    .setInterpolator(new OvershootInterpolator()).start();
        }
    }

    void updateStatus() {
        if (tunnelButtonText == null || tunnelButton == null) return;
        if (batteryHintCard != null && batteryHintCard.getVisibility() == View.VISIBLE) {
            PowerManager pm = app.getSystemService(PowerManager.class);
            if (pm != null && pm.isIgnoringBatteryOptimizations(app.getPackageName())) {
                batteryHintCard.setVisibility(View.GONE);
            }
        }
        String state = app.connectionStatus();
        long connectedAt = app.connectionStartedAt();
        if (connectedAt == 0L) {
            uptimeView.setVisibility(View.GONE);
            speedView.setVisibility(View.GONE);
        } else {
            uptimeView.setVisibility(View.VISIBLE);
            uptimeView.setText(formatUptime(System.currentTimeMillis() - connectedAt));
            long sentPerSec = app.isExitMode() ? OpenFluxExitService.getSentPerSec()
                    : app.isProxyMode() ? OpenFluxProxyService.getSentPerSec() : OpenFluxTunnelService.getSentPerSec();
            long receivedPerSec = app.isExitMode() ? OpenFluxExitService.getReceivedPerSec()
                    : app.isProxyMode() ? OpenFluxProxyService.getReceivedPerSec() : OpenFluxTunnelService.getReceivedPerSec();
            speedView.setVisibility(View.VISIBLE);
            Profile p = app.selectedProfile();
            String carriers = Profile.carriersLabel(Mobile.currentTransports(),
                    p != null && p.stream ? p.transportType : "");
            speedView.setText("↑ " + OpenFluxTunnelService.formatSpeed(sentPerSec)
                    + "   ↓ " + OpenFluxTunnelService.formatSpeed(receivedPerSec)
                    + (carriers.isEmpty() ? "" : "  ·  " + carriers));
        }

        if (state != null && !state.equals(lastAnnouncedState)) {
            if ("Подключено".equals(state)) {
                app.vibrateSuccess();
                app.appendLog("[SUCCESS] Подключено (" + MainActivity.modeLabel(app.connectionMode) + ")");
            } else if ("Ошибка".equals(state)) {
                app.vibrateError();
            }
            lastAnnouncedState = state;
        }

        int tealAccent = Color.rgb(23, 153, 162);      // #1799A2
        int tealPressed = Color.rgb(18, 122, 130);     // #127A82
        int tealGlow = Color.rgb(45, 206, 214);        // #2DCED6
        int emerald = Color.rgb(16, 185, 129);         // #10B981
        int tunnelFill;
        int tunnelPressed;
        int tunnelStroke;
        boolean pulsing;
        boolean idle;

        String lastErr = app.connectionLastError();
        if ("Подключено".equals(state)) {
            tunnelButtonText.setText("Подключено");
            tunnelFill = tealAccent;
            tunnelPressed = tealPressed;
            tunnelStroke = tealGlow;
            pulsing = true;
            idle = false;
            if (heroCard != null) heroCard.setBackground(app.rounded(app.surface, tealGlow, 1, 24));
            if (heroStatusTitle != null) {
                heroStatusTitle.setText("Защита активна");
                heroStatusTitle.setTextColor(emerald);
            }
            if (heroStatusDetail != null) {
                heroStatusDetail.setText("Защищённое подключение активно");
                heroStatusDetail.setTextColor(app.secondary);
            }
        } else if ("Ошибка".equals(state)) {
            tunnelButtonText.setText("Ошибка");
            tunnelFill = Color.rgb(220, 38, 38);
            tunnelPressed = Color.rgb(185, 28, 28);
            tunnelStroke = Color.rgb(248, 113, 113);
            pulsing = false;
            idle = false;
            if (heroCard != null) heroCard.setBackground(app.rounded(app.surface, Color.rgb(239, 68, 68), 1, 24));
            if (heroStatusTitle != null) {
                heroStatusTitle.setText("Не удалось подключиться");
                heroStatusTitle.setTextColor(Color.rgb(248, 113, 113));
            }
            if (heroStatusDetail != null) {
                heroStatusDetail.setText(lastErr != null && !lastErr.isEmpty() ? lastErr : "Нажмите для повторной попытки");
                heroStatusDetail.setTextColor(app.secondary);
            }
        } else if (state != null && (state.contains("Подключ") || state.contains("Останав")
                || state.contains("Ожидание") || state.contains("Нужна"))) {
            tunnelButtonText.setText(state);
            tunnelFill = Color.rgb(217, 119, 6);
            tunnelPressed = Color.rgb(180, 83, 9);
            tunnelStroke = Color.rgb(251, 191, 36);
            pulsing = true;
            idle = false;
            if (heroCard != null) heroCard.setBackground(app.rounded(app.surface, app.border, 1, 24));
            if (heroStatusTitle != null) {
                heroStatusTitle.setText(state);
                heroStatusTitle.setTextColor(Color.rgb(251, 191, 36));
            }
            if (heroStatusDetail != null) {
                heroStatusDetail.setText(lastErr != null && !lastErr.isEmpty() ? lastErr : "Установка защищённого канала…");
                heroStatusDetail.setTextColor(app.secondary);
            }
        } else {
            tunnelButtonText.setText("Подключиться");
            tunnelFill = app.darkMode ? Color.rgb(25, 31, 40) : app.surface;
            tunnelPressed = app.border;
            tunnelStroke = tealAccent;
            pulsing = false;
            idle = true;
            if (heroCard != null) heroCard.setBackground(app.rounded(app.surface, app.border, 1, 24));
            if (heroStatusTitle != null) {
                heroStatusTitle.setText("Подключение остановлено");
                heroStatusTitle.setTextColor(app.text);
            }
            if (heroStatusDetail != null) {
                heroStatusDetail.setText("Нажмите кнопку выше, чтобы подключиться");
                heroStatusDetail.setTextColor(app.secondary);
            }
        }

        animateTunnelButtonFill(tunnelFill, tunnelPressed, tunnelStroke);
        setRingPulsing(pulsing);

        int contentColor = idle ? (app.darkMode ? Color.rgb(241, 245, 249) : app.text) : Color.WHITE;
        int iconColor = idle ? tealGlow : Color.WHITE;
        tunnelButtonText.setTextColor(contentColor);
        uptimeView.setTextColor(contentColor);
        if (tunnelPowerIcon != null) {
            tunnelPowerIcon.setImageTintList(ColorStateList.valueOf(iconColor));
        }

        refreshExitShareCard();

        if (lastErr != null && !lastErr.isEmpty() && !lastErr.equals(app.lastShownError)) {
            app.lastShownError = lastErr;
            app.appendLog("[ERROR] " + lastErr);
        }
    }

    void setRingPulsing(boolean pulsing) {
        if (ringPulse == null || ringWave == null) return;
        if (pulsing) {
            if (!ringPulse.isRunning()) ringPulse.start();
        } else if (ringPulse.isRunning()) {
            ringPulse.cancel();
            ringWave.setScaleX(1f);
            ringWave.setScaleY(1f);
            ringWave.setAlpha(0f);
        }
    }

    private String formatUptime(long millis) {
        long totalSeconds = millis / 1000;
        long hours = totalSeconds / 3600;
        long minutes = (totalSeconds % 3600) / 60;
        long seconds = totalSeconds % 60;
        return hours > 0
                ? String.format(java.util.Locale.US, "%d:%02d:%02d", hours, minutes, seconds)
                : String.format(java.util.Locale.US, "%02d:%02d", minutes, seconds);
    }

    private void animateTunnelButtonFill(int fill, int pressed, int stroke) {
        if (tunnelButton == null) return;
        if (ringWave != null) ringWave.setBackground(app.rounded(Color.TRANSPARENT, stroke, 2, 84));
        if (lastTunnelButtonFill == fill && lastTunnelStroke == stroke) return;
        int from = lastTunnelButtonFill == -1 ? fill : lastTunnelButtonFill;
        lastTunnelButtonFill = fill;
        lastTunnelPressed = pressed;
        lastTunnelStroke = stroke;
        ValueAnimator animator = ValueAnimator.ofArgb(from, fill);
        animator.setDuration(240);
        animator.addUpdateListener(a -> {
            GradientDrawable base = app.rounded((int) a.getAnimatedValue(), lastTunnelStroke, 2, 84);
            tunnelButton.setBackground(new RippleDrawable(
                    ColorStateList.valueOf(lastTunnelPressed),
                    base,
                    app.rounded(Color.WHITE, Color.TRANSPARENT, 0, 84)));
        });
        animator.start();
    }
}
