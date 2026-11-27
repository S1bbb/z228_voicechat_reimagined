//! Запускает комплектный SSH-помощник. Секреты передаются через stdin и не пишутся в настройки.

use serde_json::Value;
use std::os::windows::process::CommandExt;
use std::path::Path;
use std::process::{Command, Stdio};

pub fn run(helper: &Path, request: Value) -> Result<Value, String> {
    const CREATE_NO_WINDOW: u32 = 0x0800_0000;
    let mut child = Command::new(helper)
        .creation_flags(CREATE_NO_WINDOW)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        .spawn()
        .map_err(|e| format!("Не удалось запустить установщик z228: {e}"))?;
    let sent = serde_json::to_writer(child.stdin.take().expect("piped stdin"), &request);
    let output = child
        .wait_with_output()
        .map_err(|e| format!("Не удалось дождаться установщика z228: {e}"))?;
    sent.map_err(|_| "Не удалось передать параметры установщику z228.")?;
    if !output.status.success() {
        return Err("Установщик z228 завершился с ошибкой.".into());
    }
    let result: Value = serde_json::from_slice(&output.stdout)
        .map_err(|_| "Установщик z228 вернул некорректный ответ.")?;
    if let Some(error) = result.get("error").and_then(Value::as_str) {
        return Err(error.into());
    }
    Ok(result)
}
