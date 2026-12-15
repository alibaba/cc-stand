//! cc-stand ghost bar — Tauri application core.
//!
//! Responsibilities:
//!   * Own a single borderless, transparent, always-on-top "ghost" window that
//!     renders the reply-draft overlay (implemented in `../ui`).
//!   * Expose Tauri commands the web UI calls to read DingTalk context and
//!     inject accepted drafts into the input box.
//!   * Run a background poll that keeps the ghost window glued above the
//!     DingTalk input box and hides it when DingTalk is not frontmost.
//!   * Provide a menu-bar/tray presence with no Dock icon (Accessory app).

mod platform;

use platform::{DingContext, DingSnapshot, InputRect};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Mutex;
use std::time::Duration;
use tauri::{
    menu::{Menu, MenuItem},
    tray::TrayIconBuilder,
    AppHandle, Emitter, Manager, PhysicalPosition, PhysicalSize, State,
};

/// Persisted user-facing settings.
#[derive(Clone, serde::Serialize, serde::Deserialize)]
pub struct Settings {
    /// cc-stand server base URL (e.g. https://host:8420).
    pub base_url: String,
    /// "auto" | "light" | "dark"
    pub theme: String,
    /// Vertical gap (px) between the input box top and the ghost bar bottom.
    pub gap: f64,
    /// Horizontal offset accumulated from user dragging (sticky).
    pub drag_dx: f64,
    pub drag_dy: f64,
}

impl Default for Settings {
    fn default() -> Self {
        Settings {
            base_url: std::env::var("CC_BASE").unwrap_or_default(),
            theme: std::env::var("CC_THEME").unwrap_or_else(|_| "auto".into()),
            gap: 8.0,
            drag_dx: 0.0,
            drag_dy: 0.0,
        }
    }
}

pub struct AppState {
    ctx: Box<dyn DingContext + Send + Sync>,
    /// Latest heavy snapshot (title + input rect) produced by the AX worker.
    /// The fast follow loop reads this without recomputing; the worker refreshes
    /// it continuously in the background.
    latest_snapshot: Mutex<DingSnapshot>,
    settings: Mutex<Settings>,
    /// True while the user is dragging the bar; pauses follow-loop repositioning.
    dragging: AtomicBool,
    /// True while the settings panel is open; keeps the window visible even when
    /// DingTalk is not frontmost so the user can enter configuration.
    settings_open: AtomicBool,
}

// ---------- commands ----------

#[tauri::command]
fn ding_snapshot(state: State<AppState>) -> DingSnapshot {
    state.latest_snapshot.lock().unwrap().clone()
}

#[tauri::command]
fn inject_reply(state: State<AppState>, text: String) -> Result<(), String> {
    state.ctx.inject_text(&text)
}

#[tauri::command]
fn get_settings(state: State<AppState>) -> Settings {
    state.settings.lock().unwrap().clone()
}

#[tauri::command]
fn set_settings(app: AppHandle, state: State<AppState>, next: Settings) -> Result<(), String> {
    {
        let mut s = state.settings.lock().unwrap();
        *s = next.clone();
    }
    persist_settings(&app, &next);
    app.emit("ghost://settings-changed", next).ok();
    Ok(())
}

/// Whether this process has macOS Accessibility permission (needed to read
/// DingTalk's window/input via AX). Always true on other platforms.
#[tauri::command]
fn ax_status() -> bool {
    #[cfg(target_os = "macos")]
    unsafe {
        return accessibility_sys::AXIsProcessTrusted();
    }
    #[cfg(not(target_os = "macos"))]
    true
}

/// Open the macOS Accessibility settings pane so the user can grant this app.
#[tauri::command]
fn open_ax_settings() {
    #[cfg(target_os = "macos")]
    {
        let _ = std::process::Command::new("open")
            .arg("x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility")
            .status();
    }
}

/// Record a user drag delta so the bar keeps its offset relative to the input.
#[tauri::command]
fn set_drag_offset(state: State<AppState>, dx: f64, dy: f64) {
    let mut s = state.settings.lock().unwrap();
    s.drag_dx = dx;
    s.drag_dy = dy;
}

/// Toggle the dragging flag so the follow loop stops repositioning mid-drag.
#[tauri::command]
fn set_dragging(state: State<AppState>, dragging: bool) {
    state.dragging.store(dragging, Ordering::Relaxed);
}

/// Toggle the settings-open flag so the window stays visible for configuration.
#[tauri::command]
fn set_settings_open(app: AppHandle, state: State<AppState>, open: bool) {
    state.settings_open.store(open, Ordering::Relaxed);
    if let Some(win) = app.get_webview_window("ghost") {
        if open {
            let _ = win.set_size(tauri::LogicalSize::new(460.0, 360.0));
            let _ = win.center();
            // Settings contain text fields, so the panel must be allowed to
            // become key here — the ghost bar is otherwise non-activating and
            // would swallow every keystroke.
            #[cfg(target_os = "macos")]
            set_panel_key_focusable(&win, true);
            let _ = win.set_focus();
        } else {
            let _ = win.set_size(tauri::LogicalSize::new(860.0, 150.0));
            #[cfg(target_os = "macos")]
            set_panel_key_focusable(&win, false);
        }
    }
}

/// Resize the ghost window height to hug the card content so the transparent
/// area below the card does not sit over (and intercept clicks meant for) the
/// DingTalk input box. No-op while the settings panel is open.
#[tauri::command]
fn fit_bar_height(app: AppHandle, state: State<AppState>, height: f64) {
    if state.settings_open.load(Ordering::Relaxed) {
        return;
    }
    let h = height.clamp(48.0, 400.0);
    if let Some(win) = app.get_webview_window("ghost") {
        let _ = win.set_size(tauri::LogicalSize::new(860.0, h));
    }
}

// ---------- settings persistence ----------

fn settings_path(app: &AppHandle) -> Option<std::path::PathBuf> {
    app.path()
        .app_config_dir()
        .ok()
        .map(|d| d.join("settings.json"))
}

fn load_settings(app: &AppHandle) -> Settings {
    if let Some(p) = settings_path(app) {
        if let Ok(txt) = std::fs::read_to_string(&p) {
            if let Ok(s) = serde_json::from_str::<Settings>(&txt) {
                return s;
            }
        }
    }
    Settings::default()
}

fn persist_settings(app: &AppHandle, s: &Settings) {
    if let Some(p) = settings_path(app) {
        if let Some(dir) = p.parent() {
            let _ = std::fs::create_dir_all(dir);
        }
        if let Ok(txt) = serde_json::to_string_pretty(s) {
            let _ = std::fs::write(p, txt);
        }
    }
}

// ---------- window positioning loop ----------

/// Background worker that continuously refreshes the heavy AX snapshot. Runs
/// as fast as it can with a small yield between iterations so the fast follow
/// loop always has a fresh conversation + input rect to work with.
fn spawn_snapshot_worker(app: AppHandle) {
    std::thread::spawn(move || {
        let mut last_conv: Option<String> = None;
        let mut last_change_at = std::time::Instant::now();
        let timing = std::env::var("GHOST_TIMING").is_ok();
        loop {
            let t0 = std::time::Instant::now();
            let (fresh, changed) = {
                let state = app.state::<AppState>();
                let s = state.ctx.snapshot();
                let changed = s.conversation != last_conv;
                if changed {
                    last_conv = s.conversation.clone();
                }
                let mut slot = state.latest_snapshot.lock().unwrap();
                *slot = s.clone();
                (s, changed)
            };
            let ax_ms = t0.elapsed().as_millis();
            // Notify the UI only when the conversation actually changes so we
            // don't spam a re-render every tick.
            if changed {
                let since_ms = last_change_at.elapsed().as_millis();
                last_change_at = std::time::Instant::now();
                if timing {
                    eprintln!(
                        "[ghost.timing] conv-change → {:?} (ax_ms={} since_prev_change={}ms)",
                        fresh.conversation, ax_ms, since_ms
                    );
                }
                app.emit("ghost://snapshot", &fresh).ok();
            } else if timing && ax_ms > 200 {
                eprintln!("[ghost.timing] slow snapshot ax_ms={}", ax_ms);
            }
            // Small yield so we don't peg a core; AX BFS is the real cost.
            std::thread::sleep(Duration::from_millis(120));
        }
    });
}

/// Fast follow loop: polls only the cheap is_frontmost check to drive show/
/// hide, and reads the pre-computed snapshot for input-rect positioning. Runs
/// at ~40ms so hide/show and drag-follow feel instantaneous.
fn spawn_follow_loop(app: AppHandle) {
    std::thread::spawn(move || {
        let mut last_visible = false;
        let mut last_frontmost = false;
        let mut last_edge_at = std::time::Instant::now();
        let mut tick: u64 = 0;
        let debug = std::env::var("GHOST_DEBUG").is_ok();
        let timing = std::env::var("GHOST_TIMING").is_ok();
        loop {
            std::thread::sleep(Duration::from_millis(40));
            tick += 1;
            let Some(win) = app.get_webview_window("ghost") else {
                continue;
            };
            let (frontmost, cached_snap, gap, dx, dy, dragging, settings_open) = {
                let state = app.state::<AppState>();
                let frontmost = state.ctx.is_frontmost();
                let cached = state.latest_snapshot.lock().unwrap().clone();
                let s = state.settings.lock().unwrap();
                let dragging = state.dragging.load(Ordering::Relaxed);
                let settings_open = state.settings_open.load(Ordering::Relaxed);
                (frontmost, cached, s.gap, s.drag_dx, s.drag_dy, dragging, settings_open)
            };

            // Emit edge timing for frontmost changes.
            if frontmost != last_frontmost {
                let dt = last_edge_at.elapsed().as_millis();
                if timing {
                    eprintln!(
                        "[ghost.timing] frontmost {} → {} (dt_since_prev_edge={}ms)",
                        last_frontmost, frontmost, dt
                    );
                }
                last_frontmost = frontmost;
                last_edge_at = std::time::Instant::now();
            }

            // While the settings panel is open, keep the window visible and stop
            // gluing it to the input box so the user can configure freely.
            if settings_open {
                if !last_visible {
                    let _ = win.show();
                    let _ = win.set_focus();
                    last_visible = true;
                }
                continue;
            }

            let mut should_show =
                frontmost && cached_snap.found && cached_snap.input_rect.is_some();
            if let Ok(v) = std::env::var("GHOST_FORCE_SHOW") {
                let t = v.trim();
                if !t.is_empty() && t != "0" && !t.eq_ignore_ascii_case("false") {
                    should_show = true;
                }
            }

            if debug && tick % 20 == 0 {
                eprintln!(
                    "[ghost] frontmost={} found={} rect={:?} title={:?} should_show={} dragging={}",
                    frontmost, cached_snap.found, cached_snap.input_rect,
                    cached_snap.conversation, should_show, dragging
                );
            }

            if should_show {
                // Don't fight the user: skip repositioning while dragging.
                if !dragging {
                    if let Some(rect) = cached_snap.input_rect {
                        position_over_input(&win, rect, gap, dx, dy);
                    }
                }
                if !last_visible {
                    if timing {
                        eprintln!("[ghost.timing] show applied");
                    }
                    let _ = win.show();
                    last_visible = true;
                }
            } else if last_visible && !dragging {
                if timing {
                    eprintln!("[ghost.timing] hide applied");
                }
                let _ = win.hide();
                last_visible = false;
            }
        }
    });
}

/// NSWindowStyleMaskNonactivatingPanel. Only honored on `NSPanel`.
#[cfg(target_os = "macos")]
const NON_ACTIVATING_PANEL: usize = 1 << 7;

#[cfg(target_os = "macos")]
const GHOST_PANEL_CLASS: &str = "CcStandGhostPanel";

/// Runtime `NSPanel` subclass that overrides `canBecomeKeyWindow`.
///
/// The ghost window is borderless (`decorations: false`), and AppKit's default
/// `canBecomeKeyWindow` answers NO for any window without a title bar or resize
/// bar. That is fine while we are a non-activating ghost, but it also means
/// simply clearing the non-activating bit is NOT enough to let the settings
/// panel take keyboard input — the window still refuses to become key, so text
/// fields silently swallow every keystroke.
///
/// The override keys off our own style mask, so the two modes stay honest:
///   * ghost mode (non-activating bit set)  -> NO, clicks never steal focus
///     from DingTalk's input and the AX inject keeps working.
///   * settings mode (bit cleared)          -> YES, the panel can become key.
#[cfg(target_os = "macos")]
fn ghost_panel_class() -> &'static objc2::runtime::AnyClass {
    use objc2::declare::ClassBuilder;
    use objc2::runtime::{AnyClass, AnyObject, Bool, Sel};
    use std::sync::OnceLock;

    static CLASS: OnceLock<&'static AnyClass> = OnceLock::new();
    CLASS.get_or_init(|| {
        extern "C" fn can_become_key(this: &AnyObject, _cmd: Sel) -> Bool {
            let mask: usize = unsafe { objc2::msg_send![this, styleMask] };
            Bool::new(mask & NON_ACTIVATING_PANEL == 0)
        }

        if let Some(existing) = AnyClass::get(GHOST_PANEL_CLASS) {
            return existing;
        }
        let mut builder = ClassBuilder::new(GHOST_PANEL_CLASS, objc2::class!(NSPanel))
            .expect("register CcStandGhostPanel");
        unsafe {
            builder.add_method(
                objc2::sel!(canBecomeKeyWindow),
                can_become_key as extern "C" fn(_, _) -> _,
            );
            builder.add_method(
                objc2::sel!(canBecomeMainWindow),
                can_become_key as extern "C" fn(_, _) -> _,
            );
        }
        builder.register()
    })
}

/// Emit focus diagnostics when `GHOST_FOCUS_DEBUG=1`.
#[cfg(target_os = "macos")]
unsafe fn log_focus_state(tag: &str, ns_window: *mut objc2::runtime::AnyObject) {
    if std::env::var("GHOST_FOCUS_DEBUG").as_deref() != Ok("1") {
        return;
    }
    use objc2::msg_send;
    use objc2::runtime::Bool;
    let mask: usize = msg_send![ns_window, styleMask];
    let can_key: Bool = msg_send![ns_window, canBecomeKeyWindow];
    let is_key: Bool = msg_send![ns_window, isKeyWindow];
    let cls: *mut objc2::runtime::AnyClass = msg_send![ns_window, class];
    let name = if cls.is_null() {
        "<null>".to_string()
    } else {
        (*cls).name().to_string()
    };
    eprintln!(
        "[ghost-focus] {tag}: class={name} styleMask={mask:#x} nonActivating={} canBecomeKey={} isKey={}",
        mask & NON_ACTIVATING_PANEL != 0,
        can_key.as_bool(),
        is_key.as_bool(),
    );
}

/// Run `f` on the AppKit main thread and wait for it to finish.
///
/// Mutating an `NSWindow` (`setStyleMask:`, `makeKeyAndOrderFront:`,
/// `makeFirstResponder:`, …) is main-thread-only. Tauri's own window APIs hop
/// internally, but the helpers below reach past Tauri to the raw `NSWindow`, so
/// they have to hop themselves — otherwise the thread is whatever the caller
/// happens to be on.
///
/// On macOS a sync `#[tauri::command]` does land on the main thread today
/// (WebKit delivers the IPC callback there and Tauri invokes sync handlers
/// inline, without an `async_runtime::spawn`), but that is WebKit's guarantee
/// rather than a Tauri API contract, and it silently stops holding for
/// `async fn` or `#[tauri::command(async)]`. Hop explicitly instead of relying
/// on it.
///
/// Blocking — rather than fire-and-forget — keeps these calls ordered with the
/// surrounding `set_size` / `set_focus`, which block on the main thread too.
/// This is the same channel pattern Tauri uses internally (`run_main_thread!`):
/// when the caller is already on the main thread `run_on_main_thread` runs the
/// closure inline before returning, so `recv()` never deadlocks.
#[cfg(target_os = "macos")]
fn run_on_main_blocking<F: FnOnce() + Send + 'static>(win: &tauri::WebviewWindow, f: F) {
    let (tx, rx) = std::sync::mpsc::sync_channel(1);
    let dispatched = win.run_on_main_thread(move || {
        f();
        let _ = tx.send(());
    });
    // The event loop is gone (shutting down); nothing will ever run the closure,
    // so do not block waiting for it.
    if dispatched.is_err() {
        return;
    }
    let _ = rx.recv();
}

/// Convert the ghost `NSWindow` into a non-activating status panel:
///   * `styleMask |= NSWindowStyleMaskNonactivatingPanel` — clicks never make
///     the window key, so DingTalk's input textarea keeps first-responder and
///     the AX inject works.
///   * `level = NSStatusWindowLevel (25)` — floats above regular windows.
///
/// Without this the ghost bar steals focus on click, causing:
///   (a) DingTalk to drop from `frontmost` (our follow loop then hides us),
///   (b) the input textarea to resign first-responder, so `AXValue` writes
///       land on nothing.
#[cfg(target_os = "macos")]
fn configure_ghost_as_panel(win: &tauri::WebviewWindow) {
    let owned = win.clone();
    run_on_main_blocking(win, move || unsafe {
        configure_ghost_as_panel_on_main(&owned);
    });
}

/// # Safety
///
/// Mutates AppKit state on the raw `NSWindow`, so it must run on the main
/// thread. Call it through [`configure_ghost_as_panel`], which guarantees that.
#[cfg(target_os = "macos")]
unsafe fn configure_ghost_as_panel_on_main(win: &tauri::WebviewWindow) {
    use objc2::msg_send;
    use objc2::runtime::AnyObject;

    let Ok(raw) = win.ns_window() else { return };
    if raw.is_null() {
        return;
    }
    let ns_window = raw as *mut AnyObject;

    // The non-activating bit is only honored on `NSPanel`; on a plain NSWindow
    // AppKit logs a warning and drops it. Tauri creates an NSWindow, so
    // isa-swizzle it to our NSPanel subclass (which also fixes
    // `canBecomeKeyWindow` for this borderless window — see `ghost_panel_class`).
    let panel_class = ghost_panel_class();
    let _: () = msg_send![ns_window, setReleasedWhenClosed: false];
    objc2::ffi::object_setClass(ns_window as *mut _, panel_class as *const _ as *mut _);

    // NSStatusWindowLevel = 25.
    const STATUS_WINDOW_LEVEL: i64 = 25;

    let cur_mask: usize = msg_send![ns_window, styleMask];
    let new_mask = cur_mask | NON_ACTIVATING_PANEL;
    let _: () = msg_send![ns_window, setStyleMask: new_mask];
    let _: () = msg_send![ns_window, setLevel: STATUS_WINDOW_LEVEL];

    // NSPanel-specific niceties: float above ordinary windows, only become
    // key when explicitly needed (so a plain click on our chrome never
    // resigns DingTalk's first-responder), and remain usable when other apps
    // present a modal.
    let _: () = msg_send![ns_window, setFloatingPanel: true];
    let _: () = msg_send![ns_window, setBecomesKeyOnlyIfNeeded: true];
    let _: () = msg_send![ns_window, setWorksWhenModal: true];
    let _: () = msg_send![ns_window, setHidesOnDeactivate: false];
}

/// Temporarily let the ghost panel take keyboard focus.
///
/// The ghost bar is deliberately a non-activating panel (see
/// `configure_ghost_as_panel`) so clicking it never steals DingTalk's
/// first-responder. But the settings panel lives in the *same* window and
/// contains text fields, so the "cc-stand 服务地址" input looked focusable
/// while silently swallowing every keystroke.
///
/// Clearing the non-activating bit alone does not fix it: the window is
/// borderless, so AppKit's default `canBecomeKeyWindow` still answers NO.
/// That is why the window is swizzled to `CcStandGhostPanel`, which overrides
/// `canBecomeKeyWindow` based on the current style mask. Measured with
/// `GHOST_FOCUS_DEBUG=1` at the same `styleMask=0x8004`:
/// plain `NSPanel` reports `canBecomeKey=false`, `CcStandGhostPanel` reports
/// `canBecomeKey=true`.
///
/// Becoming key is still not sufficient on its own — the `WKWebView` must also
/// be first responder, hence the explicit `makeFirstResponder:`. We are an
/// Accessory app, so the key window follows app activation and we must ask for
/// activation before `makeKeyAndOrderFront:`.
///
/// Must be called in pairs: closing settings restores ghost behavior and hands
/// the keyboard back to DingTalk.
#[cfg(target_os = "macos")]
fn set_panel_key_focusable(win: &tauri::WebviewWindow, focusable: bool) {
    let owned = win.clone();
    run_on_main_blocking(win, move || unsafe {
        set_panel_key_focusable_on_main(&owned, focusable);
    });
}

/// # Safety
///
/// Mutates AppKit state on the raw `NSWindow`, so it must run on the main
/// thread. Call it through [`set_panel_key_focusable`], which guarantees that.
#[cfg(target_os = "macos")]
unsafe fn set_panel_key_focusable_on_main(win: &tauri::WebviewWindow, focusable: bool) {
    use objc2::msg_send;
    use objc2::runtime::AnyObject;

    let Ok(raw) = win.ns_window() else { return };
    if raw.is_null() {
        return;
    }
    let ns_window = raw as *mut AnyObject;

    let cur_mask: usize = msg_send![ns_window, styleMask];

    if focusable {
        let _: () = msg_send![ns_window, setStyleMask: cur_mask & !NON_ACTIVATING_PANEL];
        let _: () = msg_send![ns_window, setBecomesKeyOnlyIfNeeded: false];

        // Accessory apps are not activated by a plain makeKeyAndOrderFront:
        // while another app owns the foreground, so ask for activation first.
        // Sent via msg_send rather than the objc2-app-kit wrapper because the
        // dependency tree resolves both 0.2 and 0.3 of that crate, whose
        // NSApplication constructors differ.
        let ns_app: *mut AnyObject = msg_send![objc2::class!(NSApplication), sharedApplication];
        if !ns_app.is_null() {
            let _: () = msg_send![ns_app, activateIgnoringOtherApps: true];
        }
        let _: () = msg_send![ns_window, makeKeyAndOrderFront: std::ptr::null::<AnyObject>()];

        // Becoming key is not enough: the WKWebView must also be first
        // responder or the keystrokes go to the window and get dropped.
        let content: *mut AnyObject = msg_send![ns_window, contentView];
        if !content.is_null() {
            let _: bool = msg_send![ns_window, makeFirstResponder: content];
        }
        log_focus_state("settings-open", ns_window);
    } else {
        let _: () = msg_send![ns_window, setStyleMask: cur_mask | NON_ACTIVATING_PANEL];
        let _: () = msg_send![ns_window, setBecomesKeyOnlyIfNeeded: true];
        // Hand the keyboard back so DingTalk's input regains first-responder.
        // `resignKeyWindow` is normally driven by the window server rather than
        // called directly, but restoring the non-activating bit does not by
        // itself drop key status from a window that is *already* key, so
        // without this the ghost bar keeps swallowing keystrokes until the user
        // clicks elsewhere.
        let _: () = msg_send![ns_window, resignKeyWindow];
        let _: () = msg_send![ns_window, orderFront: std::ptr::null::<AnyObject>()];
        log_focus_state("settings-closed", ns_window);
    }
}

/// Place the ghost window so its bottom edge sits `gap` px above the input box
/// top, honoring the user's sticky drag offset. Uses physical pixels.
fn position_over_input(
    win: &tauri::WebviewWindow,
    rect: InputRect,
    gap: f64,
    dx: f64,
    dy: f64,
) {
    let scale = win.scale_factor().unwrap_or(1.0);
    let size = win
        .outer_size()
        .unwrap_or(PhysicalSize::new(860, 150));
    let win_h = size.height as f64;
    let win_w = size.width as f64;

    // Screen coords (top-left origin) in logical px; convert to physical.
    let target_x_logical = rect.x + dx;
    let target_y_logical = rect.y - gap; // bottom edge target
    let phys_x = (target_x_logical * scale) as i32;
    let phys_bottom = (target_y_logical * scale) as i32;
    let phys_y = phys_bottom - win_h as i32 + (dy * scale) as i32;

    let _ = win_w;
    let _ = win.set_position(PhysicalPosition::new(phys_x, phys_y));
}

// ---------- tray ----------

fn create_tray(app: &AppHandle) -> tauri::Result<()> {
    let toggle = MenuItem::with_id(app, "toggle", "显示/隐藏幽灵条", true, None::<&str>)?;
    let settings = MenuItem::with_id(app, "settings", "设置…", true, None::<&str>)?;
    let quit = MenuItem::with_id(app, "quit", "退出", true, None::<&str>)?;
    let menu = Menu::with_items(app, &[&toggle, &settings, &quit])?;
    // Dedicated monochrome tray icon; marked as template so macOS auto-inverts
    // it for light/dark menu bars, matching the system icon style.
    const TRAY_ICON_PNG: &[u8] = include_bytes!("../icons/tray@2x.png");
    let mut builder = TrayIconBuilder::new()
        .tooltip("cc-stand ghost")
        .menu(&menu)
        .icon_as_template(true)
        .show_menu_on_left_click(true);
    if let Ok(icon) = tauri::image::Image::from_bytes(TRAY_ICON_PNG) {
        builder = builder.icon(icon);
    } else if let Some(icon) = app.default_window_icon().cloned() {
        builder = builder.icon(icon);
    }
    builder
        .on_menu_event(|app, event| match event.id().as_ref() {
            "toggle" => {
                if let Some(win) = app.get_webview_window("ghost") {
                    if win.is_visible().unwrap_or(false) {
                        let _ = win.hide();
                    } else {
                        let _ = win.show();
                    }
                }
            }
            "settings" => {
                app.state::<AppState>()
                    .settings_open
                    .store(true, Ordering::Relaxed);
                app.emit("ghost://open-settings", ()).ok();
                if let Some(win) = app.get_webview_window("ghost") {
                    let _ = win.show();
                    #[cfg(target_os = "macos")]
                    set_panel_key_focusable(&win, true);
                    let _ = win.set_focus();
                }
            }
            "quit" => {
                app.exit(0);
            }
            _ => {}
        })
        .build(app)?;
    Ok(())
}

#[cfg_attr(mobile, tauri::mobile_entry_point)]
pub fn run() {
    tauri::Builder::default()
        .plugin(tauri_plugin_opener::init())
        .setup(|app| {
            let handle = app.handle().clone();

            // macOS: run as accessory (menu-bar) app, no Dock icon.
            #[cfg(target_os = "macos")]
            {
                use tauri::ActivationPolicy;
                app.set_activation_policy(ActivationPolicy::Accessory);
            }

            let settings = load_settings(&handle);
            let needs_config = settings.base_url.trim().is_empty();
            app.manage(AppState {
                ctx: Box::new(platform::platform_context()),
                latest_snapshot: Mutex::new(DingSnapshot::default()),
                settings: Mutex::new(settings),
                dragging: AtomicBool::new(false),
                settings_open: AtomicBool::new(needs_config),
            });

            // Make the ghost window click-through-friendly & floating.
            if let Some(win) = app.get_webview_window("ghost") {
                let _ = win.set_always_on_top(true);
                let _ = win.set_skip_taskbar(true);
                #[cfg(target_os = "macos")]
                configure_ghost_as_panel(&win);
            }

            create_tray(&handle)?;
            spawn_snapshot_worker(handle.clone());
            spawn_follow_loop(handle.clone());

            // First launch with no server configured: surface the settings panel
            // immediately, regardless of whether DingTalk is frontmost.
            if needs_config {
                if let Some(win) = handle.get_webview_window("ghost") {
                    let _ = win.center();
                    let _ = win.show();
                    #[cfg(target_os = "macos")]
                    set_panel_key_focusable(&win, true);
                    let _ = win.set_focus();
                }
                handle.emit("ghost://open-settings", ()).ok();
            }
            Ok(())
        })
        .invoke_handler(tauri::generate_handler![
            ding_snapshot,
            inject_reply,
            get_settings,
            set_settings,
            set_drag_offset,
            set_dragging,
            set_settings_open,
            fit_bar_height,
            ax_status,
            open_ax_settings,
        ])
        .run(tauri::generate_context!())
        .expect("error while running cc-stand ghost");
}
