//! Loopback-only transport and lifetime management for the companion Web host.
use eframe::egui;
use serde_json::Value;
use std::{
    io::Read,
    process::{Child, Command, Stdio},
    sync::{
        atomic::{AtomicBool, Ordering},
        mpsc::{self, Receiver, RecvTimeoutError, Sender},
        Arc,
    },
    thread::{self, JoinHandle},
    time::{Duration, Instant},
};

const PERIOD: Duration = Duration::from_millis(1200);
const OFFLINE: &str = "无法连接本机 SmartClash 服务，正在重新连接";
const BUSY: &str = "另一项操作正在执行，请稍后重试";
const BAD_REPLY: &str = "本机服务返回的数据无效，请刷新后重试";

pub struct Reply {
    pub op: String,
    pub result: Result<Value, String>,
}

enum Task {
    Poll,
    Post(Value),
    Finished(Reply),
    Stop,
}

pub struct Backend {
    task: Sender<Task>,
    replies: Receiver<Reply>,
    stop: Arc<AtomicBool>,
    worker: Option<JoinHandle<()>>,
}

impl Backend {
    pub fn new(port: u16, ctx: egui::Context) -> Self {
        let (task, tasks) = mpsc::channel();
        let (reply, replies) = mpsc::channel();
        let stop = Arc::new(AtomicBool::new(false));
        let worker = {
            let sender = task.clone();
            let closing = stop.clone();
            thread::spawn(move || {
                let mut host = Host::new(port);
                let mut next = Instant::now();
                let mut cursor = Cursor::default();
                let mut writing = false;
                let mut previous_error = None;
                let notify = |message| {
                    if reply.send(message).is_ok() {
                        ctx.request_repaint();
                    }
                };

                while !closing.load(Ordering::Acquire) {
                    let manual =
                        match tasks.recv_timeout(next.saturating_duration_since(Instant::now())) {
                            Ok(Task::Stop) | Err(RecvTimeoutError::Disconnected) => break,
                            Ok(Task::Poll) => true,
                            Err(RecvTimeoutError::Timeout) => false,
                            Ok(Task::Post(body)) => {
                                let op = body["op"].as_str().unwrap_or("post").to_owned();
                                if writing {
                                    notify(Reply {
                                        op,
                                        result: Err(BUSY.into()),
                                    });
                                } else if !host.online {
                                    notify(Reply {
                                        op,
                                        result: Err(OFFLINE.into()),
                                    });
                                    next = Instant::now();
                                } else {
                                    // A subscription download can take 20 seconds. Keep GETs
                                    // and owner shutdown independent of the outstanding write.
                                    writing = true;
                                    let client = host.client.clone();
                                    let finished = sender.clone();
                                    let stopping = closing.clone();
                                    thread::spawn(move || {
                                        let result = client.post(body, &stopping);
                                        let _ = finished.send(Task::Finished(Reply { op, result }));
                                    });
                                }
                                continue;
                            }
                            Ok(Task::Finished(message)) => {
                                writing = false;
                                if message.result.is_err() {
                                    // Never replay a mutation, even if its response was lost.
                                    cursor = Cursor::default();
                                    next = Instant::now();
                                } else if message.op != "preview" {
                                    if let Ok(value) = &message.result {
                                        cursor.observe(value);
                                    }
                                }
                                notify(message);
                                continue;
                            }
                        };

                    if manual {
                        cursor = Cursor::default();
                    }
                    let result = host.snapshot(&cursor, &closing);
                    next = Instant::now() + PERIOD;
                    match &result {
                        Ok(value) => {
                            previous_error = None;
                            if value["unchanged"] == true {
                                continue;
                            }
                            cursor.observe(value);
                        }
                        Err(reason) => {
                            cursor = Cursor::default();
                            if !manual && previous_error.as_ref() == Some(reason) {
                                continue;
                            }
                            previous_error = Some(reason.clone());
                        }
                    }
                    notify(Reply {
                        op: "get".into(),
                        result,
                    });
                }
            })
        };
        Self {
            task,
            replies,
            stop,
            worker: Some(worker),
        }
    }

    pub fn post(&self, body: Value) {
        let _ = self.task.send(Task::Post(body));
    }

    pub fn poll(&self) {
        let _ = self.task.send(Task::Poll);
    }

    pub fn recv(&self) -> Option<Reply> {
        self.replies.try_recv().ok()
    }
}

impl Drop for Backend {
    fn drop(&mut self) {
        self.stop.store(true, Ordering::Release);
        let _ = self.task.send(Task::Stop);
        if let Some(worker) = self.worker.take() {
            let _ = worker.join();
        }
    }
}

// Hold only the continuation tokens on the worker. The UI owns the one
// copy of the potentially large source list, health map and event history.
#[derive(Default)]
struct Cursor {
    stamp: String,
    revision: String,
    health: String,
    epoch: String,
    after: u64,
}

impl Cursor {
    fn observe(&mut self, value: &Value) {
        self.stamp = value["stamp"].as_str().unwrap_or_default().into();
        self.revision = value["revision"].as_str().unwrap_or_default().into();
        self.epoch = value["eventsEpoch"].as_str().unwrap_or_default().into();
        self.after = value["eventsNext"].as_u64().unwrap_or_default();
        if value["sources"].is_array() || value["healthStamp"].is_string() {
            self.health = value["healthStamp"].as_str().unwrap_or_default().into();
        }
    }

    fn incremental(&self) -> bool {
        !self.stamp.is_empty()
            && !self.revision.is_empty()
            && !self.epoch.is_empty()
            && !self.health.is_empty()
    }
}

// The worker sends replies in order. Merge without cloning the existing tree.
pub fn apply_snapshot(current: &mut Value, mut next: Value) {
    if next["sources"].is_array() || !current.is_object() {
        *current = next;
        return;
    }
    if let Some(Value::Object(changes)) =
        next.as_object_mut().and_then(|v| v.remove("sampleChanges"))
    {
        if let Some(samples) = current["samples"].as_object_mut() {
            samples.extend(changes);
        }
    }
    if next["eventsDelta"] == true {
        let next_count = next["eventsCount"].as_u64().unwrap_or(160) as usize;
        let mut events = current["events"].take();
        if let (Some(old), Some(new)) = (events.as_array_mut(), next["events"].as_array_mut()) {
            old.append(new);
            let keep = next_count.min(160);
            old.drain(..old.len().saturating_sub(keep));
        }
        if events.is_array() {
            next["events"] = events;
        }
    }
    if let (Some(dst), Value::Object(fields)) = (current.as_object_mut(), next) {
        // Optional fields are absent once a temporary pin expires.
        dst.remove("pinned");
        dst.remove("until");
        dst.extend(fields);
    }
}

#[derive(Clone)]
struct Client {
    agent: ureq::Agent,
    ready: String,
    api: String,
}

impl Client {
    fn new(port: u16) -> Self {
        let base = format!("http://127.0.0.1:{port}");
        Self {
            agent: ureq::AgentBuilder::new()
                .redirects(0)
                .try_proxy_from_env(false)
                .timeout_connect(Duration::from_millis(400))
                .timeout(Duration::from_secs(4))
                .build(),
            ready: format!("{base}/ready"),
            api: format!("{base}/api/smartclash"),
        }
    }

    // Anything answering on this port with a different protocol is left alone.
    fn available(&self) -> Result<bool, String> {
        let response = self
            .agent
            .get(&self.ready)
            .set("X-Orbit", "1")
            .timeout(Duration::from_millis(900))
            .call();
        match response {
            Ok(response) if response.status() == 200 => {
                let mut marker = String::new();
                if response
                    .into_reader()
                    .take(64)
                    .read_to_string(&mut marker)
                    .is_ok()
                    && marker.trim() == "smartclash-v1"
                {
                    return Ok(true);
                }
            }
            Err(ureq::Error::Transport(_)) => return Ok(false),
            _ => {}
        }
        Err("本机端口已被其他程序占用，请更换 SMARTCLASH_PORT".into())
    }

    fn get(&self, cursor: &Cursor) -> Result<Value, String> {
        let mut request = self.agent.get(&self.api).set("X-Orbit", "1");
        if !cursor.stamp.is_empty() {
            request = request.query("since", &cursor.stamp);
        }
        if cursor.incremental() {
            request = request
                .query("live", "1")
                .query("scope", "desktop")
                .query("patch", "1")
                .query("revision", &cursor.revision)
                .query("delta", "1")
                .query("health", &cursor.health)
                .query("epoch", &cursor.epoch)
                .query("after", &cursor.after.to_string());
        }
        decode(request.call())
    }

    fn post(&self, body: Value, stop: &AtomicBool) -> Result<Value, String> {
        if !self.available()? || stop.load(Ordering::Acquire) {
            return Err(OFFLINE.into());
        }
        let request = self
            .agent
            .post(&self.api)
            .set("X-Orbit", "1")
            .timeout(Duration::from_secs(45));
        decode(request.send_json(body))
    }
}

fn decode(result: Result<ureq::Response, ureq::Error>) -> Result<Value, String> {
    match result {
        Ok(response) if response.status() == 200 => {
            let mut bytes = Vec::new();
            response
                .into_reader()
                .take(24 << 20)
                .read_to_end(&mut bytes)
                .map_err(|_| OFFLINE.to_owned())?;
            let data: Value = serde_json::from_slice(&bytes).map_err(|_| BAD_REPLY.to_owned())?;
            if data.is_object() {
                Ok(data)
            } else {
                Err(BAD_REPLY.into())
            }
        }
        Err(ureq::Error::Status(code, response)) => {
            let mut text = String::new();
            if response
                .into_reader()
                .take(1025)
                .read_to_string(&mut text)
                .is_ok()
                && text.len() <= 1024
                && safe_message(text.trim())
            {
                return Err(text.trim().into());
            }
            Err(format!("本机服务请求失败（HTTP {code}）"))
        }
        Err(ureq::Error::Transport(_)) => Err(OFFLINE.into()),
        _ => Err(BAD_REPLY.into()),
    }
}

// The bundled server emits short Chinese diagnostics, never arbitrary URLs,
// credentials or upstream bodies. Keep unrecognized text out of the native UI.
fn safe_message(text: &str) -> bool {
    if text
        .split(|c: char| !c.is_ascii_digit())
        .any(|n| n.len() > 4)
    {
        return false;
    }
    let mut filtered = text.to_owned();
    for term in [
        "SMARTCLASH_MIHOMO",
        "HTTPS",
        "HTTP",
        "Mihomo",
        "Fake-IP",
        "DNS",
        "MiB",
        "IP",
    ] {
        filtered = filtered.replace(term, "");
    }
    let chinese = |c: char| ('\u{4e00}'..='\u{9fff}').contains(&c);
    filtered.chars().any(chinese)
        && filtered
            .chars()
            .all(|c| chinese(c) || c.is_ascii_digit() || " ，。、（）".contains(c))
}

struct Host {
    port: u16,
    client: Client,
    child: Option<Child>,
    online: bool,
}

impl Host {
    fn new(port: u16) -> Self {
        Self {
            port,
            client: Client::new(port),
            child: None,
            online: false,
        }
    }

    fn launch(&mut self) -> Result<(), String> {
        let mut path = std::env::current_exe().map_err(|_| "未找到客户端目录")?;
        path.set_file_name("SmartClash-Web.exe");
        let mut command = Command::new(path);
        command
            .arg("--desktop")
            .env("SMARTCLASH_PORT", self.port.to_string())
            .stdin(Stdio::piped())
            .stdout(Stdio::null())
            .stderr(Stdio::null());
        #[cfg(windows)]
        {
            use std::os::windows::process::CommandExt;
            command.creation_flags(0x0800_0000); // CREATE_NO_WINDOW
        }
        self.child = Some(
            command
                .spawn()
                .map_err(|_| "无法启动后台，请检查同目录的 SmartClash-Web.exe")?,
        );
        Ok(())
    }

    fn reap(&mut self) {
        if let Some(child) = self.child.as_mut() {
            if matches!(child.try_wait(), Ok(Some(_))) {
                self.child = None;
                self.online = false;
            }
        }
    }

    fn snapshot(&mut self, cursor: &Cursor, stop: &AtomicBool) -> Result<Value, String> {
        self.reap();
        let reconnecting = !self.online;
        if reconnecting {
            if !self.client.available()? {
                if self.child.is_none() && !stop.load(Ordering::Acquire) {
                    self.launch()?;
                }
                // Short startup waits are interruptible even if the host
                // cannot initialize its listener or exits during startup.
                let deadline = Instant::now() + Duration::from_secs(6);
                loop {
                    if stop.load(Ordering::Acquire) || Instant::now() >= deadline {
                        return Err(OFFLINE.into());
                    }
                    thread::sleep(Duration::from_millis(70));
                    self.reap();
                    if self.client.available()? {
                        break;
                    }
                    if self.child.is_none() {
                        return Err("后台启动失败，请检查本机端口和配置目录".into());
                    }
                }
            }
            self.online = true;
        }
        let empty = Cursor::default();
        let cursor = if reconnecting { &empty } else { cursor };
        let mut data = self.client.get(cursor);
        // Changes from a second front end or a replaced background process
        // invalidate the local source index. Fetch a complete snapshot once.
        if let Ok(value) = &data {
            if cursor.incremental()
                && value["unchanged"] != true
                && !value["sources"].is_array()
                && (value["revision"] != cursor.revision || value["eventsEpoch"] != cursor.epoch)
            {
                data = self.client.get(&empty);
            }
        }
        if data.is_err() {
            self.online = false;
        }
        data
    }
}

impl Drop for Host {
    fn drop(&mut self) {
        // Closing our pipe is the Web host's graceful shutdown signal.
        // An already-running external server has no child handle here.
        if let Some(mut child) = self.child.take() {
            drop(child.stdin.take());
            let deadline = Instant::now() + Duration::from_secs(15);
            while Instant::now() < deadline {
                match child.try_wait() {
                    Ok(Some(_)) => return,
                    Ok(None) => thread::sleep(Duration::from_millis(40)),
                    Err(_) => break,
                }
            }
            if child.kill().is_ok() {
                let _ = child.wait();
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::{
        io::{BufRead, BufReader, Write},
        net::TcpListener,
    };

    #[test]
    fn no_transport_secrets_or_redirects() {
        for message in [
            "https://example.org/a?token=secret",
            "订阅失败，密码12345678",
            "用户 alice@example.org",
            "下载失败\n异常详情",
        ] {
            let response = ureq::Response::new(400, "Bad Request", message).unwrap();
            let result = decode(Err(ureq::Error::Status(400, response)));
            assert_eq!(result.unwrap_err(), "本机服务请求失败（HTTP 400）");
        }
        assert!(safe_message(
            "请使用公网 HTTPS 订阅地址，不支持本机、内网或保留地址"
        ));
        assert!(safe_message("订阅服务返回 HTTP 403"));
        assert!(safe_message("订阅过大，最多 4 MiB、4096 条节点"));
        let response = ureq::Response::new(302, "Found", "{}").unwrap();
        assert_eq!(decode(Ok(response)).unwrap_err(), BAD_REPLY);
    }

    #[test]
    fn desktop_deltas_keep_static_data_and_replace_expired_state() {
        use serde_json::json;
        let mut full = json!({"revision":"r", "stamp":"s", "healthStamp":"health", "eventsEpoch":"e",
            "eventsNext":160,"sources":[{"id":"s"}],"samples":{"n":{"ms":44}},"until":23,"pinned":"n",
            "events":(1..=160).collect::<Vec<_>>()});
        let mut cursor = Cursor::default();
        cursor.observe(&full);
        assert!(cursor.incremental());
        let patch = json!({"revision":"r","stamp":"next","eventsEpoch":"e","eventsNext":161,"eventsDelta":true,"events":[161]});
        cursor.observe(&patch);
        assert_eq!(cursor.after, 161);
        assert_eq!(cursor.health, "health");
        apply_snapshot(&mut full, patch);
        assert_eq!(full["events"][0], 2);
        assert_eq!(full["events"][159], 161);
        assert_eq!(full["samples"]["n"]["ms"], 44);
        apply_snapshot(&mut full, json!({"sampleChanges":{"other":{"ms":61}}}));
        assert_eq!(full["samples"]["n"]["ms"], 44);
        assert_eq!(full["samples"]["other"]["ms"], 61);
        assert!(full.get("sampleChanges").is_none());
        assert!(full.get("pinned").is_none() && full.get("until").is_none());
        apply_snapshot(
            &mut full,
            json!({"eventsDelta":true,"events":null,"samples":{}}),
        );
        assert_eq!(full["events"][159], 161);
        assert_eq!(full["samples"], json!({}));
        apply_snapshot(&mut full, json!({"eventsReset":true,"events":null}));
        assert!(full["events"].is_null());
        apply_snapshot(&mut full, json!({"eventsReset":true,"events":[1,2,3]}));
        apply_snapshot(
            &mut full,
            json!({"eventsDelta":true,"eventsCount":2,"events":[4]}),
        );
        assert_eq!(full["events"], json!([3, 4]));
        assert_eq!(full["sources"][0]["id"], "s");
        apply_snapshot(&mut full, json!({"revision":"s","sources":[]}));
        assert!(full.get("samples").is_none());
    }

    #[test]
    fn attached_host_and_preview_are_independent() {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port();
        let server = thread::spawn(move || {
            for (route, body) in [
                ("GET /ready", "smartclash-v1"),
                ("GET /api/smartclash", r#"{"stamp":"version.1"}"#),
                (
                    "GET /api/smartclash?since=version.1",
                    r#"{"unchanged":true}"#,
                ),
                ("GET /ready", "smartclash-v1"),
                ("POST /api/smartclash", r#"{"ticket":"preview-only"}"#),
                ("GET /api/smartclash", r#"{"stamp":"version.2","revision":"r","eventsEpoch":"e","healthStamp":"h","eventsNext":15}"#),
                ("GET /api/smartclash?since=version.2&live=1&scope=desktop&patch=1&revision=r&delta=1&health=h&epoch=e&after=15", r#"{"revision":"new","eventsEpoch":"e"}"#),
                ("GET /api/smartclash", r#"{"stamp":"version.3","revision":"new","sources":[]}"#),
                ("GET /ready", "smartclash-v1"),
            ] {
                let (mut stream, _) = listener.accept().unwrap();
                stream
                    .set_read_timeout(Some(Duration::from_secs(3)))
                    .unwrap();
                let mut reader = BufReader::new(&stream);
                let mut headers = String::new();
                while !headers.ends_with("\r\n\r\n") {
                    assert_ne!(reader.read_line(&mut headers).unwrap(), 0);
                }
                assert!(headers.starts_with(&format!("{route} HTTP/1.1\r\n")));
                assert!(headers.to_ascii_lowercase().contains("\r\nx-orbit: 1\r\n"));
                if route.starts_with("POST") {
                    let size: usize = headers
                        .lines()
                        .find_map(|line| {
                            line.to_ascii_lowercase()
                                .strip_prefix("content-length: ")
                                .and_then(|n| n.parse().ok())
                        })
                        .unwrap();
                    let mut raw = vec![0; size];
                    reader.read_exact(&mut raw).unwrap();
                    let value: Value = serde_json::from_slice(&raw).unwrap();
                    assert_eq!(value["op"], "preview");
                    assert_eq!(value["revision"], "version");
                }
                write!(
                    stream,
                    "HTTP/1.1 200 OK\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
                    body.len()
                )
                .unwrap();
            }
        });
        let stop = AtomicBool::new(false);
        let mut host = Host::new(port);
        let initial = host.snapshot(&Cursor::default(), &stop).unwrap();
        assert!(host.child.is_none());
        let mut cursor = Cursor::default();
        cursor.observe(&initial);
        let unchanged = host.snapshot(&cursor, &stop).unwrap();
        assert_eq!(unchanged["unchanged"], true);
        let body = serde_json::json!({"op":"preview","revision":"version"});
        let preview = host.client.post(body, &stop).unwrap();
        assert_eq!(preview["ticket"], "preview-only");
        let second = host.snapshot(&Cursor::default(), &stop).unwrap();
        assert_eq!(second["stamp"], "version.2");
        cursor.observe(&second);
        let replacement = host.snapshot(&cursor, &stop).unwrap();
        assert_eq!(replacement["stamp"], "version.3");
        assert!(replacement["sources"].is_array());
        drop(host);
        assert!(Client::new(port).available().unwrap());
        server.join().unwrap();
    }
}
