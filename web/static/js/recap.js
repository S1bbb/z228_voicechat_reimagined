// Отдельный документ изолирует полноэкранную историю от тем и горячих клавиш чата.
// Итоги передаются напрямую в открытое окно, без URL и localStorage.
let active = null;

export function closeRecap() {
  active?.close();
  active?.remove();
  active = null;
}

export function openRecap(data, onShown) {
  if (active) return;
  const dialog = document.createElement("dialog");
  active = dialog;
  dialog.setAttribute("aria-label", "Year Recap 2026");
  dialog.style.cssText =
    "width:100%;height:100%;max-width:none;max-height:none;padding:0;border:none;background:transparent;overflow:hidden";
  const frame = document.createElement("iframe");
  frame.src = "/recap/";
  frame.title = "Year Recap 2026";
  frame.style.cssText = "display:block;width:100%;height:100%;border:0;color-scheme:dark";
  frame.onload = () => {
    if (active !== dialog) return;
    if (typeof frame.contentWindow.initRecap !== "function") {
      closeRecap();
      return;
    }
    frame.contentWindow.initRecap(data, closeRecap);
    dialog.showModal();
    frame.focus();
    onShown();
  };
  dialog.addEventListener("cancel", closeRecap);
  dialog.append(frame);
  document.body.append(dialog);
}
