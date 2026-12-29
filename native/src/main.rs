#![windows_subsystem = "windows"]
mod backend;
mod group;
mod landscape;
mod pages;
mod settings;
mod theme;
mod windows;
use backend::Backend;
use eframe::egui::*;
use serde_json::{json, Value as V};
use std::{
    sync::mpsc,
    time::{Duration, Instant},
};
use theme::*;
use windows::{Event, Lease};

const TABS: [&str; 6] = ["概览", "节点组", "订阅", "分流规则", "连接记录", "偏好设置"];
const MODES: [(&str, &str); 3] = [
    ("auto", "直连优先"),
    ("proxy", "公网仅代理"),
    ("direct", "仅直连"),
];
const STYLES: [(&str, &str); 5] = [
    ("balance", "综合优选"),
    ("speed", "低延迟"),
    ("stable", "稳定优先"),
    ("cost", "节省流量"),
    ("order", "原始顺序"),
];
fn named<'a>(key: &str, items: &[(&str, &'a str)]) -> &'a str {
    items
        .iter()
        .find(|a| a.0 == key)
        .map(|x| x.1)
        .unwrap_or("未指定")
}
#[derive(PartialEq)]
enum Panel {
    None,
    Import,
    Preview,
    Group,
    Confirm,
    Rule,
    Rename,
}
struct Desk {
    index: std::collections::HashMap<String, (usize, usize)>,
    filter: (String, String, Vec<(usize, usize)>),
    lease: Lease,
    backend: Backend,
    rx: mpsc::Receiver<Event>,
    port: u16,
    logo: Option<TextureHandle>,
    d: V,
    draft: V,
    tab: usize,
    dialog: Panel,
    revision: String,
    selected: String,
    search: String,
    title: String,
    initial_preview: Option<String>,
    raw: String,
    name: String,
    error: String,
    note: String,
    message: Option<(String, Instant)>,
    pending: bool,
    exiting: bool,
    hidden: bool,
    settings: V,
    settings_rev: String,
    start: Instant,
}
impl Desk {
    fn new(port: u16, rx: mpsc::Receiver<Event>, hidden: bool) -> Self {
        Self {
            lease: Lease::new(port),
            backend: Backend::new(port, Context::default()),
            rx,
            port,
            logo: None,
            d: V::Null,
            index: Default::default(),
            filter: Default::default(),
            draft: V::Null,
            tab: 0,
            dialog: Panel::None,
            revision: String::new(),
            selected: String::new(),
            search: String::new(),
            title: String::new(),
            initial_preview: None,
            raw: String::new(),
            name: String::new(),
            error: String::new(),
            note: String::new(),
            message: None,
            pending: false,
            exiting: false,
            hidden,
            start: Instant::now(),
            settings: V::Null,
            settings_rev: String::new(),
        }
    }
    fn toast(&mut self, s: &str) {
        self.message = Some((s.into(), Instant::now()));
    }
    fn goto(&mut self, t: usize) {
        self.tab = t;
        self.search.clear();
        if t == 5 {
            self.settings = self.d["preferences"].clone();
            self.settings_rev = text(&self.d["revision"]).into();
        }
    }
    fn send(&mut self, mut body: V) {
        if self.pending {
            return;
        }
        self.pending = true;
        self.error.clear();
        body["revision"] = json!(if self.dialog != Panel::None {
            self.revision.as_str()
        } else if self.tab == 5 && body["op"] == "settings" {
            self.settings_rev.as_str()
        } else {
            text(&self.d["revision"])
        });
        self.backend.post(body)
    }
    fn proxy(&mut self) {
        let port = if yes(&self.d["running"]) {
            Some(num(&self.d["preferences"]["port"]) as u16)
        } else {
            None
        };
        if let Err(e) = self.lease.toggle(port) {
            if self.hidden {
                self.hidden = false;
            }
            self.toast(&e)
        }
    }
    fn reveal(&mut self, ctx: &Context) {
        self.hidden = false;
        ctx.send_viewport_cmd(ViewportCommand::Visible(true));
        ctx.send_viewport_cmd(ViewportCommand::Minimized(false));
        ctx.send_viewport_cmd(ViewportCommand::Focus);
        self.backend.poll();
    }

    fn tray_snapshot(&self) -> windows::TrayState {
        windows::TrayState {
            ready: self.note.is_empty() && self.d["revision"].is_string(),
            running: yes(&self.d["running"]),
            enabled: yes(&self.d["enabled"]),
            busy: self.pending || self.dialog != Panel::None,
            testing: yes(&self.d["testing"]),
            can_test: yes(&self.d["core"]) && !arr(&self.d["groups"]).is_empty(),
            port: num(&self.d["preferences"]["port"]) as u16,
            mode: named(text(&self.d["preferences"]["mode"]), &MODES),
        }
    }

    fn messages(&mut self, ctx: &Context) {
        while let Ok(e) = self.rx.try_recv() {
            let snapshot = self.tray_snapshot();
            match e {
                Event::Show => self.reveal(ctx),
                Event::Web => windows::open_web(self.port),
                Event::Proxy(enable) => {
                    if self.lease.active() == enable {
                        continue;
                    }
                    if !enable || snapshot.ready && snapshot.running && !snapshot.busy {
                        self.proxy();
                    } else {
                        self.reveal(ctx);
                        self.toast("请先启动本机代理。");
                    }
                }
                Event::Import | Event::History | Event::Preferences => {
                    self.reveal(ctx);
                    if snapshot.busy {
                        self.toast("请先完成当前操作。");
                    } else if e == Event::Import && snapshot.ready {
                        self.goto(2);
                        self.import();
                    } else if e == Event::History {
                        self.goto(4);
                    } else if e == Event::Preferences && self.tab != 5 {
                        self.goto(5);
                    }
                }
                Event::Gateway(_) | Event::Measure(_) if !snapshot.ready || snapshot.busy => {
                    self.reveal(ctx);
                    self.toast("当前状态已变化，请刷新后再试。");
                }
                Event::Gateway(enable) => {
                    if snapshot.enabled != enable {
                        self.send(json!({"op":"switch","enable":enable}));
                    }
                }
                Event::Measure(start) => {
                    if snapshot.testing != start {
                        self.send(json!({"op": if start {"test"} else {"stopTest"}}));
                    }
                }
                Event::Exit => {
                    self.exiting = true;
                    ctx.send_viewport_cmd(ViewportCommand::Close);
                }
            }
        }
        while let Some(reply) = self.backend.recv() {
            let op = reply.op.as_str();
            if op != "get" {
                self.pending = false
            }
            match reply.result {
                Err(e) => {
                    if op == "get" {
                        self.note = e
                    } else if self.dialog != Panel::None {
                        self.error = e
                    } else {
                        if self.hidden {
                            self.reveal(ctx);
                        }
                        self.toast(&e)
                    }
                }
                Ok(payload) => {
                    self.note.clear();
                    if op == "preview" {
                        let issues = arr(&payload["failures"]);
                        if arr(&payload["sources"]).is_empty() || !payload["ticket"].is_string() {
                            self.error = issues
                                .iter()
                                .map(|i| {
                                    format!("第 {} 行 · {}", num(&i["line"]), text(&i["reason"]))
                                })
                                .collect::<Vec<_>>()
                                .join("\n");
                            if self.error.is_empty() {
                                self.error = "没有可导入的订阅，请检查链接".into()
                            }
                            self.draft = V::Null;
                            self.dialog = Panel::Import;
                            continue;
                        }
                        if issues.is_empty() {
                            self.raw.clear();
                        }
                        self.draft = payload;
                        self.dialog = Panel::Preview;
                        continue;
                    }
                    if !payload["revision"].is_string() {
                        continue;
                    }
                    if op != "get" {
                        if op == "groups" && self.dialog == Panel::Group {
                            if let Some(g) = arr(&payload["groups"])
                                .iter()
                                .find(|g| text(&g["name"]) == self.name.trim())
                            {
                                self.selected = text(&g["id"]).into();
                            }
                            self.search.clear();
                        }
                        self.dialog = Panel::None;
                        self.error.clear();
                        self.raw.clear();
                        self.toast(match op {
                            "apply" => "订阅已同步",
                            "groups" => "分组已保存",
                            "switch" => "代理状态已同步",
                            "test" => "正在测速",
                            "stopTest" => "已请求停止测速",
                            "settings" => "偏好已保存",
                            "clear" => "记录已清空",
                            "cancel" => "已取消",
                            _ => "已同步",
                        });
                        if op == "apply" {
                            self.tab = 1;
                        }
                    }
                    let update_prefs = self.settings.is_null()
                        || op == "settings"
                        || self.settings == self.d["preferences"];
                    if payload["revision"] != self.d["revision"] {
                        self.index = pages::build_index(&payload);
                        self.filter = Default::default();
                    }
                    backend::apply_snapshot(&mut self.d, payload);
                    if self.dialog == Panel::None && !self.pending {
                        if let Some(raw) = self.initial_preview.take() {
                            self.import();
                            self.raw = raw;
                            self.send(json!({"op":"preview","data":self.raw}));
                        }
                    }
                    if update_prefs {
                        self.settings = self.d["preferences"].clone();
                        self.settings_rev = text(&self.d["revision"]).into();
                    }
                    if !arr(&self.d["groups"])
                        .iter()
                        .any(|g| g["id"] == self.selected)
                    {
                        self.selected = text(&self.d["groups"][0]["id"]).into()
                    }
                    if self.lease.active() {
                        self.lease.reconcile(if yes(&self.d["running"]) {
                            Some(num(&self.d["preferences"]["port"]) as u16)
                        } else {
                            None
                        });
                    }
                }
            }
        }
        windows::tray_state(self.tray_snapshot());
    }
    fn rail(&mut self, ctx: &Context) {
        SidePanel::left("rail")
            .exact_width(190.)
            .resizable(false)
            .show_separator_line(false)
            .frame(Frame::new().fill(SIDE))
            .show(ctx, |ui| {
                let r = ui.max_rect();
                ui.painter().image(
                    self.logo.as_ref().unwrap().id(),
                    Rect::from_min_size(r.min + vec2(19., 21.), vec2(35., 35.)),
                    Rect::from_min_max(pos2(0., 0.), pos2(1., 1.)),
                    Color32::WHITE,
                );
                txt(
                    ui.painter(),
                    r.left() + 64.,
                    r.top() + 38.,
                    "SmartClash",
                    18.5,
                    INK,
                );
                ui.add_space(90.);
                for (i, title) in TABS.iter().enumerate() {
                    if i == 3 {
                        ui.add_space(10.);
                        ui.painter().hline(
                            (r.left() + 24.)..=(r.right() - 24.),
                            ui.cursor().top() - 6.,
                            Stroke::new(1f32, LINE),
                        );
                        ui.add_space(7.);
                    }
                    let (rect, a) = ui.allocate_exact_size(vec2(190., 40.), Sense::click());
                    if self.tab == i || a.hovered() {
                        ui.painter().rect_filled(
                            rect.shrink2(vec2(13., 0.)),
                            9,
                            if self.tab == i {
                                Color32::from_rgb(49, 45, 77)
                            } else {
                                LINE
                            },
                        );
                    }
                    let c = if i == self.tab { LILAC } else { TEXT };
                    icon(ui.painter(), pos2(r.left() + 36., rect.center().y), i, c);
                    txt(
                        ui.painter(),
                        r.left() + 60.,
                        rect.center().y,
                        title,
                        14.5,
                        c,
                    );
                    if a.on_hover_cursor(CursorIcon::PointingHand).clicked() {
                        self.goto(i)
                    }
                }
                let a = ui
                    .interact(
                        Rect::from_min_size(r.left_bottom() + vec2(15., -117.), vec2(160., 42.)),
                        ui.id().with("web"),
                        Sense::click(),
                    )
                    .on_hover_cursor(CursorIcon::PointingHand);
                let color = if a.hovered() { LILAC } else { MUTED };
                icon(ui.painter(), r.left_bottom() + vec2(35., -96.), 6, color);
                txt(
                    ui.painter(),
                    r.left() + 57.,
                    r.bottom() - 96.,
                    "浏览器打开",
                    13.,
                    color,
                );
                if a.clicked() {
                    windows::open_web(self.port)
                }
                ui.painter().hline(
                    (r.left() + 21.)..=(r.right() - 21.),
                    r.bottom() - 67.,
                    Stroke::new(1f32, LINE),
                );
                let ok = !self.d.is_null() && self.note.is_empty();
                ui.painter().circle_filled(
                    r.left_bottom() + vec2(30., -34.),
                    3.8,
                    if ok { MINT } else { AMBER },
                );
                txt(
                    ui.painter(),
                    r.left() + 45.,
                    r.bottom() - 34.,
                    if ok {
                        "本机已同步"
                    } else {
                        "正在连接…"
                    },
                    12.,
                    MUTED,
                );
            });
    }
    fn header(&mut self, ui: &mut Ui) {
        let (ctx, w) = (ui.ctx().clone(), ui.available_width());
        let (r, a) = ui.allocate_exact_size(vec2(w, 57.), Sense::click_and_drag());
        let maximized = ctx.input(|i| i.viewport().maximized.unwrap_or(false));
        if a.drag_started() {
            ctx.send_viewport_cmd(ViewportCommand::StartDrag)
        }
        if a.double_clicked() {
            ctx.send_viewport_cmd(ViewportCommand::Maximized(!maximized))
        }
        txt(
            ui.painter(),
            r.left() + 32.,
            r.top() + 30.,
            TABS[self.tab],
            16.5,
            INK,
        );
        for i in 0..3 {
            let b = Rect::from_min_size(
                r.right_top() + vec2(-44. * (3 - i) as f32, 0.),
                vec2(44., 38.),
            );
            let response = ui.interact(b, ui.id().with(("win", i)), Sense::click());
            if response.hovered() {
                ui.painter().rect_filled(
                    b,
                    0,
                    if i == 2 {
                        Color32::from_rgb(189, 60, 76)
                    } else {
                        LINE
                    },
                );
            }
            icon(ui.painter(), b.center(), i + 7, TEXT);
            if response.clicked() {
                ctx.send_viewport_cmd(match i {
                    0 => ViewportCommand::Minimized(true),
                    1 => ViewportCommand::Maximized(!maximized),
                    _ => ViewportCommand::Close,
                })
            }
        }
    }
}
struct Window(std::rc::Rc<std::cell::RefCell<Desk>>);
impl eframe::App for Window {
    fn update(&mut self, ctx: &Context, _: &mut eframe::Frame) {
        self.0.borrow_mut().draw(ctx);
    }
}
impl Desk {
    fn draw(&mut self, ctx: &Context) {
        self.messages(ctx);
        if ctx.input(|i| i.viewport().close_requested()) && !self.exiting {
            self.hidden = true;
            return;
        }
        if self.exiting {
            return;
        }
        ctx.request_repaint_after(Duration::from_millis(180));
        if self.hidden {
            return;
        }
        if self.dialog == Panel::None && ctx.input(|i| i.modifiers.ctrl && i.key_pressed(Key::I)) {
            self.import();
        }
        self.rail(ctx);
        CentralPanel::default()
            .frame(Frame::new().fill(BG))
            .show(ctx, |ui| {
                self.header(ui);
                Frame::new()
                    .inner_margin(Margin::symmetric(32, 0))
                    .show(ui, |ui| {
                        if !self.note.is_empty() {
                            label(ui, &self.note, 13., AMBER);
                        }
                        if !text(&self.d["warning"]).is_empty() {
                            label(ui, text(&self.d["warning"]), 13., AMBER);
                        }
                        if self.d.is_null() {
                            ui.centered_and_justified(|ui| {
                                ui.spinner();
                            });
                            return;
                        }
                        ScrollArea::vertical()
                            .id_salt(("page", self.tab))
                            .auto_shrink([false, false])
                            .show(ui, |ui| {
                                ui.set_min_width(ui.available_width());
                                match self.tab {
                                    0 => self.overview(ui),
                                    1 => self.groups(ui),
                                    2 => self.sources(ui),
                                    3 => self.rules(ui),
                                    4 => self.history(ui),
                                    _ => self.preferences(ui),
                                }
                                ui.add_space(22.);
                            });
                    });
            });
        self.popup(ctx);
        if let Some((msg, at)) = &self.message {
            if at.elapsed().as_secs_f32() < 3. {
                Area::new("notice".into())
                    .order(Order::Tooltip)
                    .anchor(Align2::CENTER_BOTTOM, vec2(70., -22.))
                    .show(ctx, |ui| {
                        Frame::new()
                            .fill(LINE)
                            .corner_radius(10)
                            .inner_margin(12)
                            .show(ui, |ui| {
                                ui.set_max_width(480.);
                                label(ui, msg, 13., INK);
                            });
                    });
            }
        }
    }
}
fn main() -> eframe::Result {
    let port = std::env::var("SMARTCLASH_PORT")
        .unwrap_or_else(|_| "17930".into())
        .parse::<u16>()
        .unwrap_or(0);
    if port < 1024 {
        return Ok(());
    }
    let hidden = std::env::args().any(|v| v == "--tray");
    let (tx, rx) = mpsc::channel();
    if !windows::tray(tx, port) {
        return Ok(());
    }
    let desk = std::rc::Rc::new(std::cell::RefCell::new(Desk::new(port, rx, hidden)));
    // Piped imports are preview-only. Never accept a private URL in argv.
    if !hidden && std::env::args().any(|v| v == "--preview-stdin") {
        use std::io::{IsTerminal, Read};
        let stdin = std::io::stdin();
        let mut raw = String::new();
        let mut desk = desk.borrow_mut();
        if !stdin.is_terminal()
            && stdin.take((4 << 20) + 1).read_to_string(&mut raw).is_ok()
            && raw.len() <= 4 << 20
            && !raw.trim().is_empty()
        {
            desk.initial_preview = Some(raw);
        } else {
            desk.toast("未收到有效的订阅内容，请从导入窗口粘贴");
        }
    }
    let idle = Context::default();
    // Release the renderer completely in tray mode. The service, proxy lease,
    // settings and unsaved edits remain live in the desktop controller.
    let result = loop {
        if desk.borrow().exiting {
            break Ok(());
        }
        if desk.borrow().hidden {
            std::thread::sleep(Duration::from_millis(175));
            desk.borrow_mut().messages(&idle);
            continue;
        }
        let icon =
            eframe::icon_data::from_png_bytes(include_bytes!("../icon.png")).expect("app icon");
        let opts = eframe::NativeOptions {
            viewport: ViewportBuilder::default()
                .with_title("SmartClash")
                .with_inner_size([1080., 728.])
                .with_min_inner_size([860., 610.])
                .with_decorations(false)
                .with_icon(icon),
            run_and_return: true,
            centered: true,
            ..Default::default()
        };
        let state = desk.clone();
        let r = eframe::run_native(
            "SmartClash",
            opts,
            Box::new(move |cc| {
                windows::decorate(cc);
                let ctx = &cc.egui_ctx;
                fonts(ctx);
                let icon =
                    eframe::icon_data::from_png_bytes(include_bytes!("../icon.png")).unwrap();
                let logo = ctx.load_texture(
                    "logo",
                    ColorImage::from_rgba_unmultiplied(
                        [icon.width as usize, icon.height as usize],
                        &icon.rgba,
                    ),
                    TextureOptions::LINEAR,
                );

                state.borrow_mut().logo = Some(logo);
                Ok(Box::new(Window(state)))
            }),
        );
        windows::finish_window();
        let mut state = desk.borrow_mut();
        state.logo = None;
        state.hidden = true;
        if r.is_err() {
            break r;
        }
    };
    windows::stop_tray();
    result
}
