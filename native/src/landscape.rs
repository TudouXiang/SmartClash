//! The native dashboard's aurora, cut-paper mountains and reflected skyline.
//! One cached mesh for the landscape, one small mesh for a moving glint.
use eframe::egui::{pos2, Color32, Mesh, Painter, Rect, Shape};
use std::{cell::RefCell, f32::consts::TAU, sync::Arc};

const W: f32 = 520.;
const H: f32 = 208.;
const WATER: f32 = 139.;
const BG: u32 = 0x12141d;
const CREAM: u32 = 0xffefd3;

thread_local! {
    static STILL: RefCell<Option<(Rect, Arc<Mesh>)>> = const { RefCell::new(None) };
}

pub fn draw(p: &Painter, rect: Rect, phase: f32, active: bool) {
    if !rect.is_positive() || !p.clip_rect().intersects(rect) {
        return;
    }
    let p = p.with_clip_rect(rect);
    STILL.with(|slot| {
        let mut slot = slot.borrow_mut();
        if slot.as_ref().map(|(r, _)| *r) != Some(rect) {
            let mut c = Canvas::new(rect, 3000);
            c.sky();
            c.mountains();
            c.water();
            c.path();
            c.fade();
            *slot = Some((rect, Arc::new(c.mesh)));
        }
        if let Some((_, mesh)) = &*slot {
            p.add(Shape::mesh(mesh.clone()));
        }
    });
    if active {
        let mut c = Canvas::new(rect, 180);
        c.glint(phase.rem_euclid(1.));
        p.add(Shape::mesh(c.mesh));
    }
}

struct Canvas {
    mesh: Mesh,
    rect: Rect,
    sx: f32,
    sy: f32,
}

impl Canvas {
    fn new(rect: Rect, budget: usize) -> Self {
        let mut mesh = Mesh::default();
        mesh.reserve_vertices(budget);
        mesh.reserve_triangles(budget * 3 / 2);
        Self {
            mesh,
            rect,
            sx: rect.width() / W,
            sy: rect.height() / H,
        }
    }

    fn index(&self) -> u32 {
        self.mesh.vertices.len() as u32
    }

    fn v(&mut self, x: f32, y: f32, rgb: u32, alpha: f32) {
        let [_, r, g, b] = rgb.to_be_bytes();
        self.mesh.colored_vertex(
            pos2(
                self.rect.left() + self.sx * x,
                self.rect.top() + self.sy * y,
            ),
            Color32::from_rgba_unmultiplied(r, g, b, alpha as u8),
        );
    }

    // Join two adjacent columns of gradient stops. Shared vertices keep
    // the aurora and the thin light trail continuous at non-integer scales.
    fn join(&mut self, n: u32) {
        let last = self.index() - n;
        for b in last..last + n - 1 {
            let a = b - n;
            self.mesh.add_triangle(a, b, a + 1);
            self.mesh.add_triangle(a + 1, b, b + 1);
        }
    }

    fn band(&mut self, stops: &[(f32, u32, f32)], horizontal: bool) {
        for (i, &(z, color, a)) in stops.iter().enumerate() {
            if horizontal {
                self.v(z, 0., color, a);
                self.v(z, H, color, a);
            } else {
                self.v(0., z, color, a);
                self.v(W, z, color, a);
            }
            if i > 0 {
                self.join(2);
            }
        }
    }

    fn halo(&mut self, x: f32, y: f32, rx: f32, ry: f32, color: u32, alpha: f32) {
        let count = if rx <= 1.5 || ry < 1. { 4 } else { 24 };
        let start = self.index();
        self.v(x, y, color, alpha);
        for i in 0..count {
            let (dy, dx) = (TAU * i as f32 / count as f32).sin_cos();
            self.v(x + rx * dx, y + ry * dy, color, 0.);
        }
        for i in 0..count {
            self.mesh
                .add_triangle(start, start + 1 + i, start + 1 + (i + 1) % count);
        }
    }

    // All circular elements remain round as the landscape changes aspect.
    fn spot(&mut self, x: f32, y: f32, radius: f32, color: u32, alpha: f32) {
        self.halo(x, y, radius * self.sy / self.sx, radius, color, alpha);
    }

    fn star(&mut self, x: f32, y: f32, r: f32, alpha: f32) {
        self.halo(x, y, 0.85, r, 0xd9ecff, alpha);
        self.halo(x, y, r * 0.75, 0.7, 0xfff5e2, alpha);
        self.spot(x, y, 1.25, 0xffffff, alpha);
    }

    fn sky(&mut self) {
        self.band(
            &[
                (0., 0x16182b, 255.),
                (46., 0x222746, 255.),
                (90., 0x45466d, 255.),
                (120., 0x8a7798, 255.),
                (WATER, 0xb7a6b8, 255.),
                (140., 0x435772, 255.),
                (153., 0x2e3c58, 255.),
                (184., 0x1b2237, 255.),
                (H, BG, 255.),
            ],
            false,
        );
        self.halo(398., 69., 166., 105., 0x3ba79f, 104.);
        self.halo(259., 74., 148., 87., 0x8061c1, 93.);
        self.halo(304., 131., 109., 50., 0xffce9d, 144.);
        self.curtain(false);
        self.curtain(true);

        // A fixed seed prevents shimmer on resizing or changing theme.
        let mut seed = 0x5aef902fu32;
        let mut noise = || {
            seed = seed.wrapping_mul(1664525).wrapping_add(1013904223);
            (seed >> 16) as f32 / 65535.
        };
        for _ in 0..76 {
            let (x, y) = (99. + 412. * noise(), 9. + 83. * noise());
            self.spot(x, y, 0.55 + 0.95 * noise(), 0xd9e4ff, 72. + 141. * noise());
        }
        for (x, y, radius) in [
            (241., 37., 3.6),
            (283., 76., 2.6),
            (370., 24., 2.8),
            (412., 70., 3.8),
            (456., 35., 2.7),
            (159., 68., 3.),
        ] {
            self.star(x, y, radius, 166.);
        }
    }

    fn curtain(&mut self, mint: bool) {
        let colors = if mint {
            [0x5778ae, 0x62acb7, 0x83dcc4, 0xaeedd6, 0x6bccbd, 0x69acb3]
        } else {
            [0x6559b6, 0x7975d9, 0x9e8ae3, 0xb2abd7, 0x9889de, 0x624ac6]
        };
        for i in 0..=64 {
            let t = i as f32 / 64.;
            let x = 103. + 419. * t;
            let (y, weight) = if mint {
                (
                    96. - 64. * t + 11. * (11. * t + 0.9).sin() + 2.5 * (23. * t).cos(),
                    (1. - 1.9 * (t - 0.76).abs()).max(0.),
                )
            } else {
                (
                    91. - 48. * t + 15. * (9. * t + 1.).sin() + 4. * (18. * t).sin(),
                    (0.9 - 1.8 * (t - 0.40).abs()).max(0.),
                )
            };
            let strength = weight * (0.87 + 0.09 * (147. * t).sin() + 0.08 * (52. * t).sin());
            let height = 1. + 0.22 * (8. * t).sin();
            for (j, (dy, a)) in [
                (-64., 0.),
                (-29., 55.),
                (-9., 104.),
                (-1., 137.),
                (4., 58.),
                (20., 0.),
            ]
            .into_iter()
            .enumerate()
            {
                // Tilt the upper filaments towards the vanishing point.
                self.v(
                    x - (x - 298.) * dy * -0.0023,
                    y + dy * height,
                    colors[j],
                    strength * a,
                );
            }
            if i > 0 {
                self.join(6);
            }
        }
    }

    fn mountains(&mut self) {
        let far = [
            (0., 125.),
            (114., 94.),
            (151., 110.),
            (173., 102.),
            (202., 111.),
            (221., 94.),
            (228., 96.),
            (239., 87.),
            (247., 90.),
            (261., 78.),
            (280., 94.),
            (289., 92.),
            (310., 106.),
            (326., 96.),
            (338., 99.),
            (355., 86.),
            (377., 94.),
            (396., 73.),
            (407., 81.),
            (412., 79.),
            (429., 91.),
            (452., 84.),
            (470., 88.),
            (494., 72.),
            (W, 74.),
        ];
        let middle = [
            (0., 108.),
            (120., 118.),
            (159., 99.),
            (175., 108.),
            (196., 104.),
            (219., 113.),
            (234., 109.),
            (252., 114.),
            (269., 103.),
            (278., 106.),
            (293., 94.),
            (299., 95.),
            (313., 86.),
            (324., 89.),
            (340., 74.),
            (349., 71.),
            (356., 77.),
            (361., 76.),
            (369., 86.),
            (380., 92.),
            (392., 104.),
            (409., 108.),
            (421., 99.),
            (444., 105.),
            (467., 89.),
            (483., 95.),
            (502., 91.),
            (W, 98.),
        ];
        let near = [
            (0., 85.),
            (97., 90.),
            (123., 95.),
            (134., 104.),
            (149., 106.),
            (173., 115.),
            (204., 120.),
            (222., 126.),
            (245., 129.),
            (263., 134.),
            (279., 135.),
            (301., 139.),
            (329., 137.),
            (347., 133.),
            (366., 130.),
            (391., 118.),
            (417., 116.),
            (441., 103.),
            (465., 99.),
            (491., 84.),
            (W, 82.),
        ];
        self.ridge(&far, 0x575a81, 0x9486a0, 0.50);
        self.face([(239., 87.), (247., 90.), (230., 108.)], 0xb5adda, 53.);
        self.face([(261., 78.), (280., 94.), (286., 111.)], 0xb3bfd5, 68.);
        self.face([(396., 73.), (382., 99.), (377., 94.)], 0xbfdfdc, 82.);
        self.ridge(&middle, 0x323f61, 0x685f85, 0.58);
        // Selective rim light picks out crags above the mist.
        self.face([(313., 86.), (324., 89.), (289., 113.)], 0xb1bdd2, 94.);
        self.face([(340., 74.), (349., 71.), (313., 108.)], 0xa4c9d8, 149.);
        self.face([(349., 71.), (341., 93.), (313., 108.)], 0x8aa3bf, 89.);
        self.face([(349., 71.), (356., 77.), (371., 111.)], 0x1f3054, 130.);
        self.face([(361., 76.), (369., 86.), (355., 88.)], 0x9cafd2, 57.);
        self.face([(293., 94.), (299., 95.), (275., 114.)], 0xab95bf, 77.);
        self.halo(292., WATER, 154., 37., 0xf6bcaa, 91.);
        self.ridge(&near, 0x1d2943, 0x303957, 0.88);

        // Two uneven headlands frame the reflected valley.
        for (edge, tip, y) in [(0., 245., 147.), (W, 366., 154.)] {
            let x1 = edge + (tip - edge) * 0.59;
            let x2 = edge + (tip - edge) * 0.81;
            let bank = [
                (edge, 102., 182.),
                (x1, 127., 169.),
                (x2, y - 6., y + 5.),
                (tip, y, y),
            ];
            for (i, (x, top, bottom)) in bank.into_iter().enumerate() {
                self.v(x, top, 0x172135, 255.);
                self.v(x, bottom, 0x151c2b, 255.);
                if i > 0 {
                    self.join(2);
                }
            }
        }
    }

    fn face(&mut self, points: [(f32, f32); 3], color: u32, strength: f32) {
        let n = self.index();
        for (i, (x, y)) in points.into_iter().enumerate() {
            self.v(x, y, color, if i == 2 { 0. } else { strength });
        }
        self.mesh.add_triangle(n, n + 1, n + 2);
    }

    fn ridge(&mut self, points: &[(f32, f32)], peak: u32, base: u32, depth: f32) {
        for (i, &(x, y)) in points.iter().enumerate() {
            let reflected = WATER + (WATER - y) * depth;
            self.v(x, y - 0.8, peak, 0.);
            self.v(x, y, peak, 255.);
            self.v(x, WATER, base, 255.);
            self.v(x, WATER, base, 145.);
            self.v(x, reflected, peak, 82.);
            self.v(x, reflected + 3., peak, 0.);
            if i > 0 {
                self.join(6);
            }
        }
    }

    fn water(&mut self) {
        self.halo(308., 139.5, 97., 1.1, 0xffceb7, 162.);
        self.halo(309., 140., 56., 35., 0xffc79a, 58.);
        self.halo(360., 163., 85., 22., 0x7dd5c8, 31.);
        for i in 0..25 {
            let t = i as f32 / 25.;
            let x = 308. + (6. + 40. * t) * (i as f32 * 2.35).sin();
            let y = WATER + 2. + t * (19. + t * 21.);
            let color = if i % 3 == 0 { 0x9bebdc } else { 0xffe2ca };
            self.halo(x, y, 4. + ((i * 7) % 15) as f32, 0.8, color, 142. - 98. * t);
        }
        for (x, y, r) in [
            (138., 170., 53.),
            (201., 159., 42.),
            (226., 152., 18.),
            (252., 163., 23.),
            (372., 147., 45.),
            (424., 168., 36.),
            (355., 160., 33.),
            (398., 172., 49.),
            (288., 182., 71.),
        ] {
            self.halo(x, y, r, 0.9, 0x9ab3da, 54.);
        }
    }

    fn path(&mut self) {
        // A single parabola keeps the trajectory tangent through every node.
        for i in 0..=60 {
            let (x, y) = flight(i as f32 / 60.);
            for (dy, a) in [
                (-5., 0.),
                (-1.4, 31.),
                (-0.38, 227.),
                (0.38, 234.),
                (1.4, 33.),
                (5., 0.),
            ] {
                self.v(x, y + dy, CREAM, a);
            }
            if i != 0 {
                self.join(6);
            }
        }
        for (t, color) in NODES {
            let (x, y) = flight(t);
            self.spot(x, y, 17., color, 105.);
            // A dark inset keeps the luminous centers readable against the aurora.
            for i in 0..=28 {
                let (dy, dx) = (TAU * i as f32 / 28.).sin_cos();
                for (r, rgb, alpha) in [
                    (0., 0x18223b, 255.),
                    (4.4, 0x18223b, 255.),
                    (5.1, color, 255.),
                    (5.8, color, 228.),
                    (6.7, color, 0.),
                ] {
                    self.v(x + dx * r * self.sy / self.sx, y + dy * r, rgb, alpha);
                }
                if i > 0 {
                    self.join(5);
                }
            }
            self.spot(x, y, 4.5, color, 255.);
            self.spot(x, y, 2.8, color, 255.);
            self.spot(x, y, 1.55, 0xfafff5, 251.);
        }
    }

    fn fade(&mut self) {
        self.band(
            &[
                (0., BG, 255.),
                (42., BG, 255.),
                (95., BG, 220.),
                (145., BG, 103.),
                (191., BG, 13.),
                (222., BG, 0.),
                (452., BG, 0.),
                (476., BG, 39.),
                (500., BG, 184.),
                (516., BG, 253.),
                (W, BG, 255.),
            ],
            true,
        );
        self.band(
            &[
                (0., BG, 255.),
                (7., BG, 237.),
                (19., BG, 95.),
                (33., BG, 0.),
                (150., BG, 0.),
                (168., BG, 38.),
                (189., BG, 184.),
                (203., BG, 251.),
                (H, BG, 255.),
            ],
            false,
        );
    }

    fn glint(&mut self, t: f32) {
        let (x, y) = flight(t);
        let strength = (t * 17.).min((1. - t) * 17.).min(1.);
        for i in 0..=9 {
            let w = i as f32 / 9.;
            let (px, py) = flight((t - (1. - w) * 0.135).max(0.));
            let a = strength * w * w;
            self.v(px, py - 2.3, CREAM, 0.);
            self.v(px, py, 0xffffff, 238. * a);
            self.v(px, py + 2.3, CREAM, 0.);
            if i > 0 {
                self.join(3);
            }
        }
        self.spot(x, y, 10., CREAM, 121. * strength);
        self.spot(x, y, 3.6, CREAM, 255. * strength);
        self.spot(x, y, 2.2, 0xffffff, 255. * strength);
        for (at, color) in NODES {
            let d = (t - at).abs();
            if d < 0.09 {
                let (nx, ny) = flight(at);
                self.spot(nx, ny, 16., color, strength * (1. - d / 0.09) * 142.);
            }
        }
        self.star(241., 37., 4.1, 72. + 71. * (TAU * t).cos());
        self.star(412., 70., 4.4, 72. + 71. * (TAU * t).sin());
    }
}

const NODES: [(f32, u32); 3] = [(0., 0x86ead8), (0.54, 0xc4afff), (1., 0x8af1d5)];

fn flight(t: f32) -> (f32, f32) {
    (196. + t * 243., 91. - t * (154. - 135. * t))
}
