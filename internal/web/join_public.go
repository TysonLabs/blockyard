package web

import (
	"bytes"
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"strings"

	"github.com/TysonLabs/blockyard/internal/store"
)

// The join page that the public file listener serves. It is one fixed
// page with one fixed stylesheet: no script, no form, no cookie, and
// nothing of the portal. Every value on it is escaped by html/template.

const joinCSS = `:root{color-scheme:light dark;--bg:#edf0f4;--card:#fff;--ink:#171c26;--soft:#4d566b;--line:#dde2ea;--accent:#1c7a5c;--accent-ink:#fff;--code:#f7f8fa}
@media (prefers-color-scheme:dark){:root{--bg:#0e121a;--card:#171c26;--ink:#f7f8fa;--soft:#b9c1cf;--line:#232a38;--accent:#3fd9ac;--accent-ink:#0e121a;--code:#232a38}}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--ink);font:16px/1.5 ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}
main{max-width:42rem;margin:0 auto;padding:2rem 1rem 3rem}
h1{font-size:1.6rem;line-height:1.2;margin:0 0 .25rem;overflow-wrap:anywhere}
h2{font-size:1rem;margin:0 0 .5rem}
p{margin:.5rem 0}
.lead{color:var(--soft);margin:0 0 1.5rem}
section{background:var(--card);border:1px solid var(--line);border-radius:.75rem;padding:1.1rem 1.25rem;margin:0 0 1rem}
.n{display:inline-block;width:1.6rem;height:1.6rem;border-radius:50%;background:var(--accent);color:var(--accent-ink);text-align:center;font-weight:700;font-size:.9rem;line-height:1.6rem;margin-right:.4rem}
code{display:inline-block;background:var(--code);border:1px solid var(--line);border-radius:.4rem;padding:.15rem .5rem;font:600 1.05rem ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;overflow-wrap:anywhere;user-select:all}
a{color:var(--accent)}
a:focus-visible{outline:2px solid var(--accent);outline-offset:2px}
.btn{display:inline-block;background:var(--accent);color:var(--accent-ink);font-weight:700;text-decoration:none;border-radius:.5rem;padding:.6rem 1rem;margin:.25rem 0}
ul{margin:.5rem 0 0;padding-left:1.2rem}
li{margin:.15rem 0;overflow-wrap:anywhere}
.soft{color:var(--soft);font-size:.9rem}
footer{color:var(--soft);font-size:.8rem;text-align:center;margin-top:1.5rem}
`

var joinTmpl = template.Must(template.New("join").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow">
<title>Join {{.Name}}</title>
<link rel="stylesheet" href="/j/join.css">
</head>
<body>
<main>
<h1>Join {{.Name}}</h1>
<p class="lead">A Minecraft server. This page says what you need to play on it.</p>

<section>
<h2><span class="n">1</span>The game</h2>
<p>Minecraft: Java Edition{{if .Version}}, version <strong>{{.Version}}</strong>{{else}}, the newest version{{end}}.</p>
</section>

<section>
<h2><span class="n">2</span>Mods</h2>
{{if .Stale}}
<p>The mods of this server changed, and this page is not up to date yet. Ask the person who runs the server.</p>
{{else if .Modpack}}
<p>This server uses mods. The modpack file sets up your game with the mods below.</p>
<p><a class="btn" href="{{.Modpack}}" download>Download the modpack file</a></p>
<p>Open the file with a launcher that reads Modrinth modpacks, for example the Modrinth App or Prism Launcher. It installs Minecraft {{.Version}} with Fabric {{.Loader}} and the mods, from Modrinth.</p>
<ul>{{range .Mods}}<li><a href="https://modrinth.com/mod/{{.Slug}}" rel="noopener noreferrer">{{.Title}}</a> {{.Version}}{{if .Optional}} <span class="soft">(you can play without it)</span>{{end}}</li>{{end}}</ul>
{{else if .Mods}}
<p>This server uses mods. Install Fabric and {{if eq (len .Mods) 1}}this mod{{else}}these mods{{end}} for your Minecraft version:</p>
<ul>{{range .Mods}}<li><a href="https://modrinth.com/mod/{{.Slug}}" rel="noopener noreferrer">{{.Title}}</a> {{.Version}}{{if .Optional}} <span class="soft">(you can play without it)</span>{{end}}</li>{{end}}</ul>
{{else}}
<p>You need no mods.</p>
{{end}}
</section>

<section>
<h2><span class="n">3</span>The address</h2>
{{if .Address}}
<p>In the game, select Multiplayer, then Add Server, and type this address:</p>
<p><code>{{.Address}}</code></p>
{{else}}
<p>Ask the person who runs the server for the address.</p>
{{end}}
{{if .Pack}}<p class="soft">The server has its own texture pack. Your game asks you about it when you join{{if .PackRequired}}, and you must accept it to play{{end}}.</p>{{end}}
</section>

<footer>Only people who have this link can see this page.</footer>
</main>
</body>
</html>
`))

type joinPage struct {
	Name         string
	Version      string // "" = the newest
	Address      string
	Mods         []store.JoinMod
	Modpack      string // link, or ""
	Loader       string
	Stale        bool
	Pack         bool
	PackRequired bool
}

// serveJoin answers /j/... on the public listener. rest is the path after
// "/j/".
func (f *FileServer) serveJoin(w http.ResponseWriter, r *http.Request, rest string) {
	h := w.Header()
	notFound := func() { http.Error(w, "not found", http.StatusNotFound) }
	if rest == "join.css" {
		h.Set("Content-Type", "text/css; charset=utf-8")
		h.Set("Cache-Control", "public, max-age=3600")
		w.Write([]byte(joinCSS))
		return
	}
	id, wantPack := strings.CutSuffix(rest, ".mrpack")
	pj, err := f.store.JoinByPublicID(r.Context(), id)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			f.log.Error("public join page read failed", "error", err)
			h.Set("Retry-After", "30")
			http.Error(w, "try again", http.StatusServiceUnavailable)
			return
		}
		notFound()
		return
	}
	h.Set("Cache-Control", "no-store")
	hasPack := pj.Join.HasModpack && pj.Fresh
	if wantPack {
		if !hasPack {
			notFound()
			return
		}
		data, err := f.store.JoinModpack(r.Context(), id)
		if err != nil {
			notFound()
			return
		}
		h.Set("Content-Type", "application/x-modrinth-modpack+zip")
		h.Set("Content-Disposition", `attachment; filename="server-`+strconv.FormatInt(pj.Server.ID, 10)+`.mrpack"`)
		h.Set("Content-Length", strconv.Itoa(len(data)))
		w.Write(data)
		return
	}
	page := joinPage{Name: pj.Server.Name, Stale: !pj.Fresh, Loader: pj.Join.Doc.Loader}
	if pj.Server.Version != "LATEST" {
		page.Version = pj.Server.Version
	}
	if host := pj.Settings.PublicHost; host != "" {
		page.Address = host
		if pj.Server.Port != 25565 {
			page.Address += ":" + strconv.Itoa(pj.Server.Port)
		}
	}
	if pj.Fresh {
		page.Mods = pj.Join.Doc.Mods
	}
	if hasPack {
		page.Modpack = "/j/" + id + ".mrpack"
	}
	if store.PackLinkFor(pj.Settings, pj.Pack) != nil {
		page.Pack, page.PackRequired = true, pj.Pack.Required
	}
	var buf bytes.Buffer
	if err := joinTmpl.Execute(&buf, page); err != nil {
		f.log.Error("public join page render failed", "error", err)
		http.Error(w, "try again", http.StatusServiceUnavailable)
		return
	}
	// A page, so not the sandbox of a file: it may load its one stylesheet
	// and nothing else, run nothing and post nothing.
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	w.Write(buf.Bytes())
}
