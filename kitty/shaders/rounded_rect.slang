#language slang 2026
// Copyright (C) 2026 Kovid Goyal <kovid at kovidgoyal.net>
// Distributed under terms of the GPLv3 license.

import alpha_blend;

// The four corners of the full viewport quad in NDC, in triangle fan order:
// top-right, bottom-right, bottom-left, top-left.
// Note: deliberately a table of ready made positions rather than a dynamic
// index into a rect vector. slangc inlines a static const vector into the
// generated GLSL as an anonymous vec4() constructor, and on the macOS AMD
// driver (GL_RENDERER 4.1 ATI-5.5.20) dynamically indexing that temporary
// produced 0 for the right and bottom components, collapsing this quad to its
// top left quadrant so only half of each rounded border/scrollbar was drawn.
// Indexing a *named* vector dynamically is fine there, borders.slang does it.
// See https://github.com/kovidgoyal/kitty/issues/10549
static const float2 vertex_pos_map[4] = { float2(1, 1), float2(1, -1), float2(-1, -1), float2(-1, 1) };

// The uniform parameters of the program, shared by all its stages. See
// PUSH_CONSTANTS_MAX_SIZE in slang.py for why they are declared this way.
struct Params {
    float2 size; // of the rectangle in pixels, the viewport is the rectangle
    float2 params;
    float4 color;
    float4 background_color;
    float4 outer_color;
    // Which pixels to draw: 0 all of them, negative only those fully inside the
    // rounded outline, positive only the others, which must then be drawn
    // without blending as they replace what is already there
    float part;
};
[[vk::push_constant]]
ConstantBuffer<Params> uniforms;

struct VertexOutput {
    // Position within the rectangle, (0, 0) at one corner and (1, 1) at the
    // opposite one. The shape is symmetric so which corner does not matter.
    float2 uv : TEXCOORD;
    float4 position : SV_Position;
};

[shader("vertex")]
VertexOutput
vertex_main(uint vertex_id: SV_VertexID) {
    float2 pos = vertex_pos_map[vertex_id];
    return { pos * 0.5 + 0.5, float4(pos, 0, 1) };
}

// Signed distance function for a rounded rectangle
float
rounded_rectangle_sdf(float2 p, float2 b, float r) {
    // signed distance field
    // first term is used for points outside the rectangle
    float2 q = abs(p) - b;
    return length(max(q, 0.0)) + min(max(q.x, q.y), 0.0) - r;
}

[shader("fragment")]
float4
fragment_main(float2 uv: TEXCOORD)
    : SV_Target {
    float2 size = uniforms.size;
    float thickness = uniforms.params[0];
    float corner_radius = uniforms.params[1];

    // Position in pixels relative to the center of the rectangle. Not
    // computed from SV_Position, as its origin differs between backends.
    float2 position = uv * size - size / 2.0;

    // Calculate distance to rounded rectangle
    float dist = rounded_rectangle_sdf(position, size * 0.5 - corner_radius, corner_radius);

    // The border is outer - inner rects
    float outer_edge = -dist;
    float inner_edge = outer_edge - thickness;

    // Smooth borders (anti-alias)
    static const float step_size = 1.0;
    float outer_coverage = smoothstep(-step_size, step_size, outer_edge);
    float alpha = outer_coverage - smoothstep(-step_size, step_size, inner_edge);

    float4 ans = uniforms.color;
    ans.a *= alpha;

    if (uniforms.part > 0) {
        if (outer_coverage >= 1.0) discard;
        // pre-multiplied output: the border over outer_color
        return alpha_blend(ans, uniforms.outer_color);
    }
    if (uniforms.part < 0 && outer_coverage < 1.0) discard;

    // background_color shows under and inside the border, outer_color fills
    // the corner regions between the rounded outline and the bounding rect
    float4 under = lerp(uniforms.outer_color, uniforms.background_color, outer_coverage);
    // pre-multiplied output
    return alpha_blend(ans, under);
}
