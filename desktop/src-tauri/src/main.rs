use cc_stand_desktop::{
    navigation::{invitation_target, is_internal_cc_stand_url},
    service::{ServiceConfig, ServiceManager, ServiceState},
    updates::{compare_versions, parse_manifest, platform_key, select_download, UpdateCheck},
};
use std::{fs, sync::Arc};
use tauri::{
    menu::{Menu, MenuItem},
    tray::{MouseButton, MouseButtonState, TrayIconBuilder, TrayIconEvent},
    webview::NewWindowResponse,
    AppHandle, Emitter, Manager, State, WebviewUrl, WebviewWindowBuilder, WindowEvent,
};
use tauri_plugin_deep_link::DeepLinkExt;

struct AppState {
    service: Arc<ServiceManager>,
}

#[tauri::command]
fn service_status(state: State<AppState>) -> Result<ServiceState, String> {
    state.service.state().map_err(|e| e.to_string())
}

#[tauri::command]
fn restart_service(app: AppHandle, state: State<AppState>) -> Result<ServiceState, String> {
    let next = state
        .service
        .restart_embedded()
        .map_err(|e| e.to_string())?;
    open_or_focus(&app, &next.url).map_err(|e| e.to_string())?;
    Ok(next)
}

#[tauri::command]
fn open_data_dir(app: AppHandle, state: State<AppState>) -> Result<(), String> {
    let current = state.service.state().map_err(|e| e.to_string())?;
    tauri_plugin_opener::open_path(current.data_dir, None::<&str>)
        .map_err(|e| format!("open data dir: {e}"))?;
    app.emit("cc-stand://data-dir-opened", ()).ok();
    Ok(())
}

#[tauri::command]
fn open_log_dir(app: AppHandle, state: State<AppState>) -> Result<(), String> {
    let current = state.service.state().map_err(|e| e.to_string())?;
    fs::create_dir_all(&current.log_dir).map_err(|e| e.to_string())?;
    tauri_plugin_opener::open_path(current.log_dir, None::<&str>)
        .map_err(|e| format!("open log dir: {e}"))?;
    app.emit("cc-stand://log-dir-opened", ()).ok();
    Ok(())
}

#[tauri::command]
fn diagnostic_summary(state: State<AppState>) -> Result<String, String> {
    let current = state.service.state().map_err(|e| e.to_string())?;
    let status = current.status.clone().unwrap_or_default();
    Ok(format!(
        "cc-stand Desktop\nOS: {} {}\nURL: {}\nPort: {}\nPID: {:?}\nExternal service: {}\nData dir: {}\nLog dir: {}\nSidecar: {}\ncc-stand version: {}\nCommit: {}\n",
        std::env::consts::OS,
        std::env::consts::ARCH,
        current.url,
        current.port,
        current.pid,
        current.external,
        current.data_dir.display(),
        current.log_dir.display(),
        current.sidecar.display(),
        status.version.unwrap_or_default(),
        status.commit.unwrap_or_default(),
    ))
}

#[tauri::command]
fn check_update(manifest_url: String, current_version: String) -> Result<UpdateCheck, String> {
    let mut response = ureq::get(&manifest_url)
        .call()
        .map_err(|e| format!("fetch update manifest: {e}"))?;
    let raw = response
        .body_mut()
        .read_to_string()
        .map_err(|e| format!("read update manifest: {e}"))?;
    let manifest = parse_manifest(&raw).map_err(|e| e.to_string())?;
    let key = platform_key();
    Ok(UpdateCheck {
        current_version: current_version.clone(),
        latest_version: manifest.version.clone(),
        has_update: compare_versions(&current_version, &manifest.version),
        download_url: select_download(&manifest, &key).map(str::to_string),
        notes: manifest.notes,
    })
}

#[tauri::command]
fn reload_main_window(app: AppHandle) -> Result<(), String> {
    if let Some(window) = app.get_webview_window("main") {
        window
            .eval("window.location.reload()")
            .map_err(|e| format!("reload main window: {e}"))?;
    }
    Ok(())
}

#[tauri::command]
fn hide_main_window(app: AppHandle) -> Result<(), String> {
    if let Some(window) = app.get_webview_window("main") {
        window
            .hide()
            .map_err(|e| format!("hide main window: {e}"))?;
    }
    Ok(())
}

#[tauri::command]
fn open_devtools(_app: AppHandle) -> Result<bool, String> {
    #[cfg(debug_assertions)]
    {
        if let Some(window) = _app.get_webview_window("main") {
            window.open_devtools();
            return Ok(true);
        }
    }
    Ok(false)
}

fn main() {
    tauri::Builder::default()
        .plugin(tauri_plugin_single_instance::init(|app, _args, _cwd| {
            focus_main_window(app);
        }))
        .plugin(tauri_plugin_deep_link::init())
        .plugin(tauri_plugin_opener::init())
        .setup(|app| {
            let mut config = ServiceConfig::discover().map_err(|e| e.to_string())?;
            if std::env::var("CC_STAND_SIDECAR").is_err() {
                if let Ok(resource_dir) = app.path().resource_dir() {
                    let sidecar = first_existing(&[
                        resource_dir.join(sidecar_name()),
                        resource_dir.join("resources").join(sidecar_name()),
                    ]);
                    if sidecar.exists() {
                        config.sidecar = sidecar;
                    }
                    let web_dist = first_existing(&[
                        resource_dir.join("web-dist"),
                        resource_dir.join("resources").join("web-dist"),
                    ]);
                    if web_dist.exists() {
                        config.web_dist = Some(web_dist);
                    }
                }
            }
            let service = Arc::new(ServiceManager::new(config));
            let state = service.start().map_err(|e| e.to_string())?;
            app.manage(AppState {
                service: service.clone(),
            });
            let port = state.port;
            let start = app
                .deep_link()
                .get_current()
                .ok()
                .flatten()
                .and_then(|links| invitation_target(port, &links));
            let url = start
                .as_ref()
                .map_or(state.url.as_str(), |link| link.as_str());
            create_main_window(app.handle(), url).map_err(|e| e.to_string())?;
            let handle = app.handle().clone();
            app.deep_link().on_open_url(move |event| {
                if let Some(target) = invitation_target(port, &event.urls()) {
                    if let Some(window) = handle.get_webview_window("main") {
                        focus_main_window(&handle);
                        let _ = window.navigate(target);
                    }
                }
            });
            create_tray(app.handle()).map_err(|e| e.to_string())?;
            Ok(())
        })
        .on_window_event(|window, event| {
            if let WindowEvent::CloseRequested { api, .. } = event {
                api.prevent_close();
                let _ = window.hide();
            }
        })
        .invoke_handler(tauri::generate_handler![
            service_status,
            restart_service,
            open_data_dir,
            open_log_dir,
            diagnostic_summary,
            check_update,
            reload_main_window,
            hide_main_window,
            open_devtools,
        ])
        .run(tauri::generate_context!())
        .expect("error while running cc-stand desktop");
}

fn sidecar_name() -> &'static str {
    if cfg!(target_os = "windows") {
        "cc-stand.exe"
    } else {
        "cc-stand"
    }
}

fn first_existing(paths: &[std::path::PathBuf]) -> std::path::PathBuf {
    paths
        .iter()
        .find(|path| path.exists())
        .cloned()
        .unwrap_or_else(|| paths[0].clone())
}

fn create_main_window(app: &AppHandle, url: &str) -> tauri::Result<()> {
    open_or_focus(app, url)?;
    Ok(())
}

fn focus_main_window(app: &AppHandle) {
    if let Some(window) = app.get_webview_window("main") {
        let _ = window.show();
        let _ = window.set_focus();
    }
}

fn open_or_focus(app: &AppHandle, url: &str) -> tauri::Result<()> {
    if let Some(window) = app.get_webview_window("main") {
        let _ = window.show();
        let _ = window.set_focus();
        return Ok(());
    }
    let parsed: tauri::Url = url.parse().expect("valid local cc-stand URL");
    let port = parsed.port().unwrap_or(80);
    WebviewWindowBuilder::new(app, "main", WebviewUrl::External(parsed))
        .title("cc-stand")
        .inner_size(1280.0, 820.0)
        .min_inner_size(960.0, 640.0)
        .on_navigation(move |url| {
            if is_internal_cc_stand_url(url.as_str(), port) {
                true
            } else {
                let _ = tauri_plugin_opener::open_url(url.as_str(), None::<&str>);
                false
            }
        })
        .on_new_window(move |url, _features| {
            if is_internal_cc_stand_url(url.as_str(), port) {
                NewWindowResponse::Allow
            } else {
                let _ = tauri_plugin_opener::open_url(url.as_str(), None::<&str>);
                NewWindowResponse::Deny
            }
        })
        .on_page_load(|window, _| {
            let _ = window.eval(desktop_shortcut_script());
        })
        .build()?;
    Ok(())
}

fn desktop_shortcut_script() -> &'static str {
    r#"
(() => {
  if (window.__CC_STAND_DESKTOP_SHORTCUTS__) return;
  window.__CC_STAND_DESKTOP_SHORTCUTS__ = true;
  const invoke = (cmd, args) => window.__TAURI__?.core?.invoke?.(cmd, args);
  document.addEventListener("keydown", async (event) => {
    const mod = event.metaKey || event.ctrlKey;
    if (!mod) return;
    const key = event.key.toLowerCase();
    try {
      if (key === "r" && event.shiftKey) {
        event.preventDefault();
        await invoke("restart_service");
      } else if (key === "r") {
        event.preventDefault();
        await invoke("reload_main_window");
      } else if (key === "w") {
        event.preventDefault();
        await invoke("hide_main_window");
      } else if (key === "l" && event.shiftKey) {
        event.preventDefault();
        await invoke("open_log_dir");
      } else if (key === "d" && event.shiftKey) {
        event.preventDefault();
        const text = await invoke("diagnostic_summary");
        await navigator.clipboard?.writeText?.(text);
      } else if (key === "i" && event.shiftKey) {
        event.preventDefault();
        await invoke("open_devtools");
      }
    } catch (error) {
      console.error("[cc-stand-desktop] shortcut failed", error);
    }
  }, true);
})();
"#
}

fn create_tray(app: &AppHandle) -> tauri::Result<()> {
    let open = MenuItem::with_id(app, "open", "打开 cc-stand", true, None::<&str>)?;
    let restart = MenuItem::with_id(app, "restart", "重启服务", true, None::<&str>)?;
    let logs = MenuItem::with_id(app, "logs", "查看日志", true, None::<&str>)?;
    let data = MenuItem::with_id(app, "data", "打开数据目录", true, None::<&str>)?;
    let quit = MenuItem::with_id(app, "quit", "退出 cc-stand", true, None::<&str>)?;
    let menu = Menu::with_items(app, &[&open, &restart, &logs, &data, &quit])?;
    TrayIconBuilder::new()
        .tooltip("cc-stand")
        .menu(&menu)
        .show_menu_on_left_click(false)
        .on_menu_event(|app, event| match event.id().as_ref() {
            "open" => {
                if let Some(state) = app.try_state::<AppState>() {
                    if let Ok(current) = state.service.state() {
                        let _ = open_or_focus(app, &current.url);
                    }
                }
            }
            "restart" => {
                if let Some(state) = app.try_state::<AppState>() {
                    if let Ok(current) = state.service.restart_embedded() {
                        let _ = open_or_focus(app, &current.url);
                    }
                }
            }
            "logs" => {
                if let Some(state) = app.try_state::<AppState>() {
                    if let Ok(current) = state.service.state() {
                        let _ = fs::create_dir_all(&current.log_dir);
                        let _ = tauri_plugin_opener::open_path(current.log_dir, None::<&str>);
                    }
                }
            }
            "data" => {
                if let Some(state) = app.try_state::<AppState>() {
                    if let Ok(current) = state.service.state() {
                        let _ = tauri_plugin_opener::open_path(current.data_dir, None::<&str>);
                    }
                }
            }
            "quit" => {
                if let Some(state) = app.try_state::<AppState>() {
                    let _ = state.service.stop_embedded();
                }
                app.exit(0);
            }
            _ => {}
        })
        .on_tray_icon_event(|tray, event| {
            if let TrayIconEvent::Click {
                button: MouseButton::Left,
                button_state: MouseButtonState::Up,
                ..
            } = event
            {
                let app = tray.app_handle();
                if let Some(state) = app.try_state::<AppState>() {
                    if let Ok(current) = state.service.state() {
                        let _ = open_or_focus(app, &current.url);
                    }
                }
            }
        })
        .build(app)?;
    Ok(())
}
