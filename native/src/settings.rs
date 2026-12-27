use super::*;
use std::collections::HashMap;
use std::sync::Arc;
use std::time::{SystemTime, UNIX_EPOCH};

const TARGETS: [(&str, &str); 4] = [
    ("cloudflare", "Cloudflare"),
    ("github", "GitHub"),
    ("microsoft", "Microsoft"),
    ("google", "Google"),
];

fn choice(ui: &mut Ui, key: &str, value: &mut V, options: &[(&str, &str)]) {
    ComboBox::from_id_salt(("preference", key))
        .width(140.)
        .selected_text(named(text(value), options))
        .show_ui(ui, |ui| {
            for &(id, caption) in options {
                if ui.selectable_label(text(value) == id, caption).clicked() {
                    *value = json!(id);
                }
            }
        });
}

fn number(ui: &mut Ui, value: &mut V, range: std::ops::RangeInclusive<i64>, unit: &str) {
    let mut current = num(value);
    let hint = format!(
        "点击输入，或拖动调整 · {} 至 {}",
        range.start(),
        range.end()
    );
    let field = DragValue::new(&mut current)
        .range(range)
        .speed(1.)
        .suffix(unit);
    if ui
        .add_sized([140., 31.], field)
        .on_hover_text(hint)
        .changed()
    {
        *value = json!(current);
    }
}

fn toggle(ui: &mut Ui, value: &mut V) {
    if switch(ui, yes(value)) {
        *value = json!(!yes(value));
    }
}

impl Desk {
    pub(crate) fn preferences(&mut self, ui: &mut Ui) {
        let dirty = self.settings != self.d["preferences"];
        let stale = dirty && self.settings_rev != text(&self.d["revision"]);
        let conflict = num(&self.settings["port"]) == i64::from(self.port);
        let can_save = dirty && !self.pending && !stale && !conflict && self.dialog == Panel::None;
        let mut save = false;
        ui.horizontal(|ui| {
            label(ui, "本机代理", 16., LILAC);
            ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                ui.add_enabled_ui(can_save, |ui| {
                    save = btn(ui, "保存设置", true);
                });
                if dirty && !self.pending {
                    if btn(
                        ui,
                        if stale {
                            "读取最新设置"
                        } else {
                            "撤销编辑"
                        },
                        false,
                    ) {
                        self.settings = self.d["preferences"].clone();
                        self.settings_rev = text(&self.d["revision"]).into();
                    }
                }
            });
        });
        if stale {
            label(
                ui,
                "配置已在其他窗口修改，请读取最新设置后重新编辑。",
                13.,
                AMBER,
            );
        }

        ui.add_enabled_ui(!self.pending, |ui| {
            let p = &mut self.settings;
            row(
                ui,
                "连接策略",
                "SSH、内网和 Tailscale 始终直连",
                |ui| choice(ui, "mode", &mut p["mode"], &MODES),
            );
            let port_hint = if conflict {
                "与本机网页端口冲突，请更换端口"
            } else {
                "127.0.0.1  ·  HTTP / SOCKS5 / UDP"
            };
            row(ui, "混合端口", port_hint, |ui| {
                number(ui, &mut p["port"], 1024..=65535, "")
            });
            row(
                ui,
                "直连超时",
                "直连优先时，等待多久再尝试代理",
                |ui| number(ui, &mut p["timeout"], 300..=15000, " ms"),
            );
            row(
                ui,
                "失败记忆",
                "到期后，下次访问重新尝试直连",
                |ui| number(ui, &mut p["ttl"], 1..=120, " 分钟"),
            );
            row(
                ui,
                "沿用站点出口",
                "10 分钟内优先使用上次成功的节点",
                |ui| toggle(ui, &mut p["sticky"]),
            );

            ui.add_space(10.);
            label(ui, "线路检查", 16., LILAC);
            row(
                ui,
                "测速目标",
                "各目标分开记录，切回可查看近期结果",
                |ui| choice(ui, "target", &mut p["target"], &TARGETS),
            );
            row(
                ui,
                "检查间隔",
                "代理运行时分批检查组内节点",
                |ui| number(ui, &mut p["interval"], 15..=3600, " 秒"),
            );
            row(
                ui,
                "连续确认次数",
                "连续超限才切换，连续达标后恢复",
                |ui| number(ui, &mut p["rounds"], 1..=5, " 次"),
            );
            row(
                ui,
                "自动更新订阅",
                "运行期间每 6 小时检查一次远程订阅",
                |ui| toggle(ui, &mut p["refresh"]),
            );
        });

        ui.add_space(8.);
        let rollback = yes(&self.d["rollback"]);
        let hint = if rollback {
            "同时恢复订阅、节点组和规则，保持代理开关不变"
        } else {
            "暂无可恢复的配置"
        };
        row(ui, "上一版配置", hint, |ui| {
            ui.add_enabled_ui(rollback && !dirty && !self.pending, |ui| {
                if btn(ui, "恢复上一版", false) {
                    self.confirm("恢复上次的订阅、节点组和设置？", json!({"op":"undo"}));
                }
            });
        });

        if can_save && (save || ui.input_mut(|i| i.consume_key(Modifiers::CTRL, Key::S))) {
            self.send(json!({"op":"settings","preferences":self.settings}));
        }
    }

    pub(crate) fn history(&mut self, ui: &mut Ui) {
        let events = arr(&self.d["events"]);
        let has_events = !events.is_empty();
        ui.horizontal_wrapped(|ui| {
            for (key, title, color) in [
                ("direct", "直连成功", MINT),
                ("proxied", "代理成功", LILAC),
                ("failed", "连接失败", AMBER),
            ] {
                ui.horizontal(|ui| {
                    ui.spacing_mut().item_spacing.x = 7.;
                    label(ui, title, 13., TEXT);
                    label(ui, num(&self.d[key]).to_string(), 19., color);
                });
                ui.add_space(10.);
            }
        });
        ui.add_space(4.);
        let filter_id = ui.id().with("only-failures");
        let mut failures = ui.data(|d| d.get_temp::<bool>(filter_id)).unwrap_or(false);
        let mut clear = false;
        ui.horizontal(|ui| {
            let width = (ui.available_width() - 300.).clamp(150., 340.);
            ui.add_sized(
                [width, 32.],
                TextEdit::singleline(&mut self.search).hint_text("搜索站点、节点或原因"),
            );
            if btn(ui, "仅看异常", failures) {
                failures = !failures;
                ui.data_mut(|d| d.insert_temp(filter_id, failures));
            }
            ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                ui.add_enabled_ui(has_events && !self.pending, |ui| {
                    clear = btn(ui, "清空记录与记忆", false);
                });
            });
        });
        ui.separator();
        if clear {
            self.confirm("清空连接记录、计数和站点记忆？", json!({"op":"clear"}));
            return;
        }
        if !has_events {
            ui.add_space(20.);
            label(ui, "暂无连接记录", 16., INK);
            label(ui, "连接和诊断事件只保存在内存中。", 13., MUTED);
            return;
        }

        let names = node_names(ui, &self.d);
        let now = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .unwrap_or_default()
            .as_secs() as i64;
        let query = self.search.trim().to_lowercase();
        let mut shown = 0;
        for event in events.iter().rev() {
            let ok = yes(&event["ok"]);
            if failures && ok {
                continue;
            }
            let site = text(&event["site"]);
            let reason = text(&event["reason"]);
            let node = text(&event["node"]);
            let route = if site.is_empty() {
                "系统事件"
            } else if node.is_empty() {
                "直连"
            } else {
                names
                    .get(node)
                    .map(String::as_str)
                    .unwrap_or("已移除的节点")
            };
            let title = if site.is_empty() { "SmartClash" } else { site };
            if !query.is_empty()
                && ![title, reason, route]
                    .iter()
                    .any(|s| s.to_lowercase().contains(&query))
            {
                continue;
            }
            shown += 1;
            let (rect, _) = ui.allocate_exact_size(vec2(ui.available_width(), 51.), Sense::hover());
            if !ui.is_rect_visible(rect) {
                continue;
            }

            let color = if ok { MINT } else { AMBER };
            let p = ui.painter();
            p.circle_filled(pos2(rect.left() + 4., rect.center().y), 3.2, color);
            let time = elapsed(now.saturating_sub(num(&event["at"])));
            txt(p, rect.left() + 16., rect.center().y, &time, 12., MUTED);
            p.hline(rect.x_range(), rect.bottom() + 3., Stroke::new(1f32, LINE));

            let right = (rect.width() * 0.32).clamp(140., 280.);
            let left_col =
                Rect::from_min_max(rect.min + vec2(102., 4.), rect.max - vec2(right + 14., 0.));
            let right_col =
                Rect::from_min_max(pos2(rect.right() - right, rect.top() + 4.), rect.max);
            let mut detail = ui.new_child(
                UiBuilder::new()
                    .max_rect(left_col)
                    .layout(Layout::top_down(Align::Min)),
            );
            detail.spacing_mut().item_spacing.y = 1.;
            clipped(&mut detail, title, 14., INK);
            clipped(&mut detail, reason, 12., if ok { MUTED } else { AMBER });
            let mut target = ui.new_child(
                UiBuilder::new()
                    .max_rect(right_col)
                    .layout(Layout::top_down(Align::Max)),
            );
            target.spacing_mut().item_spacing.y = 1.;
            clipped(&mut target, route, 13., TEXT);
            let ms = num(&event["ms"]);
            if ms > 0 {
                label(&mut target, format!("{ms} ms"), 12., color);
            }
        }
        if shown == 0 {
            ui.add_space(15.);
            label(ui, "没有符合条件的记录", 14., MUTED);
        }
    }
}

fn clipped(ui: &mut Ui, content: &str, size: f32, color: Color32) {
    ui.add(Label::new(RichText::new(content).size(size).color(color)).truncate())
        .on_hover_text(content);
}

fn elapsed(seconds: i64) -> String {
    match seconds {
        ..=4 => "刚刚".into(),
        5..=59 => format!("{seconds} 秒前"),
        60..=3599 => format!("{} 分钟前", seconds / 60),
        3600..=86399 => format!("{} 小时前", seconds / 3600),
        _ => format!("{} 天前", seconds / 86400),
    }
}

// Node IDs in events are stable. Rebuild this lookup only on a configuration
// change, never during a repaint or a routine health update.
type Names = Arc<HashMap<String, String>>;

fn node_names(ui: &Ui, data: &V) -> Names {
    let id = ui.id().with("history-node-names");
    let revision = text(&data["revision"]);
    if let Some((cached, names)) = ui.data(|d| d.get_temp::<(String, Names)>(id)) {
        if cached == revision {
            return names;
        }
    }
    let names = Arc::new(
        arr(&data["sources"])
            .iter()
            .flat_map(|source| arr(&source["nodes"]))
            .map(|node| (text(&node["id"]).to_owned(), text(&node["name"]).to_owned()))
            .collect::<HashMap<_, _>>(),
    );
    ui.data_mut(|d| d.insert_temp(id, (revision.to_owned(), names.clone())));
    names
}
