//! Автообновление через GitHub Releases (tauri-plugin-updater, подпись ключом Tauri).
//! Проверка при старте и раз в 6 часов; ставим только по кнопке — не прерываем голос посреди игры.

use serde_json::json;
use std::time::Duration;
use tauri::{AppHandle, Manager};
use tauri_plugin_updater::UpdaterExt;

use crate::bridge::{emit_page, AppState};

static INSTALLING: tokio::sync::Mutex<()> = tokio::sync::Mutex::const_new(());

pub fn spawn_loop(app: AppHandle) {
    tauri::async_runtime::spawn(async move {
        tokio::time::sleep(Duration::from_secs(20)).await;
        loop {
            if let Err(e) = check(&app).await {
                eprintln!("updater: {e}");
            }
            tokio::time::sleep(Duration::from_secs(6 * 3600)).await;
        }
    });
}

/// Есть ли новая версия; если есть — запоминает её и показывает баннер на странице.
pub async fn check(app: &AppHandle) -> Result<Option<String>, String> {
    let found = app.updater().map_err(|e| e.to_string())?.check().await.map_err(|e| e.to_string())?;
    let Some(u) = found else { return Ok(None) };
    let version = u.version.clone();
    emit_page(app, json!({ "type": "update-available", "version": version, "notes": u.body.clone().unwrap_or_default() }));
    *app.state::<AppState>().pending_update.lock().unwrap() = Some(u);
    Ok(Some(version))
}

pub async fn install(app: &AppHandle) -> Result<(), String> {
    let _installing = INSTALLING
        .try_lock()
        .map_err(|_| "Обновление уже устанавливается")?;
    let pending = app.state::<AppState>().pending_update.lock().unwrap().take();
    let u = match pending {
        Some(u) => u,
        None => app.updater().map_err(|e| e.to_string())?.check().await.map_err(|e| e.to_string())?.ok_or("обновлений нет")?,
    };
    let mut got: u64 = 0;
    let mut last_pct = u64::MAX;
    let app2 = app.clone();
    let bytes = u
        .download(
            move |chunk, total| {
                got += chunk as u64;
                if let Some(t) = total.filter(|t| *t > 0) {
                    let pct = got * 100 / t;
                    if pct != last_pct {
                        last_pct = pct;
                        emit_page(&app2, json!({ "type": "update-progress", "pct": pct }));
                    }
                }
            },
            || {},
        )
        .await
        .map_err(|e| e.to_string())?;
    emit_page(app, json!({ "type": "update-installing" }));

    #[cfg(windows)]
    {
        start_windows_installer(&bytes)?;
        app.exit(0);
        Ok(())
    }

    #[cfg(not(windows))]
    {
        u.install(&bytes).map_err(|e| e.to_string())?;
        app.restart();
    }
}

#[cfg(windows)]
fn start_windows_installer(bytes: &[u8]) -> Result<(), String> {
    use std::{fs, process::Command};
    use windows::Win32::Foundation::{
        ERROR_ACCESS_DISABLED_BY_POLICY, ERROR_INVALID_IMAGE_HASH, WIN32_ERROR,
    };

    // The Windows release publishes a standalone NSIS executable verified by u.download.
    let directory = tempfile::Builder::new()
        .prefix("z228-updater-")
        .tempdir()
        .map_err(|e| format!("Не удалось подготовить установщик: {e}"))?;
    let installer = directory.path().join("z228-update.exe");
    fs::write(&installer, bytes).map_err(|e| format!("Не удалось записать установщик: {e}"))?;

    // CreateProcess reports a policy block before we exit and hand off to NSIS.
    Command::new(&installer)
        .args(["/S", "/UPDATE", "/R"])
        .spawn()
        .map_err(|e| match e.raw_os_error().map(|code| WIN32_ERROR(code as u32)) {
            Some(ERROR_INVALID_IMAGE_HASH | ERROR_ACCESS_DISABLED_BY_POLICY) => {
                "Защита Windows заблокировала установщик. Нужен установщик с доверенной цифровой подписью.".into()
            }
            _ => format!("Не удалось запустить установщик: {e}"),
        })?;

    // Leave the executable in place while NSIS is running.
    let _ = directory.keep();
    Ok(())
}
