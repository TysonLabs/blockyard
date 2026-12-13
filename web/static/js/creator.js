// The pack creator: the picture finder on a pack's page and the painter.
// Plain DOM and canvas; no library.
(function () {
  "use strict";

  // ---- The picture finder ----
  var tiles = document.querySelector("[data-tiles]");
  if (tiles) {
    var find = tiles.querySelector("[data-tiles-find]");
    var onlyPainted = tiles.querySelector("[data-tiles-painted]");
    var none = tiles.querySelector("[data-tiles-none]");
    var items = tiles.querySelectorAll("[data-tile]");
    var filter = function () {
      var want = find.value.trim().toLowerCase().replace(/\s+/g, "_");
      var shown = 0;
      items.forEach(function (li) {
        var ok = li.getAttribute("data-tile").indexOf(want) !== -1 && (!onlyPainted.checked || li.hasAttribute("data-painted"));
        li.hidden = !ok;
        if (ok) shown++;
      });
      none.classList.toggle("hidden", shown > 0);
    };
    find.addEventListener("input", filter);
    onlyPainted.addEventListener("change", filter);
  }

  // ---- The painter ----
  var root = document.querySelector("[data-paint]");
  if (!root) return;

  var MAX = 128;
  // The picture is square: W squares a side. "Squares on a side" changes it.
  var W = parseInt(root.getAttribute("data-w"), 10);
  if (!(W > 0 && W <= MAX && W === parseInt(root.getAttribute("data-h"), 10))) return;
  var isBlock = root.getAttribute("data-kind") === "block";

  function q(name) { return root.querySelector("[data-paint-" + name + "]"); }
  var canvas = q("canvas");
  var preview = q("preview");
  var cube = q("cube");
  var colour = q("colour");
  var solid = q("solid");
  var solidLabel = q("solid-label");
  var palette = q("palette");
  var undoBtn = q("undo");
  var redoBtn = q("redo");
  var gridBox = q("grid");
  var mirrorBox = q("mirror");
  var hue = q("hue");
  var bright = q("bright");
  var sideSel = q("side");
  var where = q("where");
  var form = q("form");
  var failed = q("failed");

  var ctx = canvas.getContext("2d");
  var pctx = preview.getContext("2d");
  var cctx = cube.getContext("2d");

  // The picture: 4 bytes a square (red, green, blue, alpha). This array is
  // the truth; the canvases are drawn from it.
  var px = new Uint8ClampedArray(W * W * 4);
  var cell = 1;
  var undo = [];
  var redo = [];
  var tool = "pencil";
  var ready = false;
  var changed = false;

  // layout sizes the canvases for W. One square of the picture is `cell`
  // canvas pixels; CSS scales the canvas to the room it has.
  function layout() {
    cell = Math.max(4, Math.floor(576 / W));
    canvas.width = W * cell;
    canvas.height = W * cell;
    var pscale = Math.max(1, Math.floor(64 / W));
    preview.width = W * 3 * pscale;
    preview.height = W * 3 * pscale;
  }

  function hex2(n) { return (n < 16 ? "0" : "") + n.toString(16); }
  function hexOf(i) { return "#" + hex2(px[i]) + hex2(px[i + 1]) + hex2(px[i + 2]); }

  // toCanvas returns the picture at its real size. shade below 1 makes it
  // darker (the sides of the block in the preview).
  function toCanvas(shade) {
    var c = document.createElement("canvas");
    c.width = W;
    c.height = W;
    var data = new Uint8ClampedArray(px);
    if (shade && shade !== 1) {
      for (var i = 0; i < data.length; i += 4) {
        data[i] *= shade; data[i + 1] *= shade; data[i + 2] *= shade;
      }
    }
    c.getContext("2d").putImageData(new ImageData(data, W, W), 0, 0);
    return c;
  }

  function draw() {
    ctx.clearRect(0, 0, canvas.width, canvas.height);
    var x, y, i;
    var half = cell / 2;
    // A checkerboard shows through see-through squares.
    ctx.fillStyle = "#ffffff";
    ctx.fillRect(0, 0, canvas.width, canvas.height);
    ctx.fillStyle = "#d5dae3";
    for (y = 0; y < W; y++) {
      for (x = 0; x < W; x++) {
        ctx.fillRect(x * cell, y * cell, half, half);
        ctx.fillRect(x * cell + half, y * cell + half, half, half);
      }
    }
    for (y = 0; y < W; y++) {
      for (x = 0; x < W; x++) {
        i = (y * W + x) * 4;
        if (px[i + 3] > 0) {
          ctx.fillStyle = "rgba(" + px[i] + "," + px[i + 1] + "," + px[i + 2] + "," + (px[i + 3] / 255) + ")";
          ctx.fillRect(x * cell, y * cell, cell, cell);
        }
      }
    }
    if (gridBox.checked && cell >= 6) {
      ctx.strokeStyle = "rgba(0,0,0,0.18)";
      ctx.lineWidth = 1;
      ctx.beginPath();
      for (x = 1; x < W; x++) { ctx.moveTo(x * cell + 0.5, 0); ctx.lineTo(x * cell + 0.5, canvas.height); }
      for (y = 1; y < W; y++) { ctx.moveTo(0, y * cell + 0.5); ctx.lineTo(canvas.width, y * cell + 0.5); }
      ctx.stroke();
    }
    if (mirrorBox.checked) {
      ctx.strokeStyle = "rgba(28,122,92,0.9)";
      ctx.lineWidth = 2;
      ctx.beginPath();
      ctx.moveTo(canvas.width / 2, 0);
      ctx.lineTo(canvas.width / 2, canvas.height);
      ctx.stroke();
    }

    var small = toCanvas(1);
    var ps = preview.width / 3;
    pctx.imageSmoothingEnabled = false;
    pctx.clearRect(0, 0, preview.width, preview.height);
    for (y = 0; y < 3; y++) {
      for (x = 0; x < 3; x++) pctx.drawImage(small, x * ps, y * ps, ps, ps);
    }
    drawCube(small);
    undoBtn.disabled = undo.length === 0;
    redoBtn.disabled = redo.length === 0;
  }

  // drawCube shows a block with the picture on its three visible sides,
  // the left and right ones darker, as the game lights a block. An item
  // is shown in an inventory slot instead.
  function drawCube(small) {
    var S = cube.width;
    cctx.setTransform(1, 0, 0, 1, 0, 0);
    cctx.clearRect(0, 0, S, S);
    cctx.imageSmoothingEnabled = false;
    if (!isBlock) {
      var pad = S * 0.14;
      cctx.fillStyle = "#8b8b8b";
      cctx.fillRect(pad, pad, S - 2 * pad, S - 2 * pad);
      cctx.fillStyle = "#373737";
      cctx.fillRect(pad, pad, S - 2 * pad, 4);
      cctx.fillRect(pad, pad, 4, S - 2 * pad);
      cctx.fillStyle = "#ffffff";
      cctx.fillRect(pad, S - pad - 4, S - 2 * pad, 4);
      cctx.fillRect(S - pad - 4, pad, 4, S - 2 * pad);
      cctx.drawImage(small, pad + 12, pad + 12, S - 2 * pad - 24, S - 2 * pad - 24);
      return;
    }
    var hw = S * 0.44;        // half the width of the block on the screen
    var qh = hw / 2;          // how far the top's corners go down
    var hh = S * 0.5;         // the height of a side
    var cx = S / 2;
    var top = (S - (2 * qh + hh)) / 2;
    var k = 1 / W;
    // Each side: the picture's square is mapped onto a slanted one.
    cctx.setTransform(hw * k, qh * k, -hw * k, qh * k, cx, top);
    cctx.drawImage(small, 0, 0);
    cctx.setTransform(hw * k, qh * k, 0, hh * k, cx - hw, top + qh);
    cctx.drawImage(toCanvas(0.8), 0, 0);
    cctx.setTransform(hw * k, -qh * k, 0, hh * k, cx, top + 2 * qh);
    cctx.drawImage(toCanvas(0.6), 0, 0);
    cctx.setTransform(1, 0, 0, 1, 0, 0);
  }

  function snapshot() { return { w: W, px: new Uint8ClampedArray(px) }; }
  function restore(s) {
    if (s.w !== W) {
      W = s.w;
      px = new Uint8ClampedArray(s.px);
      layout();
      sideSel.value = String(W);
    } else {
      px.set(s.px);
    }
  }

  function remember() {
    undo.push(snapshot());
    if (undo.length > 100) undo.shift();
    redo.length = 0;
    changed = true;
  }

  function setPalette() {
    var seen = {};
    var list = [];
    for (var i = 0; i < px.length && list.length < 32; i += 4) {
      if (px[i + 3] === 0) continue;
      var h = hexOf(i);
      if (!seen[h]) { seen[h] = 1; list.push(h); }
    }
    palette.textContent = "";
    list.forEach(function (h) {
      var b = document.createElement("button");
      b.type = "button";
      b.className = "size-7 rounded border border-slate-300 dark:border-slate-600";
      b.style.backgroundColor = h;
      b.title = h;
      b.setAttribute("aria-label", "Colour " + h);
      b.addEventListener("click", function () {
        colour.value = h;
        if (tool === "eraser" || tool === "pick" || tool === "lighten" || tool === "darken") setTool("pencil");
      });
      palette.appendChild(b);
    });
  }

  function setTool(name) {
    tool = name;
    root.querySelectorAll("[data-tool]").forEach(function (b) {
      b.setAttribute("aria-pressed", b.getAttribute("data-tool") === name ? "true" : "false");
    });
  }
  root.querySelectorAll("[data-tool]").forEach(function (b) {
    b.addEventListener("click", function () { setTool(b.getAttribute("data-tool")); });
  });

  function rgb() {
    var v = colour.value;
    return [parseInt(v.slice(1, 3), 16), parseInt(v.slice(3, 5), 16), parseInt(v.slice(5, 7), 16)];
  }
  function alpha() { return Math.round(parseInt(solid.value, 10) / 100 * 255); }
  solid.addEventListener("input", function () { solidLabel.textContent = solid.value + "%"; });

  // During one stroke Lighter and Darker change a square once, however
  // often the pointer passes over it.
  var touched = null;

  function putOne(x, y) {
    if (x < 0 || y < 0 || x >= W || y >= W) return;
    var i = (y * W + x) * 4;
    if (tool === "eraser") {
      px[i] = px[i + 1] = px[i + 2] = px[i + 3] = 0;
    } else if (tool === "lighten" || tool === "darken") {
      if (px[i + 3] === 0 || (touched && touched[y * W + x])) return;
      if (touched) touched[y * W + x] = 1;
      var d = tool === "lighten" ? 18 : -18;
      px[i] += d; px[i + 1] += d; px[i + 2] += d;
    } else {
      var c = rgb();
      px[i] = c[0]; px[i + 1] = c[1]; px[i + 2] = c[2]; px[i + 3] = alpha();
    }
  }

  function put(x, y) {
    putOne(x, y);
    if (mirrorBox.checked && W - 1 - x !== x) putOne(W - 1 - x, y);
  }

  // fill paints the square and every square of the same colour that
  // touches it.
  function fillOne(x, y) {
    var c = rgb();
    var a = alpha();
    var s = (y * W + x) * 4;
    var from = [px[s], px[s + 1], px[s + 2], px[s + 3]];
    if (from[0] === c[0] && from[1] === c[1] && from[2] === c[2] && from[3] === a) return;
    var stack = [[x, y]];
    while (stack.length) {
      var p = stack.pop();
      if (p[0] < 0 || p[1] < 0 || p[0] >= W || p[1] >= W) continue;
      var i = (p[1] * W + p[0]) * 4;
      if (px[i] !== from[0] || px[i + 1] !== from[1] || px[i + 2] !== from[2] || px[i + 3] !== from[3]) continue;
      px[i] = c[0]; px[i + 1] = c[1]; px[i + 2] = c[2]; px[i + 3] = a;
      stack.push([p[0] + 1, p[1]], [p[0] - 1, p[1]], [p[0], p[1] + 1], [p[0], p[1] - 1]);
    }
  }
  function fill(x, y) {
    fillOne(x, y);
    if (mirrorBox.checked && W - 1 - x !== x) fillOne(W - 1 - x, y);
  }

  function squareAt(ev, clamp) {
    var r = canvas.getBoundingClientRect();
    var x = Math.floor((ev.clientX - r.left) / r.width * W);
    var y = Math.floor((ev.clientY - r.top) / r.height * W);
    if (clamp) {
      x = Math.min(W - 1, Math.max(0, x));
      y = Math.min(W - 1, Math.max(0, y));
    }
    if (x < 0 || y < 0 || x >= W || y >= W) return null;
    return [x, y];
  }

  // line paints every square between two squares, so a fast stroke has no
  // gaps.
  function line(a, b) {
    var dx = Math.abs(b[0] - a[0]), dy = Math.abs(b[1] - a[1]);
    var sx = a[0] < b[0] ? 1 : -1, sy = a[1] < b[1] ? 1 : -1;
    var err = dx - dy, x = a[0], y = a[1];
    for (;;) {
      put(x, y);
      if (x === b[0] && y === b[1]) break;
      var e2 = 2 * err;
      if (e2 > -dy) { err -= dy; x += sx; }
      if (e2 < dx) { err += dx; y += sy; }
    }
  }

  // box paints the outline of the box between two corners.
  function box(a, b) {
    var x0 = Math.min(a[0], b[0]), x1 = Math.max(a[0], b[0]);
    var y0 = Math.min(a[1], b[1]), y1 = Math.max(a[1], b[1]);
    for (var x = x0; x <= x1; x++) { put(x, y0); put(x, y1); }
    for (var y = y0; y <= y1; y++) { put(x0, y); put(x1, y); }
  }

  var drawing = false;
  var last = null;
  var start = null;   // where a line or box began
  var before = null;  // the picture when it began

  canvas.addEventListener("pointerdown", function (ev) {
    if (!ready || ev.button > 0) return;
    var s = squareAt(ev, false);
    if (!s) return;
    ev.preventDefault();
    if (tool === "pick") {
      var i = (s[1] * W + s[0]) * 4;
      if (px[i + 3] > 0) {
        colour.value = hexOf(i);
        solid.value = String(Math.max(10, Math.round(px[i + 3] / 255 * 10) * 10));
        solidLabel.textContent = solid.value + "%";
        setTool("pencil");
      }
      return;
    }
    remember();
    if (tool === "fill") {
      fill(s[0], s[1]);
      draw();
      setPalette();
      return;
    }
    drawing = true;
    last = s;
    start = s;
    before = new Uint8ClampedArray(px);
    touched = new Uint8Array(W * W);
    canvas.setPointerCapture(ev.pointerId);
    put(s[0], s[1]);
    draw();
  });
  canvas.addEventListener("pointermove", function (ev) {
    var s = squareAt(ev, drawing);
    where.textContent = s ? (s[0] + 1) + ", " + (s[1] + 1) : "";
    if (!drawing || !s) return;
    if (tool === "line" || tool === "rect") {
      // Draw the shape again from where it began.
      px.set(before);
      if (tool === "line") line(start, s); else box(start, s);
    } else {
      line(last, s);
    }
    last = s;
    draw();
  });
  var stop = function () { if (drawing) { drawing = false; touched = null; before = null; setPalette(); } };
  canvas.addEventListener("pointerup", stop);
  canvas.addEventListener("pointercancel", stop);
  canvas.addEventListener("pointerleave", function () { where.textContent = ""; });

  function step(from, to) {
    if (!from.length || drawing) return;
    to.push(snapshot());
    restore(from.pop());
    changed = true;
    draw();
    setPalette();
  }
  undoBtn.addEventListener("click", function () { step(undo, redo); });
  redoBtn.addEventListener("click", function () { step(redo, undo); });

  var keys = { b: "pencil", e: "eraser", g: "fill", i: "pick", l: "line", r: "rect", u: "lighten", d: "darken" };
  document.addEventListener("keydown", function (ev) {
    var k = ev.key.toLowerCase();
    if ((ev.ctrlKey || ev.metaKey) && k === "z") {
      ev.preventDefault();
      if (ev.shiftKey) step(redo, undo); else step(undo, redo);
      return;
    }
    if (ev.ctrlKey || ev.metaKey || ev.altKey) return;
    // A key is a letter for a field that takes text, and a tool elsewhere:
    // also after a click on a box or a slider.
    var t = ev.target;
    var typing = t && (t.tagName === "SELECT" || t.tagName === "TEXTAREA" ||
      (t.tagName === "INPUT" && ["checkbox", "range", "color", "button", "submit"].indexOf(t.type) === -1));
    if (typing) return;
    if (keys[k]) setTool(keys[k]);
  });

  gridBox.addEventListener("change", draw);
  mirrorBox.addEventListener("change", draw);

  // ---- The whole picture ----

  // remap builds a new picture: square (x, y) takes the square that from
  // names in the old one.
  function remap(from) {
    var old = new Uint8ClampedArray(px);
    for (var y = 0; y < W; y++) {
      for (var x = 0; x < W; x++) {
        var s = from(x, y);
        var i = (y * W + x) * 4, j = (s[1] * W + s[0]) * 4;
        px[i] = old[j]; px[i + 1] = old[j + 1]; px[i + 2] = old[j + 2]; px[i + 3] = old[j + 3];
      }
    }
  }
  var moves = {
    // Moving wraps: what leaves on one side comes back on the other, so a
    // block's edges can be brought to the middle and painted to fit.
    left: function (x, y) { return [(x + 1) % W, y]; },
    right: function (x, y) { return [(x + W - 1) % W, y]; },
    up: function (x, y) { return [x, (y + 1) % W]; },
    down: function (x, y) { return [x, (y + W - 1) % W]; },
    flipx: function (x, y) { return [W - 1 - x, y]; },
    flipy: function (x, y) { return [x, W - 1 - y]; },
    turn: function (x, y) { return [y, W - 1 - x]; }
  };
  root.querySelectorAll("[data-paint-do]").forEach(function (b) {
    b.addEventListener("click", function () {
      if (!ready || drawing) return;
      remember();
      remap(moves[b.getAttribute("data-paint-do")]);
      draw();
    });
  });

  // Colour sliders work on a copy of the picture taken when the slider
  // was first moved, and become one step for Undo when it is let go.
  var base = null;
  function hsl(r, g, b) {
    r /= 255; g /= 255; b /= 255;
    var mx = Math.max(r, g, b), mn = Math.min(r, g, b);
    var h = 0, s = 0, l = (mx + mn) / 2;
    if (mx !== mn) {
      var d = mx - mn;
      s = l > 0.5 ? d / (2 - mx - mn) : d / (mx + mn);
      if (mx === r) h = (g - b) / d + (g < b ? 6 : 0);
      else if (mx === g) h = (b - r) / d + 2;
      else h = (r - g) / d + 4;
      h /= 6;
    }
    return [h, s, l];
  }
  function hueTo(p, q2, t) {
    if (t < 0) t += 1;
    if (t > 1) t -= 1;
    if (t < 1 / 6) return p + (q2 - p) * 6 * t;
    if (t < 1 / 2) return q2;
    if (t < 2 / 3) return p + (q2 - p) * (2 / 3 - t) * 6;
    return p;
  }
  function recolour() {
    if (!ready || drawing) return;
    if (!base) base = snapshot();
    var turn = parseInt(hue.value, 10) / 360;
    var lift = parseInt(bright.value, 10) / 100;
    var src = base.px;
    for (var i = 0; i < src.length; i += 4) {
      if (src[i + 3] === 0) continue;
      var c = hsl(src[i], src[i + 1], src[i + 2]);
      var h = (c[0] + turn + 1) % 1;
      var l = Math.min(1, Math.max(0, c[2] + lift));
      var q2 = l < 0.5 ? l * (1 + c[1]) : l + c[1] - l * c[1];
      var p = 2 * l - q2;
      px[i] = Math.round(hueTo(p, q2, h + 1 / 3) * 255);
      px[i + 1] = Math.round(hueTo(p, q2, h) * 255);
      px[i + 2] = Math.round(hueTo(p, q2, h - 1 / 3) * 255);
    }
    draw();
  }
  function recolourDone() {
    if (!base) return;
    undo.push(base);
    if (undo.length > 100) undo.shift();
    redo.length = 0;
    changed = true;
    base = null;
    hue.value = "0";
    bright.value = "0";
    draw();
    setPalette();
  }
  hue.addEventListener("input", recolour);
  bright.addEventListener("input", recolour);
  hue.addEventListener("change", recolourDone);
  bright.addEventListener("change", recolourDone);

  // More or fewer squares: each square becomes several, or several become
  // the one in their corner.
  sideSel.addEventListener("change", function () {
    var n = parseInt(sideSel.value, 10);
    if (!ready || drawing || !(n > 0 && n <= MAX) || n === W) { sideSel.value = String(W); return; }
    remember();
    var old = px, ow = W;
    W = n;
    px = new Uint8ClampedArray(W * W * 4);
    for (var y = 0; y < W; y++) {
      for (var x = 0; x < W; x++) {
        var i = (y * W + x) * 4;
        var j = (Math.floor(y * ow / W) * ow + Math.floor(x * ow / W)) * 4;
        px[i] = old[j]; px[i + 1] = old[j + 1]; px[i + 2] = old[j + 2]; px[i + 3] = old[j + 3];
      }
    }
    layout();
    draw();
    setPalette();
  });

  // load reads a picture from the portal into an array of W by W squares.
  function load(url, then) {
    var img = new Image();
    img.onload = function () {
      var c = document.createElement("canvas");
      c.width = W;
      c.height = W;
      var cx = c.getContext("2d");
      cx.imageSmoothingEnabled = false;
      cx.drawImage(img, 0, 0, W, W);
      then(cx.getImageData(0, 0, W, W).data);
    };
    img.onerror = function () { failed.classList.remove("hidden"); };
    img.src = url;
  }

  q("orig").addEventListener("click", function () {
    if (!ready || drawing) return;
    load(root.getAttribute("data-orig"), function (data) {
      remember();
      px.set(data);
      draw();
      setPalette();
    });
  });

  form.addEventListener("submit", function (ev) {
    if (!ready) { ev.preventDefault(); return; }
    form.elements.png.value = toCanvas(1).toDataURL("image/png");
    changed = false;
  });
  window.addEventListener("beforeunload", function (ev) {
    if (changed) { ev.preventDefault(); ev.returnValue = ""; }
  });

  layout();
  load(root.getAttribute("data-src"), function (data) {
    px.set(data);
    ready = true;
    draw();
    setPalette();
    // Start with a colour of the picture.
    for (var i = 0; i < px.length; i += 4) {
      if (px[i + 3] === 255) { colour.value = hexOf(i); break; }
    }
  });
})();
