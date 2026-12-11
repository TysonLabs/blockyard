# UI conventions

Pages are Go templates with Tailwind CSS v4 utility classes and Alpine.js for small
interactions. Everything is compiled or vendored into the binary; nothing loads from a CDN.

## Build

| Command | When | Output (committed) |
|---|---|---|
| `make css` | You used a class that is not in `tw.css` yet, or changed `tools/css/input.css` | `web/static/css/tw.css` |
| `make vendor` | You added an icon name to `tools/css/vendor.mjs`, or bumped Alpine or Inter | `web/static/vendor/alpine.min.js`, `web/static/fonts/`, `web/templates/partials/icons/` |
| `make css-check` | CI | Fails when the committed `tw.css` is stale |

A class compiles only when its name appears literally in `web/templates` or `web/static/js`.
Do not build class names from pieces.

## Theme

Two colour ramps carry the look: a cool **slate** for neutrals and a mint-teal **emerald**
for actions. They are defined once in the `@theme` block of `tools/css/input.css`.

- Canvas `bg-slate-100` / `dark:bg-slate-950`. Cards are white / `dark:bg-slate-900`.
- Emerald means interactive: buttons, links, the active nav item. Never decoration.
- Status colours: success emerald, warning amber, info sky, danger **rose** (never red).
- Always write the `dark:` pair with a light class.
- Text on a white card may be `slate-500`. Text on the canvas is `slate-600` or darker.
  `slate-400` is for icons and placeholders only: it fails contrast as text.

## Shell

`layouts/app.html` is the signed-in shell: a fixed sidebar (`w-72`, collapsing to a `w-18`
icon rail at desktop widths) and a fixed top bar (`h-16`) with the rail toggle, a breadcrumb
(`Blockyard › page title`), the theme toggle and the account menu. On a phone the sidebar is
a slide-over; while it is closed it is `invisible`, so the keyboard cannot reach its links.
`layouts/auth.html` is the centred card for sign-in and setup.

A page supplies only `{{define "content"}}`. The handler sets `Title` and `ActiveNav`.

## Components

Use the classes in the components layer of `input.css`. Never hand-write their colours.

| Need | Use |
|---|---|
| Main action | `btn-primary` |
| Other action | `btn-secondary` |
| Destructive action | `btn-danger` (`btn-danger-solid` only for a final confirm) |
| Small size | add `btn-sm` |
| Status | `<span class="{{pill "active"}}">`: the `pill` template func maps a state to a class |
| Text field, select | `field`, with `field-label` and `field-help` |
| Card | `card` |
| Refused form | `{{template "form-error" .Error}}` at the top of the form |
| Failed list read | `{{template "load-error" "…"}}` in place of the table. A failed read is never shown as an empty list |
| Icon | `{{template "icon-<name>" "size-4"}}` (Heroicons 20/solid) |

Rules:

- **No modals.** Add and edit on their own pages.
- **Destructive actions use the two-step confirm**: put `data-confirm` (and optionally
  `data-confirm-ok="Disable?"`) on the form. The first click swaps the button for
  `Confirm / Cancel` for 4 seconds. `web/static/js/app.js` does this for every form; do not
  build confirm state on a page. Put destructive actions in a rose-bordered "Danger zone"
  card at the bottom.
- **Every POST form** carries `<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">`.
  Submit buttons disable themselves on submit (also global).
- **Every label names its field** (`for` and `id`).
- **Do not remove focus outlines.** The base layer gives every focusable element a visible
  2px outline.
- **Messages after a redirect** are flash codes from the closed list in
  `internal/web/render.go`. The cookie carries a code, never text.
- **Times** go through `{{datetime .At}}`. Memory sizes go through `{{gb .MemoryMB}}`.
- **A server's status** is `<span class="{{pill .St.Code}}">{{statusLabel .St.Code}}</span>`.
- **A page that shows something changing** (a server starting) puts
  `<div hidden data-refresh="4"></div>` on the page. `app.js` reloads the page after that
  many seconds, and waits while a person types or has a confirm step open.
- **A log box** carries `data-scroll-end`, so it opens at its newest line. Log lines are
  untrusted text: print them with `{{.}}` only.

## No page data inside Alpine expressions

Alpine evaluates the text of `x-data`, `x-text`, `:class`, `@click` and similar attributes
as JavaScript. A name such as `O'Brien` inside `x-data="{ name: '{{.Name}}' }"` breaks the
expression, and a crafted one runs as script. So:

```html
<!-- Right: the value sits in a data attribute; the expression reads the dataset. -->
<span data-name="{{.User.DisplayName}}" x-data="{ av: window.Blockyard.identityAvatar($el.dataset.name) }" x-text="av.initials"></span>

<!-- Wrong: page data inside the expression. -->
<span x-data="{ name: '{{.User.DisplayName}}' }"></span>
```

Never use `x-html`. `TestPages_EscapeNamesAndKeepThemOutOfScript` checks the pages that
show a person's name.

The Content Security Policy also blocks inline `<script>`, `<style>`, `style="…"` and
`on…="…"` attributes. Put script in `web/static/js/app.js`.
