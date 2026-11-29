const preference = 'tide.frameRate';
const stops = [2, 15, 30, 60, 120, 240];

export function setupFrameRateControls(stepMs, onChange) {
  const button = document.getElementById('frameRateButton');
  const panel = document.getElementById('frameRatePanel');
  const slider = document.getElementById('frameRateSlider');
  const value = document.getElementById('frameRateValue');
  const reset = document.getElementById('frameRateReset');
  const shortcuts = panel.querySelector('.rateStops');
  const ticks = panel.querySelector('.rateTicks');
  let saved = null;
  try {
    const stored = Number(localStorage.getItem(preference));
    if (Number.isInteger(stored) && stored >= Number(slider.min) && stored <= Number(slider.max)) saved = stored;
  } catch {}

  function show(rate) {
    const fps = rate ?? 1000 / stepMs;
    value.textContent = fps.toLocaleString('zh-CN') + ' 帧/秒';
    slider.value = String(fps);
    slider.setAttribute('aria-valuetext', value.textContent);
    reset.hidden = rate === null;
    for (const stop of shortcuts.children) stop.setAttribute('aria-pressed', String(Number(stop.dataset.fps) === fps));
    onChange(rate);
  }
  function choose(rate) {
    try {
      if (rate === null) localStorage.removeItem(preference);
      else localStorage.setItem(preference, String(rate));
    } catch {}
    show(rate);
  }
  for (const fps of stops) {
    const tick = document.createElement('i');
    tick.style.left = (fps - Number(slider.min)) / (Number(slider.max) - Number(slider.min)) * 100 + '%';
    ticks.append(tick);
    const stop = document.createElement('button');
    stop.type = 'button';
    stop.dataset.fps = String(fps);
    stop.textContent = String(fps);
    stop.setAttribute('aria-label', fps + ' 帧/秒');
    stop.onclick = () => choose(fps);
    shortcuts.append(stop);
  }

  // A fast drag may skip several integers. Pause on a crossed notch for one
  // input event; the next movement can still land on either adjacent value.
  let previous = null;
  slider.onpointerdown = () => { previous = null; };
  slider.onpointerup = slider.onpointercancel = () => { previous = null; };
  slider.oninput = () => {
    let fps = slider.valueAsNumber;
    if (slider.matches(':active')) {
      const crossed = previous === null ? undefined : stops.find(stop =>
        Math.abs(stop - fps) === 1 && (previous - stop) * (fps - stop) < 0);
      previous = fps;
      fps = crossed ?? fps;
    }
    choose(fps);
  };
  reset.onclick = () => { choose(null); slider.focus(); };
  function openPanel(open) {
    panel.hidden = !open;
    button.setAttribute('aria-expanded', String(open));
    if (open) slider.focus();
  }
  button.onclick = () => openPanel(panel.hidden);
  document.addEventListener('pointerdown', event => {
    if (!panel.hidden && !panel.contains(event.target) && !button.contains(event.target)) openPanel(false);
  });
  document.addEventListener('keydown', event => {
    if (panel.hidden || event.key !== 'Escape') return;
    event.preventDefault();
    event.stopImmediatePropagation();
    openPanel(false);
    button.focus();
  }, true);
  show(saved);
}
