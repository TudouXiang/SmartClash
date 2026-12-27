//! Windows desktop integration. Only a confirmed action can acquire the
//! current user's Internet Settings. The machine, WinHTTP and PAC are untouched.
use raw_window_handle::{HasWindowHandle, RawWindowHandle};
use serde_json::{json, Value};
use std::{
    cell::{Cell, OnceCell, RefCell},
    ffi::OsString,
    fs::File,
    io::Read,
    mem::{size_of, zeroed},
    os::windows::ffi::OsStringExt,
    ptr::{null, null_mut},
    sync::{
        atomic::{AtomicU16, Ordering},
        mpsc::{self, Sender},
        Mutex, OnceLock,
    },
    thread,
};
use windows_sys::{
    w,
    Win32::{
        Foundation::*,
        Graphics::{Dwm::*, Gdi::*},
        Networking::WinInet::{
            InternetSetOptionW, INTERNET_OPTION_REFRESH, INTERNET_OPTION_SETTINGS_CHANGED,
        },
        System::{LibraryLoader::GetModuleHandleW, Registry::*, Threading::*},
        UI::{
            Controls::{Dialogs::*, DRAWITEMSTRUCT, MEASUREITEMSTRUCT, ODS_SELECTED, ODT_MENU},
            HiDpi::*,
            Shell::*,
            WindowsAndMessaging::*,
        },
    },
};

type Outcome<T> = Result<T, String>;
const MAX_FILE: u64 = 4 << 20;

fn wide(s: &str) -> Vec<u16> {
    s.encode_utf16().chain(Some(0)).collect()
}

fn scaled(px: i32, dpi: u32) -> i32 {
    (px * dpi.clamp(96, 768) as i32 + 48) / 96
}

// The renderer is released in tray mode. Configure each new HWND before its
// first frame; maximized Windows 11 windows automatically use square corners.
pub fn decorate(context: &eframe::CreationContext<'_>) {
    let Ok(handle) = context.window_handle() else {
        return;
    };
    let RawWindowHandle::Win32(native) = handle.as_raw() else {
        return;
    };
    let hwnd = native.hwnd.get() as HWND;
    unsafe { decorate_hwnd(hwnd) }
}

unsafe fn decorate_hwnd(hwnd: HWND) {
    let attr = |kind: i32, value: i32| {
        DwmSetWindowAttribute(
            hwnd,
            kind as u32,
            (&value as *const i32).cast(),
            size_of::<i32>() as u32,
        )
    };
    attr(DWMWA_USE_IMMERSIVE_DARK_MODE, 1);
    if attr(DWMWA_WINDOW_CORNER_PREFERENCE, DWMWCP_ROUND) < 0
        && SetWindowSubclass(hwnd, Some(corners_proc), 1, 0) != 0
    {
        apply_region(hwnd);
    }
}

unsafe extern "system" fn corners_proc(
    hwnd: HWND,
    msg: u32,
    w: WPARAM,
    l: LPARAM,
    id: usize,
    _: usize,
) -> LRESULT {
    if msg == WM_NCDESTROY {
        RemoveWindowSubclass(hwnd, Some(corners_proc), id);
    }
    let result = DefSubclassProc(hwnd, msg, w, l);
    if matches!(msg, WM_SIZE | WM_DPICHANGED) && IsWindow(hwnd) != 0 {
        apply_region(hwnd);
    }
    result
}

unsafe fn apply_region(hwnd: HWND) {
    // SetWindowRgn can synchronously trigger another size notification.
    thread_local! { static IN_REGION: Cell<bool> = const { Cell::new(false) }; }
    IN_REGION.with(|busy| {
        if IsIconic(hwnd) != 0 || busy.replace(true) {
            return;
        }
        let mut r: RECT = zeroed();
        if IsZoomed(hwnd) != 0 {
            SetWindowRgn(hwnd, null_mut(), 1);
        } else if GetWindowRect(hwnd, &mut r) != 0 && r.right > r.left && r.bottom > r.top {
            let diameter = scaled(20, GetDpiForWindow(hwnd));
            let region = CreateRoundRectRgn(
                0,
                0,
                r.right - r.left + 1,
                r.bottom - r.top + 1,
                diameter,
                diameter,
            );
            // Windows owns a successful region; failed calls retain ownership.
            if !region.is_null() && SetWindowRgn(hwnd, region, 1) == 0 {
                DeleteObject(region);
            }
        }
        busy.set(false);
    });
}

fn message(text: &str, style: u32) -> i32 {
    unsafe {
        MessageBoxW(
            null_mut(),
            wide(text).as_ptr(),
            w!("SmartClash"),
            style | MB_SETFOREGROUND,
        )
    }
}

pub fn open_web(port: u16) {
    let addr = wide(&format!("http://127.0.0.1:{port}/"));
    let result = unsafe {
        ShellExecuteW(
            null_mut(),
            w!("open"),
            addr.as_ptr(),
            null(),
            null(),
            SW_SHOWNORMAL,
        )
    };
    if (result as isize) <= 32 {
        message("无法打开系统默认浏览器。", MB_ICONWARNING);
    }
}

pub fn choose_file() -> Option<String> {
    let mut path = vec![0u16; 32768];
    let filter = wide("订阅文件 (*.yaml;*.yml;*.txt;*.conf;*.json)\0*.yaml;*.yml;*.txt;*.conf;*.json\0所有文件\0*.*\0");
    let mut request: OPENFILENAMEW = unsafe { zeroed() };
    request.lStructSize = size_of::<OPENFILENAMEW>() as u32;
    request.lpstrFile = path.as_mut_ptr();
    request.nMaxFile = path.len() as u32;
    request.lpstrFilter = filter.as_ptr();
    request.lpstrTitle = w!("选择本地订阅文件");
    request.Flags =
        OFN_FILEMUSTEXIST | OFN_PATHMUSTEXIST | OFN_NOCHANGEDIR | OFN_EXPLORER | OFN_HIDEREADONLY;
    if unsafe { GetOpenFileNameW(&mut request) } == 0 {
        return None;
    }
    let end = path.iter().position(|&c| c == 0)?;
    let result = File::open(OsString::from_wide(&path[..end]))
        .map_err(|_| "无法打开所选文件。")
        .and_then(read_subscription);
    match result {
        Ok(text) => Some(text),
        Err(reason) => {
            message(reason, MB_ICONWARNING);
            None
        }
    }
}

fn read_subscription(input: impl Read) -> Result<String, &'static str> {
    let mut bytes = Vec::new();
    input
        .take(MAX_FILE + 1)
        .read_to_end(&mut bytes)
        .map_err(|_| "无法读取所选文件。")?;
    if bytes.len() as u64 > MAX_FILE {
        return Err("订阅文件不能超过 4 MiB。");
    }
    if bytes.starts_with(b"\xef\xbb\xbf") {
        bytes.drain(..3);
    }
    String::from_utf8(bytes).map_err(|_| "请选择 UTF-8 文本订阅。")
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Event {
    Show,
    Web,
    Proxy(bool),
    Gateway(bool),
    Measure(bool),
    Import,
    History,
    Preferences,
    Exit,
}

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct TrayState {
    pub ready: bool,
    pub enabled: bool,
    pub running: bool,
    pub busy: bool,
    pub testing: bool,
    pub can_test: bool,
    pub port: u16,
    pub mode: &'static str,
}

static STATUS: Mutex<Option<TrayState>> = Mutex::new(None);
pub fn tray_state(status: TrayState) {
    *STATUS.lock().unwrap_or_else(|e| e.into_inner()) = Some(status);
}

struct Tray {
    window: isize,
    worker: thread::JoinHandle<()>,
}

static TRAY: Mutex<Option<Tray>> = Mutex::new(None);
static ACTIVE_PORT: AtomicU16 = AtomicU16::new(0);
static TASKBAR_CREATED: OnceLock<u32> = OnceLock::new();
const TRAY_MESSAGE: u32 = WM_APP + 17;
const TRAY_STOP: u32 = WM_APP + 18;
thread_local! {
    // The HWND and all callbacks belong to one message-pump thread.
    static EVENTS: OnceCell<Sender<Event>> = const { OnceCell::new() };
}

fn emit(event: Event) {
    EVENTS.with(|slot| {
        if let Some(tx) = slot.get() {
            let _ = tx.send(event);
        }
    });
}

struct Handle(HANDLE);
impl Drop for Handle {
    fn drop(&mut self) {
        unsafe {
            CloseHandle(self.0);
        }
    }
}

pub fn tray(tx: Sender<Event>, port: u16) -> bool {
    let mut slot = TRAY.lock().unwrap_or_else(|e| e.into_inner());
    if let Some(existing) = slot.as_ref() {
        unsafe {
            PostMessageW(
                existing.window as HWND,
                TRAY_MESSAGE,
                0,
                WM_LBUTTONUP as isize,
            );
        }
        return false;
    }
    let (ready, status) = mpsc::sync_channel(1);
    let worker = thread::spawn(move || unsafe { pump(tx, port, ready) });
    match status.recv() {
        Ok(Some(window)) => {
            *slot = Some(Tray { window, worker });
            true
        }
        outcome => {
            let _ = worker.join();
            if outcome.is_err() {
                message("无法创建 SmartClash 系统托盘。", MB_ICONWARNING);
            }
            false
        }
    }
}

pub fn stop_tray() {
    let tray = TRAY.lock().unwrap_or_else(|e| e.into_inner()).take();
    if let Some(tray) = tray {
        unsafe {
            let hwnd = tray.window as HWND;
            PostMessageW(hwnd, WM_CANCELMODE, 0, 0);
            PostMessageW(hwnd, TRAY_STOP, 0, 0);
        }
        let _ = tray.worker.join();
    }
}

// Use the same named auto-reset event as older clients. Wait for both the
// activation signal and Windows messages without keeping a polling timer.
unsafe fn pump(tx: Sender<Event>, port: u16, ready: mpsc::SyncSender<Option<isize>>) {
    SetThreadDpiAwarenessContext(DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2);
    let name = wide(&format!(r"Local\SmartClash.Activate.{port}"));
    SetLastError(ERROR_SUCCESS);
    let activation = Handle(CreateEventW(null(), 0, 0, name.as_ptr()));
    let error = GetLastError();
    if activation.0.is_null() {
        return;
    }
    if error == ERROR_ALREADY_EXISTS {
        SetEvent(activation.0);
        let _ = ready.send(None);
        return;
    }
    EVENTS.with(|slot| {
        let _ = slot.set(tx);
    });
    TASKBAR_CREATED.get_or_init(|| RegisterWindowMessageW(w!("TaskbarCreated")));
    let module = GetModuleHandleW(null());
    let class = WNDCLASSW {
        lpfnWndProc: Some(tray_proc),
        hInstance: module,
        lpszClassName: w!("SmartClash.Native.Tray"),
        ..zeroed()
    };
    if RegisterClassW(&class) == 0 {
        return;
    }
    let hwnd = CreateWindowExW(
        WS_EX_TOOLWINDOW,
        class.lpszClassName,
        w!("SmartClash"),
        WS_POPUP,
        0,
        0,
        0,
        0,
        null_mut(),
        null_mut(),
        module,
        null(),
    );
    if !hwnd.is_null() {
        if notify(hwnd, NIM_ADD) && ready.send(Some(hwnd as isize)).is_ok() {
            let mut msg: MSG = zeroed();
            'outer: loop {
                match MsgWaitForMultipleObjects(1, &activation.0, 0, INFINITE, QS_ALLINPUT) {
                    WAIT_OBJECT_0 => emit(Event::Show),
                    1 => {
                        while PeekMessageW(&mut msg, null_mut(), 0, 0, PM_REMOVE) != 0 {
                            if msg.message == WM_QUIT {
                                break 'outer;
                            }
                            TranslateMessage(&msg);
                            DispatchMessageW(&msg);
                        }
                    }
                    _ => {
                        emit(Event::Exit);
                        break;
                    }
                }
            }
        }
        notify(hwnd, NIM_DELETE);
        DestroyWindow(hwnd);
    }
    UnregisterClassW(class.lpszClassName, module);
}

unsafe fn notify(hwnd: HWND, action: u32) -> bool {
    let mut item: NOTIFYICONDATAW = zeroed();
    item.cbSize = size_of::<NOTIFYICONDATAW>() as u32;
    item.hWnd = hwnd;
    item.uID = 1;
    if action != NIM_DELETE {
        item.uFlags = NIF_MESSAGE | NIF_TIP | NIF_ICON;
        item.uCallbackMessage = TRAY_MESSAGE;
        item.hIcon = tray_icon();
        let mut tip = [0u16; 128];
        for (c, ch) in tip.iter_mut().zip("SmartClash · 线路管理".encode_utf16()) {
            *c = ch;
        }
        item.szTip = tip;
    }
    Shell_NotifyIconW(action, &item) != 0
}

unsafe fn tray_icon() -> HICON {
    let icon = LoadIconW(GetModuleHandleW(null()), 1usize as *const u16);
    if icon.is_null() {
        LoadIconW(null_mut(), IDI_APPLICATION)
    } else {
        icon
    }
}

unsafe extern "system" fn tray_proc(hwnd: HWND, msg: u32, w: WPARAM, l: LPARAM) -> LRESULT {
    match msg {
        WM_MEASUREITEM | WM_DRAWITEM if w == 0 && l != 0 => {
            if draw_menu_message(msg, l) {
                return 1;
            }
            return DefWindowProcW(hwnd, msg, w, l);
        }
        TRAY_MESSAGE => match l as u32 {
            WM_LBUTTONUP => emit(Event::Show),
            WM_RBUTTONUP | WM_CONTEXTMENU => popup(hwnd),
            _ => {}
        },
        TRAY_STOP => PostQuitMessage(0),
        WM_CLOSE | WM_ENDSESSION if msg == WM_CLOSE || w != 0 => emit(Event::Exit),
        m if m != 0 && Some(&m) == TASKBAR_CREATED.get() => {
            notify(hwnd, NIM_ADD);
        }
        _ => return DefWindowProcW(hwnd, msg, w, l),
    }
    0
}

struct MenuRow {
    caption: &'static str,
    symbol: &'static str,
    detail: String,
    event: Option<Event>,
    enabled: bool,
}

impl MenuRow {
    fn height(&self) -> i32 {
        if self.event.is_some() {
            35
        } else if self.caption.is_empty() {
            11
        } else {
            63
        }
    }
}

fn menu_rows(s: TrayState, leased: u16) -> Vec<MenuRow> {
    let item = |symbol, caption, event, enabled, detail: &str| MenuRow {
        caption,
        symbol,
        event: Some(event),
        enabled,
        detail: detail.into(),
    };
    let gap = || MenuRow {
        caption: "",
        symbol: "",
        event: None,
        enabled: false,
        detail: String::new(),
    };
    let subtitle = if !s.ready {
        "正在连接本机服务".to_owned()
    } else if s.running {
        format!("{}   ·   127.0.0.1:{}", s.mode, s.port)
    } else if s.enabled {
        "本机代理启动失败".into()
    } else {
        format!("{}   ·   本机代理已关闭", s.mode)
    };
    let available = s.ready && !s.busy;
    let system = if leased > 0 {
        format!(":{leased}")
    } else if s.running {
        "未启用".into()
    } else {
        "需先启动".into()
    };
    vec![
        MenuRow {
            caption: "SmartClash",
            symbol: "",
            detail: subtitle,
            event: None,
            enabled: false,
        },
        item("\u{E80F}", "打开主窗口", Event::Show, true, ""),
        item("\u{E774}", "在浏览器中打开", Event::Web, s.ready, "Web"),
        gap(),
        item(
            "\u{E7E8}",
            if s.enabled {
                "关闭本机代理"
            } else {
                "启动本机代理"
            },
            Event::Gateway(!s.enabled),
            available,
            if s.running { "运行中" } else { "" },
        ),
        item(
            "\u{E839}",
            if leased > 0 {
                "恢复原系统代理…"
            } else {
                "启用系统代理…"
            },
            Event::Proxy(leased == 0),
            leased > 0 || available && s.running,
            &system,
        ),
        item(
            "\u{E9D9}",
            if s.testing {
                "停止测速"
            } else {
                "全部节点测速"
            },
            Event::Measure(!s.testing),
            available && (s.testing || s.can_test),
            if s.testing { "测速中" } else { "" },
        ),
        gap(),
        item(
            "\u{E8B5}",
            "导入订阅…",
            Event::Import,
            available,
            "Ctrl + I",
        ),
        item("\u{E81C}", "连接记录", Event::History, true, ""),
        item("\u{E713}", "偏好设置", Event::Preferences, true, ""),
        gap(),
        item("\u{E8BB}", "退出 SmartClash", Event::Exit, true, ""),
    ]
}

// System popup tracking preserves keyboard navigation, Escape, outside clicks
// and screen-edge positioning. Only painting and measurement are customized.
thread_local! {
    static OPEN_MENU:RefCell<Option<std::rc::Rc<MenuSkin>>>=const{RefCell::new(None)};
}

struct Graphic(HGDIOBJ);
impl Drop for Graphic {
    fn drop(&mut self) {
        if !self.0.is_null() {
            unsafe {
                DeleteObject(self.0);
            }
        }
    }
}
struct MenuSkin {
    rows: Vec<MenuRow>,
    dpi: u32,
    running: bool,
    surface: Graphic,
    hover: Graphic,
    line: Graphic,
    dot: Graphic,
    title: Graphic,
    body: Graphic,
    note: Graphic,
    glyph: Graphic,
}

const fn rgb(r: u32, g: u32, b: u32) -> u32 {
    r | g << 8 | b << 16
}
const WHITE_INK: u32 = rgb(238, 240, 253);
const MUTED_INK: u32 = rgb(154, 162, 190);
const LILAC_INK: u32 = rgb(182, 166, 255);
const MINT_INK: u32 = rgb(103, 221, 192);
const EXIT_INK: u32 = rgb(250, 158, 165);

impl MenuSkin {
    unsafe fn new(status: TrayState, dpi: u32) -> Self {
        let font = |size, weight, face| {
            Graphic(CreateFontW(
                -scaled(size, dpi),
                0,
                0,
                0,
                weight,
                0,
                0,
                0,
                DEFAULT_CHARSET as u32,
                OUT_DEFAULT_PRECIS as u32,
                CLIP_DEFAULT_PRECIS as u32,
                CLEARTYPE_QUALITY as u32,
                DEFAULT_PITCH as u32,
                face,
            ))
        };
        Self {
            rows: menu_rows(status, ACTIVE_PORT.load(Ordering::Relaxed)),
            dpi,
            running: status.running && status.ready,
            surface: Graphic(CreateSolidBrush(rgb(24, 26, 37))),
            hover: Graphic(CreateSolidBrush(rgb(53, 49, 82))),
            line: Graphic(CreateSolidBrush(rgb(51, 54, 73))),
            dot: Graphic(CreateSolidBrush(if status.running && status.ready {
                MINT_INK
            } else {
                MUTED_INK
            })),
            title: font(16, 600, w!("Segoe UI")),
            body: font(14, 400, w!("Microsoft YaHei UI")),
            note: font(12, 400, w!("Microsoft YaHei UI")),
            glyph: font(15, 400, w!("Segoe MDL2 Assets")),
        }
    }

    unsafe fn draw(&self, item: &MenuRow, info: &DRAWITEMSTRUCT) {
        let px = |v| scaled(v, self.dpi);
        let dc = info.hDC;
        let r = info.rcItem;
        let center = (r.top + r.bottom) / 2;
        let selected = item.enabled && info.itemState & ODS_SELECTED != 0;
        let save = SaveDC(dc);
        if save == 0 {
            return;
        }
        FillRect(dc, &r, self.surface.0);
        SetBkMode(dc, TRANSPARENT as i32);
        SelectObject(dc, GetStockObject(NULL_PEN));
        let print = |s: &str, font: &Graphic, color: u32, mut area: RECT, align: u32| {
            SelectObject(dc, font.0);
            SetTextColor(dc, color);
            DrawTextW(
                dc,
                wide(s).as_ptr(),
                -1,
                &mut area,
                DT_SINGLELINE | DT_VCENTER | DT_NOPREFIX | DT_END_ELLIPSIS | align,
            );
        };
        let rule = |y| {
            FillRect(
                dc,
                &RECT {
                    left: r.left + px(14),
                    right: r.right - px(14),
                    top: y,
                    bottom: y + 1,
                },
                self.line.0,
            );
        };
        if item.event.is_none() && item.caption.is_empty() {
            rule(center);
        } else if item.event.is_none() {
            let icon = px(33);
            DrawIconEx(
                dc,
                r.left + px(14),
                center - icon / 2,
                tray_icon(),
                icon,
                icon,
                0,
                null_mut(),
                DI_NORMAL,
            );
            let text = RECT {
                left: r.left + px(58),
                right: r.right - px(12),
                ..r
            };
            print(
                item.caption,
                &self.title,
                WHITE_INK,
                RECT {
                    top: r.top + px(8),
                    bottom: center + px(4),
                    ..text
                },
                DT_LEFT,
            );
            print(
                &item.detail,
                &self.note,
                if self.running { MINT_INK } else { MUTED_INK },
                RECT {
                    top: center,
                    bottom: r.bottom - px(8),
                    ..text
                },
                DT_LEFT,
            );
            SelectObject(dc, self.dot.0);
            let x = r.right - px(20);
            let y = r.top + px(21);
            Ellipse(dc, x - px(4), y - px(4), x + px(4), y + px(4));
            rule(r.bottom - 1);
        } else {
            if selected {
                SelectObject(dc, self.hover.0);
                RoundRect(
                    dc,
                    r.left + px(5),
                    r.top + px(1),
                    r.right - px(5),
                    r.bottom - px(1),
                    px(13),
                    px(13),
                );
            }
            let disabled = rgb(104, 111, 137);
            let ink = if !item.enabled {
                disabled
            } else if item.event == Some(Event::Exit) && selected {
                EXIT_INK
            } else {
                WHITE_INK
            };
            let glyph = if !item.enabled {
                disabled
            } else if item.event == Some(Event::Exit) {
                EXIT_INK
            } else {
                LILAC_INK
            };
            print(
                item.symbol,
                &self.glyph,
                glyph,
                RECT {
                    left: r.left + px(11),
                    right: r.left + px(44),
                    ..r
                },
                DT_CENTER,
            );
            print(
                item.caption,
                &self.body,
                ink,
                RECT {
                    left: r.left + px(49),
                    right: r.right - px(66),
                    ..r
                },
                DT_LEFT,
            );
            if !item.detail.is_empty() {
                let active = matches!(
                    item.event,
                    Some(Event::Gateway(false) | Event::Measure(false))
                ) || item.detail.starts_with(':');
                let color = if !item.enabled {
                    disabled
                } else if active {
                    MINT_INK
                } else {
                    MUTED_INK
                };
                print(
                    &item.detail,
                    &self.note,
                    color,
                    RECT {
                        left: r.right - px(88),
                        right: r.right - px(17),
                        ..r
                    },
                    DT_RIGHT,
                );
            }
        }
        RestoreDC(dc, save);
    }
}

unsafe fn draw_menu_message(msg: u32, data: LPARAM) -> bool {
    OPEN_MENU.with(|slot| {
        let skin = slot.borrow();
        let Some(skin) = skin.as_ref() else {
            return false;
        };
        if msg == WM_MEASUREITEM {
            let info = &mut *(data as *mut MEASUREITEMSTRUCT);
            if info.CtlType != ODT_MENU {
                return false;
            }
            let Some(item) = skin.rows.get(info.itemData.wrapping_sub(1)) else {
                return false;
            };
            info.itemWidth = scaled(257, skin.dpi) as u32;
            info.itemHeight = scaled(item.height(), skin.dpi) as u32;
        } else {
            let info = &*(data as *const DRAWITEMSTRUCT);
            if info.CtlType != ODT_MENU {
                return false;
            }
            let Some(item) = skin.rows.get(info.itemData.wrapping_sub(1)) else {
                return false;
            };
            skin.draw(item, info);
        }
        true
    })
}

unsafe fn prepare_menu(menu: HMENU, skin: &MenuSkin) -> bool {
    let style = MENUINFO {
        cbSize: size_of::<MENUINFO>() as u32,
        fMask: MIM_BACKGROUND | MIM_STYLE,
        dwStyle: MNS_NOCHECK,
        hbrBack: skin.surface.0,
        ..zeroed()
    };
    if SetMenuInfo(menu, &style) == 0 {
        return false;
    }
    for (index, row) in skin.rows.iter().enumerate() {
        let mut name = wide(row.caption);
        let info = MENUITEMINFOW {
            cbSize: size_of::<MENUITEMINFOW>() as u32,
            fMask: MIIM_ID | MIIM_FTYPE | MIIM_STATE | MIIM_DATA | MIIM_STRING,
            fType: MFT_OWNERDRAW,
            fState: if row.enabled {
                MFS_ENABLED
            } else {
                MFS_DISABLED
            },
            wID: index as u32 + 1,
            dwItemData: index + 1,
            dwTypeData: name.as_mut_ptr(),
            cch: (name.len() - 1) as u32,
            ..zeroed()
        };
        if InsertMenuItemW(menu, u32::MAX, 1, &info) == 0 {
            return false;
        }
    }
    true
}

unsafe fn popup(hwnd: HWND) {
    if OPEN_MENU.with(|slot| slot.borrow().is_some()) {
        return;
    }
    let mut pt: POINT = zeroed();
    if GetCursorPos(&mut pt) == 0 {
        return;
    }
    // Move only our invisible notification owner to the taskbar's monitor.
    // PMv2 then gives us the correct font size even after a monitor change.
    SetWindowPos(
        hwnd,
        null_mut(),
        pt.x,
        pt.y,
        1,
        1,
        SWP_NOACTIVATE | SWP_NOZORDER,
    );
    let dpi = GetDpiForWindow(hwnd);
    let status = STATUS
        .lock()
        .unwrap_or_else(|e| e.into_inner())
        .unwrap_or_default();
    let menu = CreatePopupMenu();
    if menu.is_null() {
        return;
    }
    let skin = std::rc::Rc::new(MenuSkin::new(status, dpi));
    OPEN_MENU.with(|slot| *slot.borrow_mut() = Some(skin.clone()));
    if !prepare_menu(menu, &skin) {
        // Resource exhaustion must not remove the Exit / restore actions.
        while GetMenuItemCount(menu) > 0 {
            if DeleteMenu(menu, 0, MF_BYPOSITION) == 0 {
                break;
            }
        }
        let plain = MENUINFO {
            cbSize: size_of::<MENUINFO>() as u32,
            fMask: MIM_BACKGROUND,
            ..zeroed()
        };
        SetMenuInfo(menu, &plain);
        for (i, row) in skin.rows.iter().enumerate() {
            let flags = if row.event.is_none() {
                MF_SEPARATOR
            } else if row.enabled {
                MF_STRING
            } else {
                MF_STRING | MF_GRAYED
            };
            AppendMenuW(menu, flags, i + 1, wide(row.caption).as_ptr());
        }
    }
    SetForegroundWindow(hwnd);
    let command = TrackPopupMenu(
        menu,
        TPM_RETURNCMD | TPM_RIGHTBUTTON | TPM_NONOTIFY,
        pt.x,
        pt.y,
        0,
        hwnd,
        null(),
    );
    PostMessageW(hwnd, WM_NULL, 0, 0);
    DestroyMenu(menu);
    OPEN_MENU.with(|slot| slot.borrow_mut().take());
    if let Some(row) = skin
        .rows
        .get((command as usize).wrapping_sub(1))
        .filter(|r| r.enabled)
    {
        if let Some(event) = row.event {
            emit(event);
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq, Default)]
struct Values {
    enable: Option<u32>,
    server: Option<String>,
    pac: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Eq)]
struct Backup {
    owner: u16,
    original: Values,
    port: u16,
}

impl Backup {
    fn managed(&self) -> Values {
        Values {
            enable: Some(1),
            server: Some(format!("127.0.0.1:{}", self.port)),
            pac: self.original.pac.clone(),
        }
    }

    // Retain compatibility with the previous Windows desktop release.
    fn encode(&self) -> String {
        json!({
            "OwnerPort": self.owner,
            "Original": {
                "Enabled": self.original.enable,
                "Server": self.original.server,
                "AutoConfigUrl": self.original.pac,
            },
            "ManagedServer": self.managed().server,
        })
        .to_string()
    }

    fn decode(text: &str) -> Option<Self> {
        let data: Value = serde_json::from_str(text).ok()?;
        let owner: u16 = serde_json::from_value(data.get("OwnerPort")?.clone()).ok()?;
        let managed = data.get("ManagedServer")?.as_str()?;
        let port: u16 = managed.strip_prefix("127.0.0.1:")?.parse().ok()?;
        if owner == 0 || port == 0 || owner == port || managed != format!("127.0.0.1:{port}") {
            return None;
        }
        let raw = data.get("Original")?;
        let original = Values {
            enable: serde_json::from_value(raw.get("Enabled")?.clone()).ok()?,
            server: serde_json::from_value(raw.get("Server")?.clone()).ok()?,
            pac: serde_json::from_value(raw.get("AutoConfigUrl")?.clone()).ok()?,
        };
        Some(Self {
            owner,
            original,
            port,
        })
    }
}

trait ProxyStore {
    fn read(&self) -> Outcome<Values>;
    fn replace(&mut self, expected: &Values, next: &Values) -> Outcome<()>;
    fn load(&self) -> Outcome<Option<Backup>>;
    fn save(&mut self, backup: Option<&Backup>) -> Outcome<()>;
}

struct State<S> {
    store: S,
    owner: u16,
    held: Option<Backup>,
}

impl<S: ProxyStore> State<S> {
    fn enable(&mut self, port: u16) -> Outcome<()> {
        if port == 0 || port == self.owner {
            return Err("请先启动 SmartClash 本机代理。".into());
        }
        if self.store.load()?.is_some() {
            return Err("请先在原 SmartClash 客户端恢复系统代理。".into());
        }
        let original = self.store.read()?;
        if original
            .pac
            .as_deref()
            .is_some_and(|s| !s.trim().is_empty())
        {
            return Err("系统正在使用自动配置脚本，未更改代理。".into());
        }
        let backup = Backup {
            owner: self.owner,
            port,
            original,
        };
        let managed = backup.managed();
        if backup.original == managed {
            return Err("系统已经使用该代理，保留原设置。".into());
        }
        // The recovery record must be durable before altering Internet Settings.
        self.store.save(Some(&backup))?;
        self.held = Some(backup.clone());
        if let Err(err) = self.store.replace(&backup.original, &managed) {
            self.restore()?;
            return Err(err);
        }
        Ok(())
    }

    fn restore(&mut self) -> Outcome<()> {
        if let Some(backup) = self.store.load()? {
            if backup.owner == self.owner {
                let managed = backup.managed();
                // Another application (or the user) may have edited the settings.
                // Never overwrite those changes, even on crash recovery.
                if self.store.read()? == managed {
                    self.store.replace(&managed, &backup.original)?;
                }
                self.store.save(None)?;
            }
        }
        self.held = None;
        Ok(())
    }

    fn reconcile(&mut self, running: Option<u16>) -> Outcome<()> {
        if let Some(backup) = &self.held {
            if running != Some(backup.port) || self.store.read()? != backup.managed() {
                return self.restore();
            }
        }
        Ok(())
    }
}

pub struct Lease(State<Registry>);

impl Lease {
    pub fn new(web_port: u16) -> Self {
        let mut lease = Self(State {
            store: Registry,
            owner: web_port,
            held: None,
        });
        if let Err(reason) = lease.locked(|state| state.restore()) {
            message(
                &format!("未能检查上次退出时的系统代理备份。\n{reason}"),
                MB_ICONWARNING,
            );
        }
        lease
    }

    fn locked(&mut self, f: impl FnOnce(&mut State<Registry>) -> Outcome<()>) -> Outcome<()> {
        let lock = Handle(unsafe { CreateMutexW(null(), 0, w!("Local\\SmartClash.SystemProxy")) });
        if lock.0.is_null()
            || !matches!(
                unsafe { WaitForSingleObject(lock.0, 1000) },
                WAIT_OBJECT_0 | WAIT_ABANDONED
            )
        {
            return Err("另一客户端正在调整系统代理，请稍后重试。".into());
        }
        let result = f(&mut self.0);
        ACTIVE_PORT.store(
            self.0.held.as_ref().map_or(0, |b| b.port),
            Ordering::Relaxed,
        );
        unsafe {
            ReleaseMutex(lock.0);
        }
        result
    }

    pub fn active(&self) -> bool {
        self.0.held.is_some()
    }

    pub fn toggle(&mut self, proxy_port: Option<u16>) -> Outcome<()> {
        let current = self.0.held.as_ref().map(|b| b.port);
        let prompt = match (current, proxy_port) {
            (Some(port), _) => format!("停止使用 127.0.0.1:{port} 并恢复原有系统代理？"),
            (None, Some(port)) if port != 0 && port != self.0.owner =>
                format!("将当前用户的 Windows 系统代理切换到 127.0.0.1:{port}？\n\n遵循系统代理的应用将通过 SmartClash 连接。退出客户端、关闭本机代理或更改端口时会自动恢复原设置。"),
            _ => return Err("请先启动 SmartClash 本机代理。".into()),
        };
        if message(&prompt, MB_ICONQUESTION | MB_YESNO | MB_DEFBUTTON2) != IDYES {
            return Ok(());
        }
        self.locked(|state| match (current, proxy_port) {
            (None, Some(port)) => state.enable(port),
            _ => state.restore(),
        })
    }

    pub fn reconcile(&mut self, proxy_port: Option<u16>) {
        if self.active() {
            // A transient mutex/registry error leaves the snapshot in place for
            // the next status check and, if necessary, the next process start.
            let _ = self.locked(|state| state.reconcile(proxy_port));
        }
    }
}

impl Drop for Lease {
    fn drop(&mut self) {
        if self.active() {
            let _ = self.locked(|state| state.restore());
        }
    }
}

struct Registry;
const SETTINGS: *const u16 = w!("Software\\Microsoft\\Windows\\CurrentVersion\\Internet Settings");
const SAVED: *const u16 = w!("Software\\SmartClash\\Desktop");
const ENTRY: *const u16 = w!("RestoreProxy");
const SERVER: *const u16 = w!("ProxyServer");
const ENABLE: *const u16 = w!("ProxyEnable");
const PAC: *const u16 = w!("AutoConfigURL");
const CHANGED: &str = "其他应用刚刚修改了系统代理，请重新确认。";

fn check(status: u32) -> Outcome<()> {
    if status == ERROR_SUCCESS {
        return Ok(());
    }
    Err(format!(
        "无法读写当前用户的代理设置（Windows 错误 {status}）。"
    ))
}

fn text(path: *const u16, key: *const u16) -> Outcome<Option<String>> {
    let mut size = 0;
    let read = |out, size| unsafe {
        RegGetValueW(
            HKEY_CURRENT_USER,
            path,
            key,
            RRF_RT_REG_SZ | RRF_NOEXPAND,
            null_mut(),
            out,
            size,
        )
    };
    let status = read(null_mut(), &mut size);
    if status == ERROR_FILE_NOT_FOUND || status == ERROR_PATH_NOT_FOUND {
        return Ok(None);
    }
    check(status)?;
    if size > 1 << 20 || size % 2 != 0 {
        return Err("系统代理记录格式异常，未作修改。".into());
    }
    let mut bytes = vec![0u16; size as usize / 2 + 1];
    size += 2;
    check(read(bytes.as_mut_ptr().cast(), &mut size))?;
    let end = bytes.iter().position(|&c| c == 0).unwrap_or(bytes.len());
    String::from_utf16(&bytes[..end])
        .map(Some)
        .map_err(|_| "系统代理设置编码异常。".into())
}

struct Key(HKEY);
impl Drop for Key {
    fn drop(&mut self) {
        unsafe {
            RegCloseKey(self.0);
        }
    }
}

impl Key {
    fn settings() -> Outcome<Self> {
        let mut h = null_mut();
        check(unsafe { RegOpenKeyExW(HKEY_CURRENT_USER, SETTINGS, 0, KEY_SET_VALUE, &mut h) })?;
        Ok(Self(h))
    }

    fn backup() -> Outcome<Self> {
        let mut h = null_mut();
        check(unsafe {
            RegCreateKeyExW(
                HKEY_CURRENT_USER,
                SAVED,
                0,
                null(),
                REG_OPTION_NON_VOLATILE,
                KEY_SET_VALUE | KEY_QUERY_VALUE,
                null(),
                &mut h,
                null_mut(),
            )
        })?;
        Ok(Self(h))
    }

    fn delete(&self, name: *const u16) -> Outcome<()> {
        match unsafe { RegDeleteValueW(self.0, name) } {
            ERROR_FILE_NOT_FOUND => Ok(()),
            status => check(status),
        }
    }

    fn string(&self, name: *const u16, data: Option<&str>) -> Outcome<()> {
        let Some(s) = data else {
            return self.delete(name);
        };
        let value = wide(s);
        check(unsafe {
            RegSetValueExW(
                self.0,
                name,
                0,
                REG_SZ,
                value.as_ptr().cast(),
                value.len() as u32 * 2,
            )
        })
    }

    fn flag(&self, value: Option<u32>) -> Outcome<()> {
        let Some(dword) = value else {
            return self.delete(ENABLE);
        };
        check(unsafe {
            RegSetValueExW(
                self.0,
                ENABLE,
                0,
                REG_DWORD,
                dword.to_le_bytes().as_ptr(),
                4,
            )
        })
    }
}

impl ProxyStore for Registry {
    fn read(&self) -> Outcome<Values> {
        let mut enable: u32 = 0;
        let mut size = 4;
        let status = unsafe {
            RegGetValueW(
                HKEY_CURRENT_USER,
                SETTINGS,
                ENABLE,
                RRF_RT_REG_DWORD,
                null_mut(),
                (&mut enable as *mut u32).cast(),
                &mut size,
            )
        };
        let enabled = match status {
            ERROR_FILE_NOT_FOUND => None,
            _ => {
                check(status)?;
                Some(enable)
            }
        };
        Ok(Values {
            enable: enabled,
            server: text(SETTINGS, SERVER)?,
            pac: text(SETTINGS, PAC)?,
        })
    }

    fn replace(&mut self, expected: &Values, next: &Values) -> Outcome<()> {
        let key = Key::settings()?;
        if &self.read()? != expected {
            return Err(CHANGED.into());
        }
        key.string(SERVER, next.server.as_deref())?;
        if let Err(error) = key.flag(next.enable) {
            if text(SETTINGS, SERVER)? == next.server {
                key.string(SERVER, expected.server.as_deref())?;
            }
            return Err(error);
        }
        unsafe {
            InternetSetOptionW(null_mut(), INTERNET_OPTION_SETTINGS_CHANGED, null_mut(), 0);
            InternetSetOptionW(null_mut(), INTERNET_OPTION_REFRESH, null_mut(), 0);
        }
        if &self.read()? != next {
            return Err(CHANGED.into());
        }
        Ok(())
    }

    fn load(&self) -> Outcome<Option<Backup>> {
        text(SAVED, ENTRY)?
            .map(|raw| {
                Backup::decode(&raw).ok_or_else(|| "系统代理备份格式错误，未覆盖已有设置。".into())
            })
            .transpose()
    }

    fn save(&mut self, backup: Option<&Backup>) -> Outcome<()> {
        let key = Key::backup()?;
        key.string(ENTRY, backup.map(Backup::encode).as_deref())?;
        check(unsafe { RegFlushKey(key.0) })
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn menu_preserves_explicit_proxy_and_gateway_intent() {
        let offline = menu_rows(TrayState::default(), 0);
        let allowed = |list: &[MenuRow], action| {
            list.iter()
                .any(|row| row.event == Some(action) && row.enabled)
        };
        assert!(!allowed(&offline, Event::Proxy(true)));
        assert!(!allowed(&offline, Event::Gateway(true)));
        assert!(allowed(&offline, Event::Exit));
        let online = TrayState {
            ready: true,
            enabled: true,
            running: true,
            testing: true,
            mode: "直连优先",
            port: 17890,
            ..Default::default()
        };
        let rows = menu_rows(online, 0);
        assert!(allowed(&rows, Event::Proxy(true)));
        assert!(allowed(&rows, Event::Gateway(false)));
        assert!(allowed(&rows, Event::Measure(false)));
        assert!(rows[0].detail.contains("127.0.0.1:17890"));
        let lost = menu_rows(TrayState::default(), 17890);
        assert!(allowed(&lost, Event::Proxy(false)));
        assert!(!allowed(&lost, Event::Proxy(true)));
    }

    #[test]
    fn native_menu_renders_to_memory_at_multiple_dpis() {
        unsafe {
            for dpi in [96, 120, 144, 192] {
                let menu = CreatePopupMenu();
                assert!(!menu.is_null());
                let skin = std::rc::Rc::new(MenuSkin::new(TrayState::default(), dpi));
                assert!(prepare_menu(menu, &skin));
                assert_eq!(GetMenuItemCount(menu) as usize, skin.rows.len());
                OPEN_MENU.with(|slot| *slot.borrow_mut() = Some(skin.clone()));
                let dc = CreateCompatibleDC(null_mut());
                assert!(!dc.is_null());
                let bitmap = Graphic(CreateBitmap(600, 160, 1, 32, null()));
                let prev = SelectObject(dc, bitmap.0);
                for (i, entry) in skin.rows.iter().enumerate() {
                    let mut measure = MEASUREITEMSTRUCT {
                        CtlType: ODT_MENU,
                        itemData: i + 1,
                        ..zeroed()
                    };
                    assert!(draw_menu_message(
                        WM_MEASUREITEM,
                        (&mut measure as *mut MEASUREITEMSTRUCT) as LPARAM
                    ));
                    assert_eq!(measure.itemWidth, scaled(257, dpi) as u32);
                    assert_eq!(measure.itemHeight, scaled(entry.height(), dpi) as u32);
                    let draw = DRAWITEMSTRUCT {
                        CtlType: ODT_MENU,
                        itemData: i + 1,
                        hDC: dc,
                        itemState: ODS_SELECTED,
                        rcItem: RECT {
                            left: 0,
                            top: 0,
                            right: measure.itemWidth as i32,
                            bottom: measure.itemHeight as i32,
                        },
                        ..zeroed()
                    };
                    assert!(draw_menu_message(
                        WM_DRAWITEM,
                        (&draw as *const DRAWITEMSTRUCT) as LPARAM
                    ));
                    if entry.enabled {
                        assert_eq!(
                            GetPixel(dc, scaled(9, dpi), draw.rcItem.bottom / 2),
                            rgb(53, 49, 82)
                        );
                    }
                }
                SelectObject(dc, prev);
                DeleteDC(dc);
                DestroyMenu(menu);
                OPEN_MENU.with(|slot| slot.borrow_mut().take());
            }
        }
    }

    #[test]
    fn hidden_window_accepts_native_or_region_corners() {
        unsafe {
            let hwnd = CreateWindowExW(
                WS_EX_TOOLWINDOW,
                w!("STATIC"),
                w!(""),
                WS_POPUP,
                0,
                0,
                640,
                480,
                null_mut(),
                null_mut(),
                GetModuleHandleW(null()),
                null(),
            );
            assert!(!hwnd.is_null());
            decorate_hwnd(hwnd);
            let mut preference = 0i32;
            let result = DwmGetWindowAttribute(
                hwnd,
                DWMWA_WINDOW_CORNER_PREFERENCE as u32,
                (&mut preference as *mut i32).cast(),
                size_of::<i32>() as u32,
            );
            if result >= 0 {
                assert_eq!(preference, DWMWCP_ROUND);
            }
            // Also exercise the fallback, even on Windows 11.
            apply_region(hwnd);
            let region = Graphic(CreateRectRgn(0, 0, 1, 1));
            assert_ne!(GetWindowRgn(hwnd, region.0), 0);
            assert_eq!(PtInRegion(region.0, 0, 0), 0);
            assert_ne!(PtInRegion(region.0, 320, 240), 0);
            assert_eq!(IsWindowVisible(hwnd), 0);
            DestroyWindow(hwnd);
        }
    }

    // No Windows settings, dialogs, registry keys or processes in the tests.
    #[derive(Default)]
    struct Fake {
        live: Values,
        saved: Option<Backup>,
        fail_backup: bool,
        fail_apply: bool,
        writes: usize,
    }

    impl ProxyStore for Fake {
        fn read(&self) -> Outcome<Values> {
            Ok(self.live.clone())
        }
        fn replace(&mut self, expected: &Values, next: &Values) -> Outcome<()> {
            assert_eq!(&self.live, expected);
            assert!(self.saved.is_some(), "the backup must precede any write");
            self.live = next.clone();
            self.writes += 1;
            if std::mem::take(&mut self.fail_apply) {
                return Err("injected failure after writing".into());
            }
            Ok(())
        }
        fn load(&self) -> Outcome<Option<Backup>> {
            Ok(self.saved.clone())
        }
        fn save(&mut self, backup: Option<&Backup>) -> Outcome<()> {
            if self.fail_backup {
                return Err("unavailable".into());
            }
            self.saved = backup.cloned();
            Ok(())
        }
    }

    fn setup() -> State<Fake> {
        State {
            owner: 17930,
            held: None,
            store: Fake::default(),
        }
    }

    #[test]
    fn proxy_restores_on_stop_or_port_change() {
        for (enabled, server, running) in [
            (Some(1), Some("127.0.0.1:3210"), None),
            (Some(0), Some("proxy.example:3242"), Some(8182)),
            (None, None, None),
        ] {
            let mut state = setup();
            let before = Values {
                enable: enabled,
                server: server.map(String::from),
                pac: None,
            };
            state.store.live = before.clone();
            state.enable(8181).unwrap();
            assert_eq!(state.store.live.server.as_deref(), Some("127.0.0.1:8181"));
            assert_eq!(state.store.live.enable, Some(1));
            state.reconcile(Some(8181)).unwrap();
            assert!(state.held.is_some());
            assert_eq!(state.store.writes, 1);
            state.reconcile(running).unwrap();
            assert_eq!(state.store.live, before);
            assert!(state.held.is_none() && state.store.saved.is_none());
            assert_eq!(state.store.writes, 2);
        }
    }

    #[test]
    fn foreign_proxy_changes_always_win() {
        let mut state = setup();
        state.enable(8181).unwrap();
        let replacement = Values {
            enable: Some(1),
            server: Some("127.0.0.1:7001".into()),
            pac: None,
        };
        state.store.live = replacement.clone();
        state.reconcile(Some(8181)).unwrap();
        assert_eq!(state.store.live, replacement);
        assert_eq!(state.store.writes, 1);
        assert!(state.held.is_none() && state.store.saved.is_none());
        state.enable(8182).unwrap();
        state.store.live.pac = Some("https://example.invalid/changed.pac".into());
        let foreign = state.store.live.clone();
        state.restore().unwrap();
        assert_eq!(state.store.live, foreign);
    }

    #[test]
    fn proxy_rejects_conflicts_and_write_errors() {
        let mut state = setup();
        assert!(state.enable(0).is_err());
        assert!(state.enable(state.owner).is_err());
        state.store.live.pac = Some("file:///config.pac".into());
        assert!(state.enable(8181).is_err());
        state.store.live.pac = None;
        state.store.fail_backup = true;
        assert!(state.enable(8181).is_err());
        assert_eq!(state.store.writes, 0);
        state.store.fail_backup = false;
        state.store.fail_apply = true;
        assert!(state.enable(8181).is_err());
        assert_eq!(state.store.live, Values::default());
        assert!(state.held.is_none() && state.store.saved.is_none());
    }

    #[test]
    fn crash_snapshot_is_owner_scoped_and_compatible() {
        let mut state = setup();
        state.enable(8181).unwrap();
        let snap = state.store.saved.as_ref().unwrap();
        let expected = r#"{"OwnerPort":17930,"Original":{"Enabled":null,"Server":null,"AutoConfigUrl":null},"ManagedServer":"127.0.0.1:8181"}"#;
        assert_eq!(Backup::decode(expected).as_ref(), Some(snap));
        assert_eq!(Backup::decode(&snap.encode()).as_ref(), Some(snap));
        assert!(Backup::decode(&expected.replace("127.0.0.1", "other.invalid")).is_none());
        assert!(Backup::decode("{}").is_none());
        state.held = None;
        state.owner += 1;
        state.restore().unwrap();
        assert!(state.store.saved.is_some());
        assert!(state.enable(8182).is_err());
        state.owner -= 1;
        state.restore().unwrap();
        assert_eq!(state.store.live, Values::default());
        assert!(state.store.saved.is_none());
    }

    #[test]
    fn file_import_is_bounded_and_handles_bom() {
        assert_eq!(
            read_subscription(&b"\xef\xbb\xbfproxies: []"[..]).unwrap(),
            "proxies: []"
        );
        assert!(read_subscription(&[0xff][..]).is_err());
        assert!(read_subscription(std::io::repeat(0)).is_err());
    }
}

// winit posts an asynchronous destroy message when its event loop returns.
// Tray mode has no GUI loop. Complete pending destruction on the GUI thread
// before returning to the idle controller.
pub fn finish_window() {
    unsafe {
        let msg_id = RegisterWindowMessageW(w!("Winit::DestroyMsg"));
        if msg_id == 0 {
            return;
        }
        let mut msg: MSG = zeroed();
        while PeekMessageW(&mut msg, null_mut(), msg_id, msg_id, PM_REMOVE) != 0 {
            DispatchMessageW(&msg);
        }
    }
}
