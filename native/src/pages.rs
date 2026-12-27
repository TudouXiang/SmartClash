use super::*;
use std::collections::HashMap;
pub(super) fn build_index(d: &V) -> HashMap<String, (usize, usize)> {
    let mut index = HashMap::new();
    for (i, s) in arr(&d["sources"]).iter().enumerate() {
        for (j, node) in arr(&s["nodes"]).iter().enumerate() {
            index.insert(text(&node["id"]).to_owned(), (i, j));
        }
    }
    index
}
fn lookup(d: &V, (i, j): (usize, usize)) -> (&V, &str) {
    let s = &d["sources"][i];
    (&s["nodes"][j], text(&s["name"]))
}
fn layout_title(ui: &mut Ui, title: &str, hint: &str) {
    label(ui, title, 24., INK);
    label(ui, hint, 13., MUTED);
    ui.add_space(10.);
}
fn input(ui: &mut Ui, s: &mut String, hint: &str) {
    ui.add(
        TextEdit::singleline(s)
            .hint_text(hint)
            .margin(Margin::symmetric(10, 8))
            .desired_width(f32::INFINITY),
    );
}
fn toggle_member(ids: &mut V, id: &str) {
    let mut v = arr(ids).to_vec();
    if let Some(i) = v.iter().position(|x| x == id) {
        v.remove(i);
    } else {
        v.push(json!(id));
    }
    *ids = V::Array(v);
}
impl Desk {
    pub(crate) fn overview(&mut self, ui: &mut Ui) {
        let active = yes(&self.d["running"]);
        let (r, _) = ui.allocate_exact_size(vec2(ui.available_width(), 213.), Sense::hover());
        let art = Rect::from_min_max(
            pos2(r.right() - (r.width() * 0.72).min(590.), r.top()),
            r.max,
        );
        landscape::draw(
            ui.painter(),
            art,
            (self.start.elapsed().as_secs_f32() / 6.).fract(),
            active,
        );
        if active && ui.ctx().input(|i| i.focused) {
            ui.ctx().request_repaint_after(Duration::from_millis(45));
        }
        let p = ui.painter();
        let x = r.left() + 2.;
        p.circle_filled(
            pos2(x + 4., r.top() + 30.),
            4.,
            if active { MINT } else { MUTED },
        );
        txt(
            p,
            x + 18.,
            r.top() + 30.,
            if active {
                "本机代理运行中"
            } else if yes(&self.d["enabled"]) {
                "正在恢复代理"
            } else {
                "本机代理已关闭"
            },
            13.,
            if active { MINT } else { TEXT },
        );
        txt(
            p,
            x,
            r.top() + 78.,
            named(text(&self.d["preferences"]["mode"]), &MODES),
            33.,
            INK,
        );
        let has = !arr(&self.d["sources"]).is_empty();
        let detail = if !has {
            "导入订阅，选出你的首选和备用线路。"
        } else if !yes(&self.d["core"]) {
            "未找到 Mihomo，请检查内核路径。"
        } else {
            match text(&self.d["preferences"]["mode"]) {
                "direct" => "仅使用本机的正常网络路径。",
                "proxy" => "内网和管理目标保留直连。",
                _ => "直连失败时，按组自动选择可用线路。",
            }
        };
        txt(p, x, r.top() + 120., detail, 13., TEXT);
        ui.scope_builder(
            UiBuilder::new().max_rect(Rect::from_min_size(
                pos2(x, r.top() + 148.),
                vec2(344., 40.),
            )),
            |ui| {
                ui.horizontal(|ui| {
                    if has || text(&self.d["preferences"]["mode"]) == "direct" {
                        if btn(
                            ui,
                            if yes(&self.d["enabled"]) {
                                "  关闭代理  "
                            } else {
                                "  启动代理  "
                            },
                            true,
                        ) {
                            self.send(json!({"op":"switch","enable":!yes(&self.d["enabled"])}));
                        }
                        if btn(ui, "管理节点", false) {
                            self.goto(1)
                        }
                    } else {
                        if btn(ui, "  ＋  导入订阅  ", true) {
                            self.import()
                        }
                        if btn(ui, "代理设置", false) {
                            self.goto(5)
                        }
                    }
                });
            },
        );
        ui.separator();
        ui.add_space(6.);
        let (r, _) = ui.allocate_exact_size(vec2(ui.available_width(), 58.), Sense::hover());
        let counts = [
            ("直连成功", num(&self.d["direct"]), MINT),
            ("代理成功", num(&self.d["proxied"]), LILAC),
            ("节点组", arr(&self.d["groups"]).len() as i64, INK),
            (
                "可选节点",
                arr(&self.d["sources"])
                    .iter()
                    .filter(|s| !yes(&s["disabled"]))
                    .map(|s| arr(&s["nodes"]).len() as i64)
                    .sum(),
                INK,
            ),
        ];
        for (i, (k, v, c)) in counts.iter().enumerate() {
            let x = r.left() + r.width() * i as f32 / 4.;
            txt(ui.painter(), x + 4., r.top() + 9., k, 12.5, MUTED);
            txt(ui.painter(), x + 4., r.top() + 41., &v.to_string(), 23., *c);
        }
        ui.add_space(6.);
        ui.separator();
        ui.add_space(9.);
        ui.horizontal(|ui| {
            label(ui, "连接方式", 16., INK);
            ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                let core = yes(&self.d["core"]);
                label(
                    ui,
                    if core {
                        "Mihomo 已就绪"
                    } else {
                        "未找到 Mihomo"
                    },
                    12.5,
                    if core { MINT } else { AMBER },
                );
            });
        });
        let addr = format!("127.0.0.1:{}", num(&self.d["preferences"]["port"]));
        row(ui, "本地代理", "HTTP  /  SOCKS5", |ui| {
            if btn(ui, "复制", false) {
                ui.ctx().copy_text(addr.clone());
                self.toast("已复制代理地址");
            }
            ui.label(RichText::new(&addr).monospace().color(TEXT));
        });
        row(
            ui,
            "Windows 系统代理",
            "仅影响跟随系统设置的应用",
            |ui| {
                if switch(ui, self.lease.active()) {
                    self.proxy()
                }
            },
        );
        let id = text(&self.d["chosen"]["node"]);
        let g = arr(&self.d["groups"])
            .iter()
            .find(|g| g["id"] == self.d["chosen"]["group"]);
        let name = self
            .index
            .get(id)
            .map(|ij| short(text(&lookup(&self.d, *ij).0["name"]), 25))
            .unwrap_or_else(|| "还没有候选节点".into());
        let title = g
            .map(|g| format!("{}   /   {}", short(text(&g["name"]), 12), name))
            .unwrap_or(name);
        if text(&self.d["preferences"]["mode"]) != "direct" {
            row(
                ui,
                "默认候选线路",
                if has {
                    text(&self.d["chosen"]["why"])
                } else {
                    "可混选多个订阅和地区"
                },
                |ui| {
                    label(ui, &title, 13., LILAC);
                },
            );
        }
    }
    pub(crate) fn groups(&mut self, ui: &mut Ui) {
        if arr(&self.d["sources"]).is_empty() {
            layout_title(ui, "节点组", "多个机场的节点可以放在同一组里。");
            if btn(ui, "导入第一份订阅", true) {
                self.import()
            }
            return;
        }
        let mut groups = arr(&self.d["groups"]).to_vec();
        ui.horizontal(|ui| {
            label(ui, "优先顺序", 16., INK);
            ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                if btn(ui, "＋ 新建组", true) {
                    self.group_dialog(None)
                }
            });
        });
        ui.horizontal_wrapped(|ui| {
            for (i, g) in groups.iter().enumerate() {
                let id = text(&g["id"]);
                if btn(
                    ui,
                    &format!("{:02}   {}", i + 1, short(text(&g["name"]), 18)),
                    id == self.selected,
                ) {
                    self.selected = id.into();
                    self.search.clear();
                }
            }
        });
        let Some(i) = groups.iter().position(|g| g["id"] == self.selected) else {
            return;
        };
        let g = groups[i].clone();
        ui.add_space(6.);
        ui.separator();
        ui.horizontal(|ui| {
            label(
                ui,
                format!(
                    "{} ms  ·  {}",
                    num(&g["limit"]),
                    named(text(&g["style"]), &STYLES)
                ),
                13.,
                TEXT,
            );
            ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                if btn(ui, "编辑", false) {
                    self.group_dialog(Some(g.clone()))
                }
                if i + 1 < groups.len() && btn(ui, "后移", false) {
                    groups.swap(i, i + 1);
                    self.send(json!({"op":"groups","groups":groups}));
                }
                if i > 0 && btn(ui, "前移", false) {
                    groups.swap(i, i - 1);
                    self.send(json!({"op":"groups","groups":groups}));
                }
                if btn(
                    ui,
                    if yes(&self.d["testing"]) {
                        "停止测速"
                    } else {
                        "组内测速"
                    },
                    false,
                ) {
                    self.send(if yes(&self.d["testing"]) {
                        json!({"op":"stopTest"})
                    } else {
                        json!({"op":"test","id":self.selected})
                    })
                }
            });
        });
        input(ui, &mut self.search, "搜索名称、来源、城市或协议");
        let mut job = None;
        if self.filter.0 != self.selected || self.filter.1 != self.search {
            let query = self.search.trim().to_lowercase();
            let matches = arr(&self.d["members"][&self.selected])
                .iter()
                .filter_map(|id| self.index.get(text(id)).copied())
                .filter(|ij| {
                    let (n, s) = lookup(&self.d, *ij);
                    query.is_empty()
                        || [
                            text(&n["name"]),
                            s,
                            text(&n["region"]),
                            text(&n["city"]),
                            text(&n["type"]),
                        ]
                        .iter()
                        .any(|v| v.to_lowercase().contains(&query))
                })
                .collect::<Vec<_>>();
            self.filter = (self.selected.clone(), self.search.clone(), matches);
        }
        let filtered = &self.filter.2;

        label(
            ui,
            format!(
                "{} 个节点    ·    {} 个达标",
                filtered.len(),
                num(&self.d["good"][&self.selected])
            ),
            12.,
            MUTED,
        );
        let now = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .unwrap_or_default()
            .as_secs() as i64;
        ScrollArea::vertical()
            .id_salt(("nodes", &self.selected))
            .max_height((ui.available_height() - 28.).max(240.))
            .show_rows(ui, 57., filtered.len(), |ui, range| {
                for i in range {
                    let (n, s) = lookup(&self.d, filtered[i]);
                    let id = text(&n["id"]);
                    let h = &self.d["samples"][id];
                    let avoid = num(&h["avoid"]) > now;
                    let pin = self.d["pinned"] == id;
                    let ms = num(&h["ms"]);
                    let state = if avoid {
                        "暂避中".into()
                    } else if num(&h["at"]) > 0
                        && now - num(&h["at"])
                            > (num(&self.d["preferences"]["interval"]) * 6).max(180)
                    {
                        "待复测".into()
                    } else if num(&h["fails"]) > 0 {
                        h["failure"].as_str().unwrap_or("测速失败").to_owned()
                    } else if ms < 1 {
                        "待测".into()
                    } else {
                        format!("{ms} ms")
                    };
                    ui.push_id(id, |ui| {
                        ui.horizontal(|ui| {
                            ui.vertical(|ui| {
                                ui.spacing_mut().item_spacing.y = 1.;
                                label(
                                    ui,
                                    short(text(&n["name"]), 24),
                                    14.5,
                                    if self.d["chosen"]["node"] == id {
                                        LILAC
                                    } else {
                                        INK
                                    },
                                );
                                label(
                                    ui,
                                    format!(
                                        "{}   /   {}   {}{}",
                                        short(s, 12),
                                        text(&n["city"]),
                                        text(&n["type"]).to_uppercase(),
                                        if yes(&n["udp"]) { "  UDP" } else { "" }
                                    ),
                                    12.,
                                    MUTED,
                                );
                            });
                            ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                                if btn(ui, if avoid { "取消暂避" } else { "暂避" }, false) {
                                    job = Some(
                                        json!({"op":"avoid","id":id,"minutes":if avoid{0}else{30}}),
                                    );
                                }
                                if btn(ui, if pin { "取消优先" } else { "优先" }, pin) {
                                    job = Some(
                                        json!({"op":"pin","id":id,"minutes":if pin{0}else{30}}),
                                    );
                                }
                                if ui
                                    .link(&state)
                                    .on_hover_ui(|ui| {
                                        if let Some(ms) = h["median"].as_i64() {
                                            ui.label(format!(
                                                "中位数 {ms} ms · 成功 {}/{}",
                                                num(&h["success"]),
                                                num(&h["samples"])
                                            ));
                                        }
                                        ui.label("单独测速");
                                    })
                                    .clicked()
                                {
                                    job = Some(json!({"op":"test","id":id}))
                                }
                            });
                        });
                        ui.separator();
                    });
                }
            });
        if let Some(body) = job {
            self.send(body)
        }
    }
    fn group_dialog(&mut self, g: Option<V>) {
        self.open(
            Panel::Group,
            if g.is_some() {
                "编辑节点组"
            } else {
                "新建节点组"
            },
        );
        self.draft=g.unwrap_or_else(||json!({"id":"","name":"","style":"balance","auto":true,"limit":180,"sources":[],"regions":[],"include":[],"exclude":[]}));
        self.name = text(&self.draft["name"]).to_string();
        self.search.clear();
    }
    pub(crate) fn sources(&mut self, ui: &mut Ui) {
        layout_title(ui, "管理订阅", "支持多个来源，更新前可以先核对节点变化。");
        ui.horizontal(|ui| {
            if btn(ui, "＋ 导入订阅", true) {
                self.import()
            }
            if yes(&self.d["rollback"]) && btn(ui, "恢复上个版本", false) {
                self.confirm("恢复上一份配置？", json!({"op":"undo"}))
            }
        });
        ui.add_space(12.);
        for i in 0..arr(&self.d["sources"]).len() {
            let item = &self.d["sources"][i];
            let name = text(&item["name"]).to_string();
            let remote = yes(&item["remote"]);
            let id = item["id"].clone();
            let disabled = yes(&item["disabled"]);
            let mut caption = format!(
                "{} 个节点    ·    {}",
                arr(&item["nodes"]).len(),
                if yes(&item["remote"]) {
                    "远程订阅"
                } else {
                    "本地导入"
                }
            );
            let q = &item["quota"];
            if num(&q["total"]) > 0 {
                caption.push_str(&format!(
                    "    已用 {:.1} / {:.1} GB",
                    num(&q["used"]) as f64 / 1073741824.,
                    num(&q["total"]) as f64 / 1073741824.
                ));
            }
            row(ui, &short(&name, 23), &caption, |ui| {
                if switch(ui, !disabled) {
                    self.send(json!({"op":"source","id":id,"enable":disabled}))
                }
                if btn(ui, "移除", false) {
                    self.confirm("移除订阅并清理旧备份？", json!({"op":"remove","id":id}))
                }
                if btn(ui, "重命名", false) {
                    self.open(Panel::Rename, "修改来源名称");
                    self.draft = id.clone();
                    self.name = name;
                }
                if remote && btn(ui, "更新", false) {
                    self.open(Panel::Import, "正在检查订阅");
                    self.send(json!({"op":"preview","id":id}))
                }
            });
        }
    }
    pub(crate) fn rules(&mut self, ui: &mut Ui) {
        layout_title(
            ui,
            "按站点选线",
            "仅在需要代理时使用指定的节点组。子域名会优先匹配更具体的规则。",
        );
        if btn(ui, "＋ 新增规则", true) {
            self.open(Panel::Rule, "新增规则");
            self.draft = json!({"groups":[],"site":""});
        }
        ui.add_space(10.);
        let list = arr(&self.d["rules"]).to_vec();
        for (i, r) in list.iter().enumerate() {
            let route = arr(&r["groups"])
                .iter()
                .filter_map(|id| {
                    arr(&self.d["groups"])
                        .iter()
                        .find(|g| g["id"] == *id)
                        .map(|g| text(&g["name"]))
                })
                .collect::<Vec<_>>()
                .join("  →  ");
            row(ui, text(&r["site"]), &route, |ui| {
                if btn(ui, "编辑", false) {
                    self.open(Panel::Rule, "编辑规则");
                    self.draft = r.clone();
                    self.name = text(&r["site"]).into();
                }
                if btn(ui, "移除", false) {
                    let mut edited = list.clone();
                    edited.remove(i);
                    self.confirm("移除站点规则？", json!({"op":"rules","rules":edited}))
                }
            });
        }
    }
    fn open(&mut self, dialog: Panel, title: &str) {
        self.dialog = dialog;
        self.error.clear();
        self.name.clear();
        self.title = title.into();
        self.revision = text(&self.d["revision"]).into();
        self.raw.clear();
    }
    pub(crate) fn import(&mut self) {
        self.open(Panel::Import, "导入订阅");
    }
    pub(crate) fn confirm(&mut self, title: &str, body: V) {
        self.open(Panel::Confirm, title);
        self.draft = body;
    }
    fn dismiss(&mut self) {
        if self.pending {
            return;
        }
        if matches!(self.dialog, Panel::Preview | Panel::Import)
            && self.draft["ticket"].is_string()
            && self.revision == text(&self.d["revision"])
        {
            self.send(json!({"op":"cancel","ticket":self.draft["ticket"]}));
        }
        self.dialog = Panel::None;
        self.raw.clear();
        self.draft = V::Null;
        self.error.clear();
    }
    pub(crate) fn popup(&mut self, ctx: &Context) {
        if self.dialog == Panel::None {
            return;
        }
        let modal=Modal::new("editor".into()).area(Modal::default_area("editor".into()).default_size(vec2(560.,ctx.screen_rect().height()-56.))).frame(Frame::new().fill(SIDE).stroke(Stroke::new(1f32,LINE)).corner_radius(16).inner_margin(24)).backdrop_color(Color32::from_black_alpha(146)).show(ctx,|ui|{
   ui.set_width(510.);ui.set_max_height(ctx.screen_rect().height()-84.);
   ui.horizontal(|ui|{
    label(ui,if self.dialog==Panel::Preview{"确认导入"}else{&self.title},19.,INK);
    ui.with_layout(Layout::right_to_left(Align::Center),|ui|{if btn(ui,"取消",false){self.dismiss()};});
   });
   ui.add_space(6.);
   if !self.error.is_empty(){label(ui,&self.error,13.,AMBER);}
   if self.revision!=text(&self.d["revision"]){label(ui,"配置已在另一端更新，请重新打开编辑器。",13.,AMBER);}
   if self.pending{ui.horizontal(|ui|{ui.spinner();label(ui,"正在处理，请稍候…",13.,LILAC);});}
   let mut picked_count=0;
   ScrollArea::vertical().id_salt("dialogbody").max_height((ctx.screen_rect().height()-245.).max(270.)).show(ui,|ui|{
    ui.add_enabled_ui(!self.pending,|ui|match self.dialog{
     Panel::Import=>{
      label(ui,"每行一条 HTTPS 链接，也可以粘贴节点或拖入本地文件。",13.,TEXT);
      input(ui,&mut self.name,"来源名称（仅单条生效，多条按域名区分）");
      ui.add(TextEdit::multiline(&mut self.raw).hint_text("粘贴订阅链接、节点或配置内容").margin(12).desired_rows(5).desired_width(f32::INFINITY));
      if let Some(path)=ctx.input(|i|i.raw.dropped_files.first().and_then(|x|x.path.clone())){if path.metadata().map(|x|x.len()<=4<<20).unwrap_or(false){if let Ok(s)=std::fs::read_to_string(path){self.raw=s;}}}
      ui.horizontal(|ui|{
       if btn(ui,"选择文件",false){if let Some(s)=windows::choose_file(){self.raw=s;}}
       label(ui,if self.raw.is_empty(){"支持拖放文件".into()}else{format!("已输入 {} 行",self.raw.lines().count())},12.,MUTED);
       ui.with_layout(Layout::right_to_left(Align::Center),|ui|{
        if btn(ui,"预览节点",true){if self.raw.trim().is_empty(){self.error="请先粘贴订阅或选择文件".into()}else{self.send(json!({"op":"preview","data":self.raw,"name":self.name.trim()}))}}
       });
      });
     }
     Panel::Preview=>{
      let partial=!arr(&self.draft["failures"]).is_empty();
      if partial{
       for i in arr(&self.draft["failures"]){
        label(ui,format!("第 {} 行 · {}",num(&i["line"]),text(&i["reason"])),13.,AMBER);
       }
       if btn(ui,"返回修改链接",false){self.dialog=Panel::Import;}
       ui.add_space(6.);
      }
      for (i,s) in arr(&self.draft["sources"]).iter().enumerate(){
       label(ui,format!("{}   ·   {} 个节点",text(&s["name"]),num(&s["count"])),16.,INK);
       let summary=s["regions"].as_object().map(|m|m.iter().map(|(k,v)|format!("{k} {v}")).collect::<Vec<_>>().join("    ")).unwrap_or_default();
       label(ui,summary,13.,MUTED);label(ui,format!("新增 {}    移除 {}",num(&s["added"]),num(&s["removed"])),13.,TEXT);
       let names=arr(&s["names"]);
       if !names.is_empty(){
        CollapsingHeader::new("查看节点名称").id_salt(("feed",i)).show(ui,|ui|{
         ScrollArea::vertical().max_height(154.).id_salt(("feednames",i)).show_rows(ui,20.,names.len(),|ui,range|{
          for n in &names[range]{ui.add_sized([ui.available_width(),20.],Label::new(RichText::new(text(n)).size(13.5).color(TEXT)).truncate()).on_hover_text(text(n));}
         });
        });
       }
       ui.separator();
      }
      for g in arr(&self.draft["empty"]){label(ui,format!("更新后「{}」将没有节点",text(g)),13.,AMBER);}
      if btn(ui,if partial{"只导入可用订阅"}else{"确认保存"},true){self.send(json!({"op":"apply","ticket":self.draft["ticket"]}))}
     }
     Panel::Group=>{
      picked_count=self.edit_group(ui);
      if !text(&self.draft["id"]).is_empty()&&btn(ui,"删除此组",false){
       let groups=arr(&self.d["groups"]).iter().filter(|g|g["id"]!=self.draft["id"]).collect::<Vec<_>>();
       self.confirm("确认删除此节点组？",json!({"op":"groups","groups":groups}));
      }
     }
     Panel::Rule=>{
      input(ui,&mut self.name,"例如 github.com");
      label(ui,"按优先顺序点选组，再点一次即可移除。",13.,TEXT);
      ui.horizontal_wrapped(|ui|{for g in arr(&self.d["groups"]){
       let active=arr(&self.draft["groups"]).iter().position(|x|x==&g["id"]);
       let name=if let Some(i)=active{format!("{}  {}",i+1,text(&g["name"]))}else{text(&g["name"]).into()};
       if btn(ui,&name,active.is_some()){toggle_member(&mut self.draft["groups"],text(&g["id"]));}
      }});
      if btn(ui,"保存规则",true){
       let mut rules=arr(&self.d["rules"]).iter().filter(|r|r["site"]!=self.draft["site"]).cloned().collect::<Vec<_>>();
       rules.push(json!({"site":self.name.trim().to_lowercase(),"groups":self.draft["groups"]}));
       self.send(json!({"op":"rules","rules":rules}));
      }
     }
     Panel::Rename=>{input(ui,&mut self.name,"名称");if btn(ui,"保存",true){self.send(json!({"op":"rename","id":self.draft,"name":self.name.trim()}))}}
     Panel::Confirm=>{if btn(ui,"确认",true){self.send(self.draft.clone())}}
     Panel::None=>{}
    });
   });
   if self.dialog==Panel::Group {self.group_footer(ui,picked_count);}
  });
        if modal.should_close() && self.dialog != Panel::None {
            self.dismiss();
        }
    }
}
