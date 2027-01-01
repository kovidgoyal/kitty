#language slang 2026
// Copyright (C) 2026 Kovid Goyal <kovid at kovidgoyal.net>
// Distributed under terms of the GPLv3 license.

import blit_common;
import linear2srgb;

// The uniform parameters of the program, shared by all its stages. See
// PUSH_CONSTANTS_MAX_SIZE in slang.py for why they are declared this way.
struct Params {
    float4 src_rect;
    float4 dest_rect;
    float2 src_size;
    // The number of source pixels per destination pixel
    float2 scale;
};
[[vk::push_constant]]
ConstantBuffer<Params> uniforms;

// Downscaling by more than this skips some source pixels
#define MAX_SAMPLES 32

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

[[vk::binding(1)]]
uniform Sampler2D image; // binding slots: see SHADER_BINDING_SLOTS in slang.py

float3
safe_unpremult_to_linear(float4 s) {
    // Avoid division by zero by replacing 0.0 alpha with 1.0.
    // If alpha is 0.0, the division is safe, and lerp masks the result to 0.0 anyway.
    float safe_alpha = lerp(1.0f, s.a, step(0.00001f, s.a));
    float3 unpremult = s.rgb / safe_alpha;
    // Select between the computed linear color and float3(0.0) based on alpha presence
    return lerp(float3(0.0f), srgb2linear(unpremult), step(0.00001f, s.a));
}

[shader("fragment")]
float4
fragment_main(float2 texcoord: TEXCOORD)
    : SV_Target {
    // A box filter: average all the source pixels that are covered by this
    // pixel. The samples are centered on source pixels when the scale is a
    // whole number and never more than a source pixel apart, otherwise thin
    // lines and text would be lost when downscaling by more than a factor of two.
    const int2 num = int2(clamp(ceil(uniforms.scale - 0.001), float2(1.0), float2(MAX_SAMPLES)));
    const float2 pixel_size = uniforms.scale / uniforms.src_size;
    float3 weighted_sum = float3(0.0f);
    float total_weight = 0.0f;
    for (int y = 0; y < num.y; y++) {
        for (int x = 0; x < num.x; x++) {
            const float2 offset = (float2(x, y) + 0.5) / float2(num) - 0.5;
            const float4 s = image.SampleLevel(texcoord + offset * pixel_size, 0);
            // For proper downsampling with transparency, weight colors by their alpha
            weighted_sum += safe_unpremult_to_linear(s) * s.a;
            total_weight += s.a;
        }
    }
    const float avg_alpha = total_weight / float(num.x * num.y);

    // Calculate the weighted average color in linear space
    float safe_total_weight = lerp(1.0f, total_weight, step(0.00001f, total_weight));
    float3 avg_linear = lerp(float3(0.0f), weighted_sum / safe_total_weight, step(0.00001f, total_weight));

    // Convert back to sRGB
    float3 srgb_color = linear2srgb(avg_linear);

    // Output unpremultiplied sRGB color
    return float4(srgb_color, avg_alpha);
}
