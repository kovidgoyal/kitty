#language slang 2026
// Copyright (C) 2026 Kovid Goyal <kovid at kovidgoyal.net>
// Distributed under terms of the GPLv3 license.

// Renders images whose pixels are indices into the terminal color palette, so
// that they change automatically when the terminal colors change. This is a
// separate program from graphics.slang so that rendering of normal images has
// no overhead because of it.

import blit_common;
import background;
import utils;

// False for the variant used when the image is drawn at its natural size,
// which needs only a single pixel read per fragment.
extern static const bool is_scaled = true;

// The uniform parameters of the program, shared by all its stages. See
// PUSH_CONSTANTS_MAX_SIZE in slang.py for why they are declared this way.
struct Params {
    float4 src_rect;
    float4 dest_rect;
    // The image is not sampled outside this rectangle, in texture co-ords
    float4 sample_rect;
    uint has_alpha;
    float extra_alpha;
};
[[vk::push_constant]]
ConstantBuffer<Params> uniforms;

struct VSOutput {
    float2 texcoord : TEXCOORD;
    float4 position : SV_Position;
};

[shader("vertex")]
VSOutput
vertex_main(uint vertex_id: SV_VertexID) {
    BlitOutput ans = get_coords_for_blit(vertex_id, uniforms.src_rect, uniforms.dest_rect);
    return { ans.texcoord, float4(ans.position[0], ans.position[1], 0.0, 1.0) };
}

// The red channel is the palette index and, when has_alpha is non-zero, the
// green channel is the straight alpha.
[[vk::binding(1)]]
uniform Sampler2D<uint2> image; // a two channel RG8UI texture // binding slots: see SHADER_BINDING_SLOTS in slang.py

float4
premult_color_at(int2 pos, uint has_alpha) {
    uint2 px = texel_fetch(image, pos);
    float alpha = has_alpha != 0 ? float(px.g) / 255.0 : 1.0;
    return float4(indexed_image_color(px.r) * alpha, alpha);
}

[shader("fragment")]
float4
fragment_main(float2 texcoord: TEXCOORD)
    : SV_Target {
    texcoord = clamp(texcoord, uniforms.sample_rect.xy, uniforms.sample_rect.zw);
    // Integer textures cannot be filtered and anyway the palette lookup must
    // happen before interpolation, so do bilinear filtering here.
    const int2 size = texture_size(image);
    const int width = size.x, height = size.y;
    const int2 limit = size - 1;
    // When the image is drawn at its natural size every fragment is at the
    // center of a pixel, so just read that pixel. is_scaled is a compile time
    // constant so this is not a branch in the shader.
    if (!is_scaled) return premult_color_at(clamp(int2(texcoord * float2(width, height)), int2(0, 0), limit), uniforms.has_alpha) * uniforms.extra_alpha;
    const float2 pos = texcoord * float2(width, height) - 0.5;
    const float2 base = floor(pos);
    const float2 frac = pos - base;
    const int2 p0 = clamp(int2(base), int2(0, 0), limit);
    const int2 p1 = clamp(int2(base) + int2(1, 1), int2(0, 0), limit);
    const float4 top = lerp(premult_color_at(p0, uniforms.has_alpha), premult_color_at(int2(p1.x, p0.y), uniforms.has_alpha), frac.x);
    const float4 bottom = lerp(premult_color_at(int2(p0.x, p1.y), uniforms.has_alpha), premult_color_at(p1, uniforms.has_alpha), frac.x);
    return lerp(top, bottom, frac.y) * uniforms.extra_alpha;
}
