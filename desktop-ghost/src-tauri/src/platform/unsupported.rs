//! Fallback implementation for unsupported platforms (Linux, etc.).

use super::{DingContext, DingSnapshot};

pub struct UnsupportedContext;

impl UnsupportedContext {
    pub fn new() -> Self {
        UnsupportedContext
    }
}

impl DingContext for UnsupportedContext {
    fn snapshot(&self) -> DingSnapshot {
        DingSnapshot::default()
    }

    fn is_frontmost(&self) -> bool {
        false
    }

    fn inject_text(&self, _text: &str) -> Result<(), String> {
        Err("This platform is not supported".to_string())
    }
}
