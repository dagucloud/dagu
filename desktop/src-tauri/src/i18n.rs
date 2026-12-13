// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The language of the app's own text: the tray, the dialogs, the panels and
//! the notifications (RFC 033 §Language). It is the one that the user chose
//! in the web UI of the window, which the settings file keeps, else the
//! language of the OS. A text that a language lacks shows in English.
//!
//! ```text
//! web UI language --daguDesktop.setLocale--> set_locale --> settings.json
//!                                                  |
//! OS language (no choice yet) ---------------------+--> current locale
//!                                                  v
//!                          tray, dialogs, notices: t(key)
//!                          panels: read_messages, then dagu:locale
//! ```

use std::collections::HashMap;
use std::fmt::Display;
use std::sync::{OnceLock, PoisonError, RwLock};

use serde::Serialize;
use tauri::{AppHandle, Manager};

use crate::service;

/// The languages of the app, as the web UI names them; the first is the
/// one that every text has.
pub(crate) const LOCALES: [&str; 5] = ["en", "ja", "zh-CN", "de", "fr"];
const ENGLISH: &str = LOCALES[0];

/// The catalog of each language: its texts by key, which `{name}` marks
/// fill in.
static CATALOGS: OnceLock<HashMap<&'static str, HashMap<String, String>>> = OnceLock::new();
/// The language of the app's text now.
static CURRENT: RwLock<&'static str> = RwLock::new(ENGLISH);

fn catalogs() -> &'static HashMap<&'static str, HashMap<String, String>> {
    CATALOGS.get_or_init(|| {
        let sources = [
            include_str!("../../locales/en.json"),
            include_str!("../../locales/ja.json"),
            include_str!("../../locales/zh-CN.json"),
            include_str!("../../locales/de.json"),
            include_str!("../../locales/fr.json"),
        ];
        LOCALES
            .into_iter()
            .zip(sources)
            .map(|(locale, source)| {
                let catalog = serde_json::from_str(source)
                    .unwrap_or_else(|err| panic!("the catalog of {locale} is not JSON: {err}"));
                (locale, catalog)
            })
            .collect()
    })
}

/// Returns the language of the app that code names, as a web UI or an OS
/// writes it, such as `ja-JP` or `zh-Hans-CN`, or None when the app has
/// none of it.
pub(crate) fn supported(code: &str) -> Option<&'static str> {
    let code = code.replace('_', "-");
    let language = code
        .split('-')
        .next()
        .unwrap_or_default()
        .to_ascii_lowercase();
    match language.as_str() {
        // The app has Simplified Chinese only, which Traditional is not.
        "zh" if code.contains("Hant") || code.ends_with("-TW") || code.ends_with("-HK") => None,
        "zh" => Some("zh-CN"),
        _ => LOCALES.into_iter().find(|locale| *locale == language),
    }
}

/// Returns the language of the app of a Windows language ID, as an installer
/// names the language chosen for it, or None when the app has none of it.
#[cfg_attr(not(windows), allow(dead_code))]
pub(crate) fn of_windows_language(language_id: u16) -> Option<&'static str> {
    // The primary language is the low 10 bits; Chinese is Simplified only in
    // the People's Republic of China and Singapore.
    match (language_id & 0x3ff, language_id >> 10) {
        (0x09, _) => Some("en"),
        (0x11, _) => Some("ja"),
        (0x04, 0x02 | 0x04) => Some("zh-CN"),
        (0x07, _) => Some("de"),
        (0x0c, _) => Some("fr"),
        _ => None,
    }
}

/// Sets the language of the app's text to the one that the settings file
/// keeps, else to the first language of the OS that the app has.
pub(crate) fn init(chosen: Option<&str>) {
    let locale = chosen
        .and_then(supported)
        .or_else(|| sys_locale::get_locales().find_map(|code| supported(&code)))
        .unwrap_or(ENGLISH);
    *CURRENT.write().unwrap_or_else(PoisonError::into_inner) = locale;
}

/// Returns the language of the app's text now.
pub(crate) fn locale() -> &'static str {
    *CURRENT.read().unwrap_or_else(PoisonError::into_inner)
}

/// Sets the language of the app's text, and reports whether it changed.
fn switch(locale: &'static str) -> bool {
    let mut current = CURRENT.write().unwrap_or_else(PoisonError::into_inner);
    let changed = *current != locale;
    *current = locale;
    changed
}

/// Returns the text of key in the language of the app, or in English when
/// the language has none, or key itself when no language has it.
pub(crate) fn t(key: &'static str) -> &'static str {
    text_in(locale(), key).unwrap_or_else(|| {
        debug_assert!(false, "no text has the key {key}");
        key
    })
}

fn text_in(locale: &str, key: &str) -> Option<&'static str> {
    let catalogs = catalogs();
    catalogs
        .get(locale)
        .and_then(|catalog| catalog.get(key))
        .or_else(|| catalogs[ENGLISH].get(key))
        .map(String::as_str)
}

/// Returns the text of key, as a page names it, in the language of the app,
/// or in English when the language has none.
pub(crate) fn lookup(key: &str) -> Option<&'static str> {
    text_in(locale(), key)
}

/// Returns the text of key with each `{name}` of args filled in.
pub(crate) fn tf(key: &'static str, args: &[(&str, &dyn Display)]) -> String {
    fill(t(key), args)
}

/// Fills each `{name}` mark of text with its value in args, in one pass, so
/// that a value that holds a mark stays as it is.
fn fill(text: &str, args: &[(&str, &dyn Display)]) -> String {
    let mut filled = String::with_capacity(text.len());
    let mut rest = text;
    while let Some(start) = rest.find('{') {
        filled.push_str(&rest[..start]);
        rest = &rest[start..];
        let value = rest.find('}').and_then(|end| {
            let name = &rest[1..end];
            args.iter()
                .find(|(arg, _)| *arg == name)
                .map(|(_, value)| (end, value.to_string()))
        });
        match value {
            Some((end, value)) => {
                filled.push_str(&value);
                rest = &rest[end + 1..];
            }
            None => {
                filled.push('{');
                rest = &rest[1..];
            }
        }
    }
    filled.push_str(rest);
    filled
}

/// Sets the language of the app's text to locale, as the user chose it in
/// the web UI of the window, keeps it in the settings file, and shows the
/// menus and the open panels in it.
#[tauri::command]
pub(crate) async fn set_locale(app: AppHandle, locale: String) -> Result<(), String> {
    let locale =
        supported(&locale).ok_or_else(|| format!("Dagu Desktop has no text in {locale}."))?;
    let desktop = service::desktop_folder()
        .map_err(|err| format!("Cannot find the Dagu Desktop folder: {err}"))?;
    service::settings::update(&service::settings_file(&desktop), |settings| {
        service::settings::set_locale(settings, locale);
        true
    })
    .map_err(|err| err.to_string())?;
    if switch(locale) {
        crate::window::relabel(&app);
        crate::window::tell_locale(&app, locale);
        for (label, window) in app.webview_windows() {
            if let Some((_, title)) = PANELS.iter().find(|(panel, _)| *panel == label) {
                let _ = window.set_title(t(title));
                let _ = window.eval("window.dispatchEvent(new Event('dagu:locale'))");
            }
        }
    }
    Ok(())
}

/// The windows whose texts come from the catalogs, with the key of the
/// title of each.
const PANELS: [(&str, &str); 3] = [
    ("welcome", "welcome.title"),
    ("settings", "settings.title"),
    ("shortcuts", "shortcuts.title"),
];

/// The texts of the panels in the language of the app.
#[derive(Serialize)]
pub(crate) struct Messages {
    locale: &'static str,
    /// The texts by key, English where the language has none.
    messages: HashMap<&'static str, &'static str>,
}

/// Returns the texts of the panels in the language of the app.
#[tauri::command]
pub(crate) async fn read_messages() -> Messages {
    let locale = locale();
    let messages = catalogs()[ENGLISH]
        .iter()
        .map(|(key, english)| (key.as_str(), text_in(locale, key).unwrap_or(english)))
        .collect();
    Messages { locale, messages }
}

#[cfg(test)]
mod tests {
    use super::*;

    // The web UI and the OSes name languages in several ways; the app maps
    // each to one it has, or to none.
    #[test]
    fn languages_map_to_those_of_the_app() {
        for (code, locale) in [
            ("ja-JP", Some("ja")),
            ("ja", Some("ja")),
            ("zh-Hans-CN", Some("zh-CN")),
            ("zh_CN", Some("zh-CN")),
            ("zh-CN", Some("zh-CN")),
            ("zh-Hant-TW", None),
            ("de-AT", Some("de")),
            ("fr", Some("fr")),
            ("en-GB", Some("en")),
            ("ko-KR", None),
        ] {
            assert_eq!(supported(code), locale, "{code}");
        }
    }

    // The installer names its languages by Windows language ID.
    #[test]
    fn windows_languages_map_to_those_of_the_app() {
        for (id, locale) in [
            (1033, Some("en")),
            (2057, Some("en")),
            (1041, Some("ja")),
            (2052, Some("zh-CN")),
            (4100, Some("zh-CN")),
            (1028, None),
            (1031, Some("de")),
            (1036, Some("fr")),
            (1042, None),
        ] {
            assert_eq!(of_windows_language(id), locale, "{id}");
        }
    }

    // Each mark takes its value once: a value that holds a mark, as an error
    // may, is not filled again, and an unknown mark stays.
    #[test]
    fn marks_take_their_values_once() {
        let text = fill(
            "Cannot read {path}: {err} {other}",
            &[("err", &"bad {path}"), ("path", &"/a")],
        );
        assert_eq!(text, "Cannot read /a: bad {path} {other}");
    }

    // Every language has the texts that English has, with the same marks,
    // so that no text of the app falls back to English or loses a value.
    #[test]
    fn every_language_has_every_text() {
        let catalogs = catalogs();
        for locale in LOCALES {
            for (key, english) in &catalogs[ENGLISH] {
                let text = catalogs[locale]
                    .get(key)
                    .unwrap_or_else(|| panic!("{locale} has no text for {key}"));
                let marks = |text: &str| {
                    let mut marks: Vec<String> = text
                        .split('{')
                        .skip(1)
                        .filter_map(|part| part.split_once('}').map(|(name, _)| name.to_owned()))
                        .collect();
                    marks.sort();
                    marks
                };
                assert_eq!(marks(text), marks(english), "{locale}: {key}");
            }
        }
    }
}
