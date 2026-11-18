package main

import "strings"

// catalogPage is the Catalog: what can be added to this PC, grouped as
// agent integrations, app integrations and engines, from the list Setup
// installs (/apps/rows, its more rows). Things already added stand on Apps
// and Models, never here.
var catalogPage = pageOwnsReady(oaPageHead("catalog", "Catalog", "Agent integrations, apps and engines you can add to this PC.")) +
	`<div id="catalog-line" hidden><div class="oa-row"><div class="oa-row-text"><span class="oa-row-label" id="catalog-line-label"></span></div><div class="oa-row-control"><button id="catalog-retry" type="button" data-status="catalog-status">Try again</button></div></div></div>` +
	oaStatusLine("catalog-status", false) +
	strings.Replace(oaGroup("catalog-agent-box", "Agent integrations", "", `<div id="catalog-agent"></div>`), "<section ", "<section hidden ", 1) +
	strings.Replace(oaGroup("catalog-app-box", "App integrations", "", `<div id="catalog-app"></div>`), "<section ", "<section hidden ", 1) +
	strings.Replace(oaGroup("catalog-engine-box", "Engines", "", `<div id="catalog-engine"></div>`), "<section ", "<section hidden ", 1) +
	`<p class="oa-row-caption" id="catalog-listed" hidden></p>` +
	`<script>` + serviceCommonScript + appTileScript + appsRowScript + catalogPageScript + `</script>`

// catalogPageScript draws each group of the Catalog and the line about an
// offline or unreadable list.
const catalogPageScript = `
const catalogGroups=['agent','app','engine'];
async function appsReadRows(){
 let v;try{v=await call('/apps/rows')}catch(e){oaSetStatus('catalog-status','error',oaPlain(e&&e.message||String(e)).line);return}
 oaSetStatus('catalog-status','idle','');
 el('catalog-line').hidden=!(v.unread||v.offline);
 el('catalog-line-label').textContent=v.offline?'You\'re offline. This list is from '+(isNaN(new Date(Number(v.listed)))?'earlier':oaWhen(new Date(Number(v.listed)).toISOString()))+'. Adding waits until you\'re online.':'The list of things to add could not be read.';
 for(const g of catalogGroups){const rows=(v.more||[]).filter(r=>(r.group||'app')===g);el('catalog-'+g).replaceChildren(...rows.map(appsRowsRow));el('catalog-'+g+'-box').hidden=!rows.length}
 const listed=el('catalog-listed'),at=new Date(Number(v.listed));listed.hidden=!(v.listed>0)||!!v.unread||isNaN(at);if(!listed.hidden)listed.textContent='List updated '+oaWhen(at.toISOString())+'.';
}
el('catalog-retry').onclick=()=>appsReadRows();
appsReadRows().then(()=>{if(typeof oaReady==='function')oaReady()});
`
