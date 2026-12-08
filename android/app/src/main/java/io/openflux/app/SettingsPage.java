package io.openflux.app;

import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Intent;
import android.graphics.Bitmap;
import android.graphics.Color;
import android.graphics.Typeface;
import android.net.Uri;
import android.os.PowerManager;
import android.provider.Settings;
import android.text.InputType;
import android.text.method.PasswordTransformationMethod;
import android.view.Gravity;
import android.view.View;
import android.widget.Button;
import android.widget.EditText;
import android.widget.ImageButton;
import android.widget.ImageView;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.Switch;
import android.widget.TextView;
import android.widget.Toast;
import java.security.SecureRandom;
import java.util.HashSet;
import java.util.LinkedHashSet;
import com.google.zxing.BarcodeFormat;
import com.google.zxing.WriterException;
import com.google.zxing.common.BitMatrix;
import com.google.zxing.qrcode.QRCodeWriter;
import android.util.Base64;

// The Settings tab: its list, and each section's page (mode and proxy,
// network, apps, routing, look, JS transports, about). A page edits a
// draft that "Сохранить настройки" applies to MainActivity's live settings.
final class SettingsPage {
    private final MainActivity app;
    static final int SETTINGS_MODE = 0;
    private static final int SETTINGS_STABILITY = 1;
    static final int SETTINGS_APPS = 2;
    private static final int SETTINGS_ADVANCED = 3;
    private static final int SETTINGS_ABOUT = 4;
    private static final int SETTINGS_ROUTING = 5;
    private static final int SETTINGS_SCRIPTS = 6;
    int settingsSubTab = SETTINGS_STABILITY;
    boolean settingsDetailOpen;
    EditText dnsInput;
    EditText mtuInput;
    EditText proxyPortInput;
    EditText proxyUsernameInput;
    EditText proxyPasswordInput;
    private ImageButton proxyPasswordVisibilityButton;
    // The proxy address card on «Режим работы», redrawn from the draft as
    // its fields change.
    private LinearLayout proxyShareCard;
    ScriptsPanel scriptsPanel;

    // Draft state for the Network/Mode settings sub-pages: edits only take
    // effect when "Применить" is pressed, not just by navigating away (see
    // applyNetworkSettings/applyModeSettings). Seeded from the live fields
    // each time the corresponding sub-page opens (openSettingsDetail).
    private String editorDnsServer = "";

    private boolean editorDnsAuto = true;
    private int editorMtu;
    private boolean editorKillSwitchEnabled = false;
    private String editorConnectionMode = MainActivity.MODE_TUNNEL;
    private int editorProxyPort = MainActivity.DEFAULT_PROXY_PORT;
    private boolean editorProxyLanAccess;
    private boolean editorProxyAuthEnabled;
    private boolean editorDarkMode;
    private boolean editorAutoScroll;
    String editorAppFilterMode = AppFilter.MODE_OFF;
    final LinkedHashSet<String> editorSelectedApps = new LinkedHashSet<>();
    private boolean proxyPasswordVisible;
    private final LinkedHashSet<String> editorEnabledDomainPresets = new LinkedHashSet<>();
    private EditText customDomainsInput;

    // The settings search: the query stays while a found section is open, so
    // "back" returns to the results; pendingHighlight is the row to light up
    // once that section is shown.
    String searchQuery = "";
    private String pendingHighlight;
    private LinearLayout settingsList;

    SettingsPage(MainActivity app) {
        this.app = app;
    }

    // A row the search finds: its section, icon and title, the text on the
    // page to light up (usually the title itself), and other words people
    // may type for it.
    static final class SearchItem {
        final int tab, icon;
        final String title, target, words;

        SearchItem(int tab, int icon, String title, String target, String words) {
            this.tab = tab;
            this.icon = icon;
            this.title = title;
            this.target = target;
            this.words = words;
        }
    }

    // Titles here must match the rows built below, or the highlight finds
    // nothing (the section still opens).
    static java.util.List<SearchItem> searchItems() {
        java.util.List<SearchItem> items = new java.util.ArrayList<>(java.util.Arrays.asList(
                item(SETTINGS_STABILITY, R.drawable.ic_power, "Отключить оптимизацию батареи", "батарея фон энергосбережение"),
                item(SETTINGS_STABILITY, R.drawable.ic_lock, "Постоянный VPN (Always-on)", "постоянный vpn автозапуск always on"),
                item(SETTINGS_STABILITY, R.drawable.ic_lock, "Kill Switch", "килл свитч блокировка обрыв утечки сеть"),
                item(SETTINGS_APPS, R.drawable.ic_apps, "Все приложения", "фильтр приложений"),
                item(SETTINGS_APPS, R.drawable.ic_apps, "Только выбранные", "белый список whitelist"),
                item(SETTINGS_APPS, R.drawable.ic_apps, "Все, кроме выбранных", "черный список blacklist исключения"),
                item(SETTINGS_APPS, R.drawable.ic_apps, "Показать системные приложения", "системные")));
        for (DomainFilter.Preset preset : DomainFilter.PRESETS) {
            items.add(item(SETTINGS_ROUTING, presetIcon(preset.id), preset.title, "обход " + preset.description));
        }
        items.addAll(java.util.Arrays.asList(
                new SearchItem(SETTINGS_ROUTING, R.drawable.ic_routing, "Свои домены", "СВОИ ДОМЕНЫ", "домены сайты обход"),
                item(SETTINGS_ADVANCED, R.drawable.ic_public, "DNS-сервер: по умолчанию", "dns 9.9.9.9 quad9 сеть"),
                item(SETTINGS_ADVANCED, R.drawable.ic_public, "Свой DNS", "dns сервер адрес сеть"),
                item(SETTINGS_ADVANCED, R.drawable.ic_settings, "MTU пакета", "mtu размер пакета сеть"),
                item(SETTINGS_ADVANCED, R.drawable.ic_dark_mode, "Тёмная тема", "тема светлая ночная оформление"),
                item(SETTINGS_ADVANCED, R.drawable.ic_terminal, "Автопрокрутка логов", "журнал логи прокрутка"),
                new SearchItem(SETTINGS_ADVANCED, R.drawable.ic_qr_scan, "Импорт по QR-коду", "РЕЗЕРВНЫЙ ИМПОРТ ПО QR",
                        "qr камера фото код профиль"),
                new SearchItem(SETTINGS_ABOUT, R.drawable.ic_apps, "Версия приложения", BuildConfig.VERSION_NAME,
                        "обновление версия"),
                new SearchItem(SETTINGS_ABOUT, R.drawable.ic_code, "Версия ядра", BuildConfig.CORE_VERSION,
                        "core версия совместимость"),
                new SearchItem(SETTINGS_ABOUT, R.drawable.ic_telegram, "Telegram-чат", "Telegram",
                        "телеграм поддержка бот чат помощь"),
                new SearchItem(SETTINGS_ABOUT, R.drawable.ic_code, "Лицензия GPLv3 и исходный код", "GPLv3 NOTICE",
                        "лицензия gpl gplv3 notice исходники код")));
        return items;
    }

    private static SearchItem item(int tab, int icon, String title, String words) {
        return new SearchItem(tab, icon, title, title, words);
    }

    private static String normalize(String value) {
        return value.toLowerCase(java.util.Locale.ROOT).replace('ё', 'е').trim();
    }

    // The rows a query finds: every word of it must appear in the row's
    // title, its extra words or its section's name. Empty query, no rows.
    static java.util.List<SearchItem> search(String query) {
        java.util.List<SearchItem> found = new java.util.ArrayList<>();
        String[] words = normalize(query).split("\\s+");
        if (words[0].isEmpty()) return found;
        for (SearchItem item : searchItems()) {
            String haystack = normalize(item.title + " " + item.words + " " + settingsSectionTitle(item.tab));
            boolean match = true;
            for (String word : words) match &= haystack.contains(word);
            if (match) found.add(item);
        }
        return found;
    }

    void openSettingsDetail(int tab) {
        if (tab == SETTINGS_MODE || tab == SETTINGS_SCRIPTS) tab = SETTINGS_STABILITY;
        if (settingsDetailOpen && settingsSubTab == tab) return;
        settingsDetailOpen = true;
        settingsSubTab = tab;
        if (tab == SETTINGS_STABILITY) {
            editorKillSwitchEnabled = app.killSwitchEnabled;
        } else if (tab == SETTINGS_ADVANCED) {
            editorDnsServer = app.dnsServer;
            editorDnsAuto = app.dnsServer.isEmpty();
            editorMtu = app.mtu;
            editorDarkMode = app.darkMode;
            editorAutoScroll = app.autoScroll;
        } else if (tab == SETTINGS_APPS) {
            editorAppFilterMode = app.appFilterMode;
            editorSelectedApps.clear();
            editorSelectedApps.addAll(app.selectedApps);
        } else if (tab == SETTINGS_ROUTING) {
            editorEnabledDomainPresets.clear();
            editorEnabledDomainPresets.addAll(app.enabledDomainPresets);
        }
        app.showPage(MainActivity.PAGE_SETTINGS);
    }

    void closeSettingsDetail() {
        if (!settingsDetailOpen) return;
        settingsDetailOpen = false;
        app.showPage(MainActivity.PAGE_SETTINGS);
    }

    View buildSettingsPage() {
        LinearLayout page = app.page();
        // When the focused search field goes with the old page, focus lands
        // on the page itself rather than the first field on the new one.
        page.setFocusableInTouchMode(true);
        page.setDescendantFocusability(android.view.ViewGroup.FOCUS_BEFORE_DESCENDANTS);
        page.addView(buildSettingsHeader());

        if (!settingsDetailOpen) {
            LinearLayout.LayoutParams searchParams = new LinearLayout.LayoutParams(-1, app.dp(48));
            searchParams.topMargin = app.dp(16);
            page.addView(buildSearchField(), searchParams);
            LinearLayout.LayoutParams listParams = new LinearLayout.LayoutParams(-1, 0, 1f);
            listParams.topMargin = app.dp(12);
            listParams.bottomMargin = app.dp(10);
            page.addView(buildSettingsList(), listParams);
            return page;
        }

        // The scripts tab acts at once, like the about tab has nothing to save.
        boolean showSave = settingsSubTab != SETTINGS_ABOUT && settingsSubTab != SETTINGS_SCRIPTS;
        LinearLayout.LayoutParams contentParams = new LinearLayout.LayoutParams(-1, 0, 1f);
        contentParams.topMargin = app.dp(16);
        if (!showSave) contentParams.bottomMargin = app.dp(10);
        View subTab = buildSettingsSubTabContent();
        // The pinned save button already clears the nav pill; the scroll
        // needs no room of its own for it.
        if (showSave && subTab instanceof ScrollView) ThemedActivity.scrollBottom(subTab, app.dp(8));
        page.addView(subTab, contentParams);
        if (pendingHighlight != null) {
            String target = pendingHighlight;
            pendingHighlight = null;
            // After the page has laid out and started fading in.
            subTab.postDelayed(() -> highlight(subTab, target), 120);
        }

        if (showSave) {
            Button save = app.primaryButton("Сохранить настройки", () -> {
                if (settingsSubTab == SETTINGS_STABILITY) applyStabilitySettings();
                else if (settingsSubTab == SETTINGS_ADVANCED) {
                    if (!applyAdvancedSettings()) return;
                } else if (settingsSubTab == SETTINGS_APPS) {
                    if (AppFilter.MODE_WHITELIST.equals(editorAppFilterMode) && editorSelectedApps.isEmpty()) {
                        Toast.makeText(app, "Выберите хотя бы одно приложение для белого списка", Toast.LENGTH_LONG).show();
                        return;
                    }
                    applyAppsSettings();
                } else if (settingsSubTab == SETTINGS_ROUTING) applyRoutingSettings();
                Toast.makeText(app, "Настройки сохранены", Toast.LENGTH_SHORT).show();
            });
            LinearLayout.LayoutParams saveParams = new LinearLayout.LayoutParams(-1, app.dp(52));
            saveParams.topMargin = app.dp(14);
            // This button sits outside the scrollable section (as a fixed
            // footer), so it needs its own clearance from the nav pill -
            // the scroll section's internal padding doesn't cover it.
            saveParams.bottomMargin = app.navClearance();
            page.addView(save, saveParams);
            app.pinnedSave = save;
            if (app.keyboardOpen) save.setVisibility(View.GONE);
        }
        return page;
    }

    private View buildSettingsHeader() {
        LinearLayout header = new LinearLayout(app);
        header.setOrientation(LinearLayout.HORIZONTAL);
        header.setGravity(Gravity.CENTER_VERTICAL);
        if (settingsDetailOpen) {
            ImageButton back = app.iconButton(R.drawable.ic_arrow_back, "Назад к настройкам");
            back.setOnClickListener(v -> {
                app.bounce(v);
                closeSettingsDetail();
            });
            LinearLayout.LayoutParams backParams = new LinearLayout.LayoutParams(app.dp(44), app.dp(44));
            backParams.rightMargin = app.dp(6);
            header.addView(back, backParams);
            header.addView(app.text(settingsSectionTitle(settingsSubTab), 22, app.text, true),
                    new LinearLayout.LayoutParams(0, -2, 1f));
        } else {
            LinearLayout titles = new LinearLayout(app);
            titles.setOrientation(LinearLayout.VERTICAL);
            titles.addView(app.text("Настройки", 25, app.text, true));
            TextView hint = app.text("Параметры сети применяются при следующем подключении.", 12, app.secondary, false);
            LinearLayout.LayoutParams hintParams = app.matchWrap();
            hintParams.topMargin = app.dp(4);
            titles.addView(hint, hintParams);
            header.addView(titles, new LinearLayout.LayoutParams(0, -2, 1f));
        }
        return header;
    }

    static String settingsSectionTitle(int tab) {
        switch (tab) {
            case SETTINGS_APPS: return "Приложения";
            case SETTINGS_ROUTING: return "Исключения сайтов";
            case SETTINGS_ADVANCED: return "Для продвинутых";
            case SETTINGS_ABOUT: return "О приложении";
            case SETTINGS_STABILITY:
            default: return "Стабильность и защита";
        }
    }

    private View buildSettingsList() {
        ScrollView scroll = new ScrollView(app);
        scroll.setFillViewport(true);
        scroll.setClipToPadding(false);
        scroll.setVerticalScrollBarEnabled(false);
        LinearLayout list = new LinearLayout(app);
        list.setOrientation(LinearLayout.VERTICAL);
        // Inside the list, not on the scroll: see scrollBottom.
        list.setPadding(0, 0, 0, app.navClearance());
        settingsList = list;
        fillSettingsList();
        scroll.addView(list, new ScrollView.LayoutParams(-1, -2));
        return scroll;
    }

    // The sections, or while there is a query the rows that match it.
    private void fillSettingsList() {
        LinearLayout list = settingsList;
        list.removeAllViews();
        if (!normalize(searchQuery).isEmpty()) {
            for (SearchItem item : search(searchQuery)) {
                list.addView(settingsListRow(item.icon, item.title, settingsSectionTitle(item.tab), () -> {
                    hideKeyboard(list);
                    pendingHighlight = item.target;
                    openSettingsDetail(item.tab);
                }));
            }
            if (list.getChildCount() == 0) {
                TextView empty = app.text("Ничего не найдено", 13, app.secondary, false);
                empty.setGravity(Gravity.CENTER);
                empty.setPadding(0, app.dp(24), 0, 0);
                list.addView(empty, app.matchWrap());
                return;
            }
            app.groupTiles(list);
            return;
        }
        // Short groups by purpose: keep main client list clean, move technical network options into Advanced.
        addSettingsGroup(list, "ПОДКЛЮЧЕНИЕ",
                settingsListRow(R.drawable.ic_power, "Стабильность и защита",
                        "Батарея, постоянный VPN, Kill Switch", SETTINGS_STABILITY),
                settingsListRow(R.drawable.ic_apps, "Приложения",
                        "Какие приложения работают через VPN", SETTINGS_APPS),
                settingsListRow(R.drawable.ic_routing, "Исключения сайтов",
                        "Сайты РФ и банки без VPN", SETTINGS_ROUTING));
        addSettingsGroup(list, "СИСТЕМА",
                settingsListRow(R.drawable.ic_settings, "Для продвинутых",
                        "Свой DNS, MTU, тема и автопрокрутка логов", SETTINGS_ADVANCED),
                settingsListRow(R.drawable.ic_info, "О приложении",
                        "Версия, поддержка и лицензия GPLv3", SETTINGS_ABOUT));
    }

    private void addSettingsGroup(LinearLayout list, String title, View... rows) {
        list.addView(app.sectionTitle(list, title));
        LinearLayout group = new LinearLayout(app);
        group.setOrientation(LinearLayout.VERTICAL);
        for (View row : rows) group.addView(row, app.matchWrap());
        app.groupTiles(group);
        list.addView(group, app.tileParams());
    }

    private View buildSearchField() {
        LinearLayout row = new LinearLayout(app);
        row.setGravity(Gravity.CENTER_VERTICAL);
        row.setBackground(app.rounded(app.surface, app.border, 1, 24));
        EditText input = app.settingInput("Поиск настроек", searchQuery,
                InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS);
        input.setContentDescription("Поиск настроек");
        input.setImeOptions(android.view.inputmethod.EditorInfo.IME_ACTION_SEARCH);
        input.setPadding(app.dp(10), 0, 0, 0);
        LinearLayout.LayoutParams iconParams = new LinearLayout.LayoutParams(app.dp(20), app.dp(20));
        iconParams.leftMargin = app.dp(16);
        row.addView(app.icon(R.drawable.ic_search, app.hint), iconParams);
        row.addView(input, new LinearLayout.LayoutParams(0, -1, 1f));
        ImageButton clear = app.iconButton(R.drawable.ic_close, "Очистить поиск");
        clear.setVisibility(searchQuery.isEmpty() ? View.INVISIBLE : View.VISIBLE);
        clear.setOnClickListener(v -> {
            app.tap(v);
            input.setText("");
        });
        row.addView(clear, new LinearLayout.LayoutParams(app.dp(48), -1));
        input.setOnEditorActionListener((v, actionId, event) -> {
            hideKeyboard(v);
            return true;
        });
        input.addTextChangedListener(new android.text.TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int start, int count, int after) { }
            @Override public void onTextChanged(CharSequence s, int start, int before, int count) { }
            @Override public void afterTextChanged(android.text.Editable s) {
                boolean wasSearching = !searchQuery.trim().isEmpty();
                searchQuery = s.toString();
                boolean searching = !searchQuery.trim().isEmpty();
                clear.setVisibility(searchQuery.isEmpty() ? View.INVISIBLE : View.VISIBLE);
                fillSettingsList();
                // Sections and results swap with a short fade; typing within
                // the results just refreshes them.
                if (wasSearching != searching) {
                    settingsList.setAlpha(0f);
                    settingsList.animate().alpha(1f).setDuration(180)
                            .setInterpolator(ThemedActivity.EMPHASIZED).start();
                }
            }
        });
        return row;
    }

    // "Back" on the results clears the query before it leaves Settings.
    boolean clearSearch() {
        if (searchQuery.isEmpty()) return false;
        searchQuery = "";
        app.showPage(MainActivity.PAGE_SETTINGS);
        return true;
    }

    private void hideKeyboard(View view) {
        android.view.inputmethod.InputMethodManager keyboard =
                app.getSystemService(android.view.inputmethod.InputMethodManager.class);
        if (keyboard != null) keyboard.hideSoftInputFromWindow(view.getWindowToken(), 0);
    }

    // Lights up the row a search result named, as Android's settings do: the
    // page scrolls it to the middle and an accent wash pulses over it twice.
    private void highlight(View page, String target) {
        View found = findText(page, target);
        if (found == null || !found.isShown()) return;
        // The text sits in its row's copy column; the row is the first
        // ancestor with a tile, short of the page itself.
        View row = found;
        while (row.getBackground() == null && row.getParent() instanceof View) {
            View parent = (View) row.getParent();
            if (parent == page || parent instanceof ScrollView || parent.getParent() instanceof ScrollView
                    || parent instanceof androidx.recyclerview.widget.RecyclerView) break;
            row = parent;
        }
        for (View v = row; v.getParent() instanceof View; v = (View) v.getParent()) {
            if (!(v.getParent() instanceof ScrollView)) continue;
            ScrollView scroll = (ScrollView) v.getParent();
            int y = 0;
            for (View step = row; step != scroll; step = (View) step.getParent()) y += step.getTop();
            scroll.smoothScrollTo(0, Math.max(0, y - (scroll.getHeight() - row.getHeight()) / 2));
            break;
        }
        android.graphics.drawable.GradientDrawable wash = new android.graphics.drawable.GradientDrawable();
        wash.setColor(app.accent);
        wash.setCornerRadii(cornerRadii(row.getBackground()));
        wash.setAlpha(0);
        View lit = row;
        lit.setForeground(wash);
        android.animation.ValueAnimator pulse = android.animation.ValueAnimator.ofInt(0, 70, 0, 70, 0);
        pulse.setDuration(1600);
        pulse.setStartDelay(250);
        pulse.addUpdateListener(a -> wash.setAlpha((int) a.getAnimatedValue()));
        pulse.addListener(new android.animation.AnimatorListenerAdapter() {
            @Override public void onAnimationEnd(android.animation.Animator animation) {
                lit.setForeground(null);
            }
        });
        pulse.start();
    }

    private static View findText(View view, String target) {
        if (view instanceof TextView && target.contentEquals(((TextView) view).getText())) return view;
        if (!(view instanceof android.view.ViewGroup)) return null;
        android.view.ViewGroup group = (android.view.ViewGroup) view;
        for (int i = 0; i < group.getChildCount(); i++) {
            View found = findText(group.getChildAt(i), target);
            if (found != null) return found;
        }
        return null;
    }

    // The tile's own corners, so the wash covers it exactly.
    private float[] cornerRadii(android.graphics.drawable.Drawable background) {
        if (background instanceof android.graphics.drawable.LayerDrawable
                && ((android.graphics.drawable.LayerDrawable) background).getNumberOfLayers() > 0) {
            background = ((android.graphics.drawable.LayerDrawable) background).getDrawable(0);
        }
        if (background instanceof android.graphics.drawable.GradientDrawable) {
            android.graphics.drawable.GradientDrawable shape = (android.graphics.drawable.GradientDrawable) background;
            if (shape.getCornerRadii() != null) return shape.getCornerRadii();
            float r = shape.getCornerRadius();
            return new float[]{r, r, r, r, r, r, r, r};
        }
        return app.radii(10);
    }

    private View settingsListRow(int iconRes, String titleValue, String detailValue, int tab) {
        return settingsListRow(iconRes, titleValue, detailValue, () -> openSettingsDetail(tab));
    }

    private View settingsListRow(int iconRes, String titleValue, String detailValue, Runnable open) {
        LinearLayout row = new LinearLayout(app);
        row.setGravity(Gravity.CENTER_VERTICAL);
        row.setPadding(app.dp(14), app.dp(14), app.dp(14), app.dp(14));
        row.setClickable(true);
        row.setFocusable(true);
        row.addView(app.iconBubble(iconRes), new LinearLayout.LayoutParams(app.dp(40), app.dp(40)));
        LinearLayout copy = new LinearLayout(app);
        copy.setOrientation(LinearLayout.VERTICAL);
        LinearLayout.LayoutParams copyParams = new LinearLayout.LayoutParams(0, -2, 1f);
        copyParams.leftMargin = app.dp(16);
        copy.addView(app.text(titleValue, 15, app.text, true));
        copy.addView(app.text(detailValue, 12, app.secondary, false));
        row.addView(copy, copyParams);
        row.addView(app.icon(R.drawable.ic_chevron_right, app.hint), new LinearLayout.LayoutParams(app.dp(20), app.dp(20)));
        row.setOnClickListener(v -> {
            app.bounce(v);
            open.run();
        });
        return row;
    }

    private View buildSettingsSubTabContent() {
        switch (settingsSubTab) {
            case SETTINGS_APPS:
                return app.appPicker.buildAppsSettings();
            case SETTINGS_ROUTING:
                return app.wrapScroll(buildRoutingSettings());
            case SETTINGS_ADVANCED:
                return app.wrapScroll(buildAdvancedSettings());
            case SETTINGS_ABOUT:
                return app.wrapScroll(buildAboutSettings());
            case SETTINGS_STABILITY:
            default:
                return app.wrapScroll(buildStabilitySettings());
        }
    }

    private View buildModeSettings() {
        LinearLayout section = app.page();
        section.addView(app.introText(
                "Туннель направляет через систему весь трафик устройства. "
                        + "Прокси поднимает локальный SOCKS5-сервер без запроса разрешения на туннель - "
                        + "адрес нужно указать вручную в приложениях, которые поддерживают прокси."));

        String[] modes = {MainActivity.MODE_TUNNEL, MainActivity.MODE_PROXY};
        Runnable[] onModeChanged = new Runnable[1];
        View modeChoice = app.choiceList(new String[][]{
                {"Туннель", "Весь трафик устройства"},
                {"Прокси (SOCKS5)", "Без системного туннеля"},
        }, new int[]{R.drawable.ic_lock, R.drawable.ic_swap},
                Math.max(0, java.util.Arrays.asList(modes).indexOf(editorConnectionMode)), i -> {
            editorConnectionMode = modes[i];
            onModeChanged[0].run();
        });
        section.addView(modeChoice, app.tileParams());

        // The proxy's own settings, shown with their title only in proxy mode.
        LinearLayout proxyBlock = new LinearLayout(app);
        proxyBlock.setOrientation(LinearLayout.VERTICAL);
        app.setInitialVisibility(proxyBlock, MainActivity.MODE_PROXY.equals(editorConnectionMode));
        LinearLayout.LayoutParams proxyBlockParams = app.matchWrap();
        proxyBlockParams.topMargin = app.dp(ThemedActivity.SECTION_GAP);
        section.addView(proxyBlock, proxyBlockParams);
        proxyBlock.addView(app.sectionTitle(proxyBlock, "ПРОКСИ (SOCKS5)"));

        proxyPortInput = app.settingInput("Порт", String.valueOf(editorProxyPort), InputType.TYPE_CLASS_NUMBER);
        proxyBlock.addView(app.settingRow(R.drawable.ic_swap, "Локальный порт", proxyPortInput), app.tileParams());

        Switch lanSwitch = app.settingSwitch(R.drawable.ic_public, "Доступ из локальной сети",
                "Прокси станет виден другим устройствам в этой же Wi-Fi/LAN", editorProxyLanAccess);
        proxyBlock.addView((View) lanSwitch.getTag(), app.tileParams());


        Switch authSwitch = app.settingSwitch(R.drawable.ic_lock, "Логин и пароль",
                "Требовать авторизацию для подключения к прокси", editorProxyAuthEnabled);
        View authRow = (View) authSwitch.getTag();
        app.setInitialVisibility(authRow, editorProxyLanAccess);
        proxyBlock.addView(authRow, app.tileParams());
        View lanWarningHint = app.fieldHint(
                "Без пароля прокси в локальной сети открыт для всех: любой в этой Wi-Fi сможет "
                        + "ходить в интернет через ваш туннель.");
        app.setInitialVisibility(lanWarningHint, editorProxyLanAccess);
        proxyBlock.addView(lanWarningHint);

        LinearLayout credentialsBlock = new LinearLayout(app);
        credentialsBlock.setOrientation(LinearLayout.VERTICAL);
        app.setInitialVisibility(credentialsBlock, editorProxyLanAccess && editorProxyAuthEnabled);
        // Starts with a floating-label field, which keeps its own room above.
        LinearLayout.LayoutParams credentialsParams = app.tileParams();
        credentialsParams.topMargin = app.fieldParams().topMargin;
        proxyBlock.addView(credentialsBlock, credentialsParams);

        proxyUsernameInput = app.settingInput("Логин", app.proxyUsername, InputType.TYPE_CLASS_TEXT);
        credentialsBlock.addView(app.iconTextField(R.drawable.ic_person, proxyUsernameInput, null),
                new LinearLayout.LayoutParams(-1, app.dp(ThemedActivity.FIELD_HEIGHT)));
        LinearLayout.LayoutParams passwordParams = new LinearLayout.LayoutParams(-1, app.dp(ThemedActivity.FIELD_HEIGHT));
        passwordParams.topMargin = app.dp(ThemedActivity.TILE_GAP);
        credentialsBlock.addView(buildProxyPasswordField(), passwordParams);

        Button generateCreds = new Button(app);
        generateCreds.setText("Сгенерировать логин и пароль");
        generateCreds.setAllCaps(false);
        generateCreds.setTextColor(app.accent);
        generateCreds.setTextSize(13);
        generateCreds.setStateListAnimator(null);
        generateCreds.setBackground(app.ripple(Color.TRANSPARENT, 9));
        generateCreds.setOnClickListener(v -> {
            app.bounce(v);
            generateProxyCredentials();
        });
        LinearLayout.LayoutParams generateParams = new LinearLayout.LayoutParams(-1, app.dp(44));
        generateParams.topMargin = app.dp(2);
        credentialsBlock.addView(generateCreds, generateParams);

        proxyBlock.addView(buildProxyShareCard(), app.tileParams());

        section.addView(app.sectionTitle(section, "НАДЁЖНОСТЬ"));
        LinearLayout batteryRow = app.cardRow(R.drawable.ic_power, "Отключить оптимизацию батареи",
                "Чтобы система не убивала соединение в фоне");
        batteryRow.setClickable(true);
        batteryRow.setFocusable(true);
        batteryRow.setOnClickListener(v -> {
            app.bounce(v);
            requestIgnoreBatteryOptimizations();
        });
        section.addView(batteryRow, app.tileParams());

        LinearLayout alwaysOnRow = app.cardRow(R.drawable.ic_lock, "Настройки Always-on Tunnel",
                "Включите \"Блокировать соединения без туннеля\" для защиты от утечек при обрыве");
        alwaysOnRow.setClickable(true);
        alwaysOnRow.setFocusable(true);
        alwaysOnRow.setOnClickListener(v -> {
            app.bounce(v);
            app.startActivity(new Intent(Settings.ACTION_VPN_SETTINGS));
        });
        app.setInitialVisibility(alwaysOnRow, MainActivity.MODE_TUNNEL.equals(editorConnectionMode));
        section.addView(alwaysOnRow, app.tileParams());

        onModeChanged[0] = () -> {
            app.setViewVisibleAnimated(proxyBlock, MainActivity.MODE_PROXY.equals(editorConnectionMode));
            app.setViewVisibleAnimated(alwaysOnRow, MainActivity.MODE_TUNNEL.equals(editorConnectionMode));
        };

        lanSwitch.setOnCheckedChangeListener((button, checked) -> {
            app.tap(button);
            editorProxyLanAccess = checked;
            fillProxyShareCard();
            app.setViewVisibleAnimated(authRow, checked);
            app.setViewVisibleAnimated(lanWarningHint, checked);
            app.setViewVisibleAnimated(credentialsBlock, checked && editorProxyAuthEnabled);
        });

        authSwitch.setOnCheckedChangeListener((button, checked) -> {
            app.tap(button);
            editorProxyAuthEnabled = checked;
            app.setViewVisibleAnimated(credentialsBlock, checked);
            fillProxyShareCard();
        });
        android.text.TextWatcher redrawCard = new android.text.TextWatcher() {
            @Override public void beforeTextChanged(CharSequence t, int start, int count, int after) { }
            @Override public void onTextChanged(CharSequence t, int start, int before, int count) { }
            @Override public void afterTextChanged(android.text.Editable e) { fillProxyShareCard(); }
        };
        proxyPortInput.addTextChangedListener(redrawCard);
        proxyUsernameInput.addTextChangedListener(redrawCard);
        proxyPasswordInput.addTextChangedListener(redrawCard);

        return section;
    }

    // Commits the Mode/Proxy draft fields to the live settings. Called by the
    // generic "Сохранить настройки" button in buildSettingsPage() - editing
    // these fields and pressing back without it discards the draft.
    private void applyModeSettings() {
        // If the mode is actually changing while the OLD mode's service is
        // still connected, isConnectionRunning() below would start checking
        // the NEW mode's (not yet started) service and show "not connected" -
        // while the old service keeps running unseen in the background,
        // holding the VPN slot or the proxy port. Stop it explicitly instead
        // of orphaning it.
        boolean modeChanging = !editorConnectionMode.equals(app.connectionMode);
        String oldMode = app.connectionMode;
        boolean oldWasRunning = app.isConnectionRunning();

        app.connectionMode = editorConnectionMode;
        app.proxyLanAccess = editorProxyLanAccess;
        app.proxyAuthEnabled = editorProxyAuthEnabled;
        int newPort;
        try {
            newPort = Integer.parseInt(proxyPortInput.getText().toString().trim());
        } catch (NumberFormatException ignored) {
            newPort = MainActivity.DEFAULT_PROXY_PORT;
        }
        app.proxyPort = Math.max(1024, Math.min(65535, newPort));
        app.proxyUsername = proxyUsernameInput.getText().toString().trim();
        app.proxyPassword = proxyPasswordInput.getText().toString().trim();
        app.persistSettings();

        if (modeChanging && oldWasRunning) {
            app.stopConnection(oldMode);
            app.appendLog("Режим изменён - предыдущее соединение (" + MainActivity.modeLabel(oldMode) + ") остановлено");
        }
    }

    // buildProxyShareCard renders the socks:// link (and a QR encoding it)
    // that another device can use to add this proxy in an app like Happ or
    // Telegram, using whatever host/port/credentials are currently saved.
    // It reflects state as of when this settings screen was built, not live
    // as the user edits fields above - consistent with how other settings
    // here only take effect after being saved/reopened.
    private View buildProxyShareCard() {
        proxyShareCard = new LinearLayout(app);
        proxyShareCard.setOrientation(LinearLayout.VERTICAL);
        fillProxyShareCard();
        return proxyShareCard;
    }

    // The address other apps or devices connect to, from what is on the page
    // now (saved or not): copy and share buttons, and a QR code when another
    // device can reach it.
    private void fillProxyShareCard() {
        if (proxyShareCard == null) return;
        proxyShareCard.removeAllViews();
        boolean lan = editorProxyLanAccess;
        String link = proxyShareLink();
        LinearLayout card = aboutCard(R.drawable.ic_link, "Адрес прокси", lan
                ? "Для устройств в этой же Wi-Fi или локальной сети: скопируйте адрес или "
                        + "отсканируйте QR-код с другого устройства."
                : "Только для приложений на этом телефоне. Чтобы подключить другое устройство, "
                        + "включите доступ из локальной сети.");
        card.setBackground(app.rounded(app.surface, app.border, 1, ThemedActivity.TILE_RADIUS));

        TextView address = app.text(link, 13, app.text, false);
        address.setTypeface(Typeface.MONOSPACE);
        address.setTextIsSelectable(true);
        address.setPadding(app.dp(14), app.dp(12), app.dp(14), app.dp(12));
        address.setBackground(app.rounded(app.tonal(0.1f), Color.TRANSPARENT, 0, 12));
        LinearLayout.LayoutParams addressParams = app.matchWrap();
        addressParams.topMargin = app.dp(12);
        card.addView(address, addressParams);

        LinearLayout.LayoutParams buttonsParams = app.matchWrap();
        buttonsParams.topMargin = app.dp(12);
        card.addView(buttonPair(
                cardButton(R.drawable.ic_copy, "Копировать", () -> {
                    app.getSystemService(ClipboardManager.class)
                            .setPrimaryClip(ClipData.newPlainText("OpenFlux SOCKS5", link));
                    // Android 13+ confirms a copy itself.
                    if (android.os.Build.VERSION.SDK_INT < 33) {
                        Toast.makeText(app, "Адрес скопирован", Toast.LENGTH_SHORT).show();
                    }
                }),
                cardButton(R.drawable.ic_share, "Поделиться", () -> app.startActivity(Intent.createChooser(
                        new Intent(Intent.ACTION_SEND).setType("text/plain").putExtra(Intent.EXTRA_TEXT, link),
                        "Адрес прокси")))),
                buttonsParams);

        Bitmap qr = lan ? generateQrBitmap(link, app.dp(180)) : null;
        if (qr != null) {
            // The code carries its own white quiet zone; the rounded white
            // backing only softens the corners.
            ImageView qrView = new ImageView(app);
            qrView.setImageBitmap(qr);
            qrView.setBackground(app.rounded(Color.WHITE, Color.TRANSPARENT, 0, 12));
            qrView.setClipToOutline(true);
            LinearLayout.LayoutParams qrParams = new LinearLayout.LayoutParams(app.dp(180), app.dp(180));
            qrParams.topMargin = app.dp(16);
            qrParams.gravity = Gravity.CENTER_HORIZONTAL;
            card.addView(qrView, qrParams);
        }
        proxyShareCard.addView(card, app.matchWrap());
    }

    private String proxyShareLink() {
        String host = editorProxyLanAccess ? app.getLocalIpAddress() : null;
        if (host == null) host = "127.0.0.1";
        String port = proxyPortInput != null ? proxyPortInput.getText().toString().trim() : "";
        if (port.isEmpty()) port = String.valueOf(editorProxyPort);
        String auth = "";
        String user = proxyUsernameInput != null ? proxyUsernameInput.getText().toString() : "";
        if (editorProxyLanAccess && editorProxyAuthEnabled && !user.isEmpty()) {
            String password = proxyPasswordInput != null ? proxyPasswordInput.getText().toString() : "";
            auth = user + ":" + password + "@";
        }
        return "socks://" + auth + host + ":" + port;
    }

    private Bitmap generateQrBitmap(String content, int sizePx) {
        try {
            BitMatrix matrix = new QRCodeWriter().encode(content, BarcodeFormat.QR_CODE, sizePx, sizePx);
            // Dark on light in both themes: camera scanners expect it, and
            // many do not read an inverted code.
            int foreground = Color.BLACK;
            int background = Color.WHITE;
            Bitmap bitmap = Bitmap.createBitmap(sizePx, sizePx, Bitmap.Config.RGB_565);
            for (int x = 0; x < sizePx; x++) {
                for (int y = 0; y < sizePx; y++) {
                    bitmap.setPixel(x, y, matrix.get(x, y) ? foreground : background);
                }
            }
            return bitmap;
        } catch (WriterException exception) {
            return null;
        }
    }

    void requestIgnoreBatteryOptimizations() {
        PowerManager powerManager = (PowerManager) app.getSystemService(app.POWER_SERVICE);
        if (powerManager != null && powerManager.isIgnoringBatteryOptimizations(app.getPackageName())) {
            Toast.makeText(app, "Оптимизация батареи уже отключена для приложения", Toast.LENGTH_SHORT).show();
            return;
        }
        try {
            app.startActivity(new Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS,
                    Uri.parse("package:" + app.getPackageName())));
        } catch (Exception exception) {
            app.startActivity(new Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS));
        }
    }

    private View buildProxyPasswordField() {
        proxyPasswordInput = app.settingInput("Пароль", app.proxyPassword,
                InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_PASSWORD);
        proxyPasswordInput.setTransformationMethod(
                proxyPasswordVisible ? null : PasswordTransformationMethod.getInstance());
        proxyPasswordVisibilityButton = app.iconButton(
                proxyPasswordVisible ? R.drawable.ic_visibility_off : R.drawable.ic_visibility,
                proxyPasswordVisible ? "Скрыть пароль" : "Показать пароль");
        proxyPasswordVisibilityButton.setOnClickListener(v -> {
            app.tap(v);
            toggleProxyPasswordVisibility();
        });
        return app.iconTextField(R.drawable.ic_key, proxyPasswordInput, proxyPasswordVisibilityButton);
    }

    private void toggleProxyPasswordVisibility() {
        int position = proxyPasswordInput.getSelectionStart();
        proxyPasswordVisible = !proxyPasswordVisible;
        proxyPasswordInput.setTransformationMethod(
                proxyPasswordVisible ? null : PasswordTransformationMethod.getInstance());
        proxyPasswordInput.setTypeface(Typeface.DEFAULT);
        proxyPasswordVisibilityButton.setImageResource(
                proxyPasswordVisible ? R.drawable.ic_visibility_off : R.drawable.ic_visibility);
        proxyPasswordVisibilityButton.setContentDescription(
                proxyPasswordVisible ? "Скрыть пароль" : "Показать пароль");
        proxyPasswordInput.setSelection(Math.max(0, Math.min(position, proxyPasswordInput.length())));
    }

    // Only fills the (still-unsaved) input fields - applyModeSettings() is
    // what actually commits them, same as editing the fields by hand would.
    private void generateProxyCredentials() {
        byte[] randomPass = new byte[16];
        new SecureRandom().nextBytes(randomPass);
        String generatedUser = "user" + (100 + new SecureRandom().nextInt(900));
        String generatedPass = Base64.encodeToString(randomPass, Base64.NO_WRAP | Base64.NO_PADDING | Base64.URL_SAFE);
        if (proxyUsernameInput != null) proxyUsernameInput.setText(generatedUser);
        if (proxyPasswordInput != null) {
            proxyPasswordInput.setText(generatedPass);
            proxyPasswordInput.setSelection(proxyPasswordInput.length());
        }
        Toast.makeText(app, "Логин и пароль созданы - нажмите «Применить»", Toast.LENGTH_SHORT).show();
    }

    private View buildAboutSettings() {
        LinearLayout section = app.page();
        section.addView(app.sectionTitle(section, "ВЕРСИИ"));
        LinearLayout versions = new LinearLayout(app);
        View dot = new View(app);
        versions.addView(versionTile(BuildConfig.VERSION_NAME, "Приложение", dot),
                new LinearLayout.LayoutParams(0, -2, 1f));
        versions.addView(versionTile(BuildConfig.CORE_VERSION, "Ядро", null), spacedTile());
        section.addView(versions, app.tileParams());

        TextView status = app.text("", 13, app.secondary, true);
        LinearLayout.LayoutParams statusParams = app.tileParams();
        statusParams.leftMargin = app.dp(4);
        statusParams.rightMargin = app.dp(4);
        section.addView(status, statusParams);
        app.versionCheck.appStatus = status;
        app.versionCheck.appStatusDot = dot;
        app.versionCheck.updateVersionBadge();

        section.addView(app.sectionTitle(section, "О ПРИЛОЖЕНИИ"));
        TextView intro = app.introText(
                "Клиент AeroTun WhiteList для обхода сетевых ограничений. Построен на базе открытого ядра OpenFlux.");
        ((LinearLayout.LayoutParams) intro.getLayoutParams()).topMargin = app.dp(ThemedActivity.TILE_GAP);
        section.addView(intro);

        section.addView(buildHelpCard(), sectionParams());
        section.addView(buildLicenseCard(), sectionParams());
        return section;
    }

    // The version rows' titles; the search looks for the same text.
    private static String nodeVersion() {
        return BuildConfig.NODE_VERSION.replaceFirst("^node-v", "");
    }

    // A version tile; dot, when given, shows the update check's color
    // before the caption.
    private View versionTile(String version, String caption, View dot) {
        LinearLayout tile = new LinearLayout(app);
        tile.setOrientation(LinearLayout.VERTICAL);
        tile.setGravity(Gravity.CENTER);
        tile.setPadding(app.dp(8), app.dp(16), app.dp(8), app.dp(14));
        tile.setBackground(app.rounded(app.surface, app.border, 1, ThemedActivity.TILE_RADIUS));
        tile.addView(app.text(version, 20, app.text, true), new LinearLayout.LayoutParams(-2, -2));
        LinearLayout captionRow = new LinearLayout(app);
        captionRow.setGravity(Gravity.CENTER_VERTICAL);
        if (dot != null) {
            LinearLayout.LayoutParams dotParams = new LinearLayout.LayoutParams(app.dp(7), app.dp(7));
            dotParams.rightMargin = app.dp(6);
            captionRow.addView(dot, dotParams);
        }
        captionRow.addView(app.text(caption, 12, app.secondary, false));
        LinearLayout.LayoutParams captionParams = new LinearLayout.LayoutParams(-2, -2);
        captionParams.topMargin = app.dp(2);
        tile.addView(captionRow, captionParams);
        return tile;
    }

    private LinearLayout.LayoutParams sectionParams() {
        LinearLayout.LayoutParams params = app.matchWrap();
        params.topMargin = app.dp(ThemedActivity.SECTION_GAP);
        return params;
    }

    private LinearLayout.LayoutParams spacedTile() {
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(0, -2, 1f);
        params.leftMargin = app.dp(8);
        return params;
    }

    // A card on «О проекте»: icon and title, then a paragraph.
    private LinearLayout aboutCard(int iconRes, String title, String body) {
        LinearLayout card = new LinearLayout(app);
        card.setOrientation(LinearLayout.VERTICAL);
        card.setPadding(app.dp(18), app.dp(18), app.dp(18), app.dp(18));
        card.setBackground(app.rounded(app.surface, app.border, 1, 24));

        LinearLayout heading = new LinearLayout(app);
        heading.setGravity(Gravity.CENTER_VERTICAL);
        heading.addView(app.iconBubble(iconRes), new LinearLayout.LayoutParams(app.dp(40), app.dp(40)));
        LinearLayout.LayoutParams titleParams = new LinearLayout.LayoutParams(0, -2, 1f);
        titleParams.leftMargin = app.dp(14);
        heading.addView(app.text(title, 17, app.text, true), titleParams);
        card.addView(heading, app.matchWrap());

        TextView text = app.text(body, 13, app.secondary, false);
        text.setLineSpacing(app.dp(2), 1f);
        LinearLayout.LayoutParams bodyParams = app.matchWrap();
        bodyParams.topMargin = app.dp(12);
        card.addView(text, bodyParams);
        return card;
    }

    private View buttonPair(View first, View second) {
        LinearLayout buttons = new LinearLayout(app);
        buttons.addView(first, new LinearLayout.LayoutParams(0, app.dp(48), 1f));
        LinearLayout.LayoutParams secondParams = new LinearLayout.LayoutParams(0, app.dp(48), 1f);
        secondParams.leftMargin = app.dp(10);
        buttons.addView(second, secondParams);
        return buttons;
    }

    private View buildHelpCard() {
        LinearLayout card = aboutCard(R.drawable.ic_help, "Нужна помощь?",
                "Если возникла проблема с подключением, откройте вкладку «Логи», нажмите «Скопировать лог для поддержки» и отправьте журнал в бот @AeroTunVPN_Bot.");
        LinearLayout.LayoutParams buttonsParams = app.buttonParams();
        buttonsParams.topMargin = app.dp(16);
        card.addView(cardButton(R.drawable.ic_telegram, "Telegram", () -> app.openUrl("https://t.me/AeroTunVPN_Bot")),
                buttonsParams);
        return card;
    }

    private static final String MODIFIED_SOURCE_URL =
            "https://github.com/WPP-Project/aerotun-whitelist";

    private View buildLicenseCard() {
        LinearLayout card = aboutCard(R.drawable.ic_code, "Лицензия GPLv3 и исходный код",
                "Работает на базе открытого ядра OpenFlux (GNU GPLv3).\n"
                        + "Copyright (C) 2026 p1neappleXpress и OpenFlux Contributors.\n\n"
                        + "Модифицированный исходный код сборки:\n" + MODIFIED_SOURCE_URL + "\n"
                        + "Базовый проект OpenFlux: https://github.com/p1neappleXpress/OpenFlux\n\n"
                        + "Сторонние компоненты (NOTICE): wireguard-go (MIT), gopacket (BSD-3), gVisor (Apache-2.0), "
                        + "gorilla/websocket (BSD-2), pion/webrtc (MIT), golang.org/x/sys (BSD-3), pierrec/lz4 (BSD-2).");
        LinearLayout.LayoutParams sourceBtnParams = app.buttonParams();
        sourceBtnParams.topMargin = app.dp(16);
        card.addView(cardButton(R.drawable.ic_code, "Скачать исходники сборки (GPLv3)",
                () -> app.openUrl(MODIFIED_SOURCE_URL)), sourceBtnParams);
        LinearLayout.LayoutParams upstreamBtnParams = app.buttonParams();
        upstreamBtnParams.topMargin = app.dp(10);
        card.addView(cardButton(R.drawable.ic_code, "Исходный проект OpenFlux",
                () -> app.openUrl(MainActivity.MAIN_REPO_URL)), upstreamBtnParams);
        return card;
    }

    private View cardButton(int iconRes, String label, Runnable action) {
        return app.tonalButton(iconRes, label, action);
    }

    private View buildStabilitySettings() {
        LinearLayout section = app.page();

        section.addView(app.sectionTitle(section, "СТАБИЛЬНОСТЬ В ФОНЕ"));
        PowerManager powerManager = (PowerManager) app.getSystemService(app.POWER_SERVICE);
        boolean batteryIgnored = powerManager != null
                && powerManager.isIgnoringBatteryOptimizations(app.getPackageName());
        LinearLayout batteryRow = app.cardRow(R.drawable.ic_power, "Отключить оптимизацию батареи",
                batteryIgnored
                        ? "Уже отключена — приложение не выгружается в фоне"
                        : "Чтобы система не убивала соединение при выключенном экране");
        batteryRow.setClickable(true);
        batteryRow.setFocusable(true);
        batteryRow.setOnClickListener(v -> {
            app.bounce(v);
            requestIgnoreBatteryOptimizations();
        });
        section.addView(batteryRow, app.tileParams());

        LinearLayout alwaysOnRow = app.cardRow(R.drawable.ic_lock, "Постоянный VPN (Always-on)",
                "Откройте системные настройки VPN и включите «Постоянный VPN». Пункт «Блокировать без VPN» включать не нужно.");
        alwaysOnRow.setClickable(true);
        alwaysOnRow.setFocusable(true);
        alwaysOnRow.setOnClickListener(v -> {
            app.bounce(v);
            app.startActivity(new Intent(Settings.ACTION_VPN_SETTINGS));
        });
        section.addView(alwaysOnRow, app.tileParams());

        section.addView(app.sectionTitle(section, "ЗАЩИТА ОТ УТЕЧЕК"));
        Switch killSwitchSwitch = app.settingSwitch(R.drawable.ic_lock, "Kill Switch",
                "По умолчанию выкл. Блокировать интернет, если туннель потерял связь",
                editorKillSwitchEnabled);
        killSwitchSwitch.setOnCheckedChangeListener((button, checked) -> {
            app.tap(button);
            editorKillSwitchEnabled = checked;
        });
        section.addView((View) killSwitchSwitch.getTag(), app.tileParams());
        section.addView(app.fieldHint(
                "Выключено (рекомендуется): если сервер не отвечает дольше 3 минут, туннель отключится сам "
                        + "и вернёт обычный интернет. Включено: весь трафик блокируется до восстановления связи."));

        return section;
    }

    private void applyStabilitySettings() {
        app.killSwitchEnabled = editorKillSwitchEnabled;
        app.persistSettings();
    }

    private View buildAdvancedSettings() {
        LinearLayout section = app.page();

        section.addView(app.sectionTitle(section, "DNS"));
        Switch dnsAutoSwitch = app.settingSwitch(R.drawable.ic_public, "DNS-сервер: по умолчанию",
                "9.9.9.9 (Quad9) через выходную ноду; DNS-запросы в VPN идут через туннель",
                editorDnsAuto);
        section.addView((View) dnsAutoSwitch.getTag(), app.tileParams());

        dnsInput = app.settingInput("DNS-сервер", editorDnsServer,
                InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_URI);
        View dnsInputRow = app.settingRow(R.drawable.ic_public, "Свой DNS", dnsInput);
        app.setInitialVisibility(dnsInputRow, !editorDnsAuto);
        section.addView(dnsInputRow, app.tileParams());
        View dnsHint = app.fieldHint(
                "Укажите IPv4-адрес DNS-сервера, доступного с выходной ноды. "
                        + "Имена вроде dns.google здесь не поддерживаются: их пришлось бы разрешать до запуска VPN.");
        app.setInitialVisibility(dnsHint, !editorDnsAuto);
        section.addView(dnsHint);

        dnsAutoSwitch.setOnCheckedChangeListener((button, checked) -> {
            app.tap(button);
            editorDnsAuto = checked;
            app.setViewVisibleAnimated(dnsInputRow, !checked);
            app.setViewVisibleAnimated(dnsHint, !checked);
        });

        section.addView(app.sectionTitle(section, "ТУННЕЛЬ"));
        mtuInput = app.settingInput("MTU", String.valueOf(editorMtu), InputType.TYPE_CLASS_NUMBER);
        section.addView(app.settingRow(R.drawable.ic_settings, "MTU пакета", mtuInput), app.tileParams());
        section.addView(app.fieldHint(
                "Максимальный размер пакета в туннеле. Уменьшите (например, до 1280), если сайты "
                        + "грузятся не полностью или соединение обрывается."));

        section.addView(app.sectionTitle(section, "ИНТЕРФЕЙС"));
        LinearLayout group = new LinearLayout(app);
        group.setOrientation(LinearLayout.VERTICAL);
        section.addView(group, app.matchWrap());
        Switch themeSwitch = app.settingSwitch(R.drawable.ic_dark_mode, "Тёмная тема",
                "По умолчанию включена тёмная тема AeroTun", editorDarkMode);
        themeSwitch.setOnCheckedChangeListener((button, checked) -> {
            app.tap(button);
            editorDarkMode = checked;
        });
        group.addView((View) themeSwitch.getTag(), app.matchWrap());
        Switch scrollSwitch = app.settingSwitch(R.drawable.ic_terminal, "Автопрокрутка логов",
                "Показывать последние события", editorAutoScroll);
        scrollSwitch.setOnCheckedChangeListener((button, checked) -> {
            app.tap(button);
            editorAutoScroll = checked;
        });
        group.addView((View) scrollSwitch.getTag(), app.matchWrap());
        app.groupTiles(group);

        section.addView(app.sectionTitle(section, "РЕЗЕРВНЫЙ ИМПОРТ ПО QR"));
        LinearLayout.LayoutParams qrCamParams = app.buttonParams();
        section.addView(app.tonalButton(R.drawable.ic_qr_scan, "Сканировать QR-код камерой",
                app.shareLinks::scanShareQr), qrCamParams);
        LinearLayout.LayoutParams qrGalleryParams = app.buttonParams();
        section.addView(app.tonalButton(R.drawable.ic_image, "Выбрать фото с QR-кодом",
                app.shareLinks::pickShareQrImage), qrGalleryParams);

        return section;
    }

    private boolean applyAdvancedSettings() {
        String selectedDns = editorDnsAuto ? "" : DnsServer.normalizeIpv4(dnsInput.getText().toString());
        if (selectedDns == null) {
            Toast.makeText(app, "Укажите IPv4-адрес DNS-сервера, например 1.1.1.1", Toast.LENGTH_LONG).show();
            return false;
        }
        app.dnsServer = selectedDns;
        int newMtu;
        try {
            newMtu = Integer.parseInt(mtuInput.getText().toString().trim());
        } catch (NumberFormatException ignored) {
            newMtu = MainActivity.DEFAULT_MTU;
        }
        app.mtu = Math.max(576, Math.min(1500, newMtu));
        app.autoScroll = editorAutoScroll;
        app.persistSettings();
        app.switchTheme(editorDarkMode);
        return true;
    }

    private void applyAppsSettings() {
        app.appFilterMode = editorAppFilterMode;
        app.selectedApps.clear();
        app.selectedApps.addAll(editorSelectedApps);
        persistAppFilter();
    }

    private View buildRoutingSettings() {
        LinearLayout section = app.page();
        section.addView(app.introText(
                "Домены и сервисы ниже подключаются напрямую, в обход туннеля - полезно для "
                        + "локальных сервисов и всего, что чувствительно к задержке."));

        if (!app.isProxyMode()) {
            TextView tunnelNote = app.introText(
                    "Примечание: фильтрация по доменам применяется в режиме SOCKS5-прокси. "
                            + "В обычном режиме VPN-туннеля для прямой работы банков и приложений РФ "
                            + "исключайте их в разделе «Приложения».");
            tunnelNote.setTextColor(app.accent);
            section.addView(tunnelNote);
        }

        section.addView(app.sectionTitle(section, "СЕРВИСЫ"));

        LinearLayout presets = new LinearLayout(app);
        presets.setOrientation(LinearLayout.VERTICAL);
        for (DomainFilter.Preset preset : DomainFilter.PRESETS) {
            Switch presetSwitch = app.settingSwitch(presetIcon(preset.id), preset.title, preset.description,
                    editorEnabledDomainPresets.contains(preset.id));
            presetSwitch.setOnCheckedChangeListener((button, checked) -> {
                app.tap(button);
                if (checked) editorEnabledDomainPresets.add(preset.id);
                else editorEnabledDomainPresets.remove(preset.id);
            });
            presets.addView((View) presetSwitch.getTag(), app.matchWrap());
        }
        app.groupTiles(presets);
        section.addView(presets, app.tileParams());

        section.addView(app.sectionTitle(section, "СВОИ ДОМЕНЫ"));

        customDomainsInput = new EditText(app);
        customDomainsInput.setHint("youtube.com\nexample.org");
        customDomainsInput.setHintTextColor(app.hint);
        customDomainsInput.setText(String.join("\n", app.customDomains));
        customDomainsInput.setTextSize(14);
        customDomainsInput.setTextColor(app.text);
        customDomainsInput.setInputType(InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_MULTI_LINE);
        customDomainsInput.setMinLines(3);
        customDomainsInput.setGravity(Gravity.TOP | Gravity.START);
        customDomainsInput.setBackground(app.rounded(app.surface, app.border, 1, ThemedActivity.TILE_RADIUS));
        customDomainsInput.setPadding(app.dp(14), app.dp(12), app.dp(14), app.dp(12));
        section.addView(customDomainsInput, app.tileParams());
        section.addView(app.fieldHint("По одному домену на строку, без http:// и путей - например youtube.com."));

        return section;
    }

    private static int presetIcon(String id) {
        switch (id) {
            case "ru": return R.drawable.ic_gerb;
            case "youtube": return R.drawable.ic_youtube;
            case "discord": return R.drawable.ic_discord;
            case "ai": return R.drawable.ic_openai;
            default: return R.drawable.ic_public;
        }
    }

    private void applyRoutingSettings() {
        app.enabledDomainPresets.clear();
        app.enabledDomainPresets.addAll(editorEnabledDomainPresets);
        app.customDomains.clear();
        for (String line : customDomainsInput.getText().toString().split("\n")) {
            String trimmed = line.trim().toLowerCase(java.util.Locale.ROOT);
            if (!trimmed.isEmpty()) app.customDomains.add(trimmed);
        }
        persistDomainFilter();
    }

    private void persistDomainFilter() {
        app.domainFilterPrefs.edit()
                .putStringSet(DomainFilter.KEY_ENABLED_PRESETS, new HashSet<>(app.enabledDomainPresets))
                .putStringSet(DomainFilter.KEY_CUSTOM_DOMAINS, new HashSet<>(app.customDomains))
                .apply();
    }

    private View buildInterfaceSettings() {
        LinearLayout section = app.page();
        LinearLayout group = new LinearLayout(app);
        group.setOrientation(LinearLayout.VERTICAL);
        section.addView(group, app.matchWrap());
        Switch themeSwitch = app.settingSwitch(R.drawable.ic_dark_mode, "Тёмная тема",
                "До первого выбора используется тема телефона", editorDarkMode);
        themeSwitch.setOnCheckedChangeListener((button, checked) -> {
            app.tap(button);
            editorDarkMode = checked;
        });
        group.addView((View) themeSwitch.getTag(), app.matchWrap());
        Switch scrollSwitch = app.settingSwitch(R.drawable.ic_terminal, "Автопрокрутка логов",
                "Показывать последние события", editorAutoScroll);
        scrollSwitch.setOnCheckedChangeListener((button, checked) -> {
            app.tap(button);
            editorAutoScroll = checked;
        });
        group.addView((View) scrollSwitch.getTag(), app.matchWrap());
        app.groupTiles(group);
        return section;
    }

    private void persistAppFilter() {
        app.appFilterPrefs.edit()
                .putString(AppFilter.KEY_MODE, app.appFilterMode)
                .putStringSet(AppFilter.KEY_PACKAGES, new HashSet<>(app.selectedApps))
                .apply();
    }
}
