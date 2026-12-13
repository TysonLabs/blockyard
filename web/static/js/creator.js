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

  var W = parseInt(root.getAttribute("data-w"), 10);
  var H = parseInt(root.getAttribute("data-h"), 10);
  if (!(W > 0 && H > 0 && W <= 64 && H <= 64)) return;

  var canvas = root.querySelector("[data-paint-canvas]");
  var preview = root.querySelector("[data-paint-preview]");
  var colour = root.querySelector("[data-paint-colour]");
  var palette = root.querySelector("[data-paint-palette]");
  var undoBtn = root.querySelector("[data-paint-undo]");
  var redoBtn = root.querySelector("[data-paint-redo]");
  var form = root.querySelector("[data-paint-form]");
  var failed = root.querySelector("[data-paint-failed]");

  // One square of the picture is `cell` canvas pixels. The canvas is drawn
  // at that size and scaled by CSS to the room it has.
  var cell = Math.max(8, Math.floor(576 / Math.max(W, H)));
  canvas.width = W * cell;
  canvas.height = H * cell;
  var ctx = canvas.getContext("2d");
  var pctx = preview.getContext("2d");
  var pscale = Math.max(1, Math.floor(64 / Math.max(W, H)));
  preview.width = W * 3 * pscale;
  preview.height = H * 3 * pscale;

  // The picture: 4 bytes a square (red, green, blue, alpha). This array is
  // the truth; the canvases are drawn from it.
  var px = new Uint8ClampedArray(W * H * 4);
  var undo = [];
  var redo = [];
  var tool = "pencil";
  var ready = false;
  var changed = false;

  function hex2(n) { return (n < 16 ? "0" : "") + n.toString(16); }
  function hexOf(i) { return "#" + hex2(px[i]) + hex2(px[i + 1]) + hex2(px[i + 2]); }

  function draw() {
    ctx.clearRect(0, 0, canvas.width, canvas.height);
    var x, y, i;
    for (y = 0; y < H; y++) {
      for (x = 0; x < W; x++) {
        // A checkerboard shows through see-through squares.
        var half = cell / 2;
        ctx.fillStyle = "#ffffff";
        ctx.fillRect(x * cell, y * cell, cell, cell);
        ctx.fillStyle = "#d5dae3";
        ctx.fillRect(x * cell, y * cell, half, half);
        ctx.fillRect(x * cell + half, y * cell + half, half, half);
        i = (y * W + x) * 4;
        if (px[i + 3] > 0) {
          ctx.fillStyle = "rgba(" + px[i] + "," + px[i + 1] + "," + px[i + 2] + "," + (px[i + 3] / 255) + ")";
          ctx.fillRect(x * cell, y * cell, cell, cell);
        }
      }
    }
    ctx.strokeStyle = "rgba(0,0,0,0.18)";
    ctx.lineWidth = 1;
    ctx.beginPath();
    for (x = 1; x < W; x++) { ctx.moveTo(x * cell + 0.5, 0); ctx.lineTo(x * cell + 0.5, canvas.height); }
    for (y = 1; y < H; y++) { ctx.moveTo(0, y * cell + 0.5); ctx.lineTo(canvas.width, y * cell + 0.5); }
    ctx.stroke();

    var small = toCanvas();
    pctx.imageSmoothingEnabled = false;
    pctx.clearRect(0, 0, preview.width, preview.height);
    for (y = 0; y < 3; y++) {
      for (x = 0; x < 3; x++) {
        pctx.drawImage(small, x * W * pscale, y * H * pscale, W * pscale, H * pscale);
      }
    }
    undoBtn.disabled = undo.length === 0;
    redoBtn.disabled = redo.length === 0;
  }

  // toCanvas returns the picture at its real size.
  function toCanvas() {
    var c = document.createElement("canvas");
    c.width = W;
    c.height = H;
    c.getContext("2d").putImageData(new ImageData(new Uint8ClampedArray(px), W, H), 0, 0);
    return c;
  }

  function remember() {
    undo.push(new Uint8ClampedArray(px));
    if (undo.length > 100) undo.shift();
    redo.length = 0;
    changed = true;
  }

  function setPalette() {
    var seen = {};
    var list = [];
    for (var i = 0; i < px.length; i += 4) {
      if (px[i + 3] === 0) continue;
      var h = hexOf(i);
      if (!seen[h]) { seen[h] = 1; list.push(h); }
    }
    palette.textContent = "";
    list.slice(0, 32).forEach(function (h) {
      var b = document.createElement("button");
      b.type = "button";
      b.className = "size-7 rounded border border-slate-300 dark:border-slate-600";
      b.style.backgroundColor = h;
      b.title = h;
      b.setAttribute("aria-label", "Colour " + h);
      b.addEventListener("click", function () { colour.value = h; if (tool === "eraser" || tool === "pick") setTool("pencil"); });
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

  function put(x, y) {
    var i = (y * W + x) * 4;
    if (tool === "eraser") {
      px[i] = px[i + 1] = px[i + 2] = px[i + 3] = 0;
    } else {
      var c = rgb();
      px[i] = c[0]; px[i + 1] = c[1]; px[i + 2] = c[2]; px[i + 3] = 255;
    }
  }

  // fill paints the square and every square of the same colour that
  // touches it.
  function fill(x, y) {
    var c = rgb();
    var s = (y * W + x) * 4;
    var from = [px[s], px[s + 1], px[s + 2], px[s + 3]];
    if (from[0] === c[0] && from[1] === c[1] && from[2] === c[2] && from[3] === 255) return;
    var stack = [[x, y]];
    while (stack.length) {
      var p = stack.pop();
      if (p[0] < 0 || p[1] < 0 || p[0] >= W || p[1] >= H) continue;
      var i = (p[1] * W + p[0]) * 4;
      if (px[i] !== from[0] || px[i + 1] !== from[1] || px[i + 2] !== from[2] || px[i + 3] !== from[3]) continue;
      px[i] = c[0]; px[i + 1] = c[1]; px[i + 2] = c[2]; px[i + 3] = 255;
      stack.push([p[0] + 1, p[1]], [p[0] - 1, p[1]], [p[0], p[1] + 1], [p[0], p[1] - 1]);
    }
  }

  function squareAt(ev) {
    var r = canvas.getBoundingClientRect();
    var x = Math.floor((ev.clientX - r.left) / r.width * W);
    var y = Math.floor((ev.clientY - r.top) / r.height * H);
    if (x < 0 || y < 0 || x >= W || y >= H) return null;
    return [x, y];
  }

  var drawing = false;
  var last = null;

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

  canvas.addEventListener("pointerdown", function (ev) {
    if (!ready || ev.button > 0) return;
    var s = squareAt(ev);
    if (!s) return;
    ev.preventDefault();
    if (tool === "pick") {
      var i = (s[1] * W + s[0]) * 4;
      if (px[i + 3] > 0) { colour.value = hexOf(i); setTool("pencil"); }
      return;
    }
    remember();
    if (tool === "fill") {
      fill(s[0], s[1]);
      draw();
      return;
    }
    drawing = true;
    last = s;
    canvas.setPointerCapture(ev.pointerId);
    put(s[0], s[1]);
    draw();
  });
  canvas.addEventListener("pointermove", function (ev) {
    if (!drawing) return;
    var s = squareAt(ev);
    if (!s) return;
    line(last, s);
    last = s;
    draw();
  });
  var stop = function () { if (drawing) { drawing = false; setPalette(); } };
  canvas.addEventListener("pointerup", stop);
  canvas.addEventListener("pointercancel", stop);

  function step(from, to) {
    if (!from.length) return;
    to.push(new Uint8ClampedArray(px));
    px.set(from.pop());
    changed = true;
    draw();
    setPalette();
  }
  undoBtn.addEventListener("click", function () { step(undo, redo); });
  redoBtn.addEventListener("click", function () { step(redo, undo); });
  document.addEventListener("keydown", function (ev) {
    if (!(ev.ctrlKey || ev.metaKey) || ev.key.toLowerCase() !== "z") return;
    ev.preventDefault();
    if (ev.shiftKey) step(redo, undo); else step(undo, redo);
  });

  // load reads a picture from the portal into the array.
  function load(url, then) {
    var img = new Image();
    img.onload = function () {
      var c = document.createElement("canvas");
      c.width = W;
      c.height = H;
      var cx = c.getContext("2d");
      cx.drawImage(img, 0, 0, W, H);
      then(cx.getImageData(0, 0, W, H).data);
    };
    img.onerror = function () { failed.classList.remove("hidden"); };
    img.src = url;
  }

  root.querySelector("[data-paint-orig]").addEventListener("click", function () {
    if (!ready) return;
    load(root.getAttribute("data-orig"), function (data) {
      remember();
      px.set(data);
      draw();
      setPalette();
    });
  });

  form.addEventListener("submit", function (ev) {
    if (!ready) { ev.preventDefault(); return; }
    form.elements.png.value = toCanvas().toDataURL("image/png");
    changed = false;
  });
  window.addEventListener("beforeunload", function (ev) {
    if (changed) { ev.preventDefault(); ev.returnValue = ""; }
  });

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
