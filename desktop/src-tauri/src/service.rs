use serde::{Deserialize, Serialize};
use std::{
    env,
    fs::{self, File, OpenOptions},
    io::{Read, Write},
    net::{TcpListener, TcpStream},
    path::{Path, PathBuf},
    process::{Child, Command, Stdio},
    sync::Mutex,
    time::{Duration, Instant},
};
use thiserror::Error;

pub const DEFAULT_PORT: u16 = 8420;
pub const MAX_PORT: u16 = 8499;
pub const RUNTIME_OWNER_ENV: &str = "CC_STAND_RUNTIME_OWNER";
pub const RUNTIME_OWNER_DESKTOP: &str = "desktop";

#[derive(Debug, Error)]
pub enum ServiceError {
    #[error("I/O error: {0}")]
    Io(#[from] std::io::Error),
    #[error("JSON error: {0}")]
    Json(#[from] serde_json::Error),
    #[error("cannot find cc-stand data directory")]
    MissingDataDir,
    #[error("cannot find bundled cc-stand sidecar at {0}")]
    MissingSidecar(String),
    #[error("no free port in {0}-{1}")]
    NoFreePort(u16, u16),
    #[error("cc-stand sidecar did not become ready on port {0}")]
    NotReady(u16),
    #[error("service state is unavailable")]
    MissingState,
}

pub type Result<T> = std::result::Result<T, ServiceError>;

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct CcStandStatus {
    pub app: Option<String>,
    pub version: Option<String>,
    pub commit: Option<String>,
    pub build_time: Option<String>,
    pub pid: Option<u32>,
    pub data_dir: Option<String>,
    pub server_addr: Option<String>,
}

impl CcStandStatus {
    pub fn is_cc_stand(&self) -> bool {
        self.app.as_deref() == Some("cc-stand")
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ServiceState {
    pub url: String,
    pub port: u16,
    pub pid: Option<u32>,
    pub external: bool,
    pub data_dir: PathBuf,
    pub log_dir: PathBuf,
    pub sidecar: PathBuf,
    pub web_dist: Option<PathBuf>,
    pub status: Option<CcStandStatus>,
}

#[derive(Debug, Clone)]
pub struct ServiceConfig {
    pub data_dir: PathBuf,
    pub sidecar: PathBuf,
    pub web_dist: Option<PathBuf>,
    pub first_port: u16,
    pub last_port: u16,
}

impl ServiceConfig {
    pub fn discover() -> Result<Self> {
        let data_dir = cc_stand_data_dir()?;
        Ok(Self {
            data_dir,
            sidecar: cc_stand_sidecar_path(),
            web_dist: None,
            first_port: DEFAULT_PORT,
            last_port: MAX_PORT,
        })
    }
}

#[derive(Debug, Clone)]
struct PortDecision {
    port: u16,
    status: Option<CcStandStatus>,
}

pub struct ServiceManager {
    config: ServiceConfig,
    state: Mutex<Option<ServiceState>>,
    child: Mutex<Option<Child>>,
}

impl ServiceManager {
    pub fn new(config: ServiceConfig) -> Self {
        Self {
            config,
            state: Mutex::new(None),
            child: Mutex::new(None),
        }
    }

    pub fn start(&self) -> Result<ServiceState> {
        let decision = choose_port(self.config.first_port, self.config.last_port)?;
        if let Some(status) = decision.status.clone() {
            let state = self.state_from_status(decision.port, true, Some(status));
            *self.state.lock().expect("service state poisoned") = Some(state.clone());
            return Ok(state);
        }

        if !self.config.sidecar.exists() {
            return Err(ServiceError::MissingSidecar(
                self.config.sidecar.display().to_string(),
            ));
        }

        fs::create_dir_all(&self.config.data_dir)?;
        let log_dir = self.config.data_dir.join("logs");
        fs::create_dir_all(&log_dir)?;
        let stdout = log_file(&log_dir.join("server.log"))?;
        let stderr = log_file(&log_dir.join("server.err"))?;
        let addr = format!("127.0.0.1:{}", decision.port);
        let mut command = sidecar_command(&self.config, &addr);
        command
            .stdout(Stdio::from(stdout))
            .stderr(Stdio::from(stderr));
        let child = command.spawn()?;

        let pid = child.id();
        *self.child.lock().expect("service child poisoned") = Some(child);
        let status = wait_for_cc_stand(decision.port, Duration::from_secs(12))?;
        let mut state = self.state_from_status(decision.port, false, Some(status));
        state.pid = Some(pid);
        *self.state.lock().expect("service state poisoned") = Some(state.clone());
        Ok(state)
    }

    pub fn restart_embedded(&self) -> Result<ServiceState> {
        self.stop_embedded()?;
        *self.state.lock().expect("service state poisoned") = None;
        self.start()
    }

    pub fn stop_embedded(&self) -> Result<()> {
        if let Some(mut child) = self.child.lock().expect("service child poisoned").take() {
            let _ = child.kill();
            let _ = child.wait();
        }
        Ok(())
    }

    pub fn state(&self) -> Result<ServiceState> {
        self.state
            .lock()
            .expect("service state poisoned")
            .clone()
            .ok_or(ServiceError::MissingState)
    }

    fn state_from_status(
        &self,
        port: u16,
        external: bool,
        status: Option<CcStandStatus>,
    ) -> ServiceState {
        ServiceState {
            url: format!("http://127.0.0.1:{port}"),
            port,
            pid: status.as_ref().and_then(|s| s.pid),
            external,
            data_dir: self.config.data_dir.clone(),
            log_dir: self.config.data_dir.join("logs"),
            sidecar: self.config.sidecar.clone(),
            web_dist: self.config.web_dist.clone(),
            status,
        }
    }
}

fn sidecar_command(config: &ServiceConfig, addr: &str) -> Command {
    let mut command = Command::new(&config.sidecar);
    command
        .arg("server")
        .arg("--config")
        .arg(config.data_dir.join("config.yaml"))
        .arg("--data-dir")
        .arg(&config.data_dir)
        .arg("--addr")
        .arg(addr)
        .env(RUNTIME_OWNER_ENV, RUNTIME_OWNER_DESKTOP);
    if let Some(web_dist) = &config.web_dist {
        command.env("CC_STAND_WEB_DIST", web_dist);
    }
    command
}

pub fn cc_stand_data_dir() -> Result<PathBuf> {
    if let Some(raw) = env_any(&["CC_STAND_DATA_DIR"]) {
        return Ok(PathBuf::from(raw));
    }
    #[cfg(target_os = "macos")]
    {
        if let Some(home) = dirs::home_dir() {
            return Ok(home.join(".cc-stand"));
        }
    }
    #[cfg(target_os = "windows")]
    {
        if let Some(dir) = dirs::data_dir() {
            return Ok(dir.join("cc-stand"));
        }
    }
    dirs::data_dir()
        .map(|dir| dir.join("cc-stand"))
        .ok_or(ServiceError::MissingDataDir)
}

pub fn cc_stand_sidecar_path() -> PathBuf {
    if let Some(raw) = env_any(&["CC_STAND_SIDECAR"]) {
        return PathBuf::from(raw);
    }
    let exe = env::current_exe().unwrap_or_else(|_| PathBuf::from("."));
    let dir = exe.parent().unwrap_or_else(|| Path::new("."));
    #[cfg(target_os = "windows")]
    {
        dir.join("cc-stand.exe")
    }
    #[cfg(not(target_os = "windows"))]
    {
        dir.join("cc-stand")
    }
}

fn env_any(keys: &[&str]) -> Option<String> {
    keys.iter()
        .filter_map(|key| env::var(key).ok())
        .find(|value| !value.trim().is_empty())
}

fn choose_port(first: u16, last: u16) -> Result<PortDecision> {
    if let Some(status) = fetch_cc_stand_status(first) {
        if status.is_cc_stand() {
            return Ok(PortDecision {
                port: first,
                status: Some(status),
            });
        }
    }
    for port in first..=last {
        if is_port_free(port) {
            return Ok(PortDecision { port, status: None });
        }
    }
    Err(ServiceError::NoFreePort(first, last))
}

pub fn is_port_free(port: u16) -> bool {
    TcpListener::bind(("127.0.0.1", port)).is_ok()
}

pub fn fetch_cc_stand_status(port: u16) -> Option<CcStandStatus> {
    let mut stream = TcpStream::connect(("127.0.0.1", port)).ok()?;
    let _ = stream.set_read_timeout(Some(Duration::from_millis(800)));
    let req = b"GET /api/status HTTP/1.0\r\nHost: 127.0.0.1\r\n\r\n";
    stream.write_all(req).ok()?;
    let mut buf = String::new();
    stream.read_to_string(&mut buf).ok()?;
    parse_http_json(&buf).ok()
}

fn wait_for_cc_stand(port: u16, timeout: Duration) -> Result<CcStandStatus> {
    let start = Instant::now();
    while start.elapsed() < timeout {
        if let Some(status) = fetch_cc_stand_status(port) {
            if status.is_cc_stand() {
                return Ok(status);
            }
        }
        std::thread::sleep(Duration::from_millis(250));
    }
    Err(ServiceError::NotReady(port))
}

fn parse_http_json(raw: &str) -> Result<CcStandStatus> {
    let body = raw
        .split_once("\r\n\r\n")
        .map(|(_, body)| body)
        .unwrap_or(raw);
    Ok(serde_json::from_str(body.trim())?)
}

fn log_file(path: &Path) -> Result<File> {
    Ok(OpenOptions::new().create(true).append(true).open(path)?)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::{
        ffi::OsStr,
        io::{Read, Write},
        net::TcpListener,
        thread,
    };

    #[test]
    fn parse_http_status_response() {
        let raw = "HTTP/1.0 200 OK\r\nContent-Type: application/json\r\n\r\n{\"app\":\"cc-stand\",\"pid\":42,\"version\":\"v1\"}";
        let got = parse_http_json(raw).expect("parse status");
        assert!(got.is_cc_stand());
        assert_eq!(got.pid, Some(42));
        assert_eq!(got.version.as_deref(), Some("v1"));
    }

    #[test]
    fn occupied_port_is_not_free() {
        let listener = TcpListener::bind(("127.0.0.1", 0)).expect("bind test port");
        let port = listener.local_addr().unwrap().port();
        assert!(!is_port_free(port));
    }

    #[test]
    fn data_dir_can_be_overridden_by_env() {
        let dir = tempfile::tempdir().expect("tempdir");
        std::env::set_var("CC_STAND_DATA_DIR", dir.path());
        let got = cc_stand_data_dir().expect("data dir");
        std::env::remove_var("CC_STAND_DATA_DIR");
        assert_eq!(got, dir.path());
    }

    #[test]
    fn managed_sidecar_command_declares_desktop_owner() {
        let dir = tempfile::tempdir().expect("tempdir");
        let web_dist = dir.path().join("web-dist");
        let config = ServiceConfig {
            data_dir: dir.path().join("data"),
            sidecar: dir.path().join("cc-stand"),
            web_dist: Some(web_dist.clone()),
            first_port: DEFAULT_PORT,
            last_port: MAX_PORT,
        };

        let command = sidecar_command(&config, "127.0.0.1:8420");
        let owner = command
            .get_envs()
            .find(|(key, _)| *key == OsStr::new(RUNTIME_OWNER_ENV))
            .and_then(|(_, value)| value);
        let selected_web = command
            .get_envs()
            .find(|(key, _)| *key == OsStr::new("CC_STAND_WEB_DIST"))
            .and_then(|(_, value)| value);

        assert_eq!(owner, Some(OsStr::new(RUNTIME_OWNER_DESKTOP)));
        assert_eq!(selected_web, Some(web_dist.as_os_str()));
    }

    #[test]
    fn existing_external_service_is_reused_without_spawning_sidecar() {
        let listener = TcpListener::bind(("127.0.0.1", 0)).expect("bind fake service");
        let port = listener.local_addr().expect("listener address").port();
        let fake_service = thread::spawn(move || {
            let (mut stream, _) = listener.accept().expect("accept status request");
            let mut request = [0_u8; 1024];
            let _ = stream.read(&mut request).expect("read status request");
            let body = r#"{"app":"cc-stand","pid":77,"version":"v2.3.1"}"#;
            let response = format!(
                "HTTP/1.0 200 OK\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{}",
                body.len(),
                body
            );
            stream
                .write_all(response.as_bytes())
                .expect("write status response");
        });
        let dir = tempfile::tempdir().expect("tempdir");
        let manager = ServiceManager::new(ServiceConfig {
            data_dir: dir.path().join("data"),
            sidecar: dir.path().join("missing-sidecar"),
            web_dist: Some(dir.path().join("web-dist")),
            first_port: port,
            last_port: port,
        });

        let state = manager.start().expect("reuse external service");
        fake_service.join().expect("fake service thread");

        assert!(state.external);
        assert_eq!(state.pid, Some(77));
        assert!(manager
            .child
            .lock()
            .expect("service child poisoned")
            .is_none());
    }
}
