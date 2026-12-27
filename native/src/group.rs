use super::*;
use std::collections::HashSet;
use std::sync::Arc;

struct Source {
    id: String,
    name: String,
    disabled: bool,
}

struct Node {
    id: String,
    name: String,
    source: usize,
    region: String,
    city: String,
    search: String,
}

// The visible subscription inventory is immutable within a revision. Store only
// public display fields and build the folded search strings once per revision.
struct Catalog {
    revision: String,
    sources: Vec<Source>,
    nodes: Vec<Node>,
    places: Vec<String>,
}

impl Catalog {
    fn new(data: &V) -> Self {
        let mut sources = Vec::new();
        let mut nodes = Vec::new();
        let mut places = Vec::new();
        let mut seen = HashSet::new();
        for s in arr(&data["sources"]) {
            let name = text(&s["name"]);
            for n in arr(&s["nodes"]) {
                let (title, city, region) =
                    (text(&n["name"]), text(&n["city"]), text(&n["region"]));
                for place in [region, city] {
                    if !place.is_empty() && seen.insert(place) {
                        places.push(place.to_owned());
                    }
                }
                nodes.push(Node {
                    id: text(&n["id"]).into(),
                    name: title.into(),
                    source: sources.len(),
                    region: region.into(),
                    city: city.into(),
                    search: format!("{name} {title} {region} {city}").to_lowercase(),
                });
            }
            sources.push(Source {
                id: text(&s["id"]).into(),
                name: name.into(),
                disabled: yes(&s["disabled"]),
            });
        }
        let first = ["日本", "美国", "凤凰城", "香港", "新加坡"];
        places.sort_by_key(|s| {
            first
                .iter()
                .position(|k| *k == s.as_str())
                .unwrap_or(first.len())
        });
        Self {
            revision: text(&data["revision"]).into(),
            sources,
            nodes,
            places,
        }
    }

    fn get(ui: &Ui, data: &V) -> Arc<Self> {
        let key = ui.id().with("smartclash-group-catalog");
        if let Some(cache) = ui.data(|d| d.get_temp::<Arc<Self>>(key)) {
            if cache.revision == text(&data["revision"]) {
                return cache;
            }
        }
        let cache = Arc::new(Self::new(data));
        ui.data_mut(|d| d.insert_temp(key, cache.clone()));
        cache
    }

    fn picks(&self, draft: &V) -> Vec<Pick> {
        let keys = |field: &str| arr(&draft[field]).iter().map(text).collect::<HashSet<_>>();
        let (allowed, places) = (keys("sources"), keys("regions"));
        let (included, excluded) = (keys("include"), keys("exclude"));
        let auto = yes(&draft["auto"]);
        self.nodes
            .iter()
            .map(|n| {
                let s = &self.sources[n.source];
                if s.disabled {
                    Pick::Disabled
                } else if excluded.contains(n.id.as_str()) {
                    Pick::Excluded
                } else if included.contains(n.id.as_str()) {
                    Pick::Included
                } else if auto
                    && (allowed.is_empty() || allowed.contains(s.id.as_str()))
                    && (places.is_empty()
                        || places.contains(n.region.as_str())
                        || places.contains(n.city.as_str()))
                {
                    Pick::Auto
                } else {
                    Pick::Off
                }
            })
            .collect()
    }

    fn set_auto(&self, draft: &mut V, enabled: bool) {
        if !enabled {
            // Freeze every active member, including the ones outside the current
            // search results. Future subscription additions cannot join this list.
            let picks = self.picks(draft);
            draft["include"] = V::Array(
                self.nodes
                    .iter()
                    .zip(picks)
                    .filter(|(_, pick)| pick.checked())
                    .map(|(node, _)| json!(node.id))
                    .collect(),
            );
            draft["exclude"] = json!([]);
        }
        draft["auto"] = json!(enabled);
    }
}

#[derive(Clone, Copy, PartialEq, Eq, Debug)]
enum Pick {
    Off,
    Auto,
    Included,
    Excluded,
    Disabled,
}

impl Pick {
    fn checked(self) -> bool {
        matches!(self, Self::Auto | Self::Included)
    }
}

fn set_member(draft: &mut V, key: &str, id: &str, wanted: bool) {
    if let Some(list) = draft[key].as_array_mut() {
        list.retain(|v| text(v) != id);
        if wanted {
            list.push(json!(id));
        }
    } else if wanted {
        draft[key] = json!([id]);
    }
}

fn chip(ui: &mut Ui, name: &str, picked: bool) -> Response {
    let (fg, bg, edge) = if picked {
        (
            LILAC,
            Color32::from_rgb(48, 43, 79),
            Color32::from_rgb(92, 78, 151),
        )
    } else {
        (TEXT, Color32::from_rgb(32, 35, 49), LINE)
    };
    ui.add(
        Button::new(RichText::new(short(name, 11)).size(12.5).color(fg))
            .fill(bg)
            .stroke(Stroke::new(1f32, edge))
            .corner_radius(7),
    )
    .on_hover_cursor(CursorIcon::PointingHand)
}

fn filters(ui: &mut Ui, catalog: &Catalog, draft: &mut V) {
    ui.scope(|ui| {
        ui.spacing_mut().item_spacing = vec2(6., 5.);
        ui.spacing_mut().button_padding = vec2(9., 3.);
        ui.spacing_mut().interact_size.y = 25.;
        ui.horizontal_wrapped(|ui| {
            label(ui, "来源", 12.5, MUTED);
            if chip(ui, "全部", arr(&draft["sources"]).is_empty()).clicked() {
                draft["sources"] = json!([]);
            }
            for s in &catalog.sources {
                let selected = arr(&draft["sources"]).iter().any(|v| text(v) == s.id);
                let title = if s.disabled {
                    format!("{} · 停用", short(&s.name, 6))
                } else {
                    s.name.clone()
                };
                if chip(ui, &title, selected).on_hover_text(&s.name).clicked() {
                    set_member(draft, "sources", &s.id, !selected);
                }
            }
            // Keep a deleted source filter discoverable and removable. Silently
            // clearing the last filter here would instead admit every source.
            let stale = arr(&draft["sources"])
                .iter()
                .any(|v| !catalog.sources.iter().any(|s| text(v) == s.id));
            if stale && chip(ui, "已移除来源 ×", true).clicked() {
                if let Some(sources) = draft["sources"].as_array_mut() {
                    sources.retain(|v| catalog.sources.iter().any(|s| text(v) == s.id));
                }
            }
        });
        ui.horizontal_wrapped(|ui| {
            label(ui, "地区或城市", 12.5, MUTED);
            if chip(ui, "全部", arr(&draft["regions"]).is_empty()).clicked() {
                draft["regions"] = json!([]);
            }
            let expanded_id = ui.id().with("expand-places");
            let expanded = ui.data(|d| d.get_temp::<bool>(expanded_id).unwrap_or(false));
            let selected: HashSet<_> = arr(&draft["regions"]).iter().map(text).collect();
            let mut change = None;
            let extra = selected
                .iter()
                .copied()
                .filter(|k| !catalog.places.iter().any(|s| s.as_str() == *k));
            for (i, place) in catalog
                .places
                .iter()
                .map(String::as_str)
                .chain(extra)
                .enumerate()
            {
                let picked = selected.contains(place);
                if i >= 9 && !picked && !expanded {
                    continue;
                }
                if chip(ui, place, picked).on_hover_text(place).clicked() {
                    change = Some((place.to_owned(), !picked));
                }
            }
            if catalog.places.len() > 9 {
                let action = if expanded {
                    "收起".to_owned()
                } else {
                    format!("更多 · {}", catalog.places.len() - 9)
                };
                if ui.link(action).clicked() {
                    ui.data_mut(|d| d.insert_temp(expanded_id, !expanded));
                }
            }
            if let Some((id, wanted)) = change {
                set_member(draft, "regions", &id, wanted);
            }
        });
    });
}

fn node_row(ui: &mut Ui, node: &Node, source: &Source, pick: Pick, auto: bool) -> bool {
    let enabled = pick != Pick::Disabled;
    let sense = if enabled {
        Sense::click()
    } else {
        Sense::hover()
    };
    let (row, response) = ui.allocate_exact_size(vec2(ui.available_width() - 9., 31.), sense);
    if !ui.is_rect_visible(row) {
        return false;
    }
    response.widget_info(|| {
        WidgetInfo::selected(WidgetType::Checkbox, enabled, pick.checked(), &node.name)
    });
    let p = ui.painter();
    let y = row.center().y;
    if enabled && (response.hovered() || response.has_focus()) {
        p.rect_filled(row, 6, LINE);
    }
    let box_rect = Rect::from_center_size(pos2(row.left() + 13., y), vec2(15., 15.));
    if pick.checked() {
        p.rect_filled(box_rect, 4, ACCENT);
        let c = box_rect.center();
        let line = Stroke::new(1.6f32, INK);
        p.line_segment([c + vec2(-4., 0.), c + vec2(-1., 3.)], line);
        p.line_segment([c + vec2(-1., 3.), c + vec2(4., -3.)], line);
    } else {
        p.rect_stroke(
            box_rect,
            4,
            Stroke::new(1f32, if enabled { MUTED } else { LINE }),
            StrokeKind::Inside,
        );
    }
    let place = if !node.city.is_empty() {
        &node.city
    } else {
        &node.region
    };
    let (detail, color): (&str, Color32) = match pick {
        Pick::Disabled => ("已停用", MUTED),
        Pick::Included if auto => ("手动加入", MINT),
        Pick::Excluded if auto => ("已排除", AMBER),
        _ => (place, MUTED),
    };
    let x = row.left() + 31.;
    let right = row.right() - 4.;
    let source_x = right - 173.;
    let clip = Rect::from_min_max(row.min, pos2(source_x - 8., row.bottom()));
    txt(
        &p.with_clip_rect(clip),
        x,
        y,
        &node.name,
        13.,
        if enabled { INK } else { MUTED },
    );
    txt(p, source_x, y, &short(&source.name, 8), 12., MUTED);
    p.text(
        pos2(right, y),
        Align2::RIGHT_CENTER,
        short(detail, 5),
        FontId::proportional(12.),
        color,
    );
    let response = response.on_hover_text(format!("{} · {} · {}", node.name, source.name, place));
    enabled && response.on_hover_cursor(CursorIcon::PointingHand).clicked()
}

fn node_list(ui: &mut Ui, cat: &Catalog, draft: &mut V, search: &mut String) -> usize {
    let auto = yes(&draft["auto"]);
    let only_id = ui.id().with(("chosen-nodes", text(&draft["id"])));
    let mut only = ui.data(|d| d.get_temp::<bool>(only_id).unwrap_or(false));
    let mut reset_scroll = false;
    ui.horizontal(|ui| {
        reset_scroll |= ui
            .add(
                TextEdit::singleline(search)
                    .hint_text("查找节点、来源或城市")
                    .desired_width(205.),
            )
            .changed();
        if chip(ui, "只看已选", only).clicked() {
            only = !only;
            ui.data_mut(|d| d.insert_temp(only_id, only));
            reset_scroll = true;
        }
        ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
            let can_clear =
                !arr(&draft["include"]).is_empty() || !arr(&draft["exclude"]).is_empty();
            let title = if auto {
                "清除手动例外"
            } else {
                "清空名单"
            };
            if ui
                .add_enabled(
                    can_clear,
                    Button::new(RichText::new(title).size(12.5)).frame(false),
                )
                .clicked()
            {
                draft["include"] = json!([]);
                draft["exclude"] = json!([]);
                only = false;
                ui.data_mut(|d| d.insert_temp(only_id, false));
                reset_scroll = true;
            }
        });
    });
    let query = search.trim().to_lowercase();
    let picks = cat.picks(draft);
    let mut count = picks.iter().filter(|p| p.checked()).count();
    let matches: Vec<_> = cat
        .nodes
        .iter()
        .enumerate()
        .filter(|(i, n)| {
            (!only || picks[*i].checked()) && (query.is_empty() || n.search.contains(&query))
        })
        .map(|(i, _)| i)
        .collect();
    if matches.is_empty() {
        label(
            ui,
            if only {
                "没有符合搜索条件的已选节点，点「只看已选」可返回全部。"
            } else {
                "没有匹配的节点。"
            },
            13.,
            MUTED,
        );
        return count;
    }
    ui.scope(|ui| {
        ui.spacing_mut().item_spacing.y = 1.;
        let mut area = ScrollArea::vertical()
            .id_salt(("pick-group-nodes", text(&draft["id"])))
            .max_height(161.)
            .auto_shrink([false, true]);
        if reset_scroll {
            area = area.vertical_scroll_offset(0.);
        }
        area.show_rows(ui, 31., matches.len(), |ui, visible| {
            for &i in &matches[visible] {
                let n = &cat.nodes[i];
                if node_row(ui, n, &cat.sources[n.source], picks[i], auto) {
                    let checked = !picks[i].checked();
                    set_member(draft, "include", &n.id, checked);
                    set_member(draft, "exclude", &n.id, !checked);
                    if checked {
                        count += 1;
                    } else {
                        count -= 1;
                    }
                }
            }
        });
    });
    count
}

fn apply_group(groups: &[V], mut draft: V, name: &str) -> Result<Vec<V>, &'static str> {
    let name = name.trim();
    let id = text(&draft["id"]);
    if name.is_empty() || name.chars().count() > 48 {
        return Err("请输入 1 至 48 个字的组名。");
    }
    if groups
        .iter()
        .any(|g| text(&g["name"]) == name && text(&g["id"]) != id)
    {
        return Err("这个组名已经使用，请换一个名称。");
    }
    let mut list = groups.to_vec();
    if id.is_empty() {
        let index = groups
            .iter()
            .position(|g| {
                yes(&g["auto"]) && arr(&g["sources"]).is_empty() && arr(&g["regions"]).is_empty()
            })
            .unwrap_or(groups.len());
        draft["name"] = json!(name);
        list.insert(index, draft);
    } else {
        let index = groups
            .iter()
            .position(|g| text(&g["id"]) == id)
            .ok_or("该组已移除，请关闭编辑窗口后重试。")?;
        draft["name"] = json!(name);
        list[index] = draft;
    }
    Ok(list)
}

impl Desk {
    pub(crate) fn edit_group(&mut self, ui: &mut Ui) -> usize {
        let cat = Catalog::get(ui, &self.d);
        ui.horizontal(|ui| {
            label(ui, "组名", 13., TEXT);
            ui.add(
                TextEdit::singleline(&mut self.name)
                    .desired_width(178.)
                    .char_limit(48)
                    .hint_text("如 日美混合"),
            );
            ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                ComboBox::from_id_salt("group-style")
                    .selected_text(named(text(&self.draft["style"]), &STYLES))
                    .width(115.)
                    .show_ui(ui, |ui| {
                        for (key, title) in STYLES {
                            if ui
                                .selectable_label(text(&self.draft["style"]) == key, title)
                                .clicked()
                            {
                                self.draft["style"] = json!(key);
                            }
                        }
                    });
                label(ui, "组内策略", 13., TEXT);
            });
        });
        ui.horizontal(|ui| {
            let auto = yes(&self.draft["auto"]);
            if switch(ui, auto) {
                cat.set_auto(&mut self.draft, !auto);
            }
            label(ui, "自动收录", 13., TEXT);
            ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                let mut ms = num(&self.draft["limit"]);
                if ui
                    .add_sized(
                        [115., 30.],
                        DragValue::new(&mut ms).range(1..=5000).suffix(" ms"),
                    )
                    .on_hover_text("组内节点全部超限或不可用时，尝试下一组。")
                    .changed()
                {
                    self.draft["limit"] = json!(ms);
                }
                label(ui, "延迟上限", 13., TEXT);
            });
        });
        if yes(&self.draft["auto"]) {
            label(
                ui,
                "来源和地区均可多选。勾选可额外加入节点，取消勾选会持续排除。",
                12.,
                MUTED,
            );
            filters(ui, &cat, &mut self.draft);
        } else {
            label(
                ui,
                "当前名单已固定。更新订阅时不会自动加入新节点。",
                12.,
                MUTED,
            );
        }
        ui.separator();
        node_list(ui, &cat, &mut self.draft, &mut self.search)
    }
    pub(crate) fn group_footer(&mut self, ui: &mut Ui, count: usize) {
        ui.separator();
        ui.horizontal(|ui| {
            let tone = if count == 0 { AMBER } else { MINT };
            label(ui, format!("已选 {count} 个节点"), 13.5, tone);
            ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                if btn(ui, "保存节点组", true) && !self.pending {
                    if count == 0 {
                        self.error = "请至少选择一个启用中的节点。".into();
                        return;
                    }
                    match apply_group(arr(&self.d["groups"]), self.draft.clone(), &self.name) {
                        Ok(list) => {
                            self.search.clear();
                            self.send(json!({"op": "groups", "groups": list}));
                        }
                        Err(reason) => self.error = reason.into(),
                    }
                }
            });
        });
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn catalog() -> Catalog {
        Catalog::new(&json!({
            "revision": "one",
            "sources": [
                {"id": "a", "name": "远山", "nodes": [
                    {"id": "a1", "name": "Tokyo", "region": "日本", "city": "东京"},
                    {"id": "a2", "name": "London", "region": "英国", "city": "伦敦"}
                ]},
                {"id": "b", "name": "潮汐", "nodes": [
                    {"id": "b1", "name": "Osaka", "region": "日本", "city": "大阪"},
                    {"id": "b2", "name": "Phoenix", "region": "美国", "city": "凤凰城"}
                ]},
                {"id": "c", "name": "停用", "disabled": true, "nodes": [
                    {"id": "c1", "name": "JP", "region": "日本"}
                ]}
            ]
        }))
    }

    #[test]
    fn mixed_countries_cities_sources_and_exceptions() {
        use Pick::*;
        let cat = catalog();
        let mut group = json!({"auto": true, "regions": ["日本", "凤凰城"]});
        assert_eq!(cat.picks(&group), [Auto, Off, Auto, Auto, Disabled]);
        group["sources"] = json!(["a"]);
        group["exclude"] = json!(["a1"]);
        group["include"] = json!(["b2", "c1"]);
        assert_eq!(cat.picks(&group), [Excluded, Off, Off, Included, Disabled]);
        assert!(cat.nodes[3].search.contains("phoenix"));
        assert!(cat.nodes[3].search.contains("潮汐"));
    }

    #[test]
    fn freeze_preserves_chosen_members_and_reenabling_keeps_exceptions() {
        use Pick::*;
        let cat = catalog();
        let mut group =
            json!({"auto": true, "regions": ["日本"], "exclude": ["b1"], "include": ["a2"]});
        cat.set_auto(&mut group, false);
        assert_eq!(group["include"], json!(["a1", "a2"]));
        assert_eq!(cat.picks(&group), [Included, Included, Off, Off, Disabled]);
        set_member(&mut group, "include", "a1", false);
        set_member(&mut group, "exclude", "a1", true);
        cat.set_auto(&mut group, true);
        assert_eq!(cat.picks(&group), [Excluded, Included, Auto, Off, Disabled]);
    }

    #[test]
    fn new_group_precedes_catch_all_and_edit_preserves_order() {
        let groups = vec![
            json!({"id": "jp", "name": "日本", "auto": true, "regions": ["日本"]}),
            json!({"id": "all", "name": "全部线路", "auto": true}),
        ];
        let draft = json!({"id": "", "auto": true, "regions": ["日本", "美国"]});
        let new = apply_group(&groups, draft.clone(), "  日美混合 ").unwrap();
        assert_eq!(new[1]["name"], "日美混合");
        assert_eq!(new[2], groups[1]);
        let edited = apply_group(&groups, groups[0].clone(), "日本优先").unwrap();
        assert_eq!(edited[0]["id"], "jp");
        assert_eq!(edited[0]["name"], "日本优先");
        assert!(apply_group(&groups, draft, "日本").is_err());
    }
}
