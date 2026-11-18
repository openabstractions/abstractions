package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/monitor/win"
)

// The app's icon on its page and in the Apps list (GET /app/<name>/icon):
// the icon Windows shows for the app's program, read by the same code as the
// question windows (win.ProgramIconPNG). The page draws the app's first
// letter on a tile and replaces it once this answers; a 404 keeps the
// letter. A connector helper's own icon is never the app's: the icon is the
// host program's when the registration names it, else none.

// appIconPixels is the icon's edge in pixels, twice the tile's 56 CSS
// pixels, so it stays sharp at 200% scaling.
const appIconPixels = 112

// appIconRead is the icon reader; a test replaces it.
var appIconRead = win.ProgramIconPNG

type appIconKey struct {
	program  string
	size     int64
	modified time.Time
}

// appIcons keeps each program's icon until the file changes.
var appIcons sync.Map // appIconKey -> []byte (nil: no icon)

func (p *servicePanel) appIcon(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	program := p.appIconProgram(ctx, name)
	icon := appIconOf(program)
	if icon == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, max-age=300")
	//unchecked: a failed write means the client is already gone
	_, _ = w.Write(icon)
}

// appIconOf is program's icon after the usual check of that file: a local
// path identity accepts, a regular file. The result is kept per file
// version.
func appIconOf(program string) []byte {
	if program == "" || identity.LocalPath(program) != nil {
		return nil
	}
	info, err := os.Stat(program)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	key := appIconKey{program: filepath.Clean(program), size: info.Size(), modified: info.ModTime()}
	if kept, ok := appIcons.Load(key); ok {
		return kept.([]byte)
	}
	icon := appIconRead(program, appIconPixels)
	appIcons.Store(key, icon)
	return icon
}

// appIconProgram is the program whose icon stands for the app named name:
// the host program its kept Panel manifest declares, else, for a connector
// helper, its host app's registered program, else the app's own program.
func (p *servicePanel) appIconProgram(ctx context.Context, name string) string {
	if s := appSectionsOpen(ctx, name); s != nil && s.manifest != nil && s.manifest.AgentHost != nil {
		host := filepath.FromSlash(s.manifest.AgentHost.Program)
		if host != "" && filepath.IsLocal(host) {
			if local, _, err := manifestAccountFolders(); err == nil {
				return filepath.Join(local, host)
			}
		}
	}
	if agent, ok := integrations.ForHelper(name); ok {
		return appRegisteredProgram(ctx, p, agent.Name)
	}
	_, entry, _, err := p.appPageApplications(ctx, name)
	if err != nil || entry == nil {
		return ""
	}
	return entry.Descriptor.Program
}

// appRegisteredProgram is the program registered under name, or "".
func appRegisteredProgram(ctx context.Context, p *servicePanel, name string) string {
	apps, err := p.setupApplicationsForPanel(ctx)
	if err != nil {
		return ""
	}
	page, err := apps.Observe(ctx, "", 0)
	if err != nil || page.Outcome != fwire.ApplicationOutcomePage {
		slog.Warn("the icon of {app} has no host program: the registry is unreadable", "component", "app page", "app", name)
		return ""
	}
	if entry := appPageListed(page, name); entry != nil {
		return entry.Descriptor.Program
	}
	return ""
}

// appTileLetter is the letter on an app's plain tile: the first letter of its
// name, upper case.
func appTileLetter(title string) string {
	for _, r := range strings.TrimSpace(title) {
		return strings.ToUpper(string(r))
	}
	return "?"
}

// appTileScript draws an app's tile: its first letter on a plain tile at
// once, then its program's icon from /app/<name>/icon after the first paint.
// The read never holds the page; a missing icon keeps the letter.
const appTileScript = `
function appTileLetter(t){const c=Array.from(String(t||'').trim())[0];return c?c.toUpperCase():'?'}
function oaAppTile(name,title,tile){if(!tile){tile=document.createElement('span');tile.className='app-tile';tile.setAttribute('aria-hidden','true');tile.textContent=appTileLetter(title||name)}
 const load=()=>fetch('/app/'+encodeURIComponent(name)+'/icon',{headers:{'X-Panel-Key':key||''}}).then(r=>r.ok?r.blob():null).then(b=>{if(!b)return;const img=document.createElement('img');img.alt='';img.onload=()=>{tile.classList.add('app-tile-icon');tile.replaceChildren(img)};img.src=URL.createObjectURL(b)}).catch(()=>{});
 if(typeof requestAnimationFrame==='function')requestAnimationFrame(()=>setTimeout(load,0));else setTimeout(load,0);return tile}
`
