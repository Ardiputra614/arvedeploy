package nginx

import "strings"

// The pages below are served by nginx itself, so they work while the app is
// down: one when the app cannot be reached (502/503/504 from the upstream)
// and one for the maintenance mode. Each one is a single-quoted nginx string,
// so it must not contain ' or $ or a backslash or a newline, and it must stay
// below nginx's 4096-byte parameter limit (TestPagesAreSafeForNginx checks
// this with the longest hostname). No external assets: the illustration is an
// inline SVG and the page also works offline and in dark mode.

const (
	// downRetrySeconds is short: the app is usually back after a restart.
	downRetrySeconds = "30"
	// maintenanceRetrySeconds matches the manual maintenance mode.
	maintenanceRetrySeconds = "3600"
)

const pageStyle = `:root{--bg:#f5f7f8;--fg:#1c2b33;--mu:#52666f;--w:#fff;--b:#e1e8eb;--a:#2f7cf6;--o:#f5a524}` +
	`@media (prefers-color-scheme:dark){:root{--bg:#11181c;--fg:#e8eef0;--mu:#9fb0b7;--w:#1b2429;--b:#2a363d;--a:#5b9bff}}` +
	`body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;font-family:system-ui,sans-serif;background:var(--bg);color:var(--fg);text-align:center;padding:24px;box-sizing:border-box}` +
	`main{max-width:420px}svg{width:min(240px,70vw);height:auto;margin-bottom:20px}` +
	`h1{font-size:1.5rem;margin:0 0 12px}p{margin:0 0 12px;line-height:1.6;color:var(--mu)}b{color:var(--fg);word-break:break-all}` +
	`a{display:inline-block;margin-top:8px;padding:10px 20px;border-radius:999px;background:var(--a);color:#fff;text-decoration:none;font-weight:600}` +
	`small{display:block;margin-top:16px;color:var(--mu)}` +
	`.w{fill:var(--w)}.b{fill:var(--b)}.a{fill:var(--a)}.o{fill:var(--o)}` +
	`.g{fill:none;stroke:var(--a);stroke-width:9;stroke-dasharray:6 5.5}` +
	`.r{transform-origin:100px 70px;animation:r 6s linear infinite}@keyframes r{to{transform:rotate(360deg)}}` +
	`.p{animation:p 1.2s infinite}.p+.p{animation-delay:.3s}.p+.p+.p{animation-delay:.6s}@keyframes p{50%{opacity:.2}}` +
	`@media (prefers-reduced-motion:reduce){.r,.p{animation:none}}`

// pageArt draws a browser window with a turning gear; extra adds the part
// that tells the two pages apart (waiting dots or a wrench).
func pageArt(extra string) string {
	return `<svg viewBox="0 0 200 140" role="img" aria-hidden="true">` +
		`<ellipse cx="100" cy="130" rx="72" ry="6" class="b"/>` +
		`<rect x="28" y="16" width="144" height="104" rx="12" class="w"/>` +
		`<path d="M28 28a12 12 0 0 1 12-12h120a12 12 0 0 1 12 12v6H28z" class="b"/>` +
		`<circle cx="40" cy="25" r="3" class="o"/><circle cx="50" cy="25" r="3" class="a"/><circle cx="60" cy="25" r="3" class="a"/>` +
		`<g class="r"><circle cx="100" cy="70" r="22" class="g"/><circle cx="100" cy="70" r="19" class="a"/><circle cx="100" cy="70" r="7" class="w"/></g>` +
		extra + `</svg>`
}

const downArt = `<g class="a"><circle class="p" cx="88" cy="106" r="3.5"/><circle class="p" cx="100" cy="106" r="3.5"/><circle class="p" cx="112" cy="106" r="3.5"/></g>`

const wrenchArt = `<g transform="rotate(40 152 96)" class="o"><rect x="148" y="84" width="8" height="34" rx="4"/><circle cx="152" cy="82" r="10"/><rect x="149" y="70" width="6" height="12" class="w"/></g>`

func renderPage(title, heading, body, refresh, art string) string {
	var b strings.Builder
	b.WriteString(`<!doctype html><html lang="id"><head><meta charset="utf-8">`)
	b.WriteString(`<meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex">`)
	b.WriteString(`<meta http-equiv="refresh" content="` + refresh + `"><title>` + title + `</title><style>` + pageStyle + `</style></head>`)
	b.WriteString(`<body><main>` + art + `<h1>` + heading + `</h1>` + body + `</main></body></html>`)
	return b.String()
}

// downPage is shown when nginx cannot reach the app (stopped, restarting,
// crashed or still starting). hostname has passed ValidateHostname, so it
// holds only letters, digits, dots and hyphens.
func downPage(hostname string) string {
	return renderPage("Sebentar lagi kembali", "Sebentar lagi kembali",
		`<p><b>`+hostname+`</b> sedang dimulai ulang atau belum siap menerima pengunjung.</p>`+
			`<p>Halaman ini mencoba lagi sendiri setiap 20 detik.</p><a href="">Coba lagi sekarang</a>`,
		"20", pageArt(downArt))
}

// maintenancePage is the page of the manual maintenance mode.
func maintenancePage(hostname string) string {
	return renderPage("Sedang dalam pemeliharaan", "Sedang dalam pemeliharaan",
		`<p>Kami sedang memperbarui <b>`+hostname+`</b>.<br>Silakan coba lagi beberapa saat lagi.</p>`+
			`<small>Halaman ini memuat ulang sendiri setiap menit.</small>`,
		"60", pageArt(wrenchArt))
}

// API clients that ask for JSON get a short JSON body instead of the page.
const (
	downJSON        = `{"error":"service_unavailable","message":"Layanan sedang dimulai ulang. Coba lagi beberapa saat lagi.","retry_after":30}`
	maintenanceJSON = `{"error":"maintenance","message":"Layanan sedang dalam pemeliharaan. Coba lagi beberapa saat lagi.","retry_after":3600}`
)
