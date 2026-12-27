use eframe::egui::*;
pub const BG: Color32 = Color32::from_rgb(18, 20, 29);
pub const SIDE: Color32 = Color32::from_rgb(24, 26, 37);
pub const INK: Color32 = Color32::from_rgb(238, 240, 253);
pub const TEXT: Color32 = Color32::from_rgb(191, 198, 222);
pub const LINE: Color32 = Color32::from_rgb(45, 48, 63);
pub const MUTED: Color32 = Color32::from_rgb(145, 151, 177);
pub const MINT: Color32 = Color32::from_rgb(103, 221, 192);
pub const LILAC: Color32 = Color32::from_rgb(182, 166, 255);
pub const AMBER: Color32 = Color32::from_rgb(250, 181, 127);
pub const ACCENT: Color32 = Color32::from_rgb(115, 94, 220);
pub fn fonts(ctx: &Context) {
    let mut fonts = FontDefinitions::default();
    for file in ["msyh.ttc", "simhei.ttf", "simsun.ttc"] {
        if let Ok(bytes) = std::fs::read(
            std::path::PathBuf::from(
                std::env::var_os("WINDIR").unwrap_or_else(|| "C:\\Windows".into()),
            )
            .join("Fonts")
            .join(file),
        ) {
            fonts
                .font_data
                .insert("CJK".into(), FontData::from_owned(bytes).into());
            for family in [FontFamily::Proportional, FontFamily::Monospace] {
                fonts.families.get_mut(&family).unwrap().push("CJK".into());
            }
            break;
        }
    }
    ctx.set_fonts(fonts);
    let mut s = (*ctx.style()).clone();
    s.visuals = Visuals::dark();
    s.visuals.panel_fill = BG;
    s.visuals.window_fill = SIDE;
    s.visuals.window_stroke = Stroke::new(1f32, LINE);
    s.visuals.window_corner_radius = 14.into();
    s.visuals.extreme_bg_color = Color32::from_rgb(15, 17, 25);
    s.visuals.widgets.noninteractive.bg_stroke.color = LINE;
    s.visuals.override_text_color = Some(TEXT);
    s.visuals.selection.bg_fill = Color32::from_rgb(64, 55, 113);
    s.visuals.selection.stroke = Stroke::new(1.5f32, LILAC);
    s.visuals.hyperlink_color = LILAC;
    s.visuals.widgets.inactive.weak_bg_fill = Color32::from_rgb(37, 40, 55);
    s.visuals.widgets.hovered.weak_bg_fill = Color32::from_rgb(51, 54, 74);
    s.visuals.widgets.active.weak_bg_fill = ACCENT;
    s.spacing.item_spacing = vec2(9., 8.);
    s.spacing.interact_size.y = 30.;
    s.spacing.button_padding = vec2(11., 5.);
    s.spacing.combo_width = 116.;
    s.spacing.slider_width = 138.;
    for style in [TextStyle::Button, TextStyle::Body] {
        s.text_styles.insert(style, FontId::proportional(14.));
    }
    ctx.set_style(s);
}
pub fn label(ui: &mut Ui, s: impl Into<String>, size: f32, col: Color32) {
    ui.label(RichText::new(s).size(size).color(col));
}
pub fn txt(p: &Painter, x: f32, y: f32, s: &str, size: f32, c: Color32) {
    p.text(
        pos2(x, y),
        Align2::LEFT_CENTER,
        s,
        FontId::proportional(size),
        c,
    );
}
pub fn btn(ui: &mut Ui, s: &str, on: bool) -> bool {
    let r = ui
        .add(
            Button::new(
                RichText::new(s)
                    .size(13.5)
                    .color(if on { INK } else { TEXT }),
            )
            .min_size(vec2(52., 32.))
            .corner_radius(8)
            .fill(if on {
                ACCENT
            } else {
                Color32::from_rgb(38, 41, 56)
            })
            .stroke(Stroke::new(
                1f32,
                if on {
                    Color32::from_rgb(144, 125, 245)
                } else {
                    Color32::from_rgb(55, 58, 76)
                },
            )),
        )
        .on_hover_cursor(CursorIcon::PointingHand);
    if r.hovered() {
        ui.painter()
            .rect_filled(r.rect, 8, Color32::from_white_alpha(13));
    }
    r.clicked()
}
pub fn switch(ui: &mut Ui, state: bool) -> bool {
    let (r, res) = ui.allocate_exact_size(vec2(40., 22.), Sense::click());
    ui.painter().rect_filled(
        r,
        11,
        if state {
            ACCENT
        } else {
            Color32::from_rgb(70, 74, 93)
        },
    );
    let t = ui.ctx().animate_bool_with_time(res.id, state, 0.15);
    ui.painter().circle_filled(
        pos2(r.left() + 11. + 18. * t, r.center().y),
        8.,
        if res.hovered() { Color32::WHITE } else { INK },
    );
    res.on_hover_cursor(CursorIcon::PointingHand).clicked()
}
pub fn icon(p: &Painter, c: Pos2, id: usize, color: Color32) {
    let point = |x: f32, y: f32| c + vec2(x, y);
    let st = Stroke::new(1.55f32, color);
    let path = |xy: &[(f32, f32)]| {
        p.add(Shape::line(
            xy.iter().map(|&(x, y)| point(x, y)).collect(),
            st,
        ));
    };
    let circle = |x, y, r| {
        p.circle_stroke(point(x, y), r, st);
    };
    match id {
        0 => {
            circle(0., 0., 8.);
            path(&[(-4., 4.), (-1.5, -1.5), (4., -4.), (1.5, 1.5), (-4., 4.)]);
        }
        1 => {
            path(&[(-6., 4.), (0., -5.), (6., 4.), (-6., 4.)]);
            for (x, y) in [(-6., 5.), (0., -6.), (6., 5.)] {
                p.circle_filled(point(x, y), 3., SIDE);
                circle(x, y, 2.65)
            }
        }
        2 => {
            for radius in [6., 11.] {
                p.add(Shape::line(
                    (0..=20)
                        .map(|i| {
                            let a = i as f32 * std::f32::consts::FRAC_PI_2 / 20.;
                            point(-5. + radius * a.cos(), 5. - radius * a.sin())
                        })
                        .collect(),
                    st,
                ));
            }
            p.circle_filled(point(-5., 5.), 1.7, color);
        }
        3 => {
            path(&[(-4., 5.), (-4., 1.), (4., -3.), (4., -7.)]);
            path(&[(-4., 1.), (-4., -5.)]);
            path(&[(0., -4.), (4., -8.), (8., -4.)]);
            circle(-4., 6., 2.);
        }
        4 => path(&[
            (-9., 1.),
            (-5., 1.),
            (-2., -7.),
            (2., 7.),
            (5., -1.),
            (9., -1.),
        ]),
        5 => {
            for (x, y) in [(-3., -5.), (4., 0.), (-2., 5.)] {
                path(&[(-8., y), (x - 2., y)]);
                circle(x, y, 2.);
                path(&[(x + 2., y), (8., y)])
            }
        }
        6 => {
            circle(0., 0., 8.);
            path(&[(-8., 0.), (8., 0.)]);
            p.add(Shape::ellipse_stroke(c, vec2(3.6, 8.), st));
        }
        7 => path(&[(-5., 0.), (5., 0.)]),
        8 => {
            p.rect_stroke(
                Rect::from_center_size(c, vec2(10., 10.)),
                2,
                st,
                StrokeKind::Inside,
            );
        }
        9 => {
            path(&[(-5., -5.), (5., 5.)]);
            path(&[(5., -5.), (-5., 5.)]);
        }
        _ => {}
    }
}
pub fn row(ui: &mut Ui, a: &str, b: &str, widget: impl FnOnce(&mut Ui)) {
    ui.horizontal(|ui| {
        ui.set_min_height(51.);
        ui.vertical(|ui| {
            ui.set_max_width((ui.available_width() - 250.).max(140.));
            ui.spacing_mut().item_spacing.y = 2.;
            label(ui, a, 14.5, INK);
            if !b.is_empty() {
                label(ui, b, 12., MUTED);
            }
        });
        ui.with_layout(Layout::right_to_left(Align::Center), widget);
    });
    ui.separator();
}
pub fn text(v: &serde_json::Value) -> &str {
    v.as_str().unwrap_or("")
}
pub fn arr(v: &serde_json::Value) -> &[serde_json::Value] {
    v.as_array().map(|x| x.as_slice()).unwrap_or(&[])
}
pub fn yes(v: &serde_json::Value) -> bool {
    v.as_bool().unwrap_or(false)
}
pub fn num(v: &serde_json::Value) -> i64 {
    v.as_i64().unwrap_or(0)
}
pub fn short(s: &str, max: usize) -> String {
    if s.chars().count() <= max {
        s.into()
    } else {
        format!("{}…", s.chars().take(max - 1).collect::<String>())
    }
}
