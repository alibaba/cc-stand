//! Windows UI Automation implementation of [`DingContext`] — STUB.
//!
//! Windows support is planned but not yet implemented. The real version will
//! use UI Automation (`IUIAutomation` via the `uiautomation` crate or
//! `windows` crate bindings) to:
//!   1. Find the DingTalk top-level window (class/process match).
//!   2. Walk the automation tree to locate the message input `Edit`/`Document`
//!      control and its bounding rectangle.
//!   3. Read the conversation-title element from the header, applying the same
//!      depth/occlusion filtering used on macOS.
//!   4. Inject text via the `ValuePattern::SetValue` on the input control.
//!   5. Detect foreground via `GetForegroundWindow` + process id comparison.
//!
//! The struct and trait wiring are kept in place so the rest of the app
//! (commands, window management, UI) is already cross-platform; only these
//! method bodies need to be filled in on a Windows host.

use super::{DingContext, DingSnapshot};

pub struct WinDingContext;

impl WinDingContext {
    pub fn new() -> Self {
        WinDingContext
    }
}

impl DingContext for WinDingContext {
    fn snapshot(&self) -> DingSnapshot {
        // TODO(windows): implement via UI Automation.
        DingSnapshot::default()
    }

    fn is_frontmost(&self) -> bool {
        false
    }

    fn inject_text(&self, _text: &str) -> Result<(), String> {
        Err("Windows support not yet implemented".to_string())
    }
}
