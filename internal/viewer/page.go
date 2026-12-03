package viewer

import (
	"path/filepath"
	"strconv"
	"strings"

	"github.com/meshy-dev/meshy-cli/internal/js"
)

// cdn is the three.js release the page loads.
const cdn = "https://cdn.jsdelivr.net/npm/three@0.170.0"

// modules are the jsDelivr files the page loads (its imports and theirs),
// with the Subresource Integrity hashes the import map checks.
var modules = []struct{ path, hash string }{
	{"/build/three.module.min.js", "sha384-IDC7sAMAIMB/TZ6dgKKPPAKZ2bXXXP8+FBMBC8cU319eBhKITx+PaalhfDkDNH28"},
	{"/examples/jsm/controls/OrbitControls.js", "sha384-aJoe4qqS/DgF2jh9njAuvA6QIveJYoCuYOfYjdFY8P3eawzmc9bEQ40jq2TvOyuP"},
	{"/examples/jsm/loaders/GLTFLoader.js", "sha384-Lq1Wl94so5JCKGDvezrdVMJhdeKQkwb8iwRo59QrPPd61CnrCJZLxYmFlQ8ZuOKR"},
	{"/examples/jsm/loaders/RGBELoader.js", "sha384-df8Ij6+muzecLENB3U9Z40GSfTjNV/TbniF7LQdZiYn4nHS5Javsoo5xFTWG0EJE"},
	{"/examples/jsm/utils/BufferGeometryUtils.js", "sha384-wOjwauvHlJO7K6APr7FmMGH2nupQa3Ndzas9bJZhsAMOK055efJud8ns4aYmASKv"},
}

// Page is the viewer page for m.
func Page(m *Model) string {
	name := filepath.Base(m.Path)
	return strings.NewReplacer(
		"@@TITLE@@", escapeHTML(name),
		"@@IMPORTMAP@@", importMap(),
		"@@EXT@@", m.Ext,
		"@@JSTITLE@@", strings.ReplaceAll(js.StringifyString(name), "<", `\u003c`),
	).Replace(pageTemplate)
}

// importMap is the import map as JSON.stringify writes it: imports, then
// the integrity hash of every module, in this order.
func importMap() string {
	var b strings.Builder
	b.WriteString(`{"imports":{"three":`)
	b.WriteString(js.StringifyString(cdn + "/build/three.module.min.js"))
	b.WriteString(`,"three/addons/":`)
	b.WriteString(js.StringifyString(cdn + "/examples/jsm/"))
	b.WriteString(`},"integrity":{`)
	for i, mod := range modules {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(js.StringifyString(cdn + mod.path))
		b.WriteByte(':')
		b.WriteString(js.StringifyString(mod.hash))
	}
	b.WriteString("}}")
	return b.String()
}

// escapeHTML replaces & < > " ' with numeric character references, as
// 0.8.8 does.
func escapeHTML(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '&', '<', '>', '"', '\'':
			b.WriteString("&#" + strconv.Itoa(int(r)) + ";")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
