use serde::{Deserialize, Serialize};
use std::{collections::HashMap, env};
use thiserror::Error;

#[derive(Debug, Error)]
pub enum UpdateError {
    #[error("JSON error: {0}")]
    Json(#[from] serde_json::Error),
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct UpdateManifest {
    pub version: String,
    pub notes: Option<String>,
    pub pub_date: Option<String>,
    pub downloads: HashMap<String, String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct UpdateCheck {
    pub current_version: String,
    pub latest_version: String,
    pub has_update: bool,
    pub download_url: Option<String>,
    pub notes: Option<String>,
}

pub fn parse_manifest(raw: &str) -> Result<UpdateManifest, UpdateError> {
    Ok(serde_json::from_str(raw)?)
}

pub fn select_download<'a>(manifest: &'a UpdateManifest, platform_key: &str) -> Option<&'a str> {
    manifest.downloads.get(platform_key).map(String::as_str)
}

pub fn platform_key() -> String {
    let os = match env::consts::OS {
        "macos" => "darwin",
        "windows" => "windows",
        other => other,
    };
    let arch = match env::consts::ARCH {
        "x86_64" => "x64",
        "aarch64" => "aarch64",
        other => other,
    };
    format!("{os}-{arch}")
}

pub fn compare_versions(current: &str, latest: &str) -> bool {
    normalize_version(current) != normalize_version(latest)
}

fn normalize_version(v: &str) -> &str {
    v.trim().trim_start_matches('v')
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_manifest_and_selects_platform_download() {
        let raw = r#"{
          "version": "0.2.0",
          "notes": "new",
          "downloads": {
            "darwin-aarch64": "https://example.com/cc-stand.dmg"
          }
        }"#;
        let manifest = parse_manifest(raw).expect("manifest");
        assert_eq!(manifest.version, "0.2.0");
        assert_eq!(
            select_download(&manifest, "darwin-aarch64"),
            Some("https://example.com/cc-stand.dmg")
        );
    }

    #[test]
    fn compares_versions_without_v_prefix() {
        assert!(!compare_versions("v0.1.0", "0.1.0"));
        assert!(compare_versions("0.1.0", "0.2.0"));
    }
}
