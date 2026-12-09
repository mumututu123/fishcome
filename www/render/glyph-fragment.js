export const GLYPH_FRAGMENT = `#version 300 es
precision highp float;
precision highp int;
uniform sampler2D uAtlas0;
uniform sampler2D uAtlas1;
uniform sampler2D uAtlas2;
uniform sampler2D uAtlas3;
uniform sampler2D uAtlas4;
uniform sampler2D uAtlas5;
uniform sampler2D uAtlas6;
uniform sampler2D uAtlas7;
in vec2 texCoord;
in float alpha;
flat in int page;
out vec4 outputColor;
void main() {
  vec4 glyph;
  if (page < 4) {
    if (page < 2) {
      if (page == 0) glyph = texture(uAtlas0, texCoord);
      else glyph = texture(uAtlas1, texCoord);
    } else {
      if (page == 2) glyph = texture(uAtlas2, texCoord);
      else glyph = texture(uAtlas3, texCoord);
    }
  } else {
    if (page < 6) {
      if (page == 4) glyph = texture(uAtlas4, texCoord);
      else glyph = texture(uAtlas5, texCoord);
    } else {
      if (page == 6) glyph = texture(uAtlas6, texCoord);
      else glyph = texture(uAtlas7, texCoord);
    }
  }
  outputColor = glyph * alpha;
}`;

