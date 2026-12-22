// Crop indexed frame patches in a worker. Keeping the original palettes avoids
// quantizing each frame and preserves transparency, timing and disposal.
import { GifReader, GifWriter, GifReaderLZWOutputIndexStream } from "../vendor/omggif.js";

function encode(bytes, box, width, height) {
  const gif = new GifReader(bytes);
  const output = new Uint8Array(bytes.length + width * height * 2 + 4096);
  const writer = new GifWriter(output, width, height, { loop: gif.loopCount() });
  const chunks = [];
  const xs = Array.from({ length: width }, (_, i) => Math.floor(box.x + (i + 0.5) * box.w / width));
  const ys = Array.from({ length: height }, (_, i) => Math.floor(box.y + (i + 0.5) * box.h / height));
  for (let i = 0; i < gif.numFrames(); i++) {
    const frame = gif.frameInfo(i);
    const left = xs.findIndex(x => x >= frame.x);
    const top = ys.findIndex(y => y >= frame.y);
    const right = xs.findIndex(x => x >= frame.x + frame.width);
    const bottom = ys.findIndex(y => y >= frame.y + frame.height);
    const w = (right < 0 ? width : right) - left;
    const h = (bottom < 0 ? height : bottom) - top;
    if (left < 0 || top < 0 || !w || !h) {
      // A patch outside the crop still contributes its delay.
      writer.addFrame(0, 0, 1, 1, [0], { palette: [0, 0], delay: frame.delay, transparent: 0 });
    } else {
      const size = frame.width * frame.height;
      if (size > 32 * 1024 * 1024) throw Error("GIF слишком большого разрешения.");
      const indices = new Uint8Array(size);
      GifReaderLZWOutputIndexStream(bytes, frame.data_offset, indices, size);
      const rows = new Uint32Array(frame.height);
      let offset = 0;
      const passes = frame.interlaced ? [[0, 8], [4, 8], [2, 4], [1, 2]] : [[0, 1]];
      for (const [start, step] of passes) {
        for (let y = start; y < frame.height; y += step) rows[y] = offset++ * frame.width;
      }
      const pixels = new Uint8Array(w * h);
      for (let y = 0; y < h; y++) {
        const row = rows[ys[top + y] - frame.y];
        for (let x = 0; x < w; x++) pixels[y * w + x] = indices[row + xs[left + x] - frame.x];
      }
      const palette = Array.from({ length: frame.palette_size }, (_, j) => {
        const p = frame.palette_offset + j * 3;
        return (bytes[p] << 16) | (bytes[p + 1] << 8) | bytes[p + 2];
      });
      writer.addFrame(left, top, w, h, pixels, {
        palette, delay: frame.delay, disposal: frame.disposal, transparent: frame.transparent_index,
      });
    }
    const length = writer.getOutputBufferPosition();
    chunks.push(output.slice(0, length));
    writer.setOutputBufferPosition(0);
  }
  chunks.push(output.slice(0, writer.end()));
  return new Blob(chunks, { type: "image/gif" });
}

self.onmessage = async ({ data: { file, box, width, height } }) => {
  try {
    const blob = encode(new Uint8Array(await file.arrayBuffer()), box, width, height);
    self.postMessage({ blob });
  } catch {
    self.postMessage({ error: "Не удалось обрезать GIF. Попробуйте другую анимацию." });
  }
};
