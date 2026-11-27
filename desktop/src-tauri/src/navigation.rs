pub fn is_internal_cc_stand_url(raw: &str, port: u16) -> bool {
    let Some(rest) = raw.strip_prefix("http://") else {
        return false;
    };
    let host_port = rest.split('/').next().unwrap_or(rest);
    host_port == format!("127.0.0.1:{port}") || host_port == format!("localhost:{port}")
}

#[cfg(test)]
mod tests {
    use super::*;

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
        assert!(!is_internal_cc_stand_url(
            "https://code.alibaba-inc.com/a/b",
            8420
        ));
        assert!(!is_internal_cc_stand_url(
            "http://127.0.0.1:8421/settings",
            8420
        ));
        assert!(!is_internal_cc_stand_url("http://example.com:8420/", 8420));
    }
}
