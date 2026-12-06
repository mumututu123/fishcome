import { wrapX } from './geography.js';
import { Renderer } from './renderer.js';

const canvas = new OffscreenCanvas(1, 1);
let draw;

onmessage = async ({ data }) => {
  try {
    if (data.depths) {
      // Encoding reads pixels back. Keep the photo and its glyphs on the software raster path.
      const renderer = new Renderer(canvas, { width: 1, height: 1, dpr: 1 }, { willReadFrequently: true });
      draw = renderer.beginSnapshot({ floorAt: x => data.depths[Math.floor(wrapX(x))] }, canvas);
    } else if (data.glyphs) {
      const { glyphs } = data;
      for (let i = 0; i < glyphs.length; i += 4) draw(glyphs[i], glyphs[i + 1], glyphs[i + 2], glyphs[i + 3]);
    } else if (data.finish) {
      const blob = await canvas.convertToBlob({ type: 'image/webp', quality: .82 });
      postMessage({ blob });
    }
  } catch (error) { postMessage({ error: error.message }); }
};
