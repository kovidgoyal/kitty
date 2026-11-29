#language slang 2026
// Copyright (C) 2026 Kovid Goyal <kovid at kovidgoyal.net>
// Distributed under terms of the GPLv3 license.

// Draws the frame of a floating window: its drop shadow, its padding and its
// border, in one pass over a quad covering the window and its shadow. The cell
// area of the window, the hole, is left untouched, the cells are drawn over it.

import alpha_blend;

// The corners of the full viewport quad in NDC in triangle fan order, see
// rounded_rect.slang for why this is a table of positions
static const float2 vertex_pos_map[4] = { float2(1, 1), float2(1, -1), float2(-1, -1), float2(-1, 1) };

// Border styles, must match the values used by the C code
#define STYLE_SOLID 0
#define STYLE_DOUBLE 1
#define STYLE_DASHED 2
#define STYLE_DOTTED 3
#define PI 3.14159265358979

// The uniform parameters of the program, shared by all its stages. See
// PUSH_CONSTANTS_MAX_SIZE in slang.py for why they are declared this way. All
// positions are in pixels relative to the top left corner of the quad.
struct Params {
    float2 size;          // of the quad
    float2 shadow_offset; // of the shadow relative to the window
    float4 rect;          // the outer edge of the border: left, top, right, bottom
    float4 hole;          // the area not drawn: left, top, right, bottom
    float4 params;        // border thickness, corner radius, border style, shadow blur size
    float4 color;         // of the border, opaque
    float4 background_color;
    float4 shadow_color;
};
[[vk::push_constant]]
ConstantBuffer<Params> uniforms;

struct VertexOutput {
    float2 uv : TEXCOORD;
    float4 position : SV_Position;
};

[shader("vertex")]
VertexOutput
vertex_main(uint vertex_id: SV_VertexID) {
    float2 pos = vertex_pos_map[vertex_id];
    return { pos * 0.5 + 0.5, float4(pos, 0, 1) };
}

// Signed distance to a rectangle with rounded corners, centered on the origin,
// with half size b + r and corner radius r, negative inside
float
rounded_rectangle_sdf(float2 p, float2 b, float r) {
    float2 q = abs(p) - b;
    return length(max(q, 0.0)) + min(max(q.x, q.y), 0.0) - r;
}

// Anti-aliased coverage of the region x >= 0
float
coverage(float x) {
    return clamp(x + 0.5, 0.0, 1.0);
}

// The distance along the outline of a rounded rectangle, clockwise from the
// left end of its top edge, of the point of the outline nearest to p, and the
// length of the outline. h is the half size of the straight part of the
// outline and r the corner radius.
float2
distance_along_outline(float2 p, float2 h, float r) {
    const float q = 0.5 * PI * r; // length of a corner
    const float total = 4.0 * (h.x + h.y + q);
    float2 c = clamp(p, -h, h);
    float2 d = p - c;
    if (d.x == 0.0 && d.y == 0.0) {
        // Inside the straight part, use the nearest edge
        if (h.x - abs(p.x) < h.y - abs(p.y)) d.x = p.x < 0.0 ? -1.0 : 1.0;
        else d.y = p.y < 0.0 ? -1.0 : 1.0;
        if (d.x != 0.0) d.y = 0.0;
    }
    float s;
    if (d.x == 0.0) {
        // top or bottom edge
        s = d.y < 0.0 ? p.x + h.x : 2.0 * h.x + 2.0 * q + 2.0 * h.y + (h.x - p.x);
    } else if (d.y == 0.0) {
        // right or left edge
        s = d.x > 0.0 ? 2.0 * h.x + q + (p.y + h.y) : 4.0 * h.x + 3.0 * q + 2.0 * h.y + (h.y - p.y);
    } else {
        // corners, the angle swept clockwise from the start of the corner
        if (d.x > 0.0 && d.y < 0.0) s = 2.0 * h.x + atan2(d.x, -d.y) * r;
        else if (d.x > 0.0) s = 2.0 * h.x + q + 2.0 * h.y + atan2(d.y, d.x) * r;
        else if (d.y > 0.0) s = 4.0 * h.x + 2.0 * q + 2.0 * h.y + atan2(-d.x, d.y) * r;
        else s = 4.0 * h.x + 3.0 * q + 4.0 * h.y + atan2(-d.y, -d.x) * r;
    }
    return float2(s, total);
}

// The coverage of the border at a point depth pixels inside the outer edge of the border
float
border_coverage(float depth, float thickness, int style, float2 p, float2 h, float r) {
    if (thickness <= 0.0) return 0.0;
    float band = coverage(depth) - coverage(depth - thickness);
    if (style == STYLE_DOUBLE) {
        float t = thickness / 3.0;
        return band * (1.0 - (coverage(depth - t) - coverage(depth - 2.0 * t)));
    }
    if (style == STYLE_DASHED || style == STYLE_DOTTED) {
        float2 st = distance_along_outline(p, h, r);
        // Fit a whole number of dashes or dots around the outline, so that
        // there is no partial one where the outline starts
        float wanted = style == STYLE_DASHED ? 3.0 * thickness : 2.0 * thickness;
        float period = st.y / max(1.0, round(st.y / max(wanted, 1.0)));
        float f = fmod(st.x, period);
        if (style == STYLE_DASHED) {
            float dash = period * 2.0 / 3.0;
            return band * clamp(min(f, dash - f) + 0.5, 0.0, 1.0);
        }
        float2 from_center = float2(f - 0.5 * period, depth - 0.5 * thickness);
        return clamp(0.5 * thickness - length(from_center) + 0.5, 0.0, 1.0);
    }
    return band;
}

// An approximation of the error function, with a maximum error of about 5e-4
float2
erf_approx(float2 x) {
    float2 s = sign(x), a = abs(x);
    x = 1.0 + (0.278393 + (0.230389 + 0.078108 * (a * a)) * a) * a;
    x *= x;
    return s - s / (x * x);
}

float
gaussian(float x, float sigma) {
    return exp(-(x * x) / (2.0 * sigma * sigma)) / (sqrt(2.0 * PI) * sigma);
}

// The integral along the x axis of a gaussian blur of the row at y of a
// rounded rectangle centered on the origin with half size half_size and corner radius r
float
blurred_row(float x, float y, float sigma, float r, float2 half_size) {
    float delta = min(half_size.y - r - abs(y), 0.0);
    float curved = half_size.x - r + sqrt(max(0.0, r * r - delta * delta));
    float2 integral = 0.5 + 0.5 * erf_approx((x + float2(-curved, curved)) * (sqrt(0.5) / sigma));
    return integral.y - integral.x;
}

// The coverage at p of a rounded rectangle centered on the origin, with half
// size half_size and corner radius r, blurred with a gaussian of standard
// deviation sigma. This is exact along the x axis and sampled along the y
// axis, see https://madebyevan.com/shaders/fast-rounded-rectangle-shadows/
float
blurred_rounded_rectangle(float2 p, float2 half_size, float r, float sigma) {
    // The blur is only significant within three standard deviations
    float low = p.y - half_size.y, high = p.y + half_size.y;
    float start = clamp(-3.0 * sigma, low, high), end = clamp(3.0 * sigma, low, high);
    float step = (end - start) / 4.0;
    float y = start + 0.5 * step;
    float ans = 0.0;
    for (int i = 0; i < 4; i++) {
        ans += blurred_row(p.x, p.y - y, sigma, r, half_size) * gaussian(y, sigma) * step;
        y += step;
    }
    return ans;
}

// The opacity of the drop shadow at q, relative to the center of the window.
// Like the shadows of windows in desktop environments, it is made of a wide,
// soft, ambient shadow, that fades out at the blur distance, and a tighter,
// darker, contact shadow near the edges of the window, that gives a sense of
// depth.
float
shadow_mask(float2 q, float2 half_size, float r, float blur, float2 offset) {
    float ambient = blurred_rounded_rectangle(q - offset, half_size, r, blur / 3.0);
    // The contact shadow is offset only slightly, so that it stays close to the window
    float contact = blurred_rounded_rectangle(q - clamp(0.25 * offset, -0.25 * blur, 0.25 * blur), half_size, r, max(0.5, blur / 10.0));
    return clamp(0.7 * ambient + 0.45 * contact, 0.0, 1.0);
}

[shader("fragment")]
float4
fragment_main(float2 uv: TEXCOORD)
    : SV_Target {
    // Not computed from SV_Position, as its origin differs between backends.
    // NDC -1 is the top of the viewport, see gpu/api.h, so uv is zero at the top left.
    float2 p = uv * uniforms.size;
    float4 rect = uniforms.rect;
    float thickness = uniforms.params[0];
    float2 half_size = 0.5 * (rect.zw - rect.xy);
    float radius = clamp(uniforms.params[1], 0.0, min(half_size.x, half_size.y));
    int style = int(uniforms.params[2] + 0.5);
    float blur = uniforms.params[3];
    float2 center = 0.5 * (rect.xy + rect.zw);
    float2 h = half_size - radius;

    float2 q = p - center;
    float depth = -rounded_rectangle_sdf(q, h, radius);
    float inside = coverage(depth);

    // The shadow is only drawn outside the window
    float4 ans = float4(0.0);
    if (blur > 0.0 && inside < 1.0) {
        float a = uniforms.shadow_color.a * shadow_mask(q, half_size, radius, blur, uniforms.shadow_offset) * (1.0 - inside);
        // Blending is done in linear space, which makes translucent dark
        // colors look much lighter than when blending in sRGB space, as
        // desktop environments do for their shadows. Use the opacity that
        // darkens what is below the shadow as much as blending in sRGB space
        // would, exact for black shadows.
        a = 1.0 - pow(1.0 - a, 2.2);
        ans = float4(uniforms.shadow_color.rgb * a, a);
    }
    // The padding, inside the border but outside the hole
    float4 hole = uniforms.hole;
    float in_hole = (p.x >= hole.x && p.x < hole.z && p.y >= hole.y && p.y < hole.w) ? 1.0 : 0.0;
    float fill = coverage(depth - thickness) * (1.0 - in_hole) * uniforms.background_color.a;
    ans = alpha_blend_premul(float4(uniforms.background_color.rgb * fill, fill), ans);
    // The border
    float b = border_coverage(depth, thickness, style, q, h, radius);
    ans = alpha_blend_premul(float4(uniforms.color.rgb * b, b), ans);
    return ans;
}
