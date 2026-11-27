use std::path::{Path, PathBuf};
use std::process::Command;

fn build_selfhost() {
    let manifest =
        PathBuf::from(std::env::var_os("CARGO_MANIFEST_DIR").expect("CARGO_MANIFEST_DIR"));
    let root = manifest.join("../..");
    let output = manifest.join("gen/selfhost");
    std::fs::create_dir_all(&output).expect("create self-host resources directory");
    for path in [
        "go.mod",
        "go.sum",
        "cmd/server",
        "internal",
        "web",
        "tools/selfhost",
    ] {
        println!("cargo:rerun-if-changed={}", root.join(path).display());
    }
    let version = Command::new("git")
        .current_dir(&root)
        .args(["rev-parse", "--short", "HEAD"])
        .output()
        .ok()
        .filter(|out| out.status.success())
        .map(|out| String::from_utf8_lossy(&out.stdout).trim().to_owned())
        .unwrap_or_else(|| "dev".into());
    let server_flags = format!("-s -w -X main.version={version}");
    build_go(
        &root,
        &output.join("z228-selfhost.exe"),
        "windows",
        "amd64",
        "-s -w",
        "./tools/selfhost",
    );
    for arch in ["amd64", "arm64"] {
        build_go(
            &root,
            &output.join(format!("z228-linux-{arch}")),
            "linux",
            arch,
            &server_flags,
            "./cmd/server",
        );
    }
}

fn build_go(root: &Path, output: &Path, os: &str, arch: &str, flags: &str, package: &str) {
    let status = Command::new("go")
        .current_dir(root)
        .env("CGO_ENABLED", "0")
        .env("GOOS", os)
        .env("GOARCH", arch)
        .args(["build", "-trimpath", "-ldflags", flags, "-o"])
        .arg(output)
        .arg(package)
        .status()
        .expect("run Go to build self-host resources (Go 1.24+ required)");
    assert!(
        status.success(),
        "failed to build {package} for {os}/{arch}"
    );
}

fn main() {
    build_selfhost();
    // Свои команды описываем в манифесте: так их можно разрешать поимённо —
    // окну connect одни, странице сервера (удалённый origin) другие.
    let attrs = tauri_build::Attributes::new().app_manifest(tauri_build::AppManifest::new().commands(&[
        "desktop_info",
        "desktop_report_state",
        "desktop_record_binding",
        "desktop_clear_binding",
        "desktop_set_options",
        "desktop_change_server",
        "desktop_check_update",
        "desktop_install_update",
        "desktop_create_shortcut",
        "connect_status",
        "connect_submit",
        "connect_retry",
        "connect_quit",
        "connect_selfhost",
    ]));
    tauri_build::try_build(attrs).expect("tauri build");
}
