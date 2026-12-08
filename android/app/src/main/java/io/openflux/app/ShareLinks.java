package io.openflux.app;

import android.app.AlertDialog;
import android.content.ClipboardManager;
import android.content.Intent;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.graphics.Color;
import android.graphics.Typeface;
import android.graphics.drawable.ColorDrawable;
import android.net.Uri;
import android.text.InputType;
import android.view.Gravity;
import android.view.View;
import android.widget.Button;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.TextView;
import android.widget.Toast;
import java.io.InputStream;
import java.util.Collections;
import com.google.zxing.BarcodeFormat;
import com.google.zxing.BinaryBitmap;
import com.google.zxing.DecodeHintType;
import com.google.zxing.MultiFormatReader;
import com.google.zxing.RGBLuminanceSource;
import com.google.zxing.common.HybridBinarizer;
import com.google.zxing.integration.android.IntentIntegrator;
import org.json.JSONObject;
import io.openflux.bridge.mobile.Mobile;

// openflux:// links in: a link opened from a chat or the system camera, the
// in-app QR scanner, or a QR read off a photo. The core reads the link; this
// asks before adding the profile and words what the core rejected.
final class ShareLinks {
    private final MainActivity app;

    ShareLinks(MainActivity app) {
        this.app = app;
    }

    void handleShareIntent(Intent intent) {
        if (intent == null || !Intent.ACTION_VIEW.equals(intent.getAction()) || intent.getData() == null) return;
        importShareLink(intent.getData().toString());
        // Not again on a configuration change.
        intent.setAction(Intent.ACTION_MAIN);
    }

    // Reads openflux:// from the system clipboard on user action, or opens a
    // custom theme-matched dialog (pre-filling ONLY if clipboard holds openflux://).
    void importFromClipboard() {
        String clipText = readClipboardText();
        String extracted = extractShareLink(clipText);
        if (!extracted.isEmpty()) {
            importShareLink(extracted);
            return;
        }

        LinearLayout sheet = new LinearLayout(app);
        sheet.setOrientation(LinearLayout.VERTICAL);
        sheet.setPadding(app.dp(20), app.dp(20), app.dp(20), app.dp(18));
        sheet.setBackground(app.rounded(app.surface, app.border, 1, 22));

        TextView title = app.text("Вставить ключ подключения", 18, app.text, true);
        sheet.addView(title, app.matchWrap());

        TextView hintView = app.text(
                "Скопируйте ссылку openflux://v1/... в Telegram-боте @AeroTunVPN_Bot и вставьте ниже.",
                13, app.secondary, false);
        LinearLayout.LayoutParams hintParams = app.matchWrap();
        hintParams.topMargin = app.dp(6);
        sheet.addView(hintView, hintParams);

        EditText input = new EditText(app);
        input.setHint("openflux://v1/...");
        input.setTextColor(app.text);
        input.setHintTextColor(app.hint);
        input.setTextSize(13);
        input.setTypeface(Typeface.MONOSPACE);
        input.setGravity(Gravity.TOP | Gravity.START);
        input.setInputType(InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_MULTI_LINE);
        input.setMinLines(3);
        input.setMaxLines(5);
        input.setPadding(app.dp(14), app.dp(12), app.dp(14), app.dp(12));
        input.setBackground(app.rounded(app.background, app.border, 1, 14));
        LinearLayout.LayoutParams inputParams = app.matchWrap();
        inputParams.topMargin = app.dp(14);
        sheet.addView(input, inputParams);

        AlertDialog dialog = new AlertDialog.Builder(app)
                .setView(sheet)
                .create();

        LinearLayout buttons = new LinearLayout(app);
        buttons.setOrientation(LinearLayout.HORIZONTAL);
        LinearLayout.LayoutParams buttonsParams = app.matchWrap();
        buttonsParams.topMargin = app.dp(16);

        View cancelBtn = app.tonalButton(R.drawable.ic_close, "Отмена", app.secondary, dialog::dismiss);
        Button addBtn = app.primaryButton("Добавить", () -> {
            String raw = input.getText().toString().trim();
            if (raw.isEmpty()) {
                Toast.makeText(app, "Вставьте ссылку подключения", Toast.LENGTH_SHORT).show();
                return;
            }
            dialog.dismiss();
            String link = extractShareLink(raw);
            importShareLink(link.isEmpty() ? raw : link);
        });
        buttons.addView(cancelBtn, new LinearLayout.LayoutParams(0, app.dp(48), 1f));
        LinearLayout.LayoutParams addParams = new LinearLayout.LayoutParams(0, app.dp(48), 1f);
        addParams.leftMargin = app.dp(10);
        buttons.addView(addBtn, addParams);
        sheet.addView(buttons, buttonsParams);

        dialog.show();
        if (dialog.getWindow() != null) {
            dialog.getWindow().setBackgroundDrawable(new ColorDrawable(Color.TRANSPARENT));
        }
    }

    private String readClipboardText() {
        try {
            ClipboardManager clipboard = app.getSystemService(ClipboardManager.class);
            if (clipboard == null || !clipboard.hasPrimaryClip() || clipboard.getPrimaryClip() == null) return "";
            android.content.ClipData clip = clipboard.getPrimaryClip();
            if (clip.getItemCount() == 0) return "";
            CharSequence text = clip.getItemAt(0).coerceToText(app);
            return text != null ? text.toString().trim() : "";
        } catch (Exception ignored) {
            return "";
        }
    }

    static String extractShareLink(String text) {
        if (text == null) return "";
        int idx = text.indexOf("openflux://");
        if (idx < 0) return "";
        String tail = text.substring(idx).trim();
        for (int i = 0; i < tail.length(); i++) {
            char c = tail.charAt(i);
            if (Character.isWhitespace(c)) {
                return tail.substring(0, i);
            }
        }
        return tail;
    }

    void scanShareQr() {
        new IntentIntegrator(app)
                .setDesiredBarcodeFormats(IntentIntegrator.QR_CODE)
                .setPrompt("Наведите камеру на QR-код подключения")
                .setBeepEnabled(false)
                .setOrientationLocked(true)
                .initiateScan();
    }

    void pickShareQrImage() {
        Intent pick = new Intent(Intent.ACTION_GET_CONTENT);
        pick.setType("image/*");
        pick.addCategory(Intent.CATEGORY_OPENABLE);
        app.startActivityForResult(Intent.createChooser(pick, "Выберите фото с QR-кодом"), MainActivity.QR_IMAGE_REQUEST);
    }

    void importQrImage(Uri uri) {
        new Thread(() -> {
            String result = null;
            String error = null;
            Bitmap bitmap = null;
            try {
                BitmapFactory.Options bounds = new BitmapFactory.Options();
                bounds.inJustDecodeBounds = true;
                try (InputStream stream = app.getContentResolver().openInputStream(uri)) {
                    if (stream == null) throw new IllegalArgumentException("Не удалось открыть фото");
                    BitmapFactory.decodeStream(stream, null, bounds);
                }
                if (bounds.outWidth <= 0 || bounds.outHeight <= 0) {
                    throw new IllegalArgumentException("Файл не является изображением");
                }
                BitmapFactory.Options options = new BitmapFactory.Options();
                options.inSampleSize = 1;
                while (Math.max(bounds.outWidth / options.inSampleSize,
                        bounds.outHeight / options.inSampleSize) > 2048) options.inSampleSize *= 2;
                try (InputStream stream = app.getContentResolver().openInputStream(uri)) {
                    if (stream == null) throw new IllegalArgumentException("Не удалось открыть фото");
                    bitmap = BitmapFactory.decodeStream(stream, null, options);
                }
                if (bitmap == null) throw new IllegalArgumentException("Не удалось прочитать фото");
                int width = bitmap.getWidth(), height = bitmap.getHeight();
                int[] pixels = new int[width * height];
                bitmap.getPixels(pixels, 0, width, 0, 0, width, height);
                BinaryBitmap image = new BinaryBitmap(new HybridBinarizer(
                        new RGBLuminanceSource(width, height, pixels)));
                java.util.Map<DecodeHintType, Object> hints = new java.util.EnumMap<>(DecodeHintType.class);
                hints.put(DecodeHintType.POSSIBLE_FORMATS,
                        java.util.Collections.singletonList(BarcodeFormat.QR_CODE));
                hints.put(DecodeHintType.TRY_HARDER, Boolean.TRUE);
                result = new MultiFormatReader().decode(image, hints).getText();
            } catch (Exception e) {
                error = e instanceof com.google.zxing.NotFoundException
                        ? "На фото нет QR-кода" : "Не удалось прочитать фото: " + e.getMessage();
            } finally {
                if (bitmap != null) bitmap.recycle();
            }
            String link = result, problem = error;
            app.runOnUiThread(() -> {
                if (link != null) importShareLink(link);
                else Toast.makeText(app, problem, Toast.LENGTH_LONG).show();
            });
        }, "read-share-qr-image").start();
    }

    // Turns an openflux:// link into a profile after the user confirms: the
    // link carries the exit's key, so nothing is saved silently.
    void importShareLink(String link) {
        Profile p;
        try {
            JSONObject read = new JSONObject(Mobile.readShareLink(link.trim()));
            if (!read.has("config")) {
                // A dialog, not a toast: Android cuts a toast to two lines.
                new AlertDialog.Builder(app, app.darkMode
                        ? android.R.style.Theme_DeviceDefault_Dialog_Alert
                        : android.R.style.Theme_DeviceDefault_Light_Dialog_Alert)
                        .setTitle("Не удалось добавить профиль")
                        .setMessage(shareLinkProblem(read, link.trim()))
                        .setPositiveButton("OK", null)
                        .show();
                return;
            }
            p = Profile.fromShare(read.getJSONObject("config"));
        } catch (Exception e) {
            Toast.makeText(app, "Не удалось прочитать QR: " + e.getMessage(), Toast.LENGTH_LONG).show();
            return;
        }
        new AlertDialog.Builder(app, app.darkMode
                ? android.R.style.Theme_DeviceDefault_Dialog_Alert
                : android.R.style.Theme_DeviceDefault_Light_Dialog_Alert)
                .setTitle("Добавить профиль?")
                .setMessage(p.name + "\n" + app.profileTransportSummary(p)
                        + "\n\nДобавляйте профили подключения только из доверенных источников.")
                .setPositiveButton("Добавить", (dialog, which) -> {
                    app.profiles.add(p);
                    app.profileStore.save(app.profiles);
                    if (app.isConnectionRunning()) app.showPage(MainActivity.PAGE_HOME);
                    else app.selectProfile(p.id);
                    app.appendLog("Профиль «" + p.name + "» добавлен");
                    Toast.makeText(app, "Профиль добавлен", Toast.LENGTH_SHORT).show();
                })
                .setNegativeButton("Отмена", null)
                .show();
    }

    // Why the core rejected a link (share.Result's code and param), in the
    // user's words; the core's English detail is the fallback.
    private static String shareLinkProblem(JSONObject r, String link) {
        String param = r.optString("param");
        switch (r.optString("code")) {
            case "not_link": return "Это не ссылка подключения";
            // Any openflux:// link not under v1/: a newer format, or a start
            // mangled on the way. Shows the start (no further: the payload
            // carries the key), so a report says which.
            case "unsupported_version": return "Ссылка начинается с «" + link.substring(0, Math.min(14, link.length()))
                    + "…», а приложение понимает «openflux://v1/…». Скопируйте её заново; если начало верное, обновите приложение";
            case "case_changed": return "В ссылке по дороге поменялся регистр букв: скопируйте её заново";
            case "damaged": return "Ссылка повреждена или обрезана: скопируйте её заново";
            case "too_large": return "Ссылка слишком большая";
            case "bad_payload":
            case "bad_config": return "В ссылке нет настроек подключения";
            case "no_transports": return "В ссылке не указан ни один транспорт";
            case "several_need_session": return "Несколько транспортов работают только в режиме Session, а в ссылке он выключен";
            case "session_secret": return "Для Session нужен ключ шифрования не короче " + param + " символов";
            case "short_secret": return "Ключ шифрования в ссылке короче " + param + " символов";
            case "unknown_codec": return "Неизвестный кодек «" + param + "»: обновите приложение";
            case "not_shareable": return "MAX нельзя передать ссылкой: токен привязан к одному аккаунту";
            case "unknown_transport": return "Неизвестный транспорт «" + param + "»: обновите приложение";
            case "direct_no_dial": return "Direct: в ссылке нет адреса ноды";
            case "direct_needs_session": return "Direct работает только в режиме Session";
            case "unknown_mode": return "Неизвестный режим «" + param + "»: обновите приложение";
            case "stream_transport": return "Режим без сервера работает только через Cups.online или Mail.ru, а в ссылке "
                    + Profile.transportLabel(param);
            case "stream_one_transport": return "В режиме без сервера должен быть ровно один транспорт";
            case "stream_plain_only": return "В режиме без сервера нет ключа шифрования и Session, а в ссылке они есть";
            default: return "Не удалось прочитать ссылку: " + r.optString("error");
        }
    }
}
