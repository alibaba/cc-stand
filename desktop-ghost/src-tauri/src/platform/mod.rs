//! Cross-platform accessibility layer for reading the DingTalk conversation
//! context and injecting reply-draft text into its input box.
//!
//! Each supported OS provides an implementation of [`DingContext`]. macOS uses
//! the Accessibility (AX) API; Windows will use UI Automation (stubbed for now).

use serde::Serialize;

/// The geometry of the DingTalk message input box, in **screen** coordinates
/// with a top-left origin (already normalized away from any AX/native quirks).
#[derive(Debug, Clone, Copy, Serialize)]
pub struct InputRect {
    pub x: f64,
    pub y: f64,
    pub w: f64,
    pub h: f64,
}

/// A snapshot of the currently focused DingTalk conversation.
#[derive(Debug, Clone, Serialize, Default)]
pub struct DingSnapshot {
    /// Whether the DingTalk main window was found at all.
    pub found: bool,
    /// Whether DingTalk is the frontmost application.
    pub frontmost: bool,
    /// The visible conversation title (group or contact name), best-effort.
    pub conversation: Option<String>,
    /// All header title candidates, shallowest-first (for matching fallbacks).
    pub title_candidates: Vec<String>,
    /// The input box rect in screen coordinates, if located.
    pub input_rect: Option<InputRect>,
}

/// Platform capability for reading DingTalk context and injecting text.
pub trait DingContext {
    /// Read the current conversation snapshot (window, titles, input rect).
    /// This may be expensive (walks the AX tree).
    fn snapshot(&self) -> DingSnapshot;
    /// Cheap check: is DingTalk the frontmost application right now?
    /// Must be fast enough to poll at ~50ms without noticeable CPU cost.
    fn is_frontmost(&self) -> bool;
    /// Inject `text` into the DingTalk input box. Returns Ok on success.
    /// This never *sends* the message; the user reviews and sends manually.
    fn inject_text(&self, text: &str) -> Result<(), String>;
}

#[cfg(target_os = "macos")]
mod macos;
#[cfg(target_os = "macos")]
pub use macos::MacDingContext as PlatformContext;

#[cfg(target_os = "windows")]
mod windows;
#[cfg(target_os = "windows")]
pub use windows::WinDingContext as PlatformContext;

#[cfg(not(any(target_os = "macos", target_os = "windows")))]
mod unsupported;
#[cfg(not(any(target_os = "macos", target_os = "windows")))]
pub use unsupported::UnsupportedContext as PlatformContext;

/// Construct the platform-appropriate context implementation.
pub fn platform_context() -> PlatformContext {
    PlatformContext::new()
}
