// Copies third-party front-end assets out of node_modules into web/, so the
// server embeds them and never loads anything from a CDN.
//
//   node vendor.mjs
//
// Run by `make vendor`. The outputs are committed.
import { copyFileSync, mkdirSync, readFileSync, writeFileSync, readdirSync, rmSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const web = join(here, "..", "..", "web");
const mods = join(here, "node_modules");

// Heroicons 20/solid, one template partial per icon: {{template "icon-<name>" "<classes>"}}.
// Add a name here, run `make vendor`, commit the new partial.
const icons = [
  "arrow-path",
  "puzzle-piece",
  "photo",
  "paint-brush",
  "pencil",
  "eye-dropper",
  "arrow-uturn-left",
  "arrow-uturn-right",
  "arrow-up-tray",
  "arrow-down-tray",
  "adjustments-horizontal",
  "pencil-square",
  "play",
  "stop",
  "trash",
  "arrow-right-on-rectangle",
  "bars-3",
  "chat-bubble-left-right",
  "check",
  "chevron-double-left",
  "chevron-double-right",
  "chevron-down",
  "chevron-left",
  "chevron-right",
  "clipboard-document-list",
  "cog-6-tooth",
  "cube",
  "exclamation-triangle",
  "key",
  "lock-closed",
  "moon",
  "plus",
  "server-stack",
  "shield-check",
  "sun",
  "user-circle",
  "users",
  "x-mark",
];

function copy(from, to) {
  mkdirSync(dirname(to), { recursive: true });
  copyFileSync(from, to);
}

copy(join(mods, "alpinejs", "dist", "cdn.min.js"), join(web, "static", "vendor", "alpine.min.js"));
copy(
  join(mods, "@fontsource-variable", "inter", "files", "inter-latin-wght-normal.woff2"),
  join(web, "static", "fonts", "inter-latin-wght-normal.woff2"),
);

const iconDir = join(web, "templates", "partials", "icons");
mkdirSync(iconDir, { recursive: true });
for (const f of readdirSync(iconDir)) rmSync(join(iconDir, f));
for (const name of icons) {
  const svg = readFileSync(join(mods, "heroicons", "20", "solid", `${name}.svg`), "utf8");
  if (!svg.includes('aria-hidden="true"') || svg.includes("class=")) {
    throw new Error(`unexpected heroicons markup for ${name}`);
  }
  const out = svg.trim().replace("<svg ", '<svg class="{{.}}" ');
  writeFileSync(join(iconDir, `${name}.html`), `{{define "icon-${name}"}}${out}{{end}}\n`);
}
console.log(`vendored alpine, inter and ${icons.length} icons`);
