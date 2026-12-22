import { h } from "./util.js";

function cropGif(file, box, width, height, signal) {
  return new Promise((resolve, reject) => {
    const worker = new Worker(new URL("./crop-gif.js", import.meta.url), { type: "module" });
    const finish = (blob, error) => {
      worker.terminate();
      if (error) reject(new Error(error));
      else resolve(new File([blob], "profile.gif", { type: blob.type }));
    };
    signal.addEventListener("abort", () => finish(null, "Отменено"), { once: true });
    worker.onmessage = ({ data }) => finish(data.blob, data.error);
    worker.onerror = () => finish(null, "Не удалось обработать GIF.");
    worker.postMessage({ file, box, width, height });
  });
}

async function crop(file, image, box, banner, signal) {
  const ratio = banner ? 5 : 1;
  const width = Math.max(ratio, Math.min(banner ? 1200 : 512, Math.round(box.w / ratio) * ratio));
  const height = width / ratio;
  const signature = new Uint8Array(await file.slice(0, 6).arrayBuffer());
  if (signal.aborted) throw Error("Отменено");
  if (/^GIF8[79]a$/.test(String.fromCharCode(...signature))) {
    return cropGif(file, box, width, height, signal);
  }
  const canvas = document.createElement("canvas");
  canvas.width = width;
  canvas.height = height;
  const ctx = canvas.getContext("2d");
  ctx.imageSmoothingQuality = "high";
  ctx.drawImage(image, box.x, box.y, box.w, box.h, 0, 0, width, height);
  const blob = await new Promise(resolve => canvas.toBlob(resolve, "image/webp", 0.92));
  if (!blob) throw Error("Не удалось сохранить изображение.");
  return new File([blob], blob.type === "image/webp" ? "profile.webp" : "profile.png", { type: blob.type });
}

export async function editProfileImage(file, banner, modal, save) {
  const url = URL.createObjectURL(file);
  const img = h("img", { alt: "", draggable: "false", src: url });
  try {
    await img.decode();
  } catch {
    URL.revokeObjectURL(url);
    throw Error("Не удалось открыть изображение. Выберите JPEG, PNG, GIF или WebP.");
  }
  const W = img.naturalWidth, H = img.naturalHeight;
  const ratio = banner ? 5 : 1;
  let cx = W / 2, cy = H / 2, box, drag;
  const zoom = h("input", { type: "range", min: 1, max: 5, step: 0.01, value: 1, "aria-label": "Масштаб" });
  const frame = h(banner ? "div.crop-frame.wide" : "div.crop-frame", {
    tabindex: 0, role: "group", "aria-label": "Область обрезки. Перемещайте стрелками.",
  }, img);
  function paint() {
    const w = Math.min(W, H * ratio) / Number(zoom.value), h = w / ratio;
    cx = Math.max(w / 2, Math.min(W - w / 2, cx));
    cy = Math.max(h / 2, Math.min(H - h / 2, cy));
    box = { x: cx - w / 2, y: cy - h / 2, w, h };
    Object.assign(img.style, {
      width: W / w * 100 + "%", height: H / h * 100 + "%",
      left: -box.x / w * 100 + "%", top: -box.y / h * 100 + "%",
    });
  }
  zoom.oninput = paint;
  frame.onpointerdown = e => {
    frame.setPointerCapture(e.pointerId);
    drag = { x: e.clientX, y: e.clientY, cx, cy };
  };
  frame.onlostpointercapture = () => { drag = null; };
  frame.onpointermove = e => {
    if (!drag || !frame.hasPointerCapture(e.pointerId)) return;
    cx = drag.cx - (e.clientX - drag.x) * box.w / frame.clientWidth;
    cy = drag.cy - (e.clientY - drag.y) * box.h / frame.clientHeight;
    paint();
  };
  frame.onkeydown = e => {
    const delta = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] }[e.key];
    if (!delta) return;
    e.preventDefault();
    cx += delta[0] * box.w / 30;
    cy += delta[1] * box.h / 30;
    paint();
  };
  paint();
  const controller = new AbortController();
  const { signal } = controller;
  const message = h("p.small.muted", { role: "status" }, "Перетащите изображение, чтобы выбрать область.");
  modal({
    title: banner ? "Баннер профиля" : "Аватарка",
    body: [frame, message, h("label.crop-zoom", null, "Масштаб", zoom)],
    okText: "Сохранить",
    onClose: () => { controller.abort(); URL.revokeObjectURL(url); },
    onOk: (back, close) => {
      const button = back.querySelector(".btn-primary");
      button.disabled = true;
      zoom.disabled = true;
      frame.inert = true;
      message.textContent = "Обработка…";
      crop(file, img, box, banner, signal).then(async prepared => {
        if (signal.aborted) return;
        message.textContent = "Загрузка…";
        await save(prepared, signal);
        close();
      }).catch(error => {
        if (signal.aborted) return;
        message.textContent = error.message;
        button.disabled = zoom.disabled = frame.inert = false;
      });
      return false;
    },
  });
}
