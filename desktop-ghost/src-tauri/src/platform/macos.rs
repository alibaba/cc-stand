//! macOS Accessibility (AX) implementation of [`DingContext`].
//!
//! Reads the DingTalk main window's input-box rect and conversation-title
//! candidates, using a BFS that records each node's tree depth so that
//! message-list sender labels (which scroll *underneath* the header bar and
//! land in the header y-band) can be rejected: the real title is a shallow
//! direct child of the header container, while message content is buried deep
//! in the scroll subtree.

use super::{DingContext, DingSnapshot, InputRect};
use accessibility_sys::{
    kAXChildrenAttribute, kAXDescriptionAttribute, kAXErrorSuccess, kAXMainWindowAttribute,
    kAXPositionAttribute, kAXRoleAttribute, kAXSizeAttribute, kAXTitleAttribute,
    kAXValueAttribute, kAXValueTypeCGPoint, kAXValueTypeCGSize, AXUIElementCopyAttributeValue,
    AXUIElementCreateApplication, AXUIElementRef, AXUIElementSetAttributeValue, AXValueGetType,
    AXValueGetValue, AXValueRef,
};
use core_foundation::array::CFArrayRef;
use core_foundation::base::{CFGetTypeID, CFRelease, CFTypeID, CFTypeRef, TCFType};
use core_foundation::string::{CFString, CFStringRef};
use core_graphics::geometry::{CGPoint, CGSize};
use std::collections::VecDeque;
use std::ffi::c_void;
use std::sync::Mutex;

extern "C" {
    fn CFArrayGetCount(a: CFArrayRef) -> isize;
    fn CFArrayGetValueAtIndex(a: CFArrayRef, idx: isize) -> *const c_void;
    fn CFArrayGetTypeID() -> CFTypeID;
    fn CFRetain(cf: CFTypeRef) -> CFTypeRef;
}

/// Cached DingTalk PID so we don't fork `ps` on every 100ms tick.
/// Invalidated whenever an AX call fails or the process disappears.
static DING_PID_CACHE: Mutex<Option<i32>> = Mutex::new(None);

fn cached_ding_pid() -> Option<i32> {
    if let Some(pid) = *DING_PID_CACHE.lock().unwrap() {
        // Cheap liveness check via kill(pid, 0). If it fails, fall through to
        // a fresh lookup.
        unsafe {
            if libc::kill(pid, 0) == 0 {
                return Some(pid);
            }
        }
    }
    let fresh = find_ding_pid();
    *DING_PID_CACHE.lock().unwrap() = fresh;
    fresh
}

fn invalidate_ding_pid() {
    *DING_PID_CACHE.lock().unwrap() = None;
}

pub struct MacDingContext;

impl MacDingContext {
    pub fn new() -> Self {
        MacDingContext
    }
}

impl DingContext for MacDingContext {
    fn snapshot(&self) -> DingSnapshot {
        unsafe { read_snapshot() }
    }

    fn is_frontmost(&self) -> bool {
        ding_is_frontmost()
    }

    fn inject_text(&self, text: &str) -> Result<(), String> {
        unsafe { inject(text) }
    }
}

// ---------- AX helpers ----------

unsafe fn copy_attr(el: AXUIElementRef, attr: &str) -> Option<CFTypeRef> {
    let k = CFString::new(attr);
    let mut val: CFTypeRef = std::ptr::null();
    let err = AXUIElementCopyAttributeValue(el, k.as_concrete_TypeRef(), &mut val);
    if err == kAXErrorSuccess && !val.is_null() {
        Some(val)
    } else {
        None
    }
}

unsafe fn attr_string(el: AXUIElementRef, attr: &str) -> Option<String> {
    let v = copy_attr(el, attr)?;
    if CFGetTypeID(v) == CFString::type_id() {
        let s = CFString::wrap_under_create_rule(v as CFStringRef).to_string();
        Some(s)
    } else {
        CFRelease(v);
        None
    }
}

unsafe fn attr_point(el: AXUIElementRef, attr: &str) -> Option<(f64, f64)> {
    let v = copy_attr(el, attr)?;
    let axv = v as AXValueRef;
    let mut res = None;
    if AXValueGetType(axv) == kAXValueTypeCGPoint {
        let mut p = CGPoint::new(0.0, 0.0);
        if AXValueGetValue(axv, kAXValueTypeCGPoint, &mut p as *mut _ as *mut c_void) {
            res = Some((p.x, p.y));
        }
    }
    CFRelease(v);
    res
}

unsafe fn attr_size(el: AXUIElementRef, attr: &str) -> Option<(f64, f64)> {
    let v = copy_attr(el, attr)?;
    let axv = v as AXValueRef;
    let mut res = None;
    if AXValueGetType(axv) == kAXValueTypeCGSize {
        let mut sz = CGSize::new(0.0, 0.0);
        if AXValueGetValue(axv, kAXValueTypeCGSize, &mut sz as *mut _ as *mut c_void) {
            res = Some((sz.width, sz.height));
        }
    }
    CFRelease(v);
    res
}

/// Return retained children (caller must CFRelease each). The CFArray Rust
/// wrapper mis-dereferences AXUIElementRef arrays, so we use raw CF FFI.
unsafe fn children(el: AXUIElementRef) -> Vec<AXUIElementRef> {
    let mut out = Vec::new();
    if let Some(v) = copy_attr(el, kAXChildrenAttribute) {
        if CFGetTypeID(v) == CFArrayGetTypeID() {
            let arr = v as CFArrayRef;
            let n = CFArrayGetCount(arr);
            for i in 0..n {
                let child = CFArrayGetValueAtIndex(arr, i) as AXUIElementRef;
                if !child.is_null() {
                    CFRetain(child as CFTypeRef);
                    out.push(child);
                }
            }
        }
        CFRelease(v);
    }
    out
}

fn find_ding_pid() -> Option<i32> {
    let out = std::process::Command::new("ps")
        .args(["-axo", "pid,comm"])
        .output()
        .ok()?;
    let s = String::from_utf8_lossy(&out.stdout);
    for line in s.lines() {
        if line.contains("/iDingTalk.app/Contents/MacOS/DingTalk")
            && !line.contains("ScreenShotTool")
            && !line.contains("Helper")
        {
            return line.trim().split_whitespace().next()?.parse().ok();
        }
    }
    None
}

/// Known DingTalk bundle identifiers. Standard editions use
/// `com.alibaba.DingTalk`; the enterprise "exclusive" edition uses
/// `dd.work.exclusive4aliding`. Match these exactly rather than doing a loose
/// substring test, so unrelated tools whose bundle id merely *contains*
/// "dingtalk"/"aliding" are never mistaken for DingTalk being frontmost (which
/// would make us run AX BFS — or even AX injection — against the wrong host app).
const DING_BUNDLE_IDS: &[&str] = &["com.alibaba.DingTalk", "dd.work.exclusive4aliding"];

/// Is DingTalk the frontmost app?
fn ding_is_frontmost() -> bool {
    use objc2_app_kit::NSWorkspace;
    unsafe {
        let ws = NSWorkspace::sharedWorkspace();
        if let Some(app) = ws.frontmostApplication() {
            if let Some(bid) = app.bundleIdentifier() {
                let s = bid.to_string();
                return DING_BUNDLE_IDS.iter().any(|id| *id == s);
            }
        }
    }
    false
}

unsafe fn read_snapshot() -> DingSnapshot {
    let mut snap = DingSnapshot::default();
    snap.frontmost = ding_is_frontmost();

    // When DingTalk is not frontmost we don't need the full BFS — the follow
    // loop will hide the bar anyway. Skipping the AX walk makes hide/show
    // and contact switches feel instantaneous.
    if !snap.frontmost {
        return snap;
    }

    let pid = match cached_ding_pid() {
        Some(p) => p,
        None => return snap,
    };
    let app = AXUIElementCreateApplication(pid);
    let main = match copy_attr(app, kAXMainWindowAttribute) {
        Some(v) => v as AXUIElementRef,
        None => {
            CFRelease(app as CFTypeRef);
            invalidate_ding_pid();
            return snap;
        }
    };
    snap.found = true;

    let (wx, wy) = attr_point(main, kAXPositionAttribute).unwrap_or((0.0, 0.0));
    let (ww, wh) = attr_size(main, kAXSizeAttribute).unwrap_or((0.0, 0.0));

    // BFS with depth tracking. `main` already carries the +1 owned reference
    // from copy_attr; it is enqueued as the first node and released exactly once
    // when dequeued in the loop body, so we must NOT retain it again here (doing
    // so leaked one AXUIElement ref to the DingTalk main window on every call,
    // and this runs ~500x/minute from the background worker).
    let mut q: VecDeque<(AXUIElementRef, u32)> = VecDeque::new();
    q.push_back((main, 0));

    let mut title_cands: Vec<(u32, f64, f64, String)> = Vec::new(); // (depth, ry, rx, val)
    let mut input_best: Option<(f64, f64, f64, f64)> = None;
    let mut input_best_y = -1e9;
    let mut title_min_depth: Option<u32> = None;

    // Hard budget on how much of the AX tree we walk. Each node touches AX via
    // IPC (role + pos + size); at ~200µs/node this keeps ax_ms comfortably
    // under 200ms even on a bloated DingTalk window.
    const MAX_VISIT: u32 = 4000;
    let mut visited: u32 = 0;

    while let Some((el, depth)) = q.pop_front() {
        visited += 1;
        if visited > MAX_VISIT {
            CFRelease(el as CFTypeRef);
            // Drain the rest of the queue without touching AX.
            while let Some((leftover, _)) = q.pop_front() {
                CFRelease(leftover as CFTypeRef);
            }
            break;
        }

        let role = attr_string(el, kAXRoleAttribute).unwrap_or_default();

        // AX pos/size are IPC round-trips; only fetch them for roles we
        // actually inspect. Everything else just needs to enqueue children.
        let is_input_role = role == "AXTextArea";
        let is_title_role =
            role == "AXStaticText" || role == "AXButton" || role == "AXHeading";
        let (pos, sz) = if is_input_role || is_title_role {
            (
                attr_point(el, kAXPositionAttribute),
                attr_size(el, kAXSizeAttribute),
            )
        } else {
            (None, None)
        };

        if is_input_role {
            if let (Some((x, y)), Some((w, h))) = (pos, sz) {
                if y > wy + wh * 0.4 && w >= ww * 0.3 && y > input_best_y {
                    input_best_y = y;
                    input_best = Some((x, y, w, h));
                }
            }
        }

        if is_title_role {
            if let (Some((x, y)), Some((w, _h))) = (pos, sz) {
                let rx = x - wx;
                let ry = y - wy;
                if (400.0..=1400.0).contains(&rx) && (0.0..=100.0).contains(&ry) && w >= 30.0 {
                    let val = attr_string(el, kAXValueAttribute)
                        .or_else(|| attr_string(el, kAXTitleAttribute))
                        .or_else(|| attr_string(el, kAXDescriptionAttribute))
                        .unwrap_or_default();
                    if let Some(v) = clean_title(&val) {
                        title_cands.push((depth, ry, rx, v));
                        title_min_depth = Some(match title_min_depth {
                            Some(d) => d.min(depth),
                            None => depth,
                        });
                    }
                }
            }
        }

        // Early exit: once we have both an input and a shallow title, and
        // we're past the depth window where a better title could still show
        // up, there's no reason to keep walking. This is what actually gets
        // ax_ms down on DingTalk's message-list-heavy tree.
        let have_both = input_best.is_some() && title_min_depth.is_some();
        let past_title_window = title_min_depth
            .map(|d| depth > d + 2)
            .unwrap_or(false);
        if have_both && past_title_window {
            CFRelease(el as CFTypeRef);
            while let Some((leftover, _)) = q.pop_front() {
                CFRelease(leftover as CFTypeRef);
            }
            break;
        }

        // Depth cap: header/input are always shallow; anything past this is
        // the message list scroller and never contains what we need.
        if depth < 10 {
            for c in children(el) {
                q.push_back((c, depth + 1));
            }
        }
        CFRelease(el as CFTypeRef);
    }

    if let Some((x, y, w, h)) = input_best {
        snap.input_rect = Some(InputRect { x, y, w, h });
    }

    if std::env::var("GHOST_DEBUG_BFS").is_ok() {
        eprintln!(
            "[ghost.bfs] visited={} title_cands={} input={} title_min_depth={:?}",
            visited,
            title_cands.len(),
            input_best.is_some(),
            title_min_depth
        );
    }

    if !title_cands.is_empty() {
        // Keep only the shallowest tier (header direct children); drop the
        // occluded deep message-list elements. +2 tolerance for version drift.
        let min_depth = title_cands.iter().map(|c| c.0).min().unwrap();
        let mut kept: Vec<_> = title_cands
            .into_iter()
            .filter(|c| c.0 <= min_depth + 2)
            .collect();
        // Order by vertical then horizontal position.
        kept.sort_by(|a, b| {
            a.1.partial_cmp(&b.1)
                .unwrap()
                .then(a.2.partial_cmp(&b.2).unwrap())
        });
        let mut seen = std::collections::HashSet::new();
        let mut titles = Vec::new();
        for (_, _, _, v) in kept {
            if seen.insert(v.clone()) {
                titles.push(v);
            }
        }
        snap.conversation = titles.first().cloned();
        snap.title_candidates = titles;
    }

    CFRelease(app as CFTypeRef);
    snap
}

/// Apply the same text filters as the pyobjc version.
fn clean_title(raw: &str) -> Option<String> {
    let v = raw.trim();
    if v.chars().count() < 2 {
        return None;
    }
    if v.starts_with("归属于") {
        return None;
    }
    if v.ends_with(':') || v.ends_with('：') {
        return None;
    }
    if v.chars().all(|c| ('\u{E000}'..='\u{F8FF}').contains(&c)) {
        return None;
    }
    Some(v.to_string())
}

/// Inject `text` into the DingTalk input box via AX `AXValue` set.
///
/// This works reliably when the ghost bar is a non-activating panel: clicking
/// the bar does not resign the DingTalk input's first-responder status, so the
/// AX write is applied to the focused text field and DingTalk's JS layer
/// picks it up.
unsafe fn inject(text: &str) -> Result<(), String> {
    let pid = cached_ding_pid().ok_or("DingTalk not running")?;
    let app = AXUIElementCreateApplication(pid);
    let main = match copy_attr(app, kAXMainWindowAttribute) {
        Some(v) => v as AXUIElementRef,
        None => {
            CFRelease(app as CFTypeRef);
            invalidate_ding_pid();
            return Err("DingTalk main window not found".to_string());
        }
    };

    let (wx, wy) = attr_point(main, kAXPositionAttribute).unwrap_or((0.0, 0.0));
    let (ww, wh) = attr_size(main, kAXSizeAttribute).unwrap_or((0.0, 0.0));

    // Find the input AXTextArea (lowest, wide enough). This mirrors the read
    // path's BFS budget: `main` keeps the single +1 owned ref from copy_attr (no
    // extra CFRetain — retaining again leaked one ref per accept click), and the
    // walk is bounded by MAX_VISIT + a depth cap so a bloated DingTalk window
    // (huge group, un-recycled message list) can't make one click walk an
    // unbounded tree.
    const MAX_VISIT: u32 = 4000;
    let mut visited: u32 = 0;
    let mut q: VecDeque<(AXUIElementRef, u32)> = VecDeque::new();
    q.push_back((main, 0));
    let mut best: Option<AXUIElementRef> = None;
    let mut best_y = -1e9;

    while let Some((el, depth)) = q.pop_front() {
        visited += 1;
        if visited > MAX_VISIT {
            CFRelease(el as CFTypeRef);
            while let Some((leftover, _)) = q.pop_front() {
                CFRelease(leftover as CFTypeRef);
            }
            break;
        }

        let role = attr_string(el, kAXRoleAttribute).unwrap_or_default();
        if role == "AXTextArea" {
            if let (Some((_x, y)), Some((w, _h))) =
                (attr_point(el, kAXPositionAttribute), attr_size(el, kAXSizeAttribute))
            {
                let _ = (wx, ww);
                if y > wy + wh * 0.4 && w >= ww * 0.3 && y > best_y {
                    if let Some(prev) = best.take() {
                        CFRelease(prev as CFTypeRef);
                    }
                    best_y = y;
                    CFRetain(el as CFTypeRef);
                    best = Some(el);
                }
            }
        }

        // Header/input are always shallow; the deep subtree is the message-list
        // scroller and never contains the input box.
        if depth < 10 {
            for c in children(el) {
                q.push_back((c, depth + 1));
            }
        }
        CFRelease(el as CFTypeRef);
    }

    let result = if let Some(input) = best {
        // Set AXFocused=true first (best-effort) so the input is first
        // responder when we write AXValue.
        let focused_key = CFString::new("AXFocused");
        let true_val = core_foundation::boolean::CFBoolean::true_value();
        let _ = AXUIElementSetAttributeValue(
            input,
            focused_key.as_concrete_TypeRef(),
            true_val.as_CFTypeRef(),
        );

        let cf = CFString::new(text);
        let key = CFString::new(kAXValueAttribute);
        let err = AXUIElementSetAttributeValue(
            input,
            key.as_concrete_TypeRef(),
            cf.as_concrete_TypeRef() as CFTypeRef,
        );
        CFRelease(input as CFTypeRef);
        if err == kAXErrorSuccess {
            Ok(())
        } else {
            Err(format!("AXUIElementSetAttributeValue failed: {err}"))
        }
    } else {
        Err("input box not found".to_string())
    };

    CFRelease(app as CFTypeRef);
    result
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn clean_title_accepts_normal_conversation_names() {
        assert_eq!(clean_title("数据网关小组"), Some("数据网关小组".to_string()));
        assert_eq!(clean_title("徐大丁"), Some("徐大丁".to_string()));
    }

    #[test]
    fn clean_title_trims_surrounding_whitespace() {
        assert_eq!(clean_title("  项目群  "), Some("项目群".to_string()));
    }

    #[test]
    fn clean_title_rejects_too_short() {
        // Fewer than 2 chars is noise (a stray glyph or single letter badge).
        assert_eq!(clean_title(""), None);
        assert_eq!(clean_title("A"), None);
        assert_eq!(clean_title("  x  "), None);
    }

    #[test]
    fn clean_title_rejects_ownership_prefix() {
        // "归属于…" is a DingTalk attribution label, never a conversation title.
        assert_eq!(clean_title("归属于某某部门"), None);
    }

    #[test]
    fn clean_title_rejects_sender_labels_ending_in_colon() {
        // Message-list sender lines look like "张三:" / "张三：".
        assert_eq!(clean_title("张三:"), None);
        assert_eq!(clean_title("张三："), None);
    }

    #[test]
    fn clean_title_rejects_all_private_use_glyphs() {
        // Icon-font runs live entirely in the Unicode Private Use Area and must
        // not be mistaken for a title.
        assert_eq!(clean_title("\u{E001}\u{E002}"), None);
    }

    #[test]
    fn clean_title_keeps_names_with_embedded_pua() {
        // A real name that merely contains an icon should still be accepted.
        assert_eq!(
            clean_title("群\u{E001}名"),
            Some("群\u{E001}名".to_string()),
        );
    }

    #[test]
    fn ding_bundle_ids_cover_standard_and_exclusive_editions() {
        assert!(DING_BUNDLE_IDS.contains(&"com.alibaba.DingTalk"));
        assert!(DING_BUNDLE_IDS.contains(&"dd.work.exclusive4aliding"));
    }
}
