// Falling snow for the Christmas theme: spinning six-armed crystals on a
// canvas, ported from clock.apphub.casa (which took them from javalin.io's
// Christmas theme). Watches <html data-theme> itself, so applyTheme() in
// helpers.js — which must stay a leaf — needn't know it exists. The canvas
// lives on <body>, outside #app, so render()'s full rebuild never touches it.
// ~30 fps and at most 80 crystals: kiosks run this for weeks.

const THEME = "christmas";

export function startSnow() {
  if (!window.matchMedia || matchMedia("(prefers-reduced-motion: reduce)").matches) return;
  let canvas = null;
  let ctx = null;
  let width = 0, height = 0, scale = 1, flakes = [];
  let frame = 0, last = 0, sized = false;

  function newFlake(y) {
    const r = (3 + Math.random() * 5) * scale; // arm length
    return {
      x: Math.random() * width, y, r,
      speed: (10 + (r / scale) * 5) * scale, sway: 0.4 + Math.random(), phase: Math.random() * 6.28,
      angle: (Math.random() * Math.PI) / 3, spin: (Math.random() - 0.5) * 0.9,
      alpha: 0.5 + Math.random() * 0.45,
    };
  }
  function resize() {
    const dpr = window.devicePixelRatio || 1;
    width = innerWidth;
    height = innerHeight;
    scale = Math.max(1, height / 1080); // big wall screens get bigger flakes
    canvas.width = Math.round(width * dpr);
    canvas.height = Math.round(height * dpr);
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    const count = Math.round(Math.min(80, (width * height) / 15000 / scale / scale));
    flakes = Array.from({ length: count }, () => newFlake(Math.random() * height));
  }
  // Six arms; arms longer than ~4.5 px also get a pair of side branches.
  function drawCrystal(f) {
    ctx.save();
    ctx.translate(f.x, f.y);
    ctx.rotate(f.angle);
    ctx.beginPath();
    for (let k = 0; k < 6; k++) {
      ctx.rotate(Math.PI / 3);
      ctx.moveTo(0, 0);
      ctx.lineTo(0, -f.r);
      if (f.r > 4.5 * scale) {
        const by = -f.r * 0.6, bl = f.r * 0.35;
        ctx.moveTo(0, by);
        ctx.lineTo(-bl * 0.8, by - bl * 0.6);
        ctx.moveTo(0, by);
        ctx.lineTo(bl * 0.8, by - bl * 0.6);
      }
    }
    ctx.stroke();
    ctx.restore();
  }
  function draw(t, dt) {
    ctx.clearRect(0, 0, width, height);
    ctx.strokeStyle = "#fff";
    ctx.lineCap = "round";
    for (const f of flakes) {
      f.y += f.speed * dt;
      f.x += Math.sin(t * f.sway + f.phase) * 14 * scale * dt;
      f.angle += f.spin * dt;
      if (f.y - f.r > height) Object.assign(f, newFlake(-f.r));
      ctx.globalAlpha = f.alpha;
      ctx.lineWidth = (f.r > 4.5 * scale ? 1.3 : 1) * scale;
      drawCrystal(f);
    }
  }
  function tick(now) {
    frame = requestAnimationFrame(tick);
    if (now - last < 33) return;
    const dt = last ? Math.min(now - last, 100) / 1000 : 0;
    last = now;
    if (!sized) { resize(); sized = true; }
    draw(now / 1000, dt);
  }

  // Only exists (and only costs a frame loop) while the theme is in use.
  function sync() {
    const on = document.documentElement.getAttribute("data-theme") === THEME;
    if (on && !canvas) {
      canvas = document.createElement("canvas");
      canvas.className = "snowfall";
      canvas.setAttribute("aria-hidden", "true");
      ctx = canvas.getContext("2d");
      document.body.appendChild(canvas);
      sized = false;
      last = 0;
      frame = requestAnimationFrame(tick);
    } else if (!on && canvas) {
      cancelAnimationFrame(frame);
      canvas.remove();
      canvas = ctx = null;
    }
  }
  addEventListener("resize", () => { sized = false; });
  new MutationObserver(sync).observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
  sync();
}
