pub fn is_internal_cc_stand_url(raw: &str, port: u16) -> bool {
    let Some(rest) = raw.strip_prefix("http://") else {
        return false;
    };
    let host_port = rest.split('/').next().unwrap_or(rest);
    host_port == format!("127.0.0.1:{port}") || host_port == format!("localhost:{port}")
}

// 邀请只作为本机加入页的片段传递。WebView 不导航到分享者提供的地址。
pub fn invitation_target(port: u16, links: &[tauri::Url]) -> Option<tauri::Url> {
    links.iter().find_map(|link| {
        let encoded = link.as_str().strip_prefix("cc-stand://a2ui/join#")?;
        let raw = percent_encoding::percent_decode_str(encoded)
            .decode_utf8()
            .ok()?;
        let invite = tauri::Url::parse(&raw).ok()?;
        let token = invite.fragment()?;
        if !matches!(invite.scheme(), "http" | "https")
            || !invite.username().is_empty()
            || invite.password().is_some()
            || invite.path() != "/cc-stand/a2ui/"
            || invite.query().is_some()
            || token.len() != 32
            || !token
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
        {
            return None;
        }
        tauri::Url::parse(&format!("http://127.0.0.1:{port}/a2ui/join#{encoded}")).ok()
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn routes_invites_only_to_current_local_service() {
        for origin in [
            "https%3A%2F%2Fexample.com",
            "http%3A%2F%2F192.168.1.20%3A8431",
        ] {
            let fragment =
                format!("{origin}%2Fcc-stand%2Fa2ui%2F%23abcdefghijklmnopqrstuvwxyz01_-23");
            let link = tauri::Url::parse(&format!("cc-stand://a2ui/join#{fragment}")).unwrap();
            let target = invitation_target(8456, &[link]).unwrap();
            assert_eq!(
                target.as_str(),
                format!("http://127.0.0.1:8456/a2ui/join#{fragment}")
            );
            assert!(is_internal_cc_stand_url(target.as_str(), 8456));
        }
    }

    #[test]
    fn ignores_other_links_and_invalid_invites() {
        let valid = "cc-stand://a2ui/join#https%3A%2F%2Fexample.com%2Fcc-stand%2Fa2ui%2F%23abcdefghijklmnopqrstuvwxyz01_-23";
        for input in [
            valid.replace("cc-stand:", "other:"),
            valid.replace("a2ui/join", "other/join"),
            valid.replace("a2ui/join", "a2ui/join?x=1"),
            valid.replace("https", "file"),
            valid.replace("example.com", "user%40example.com"),
            valid.replace("%23", "%3Fx%3D1%23"),
            valid.replace("%2Fa2ui%2F", "%2Fadmin%2F"),
            valid.replace("%23", "%2523"),
            valid.replace("_-23", "_!23"),
            valid.replace("_-23", "x"),
        ] {
            let link = tauri::Url::parse(&input).unwrap();
            assert!(invitation_target(8456, &[link]).is_none(), "{input}");
        }
        assert!(invitation_target(8456, &[]).is_none());
    }

    #[test]
    fn desktop_registers_invitation_scheme() {
        let config: serde_json::Value =
            serde_json::from_str(include_str!("../tauri.conf.json")).unwrap();
        assert_eq!(
            config["plugins"]["deep-link"]["desktop"]["schemes"],
            serde_json::json!(["cc-stand"])
        );
    }

    #[test]
    fn allows_local_cc_stand_urls_for_current_port() {
        assert!(is_internal_cc_stand_url(
            "http://127.0.0.1:8420/settings",
            8420
        ));
        assert!(is_internal_cc_stand_url("http://localhost:8420/", 8420));
    }

    #[test]
    fn rejects_external_or_wrong_port_urls() {
        assert!(!is_internal_cc_stand_url("https://example.com/a/b", 8420));
        assert!(!is_internal_cc_stand_url(
            "http://127.0.0.1:8421/settings",
            8420
        ));
        assert!(!is_internal_cc_stand_url("http://example.com:8420/", 8420));
    }
}
