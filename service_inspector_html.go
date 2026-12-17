package main

const inspectorHTMLDocument = `<!DOCTYPE html><html lang="pt-BR"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Anirium+ Service</title><link rel="icon" href="/assets/favicon.ico"><style>
:root{color-scheme:dark;--bg:#0b0b0d;--card:#17171c;--sub:#222228;--gold:#ffc766;--text:#eadcc8;--muted:#9696a0;--green:#65dda2;--red:#f87171;--border:#303036}
*{box-sizing:border-box}
body{margin:0;background:radial-gradient(ellipse at top,rgba(255,199,102,.07),transparent 52%),var(--bg);color:var(--text);font:15px 'Segoe UI',system-ui,sans-serif;user-select:none}
button{font:inherit;color:inherit;background:var(--card);border:1px solid var(--border);border-radius:10px;padding:10px 16px;cursor:pointer;transition:border-color .15s ease,background .15s ease,transform .15s ease,box-shadow .15s ease}
button:hover{border-color:var(--gold);box-shadow:0 4px 18px rgba(255,199,102,.08)}
button:focus-visible,summary:focus-visible{outline:2px solid var(--gold)}
header,footer{padding:16px 28px;display:flex;align-items:center;gap:14px;background:rgba(11,11,13,.88);backdrop-filter:blur(12px)}
header{border-bottom:1px solid var(--border);position:sticky;top:0;z-index:10}
footer{border-top:1px solid var(--border);font-size:12px;color:var(--muted)}
.brand-wrap{display:flex;align-items:center;gap:12px}
.brand-logo{height:28px;width:auto;object-fit:contain;filter:drop-shadow(0 0 12px rgba(255,199,102,.25))}
.ver-pill{font-size:11px;font-weight:700;letter-spacing:.4px;color:var(--gold);background:rgba(255,199,102,.1);border:1px solid rgba(255,199,102,.28);border-radius:999px;padding:4px 10px}
.spacer{flex:1}
.muted,small{color:var(--muted)}
.online{color:var(--green)}
.offline{color:var(--red)}
#app{min-height:100vh;display:flex;flex-direction:column}
main{flex:1;width:min(1100px,100%);margin:auto;padding:24px}
h1{font-size:26px;margin:0 0 10px}
h2{font-size:19px;margin:0 0 12px}
.center{text-align:center;padding:34px 0 18px}
.hero-logo{height:44px;width:auto;margin-bottom:14px;filter:drop-shadow(0 0 20px rgba(255,199,102,.28))}
.profiles{display:flex;justify-content:center;flex-wrap:wrap;gap:30px;margin:20px 0 44px}
.profile{border:0;background:none;box-shadow:none;display:grid;justify-items:center;gap:10px;width:180px;padding:0}
.profile:hover{box-shadow:none;transform:translateY(-2px)}
.profile:hover .avatar{border-color:var(--gold);box-shadow:0 10px 28px rgba(255,199,102,.22)}
.avatar{position:relative;width:116px;height:116px;background:var(--card);border:2px solid var(--gold);border-radius:22px;display:grid;place-items:center;color:var(--gold);overflow:hidden;transition:box-shadow .2s ease,transform .2s ease}
.avatar img{width:100%;height:100%;object-fit:cover;display:block}
.avatar svg{width:56px;height:56px}
.avatar-dot{position:absolute;right:8px;bottom:8px;width:12px;height:12px;border-radius:999px;background:var(--green);border:2px solid var(--bg);box-shadow:0 0 8px var(--green)}
.metrics{display:grid;grid-template-columns:repeat(auto-fit,minmax(160px,1fr));gap:12px}
.metric,.hero,.connection{background:var(--card);border:1px solid var(--border);border-radius:12px;padding:18px}
.metric strong{display:block;font-size:26px;color:var(--gold);margin-top:8px}
.tabs{display:flex;gap:8px;overflow-x:auto;padding:0 0 12px;margin-bottom:12px;border-bottom:1px solid var(--border)}
.tabs button{white-space:nowrap}
.selected{background:#30271a;color:var(--gold);border-color:#806338}
.connection{display:flex;align-items:center;gap:16px;width:100%;text-align:left;margin-bottom:10px}
.connection strong{display:block;margin:6px 0}
.tile{width:52px;height:52px;display:grid;place-items:center;background:#30271a;color:var(--gold);border-radius:9px;font-size:25px;flex-shrink:0}
.hero{margin-bottom:20px}
.hero h1{margin:8px 0}
.toolbar{display:flex;align-items:center;gap:8px;margin-bottom:12px}
.toolbar h2{margin:0}
.toolbar button{font-size:12px;padding:7px 10px}
details{background:var(--card);border:1px solid var(--border);border-radius:10px;margin-bottom:9px;overflow:hidden}
summary{cursor:pointer;list-style:none;display:flex;gap:12px;align-items:center;padding:15px}
summary::-webkit-details-marker{display:none}
summary:before{content:'›';color:var(--gold);font-size:24px;line-height:1;transition:transform .12s ease}
details[open]>summary:before{transform:rotate(90deg)}
summary strong,summary small{display:block}
summary small{margin-top:4px}
.body{border-top:1px solid var(--border);padding:10px 15px}
.kv{display:flex;justify-content:space-between;gap:16px;padding:9px 0;border-bottom:1px solid #ffffff09;user-select:text}
.kv:last-child{border-bottom:0}
.kv span:last-child{text-align:right;overflow-wrap:anywhere}
.nested{background:var(--sub);margin-top:10px}
.empty{text-align:center;color:var(--muted);padding:24px 0}
@media(max-width:600px){main{padding:14px}header,footer{padding:14px}.brand{font-size:19px}.toolbar{flex-wrap:wrap}.profile{width:140px}.avatar{width:95px;height:95px}}
</style></head><body><div id="app">
<header><div class="brand-wrap"><img src="/assets/logo-text.png" alt="ANIRIUM+" class="brand-logo"><span id="hdr-ver" class="ver-pill">Service</span></div><span class="spacer"></span><button id="home" aria-label="Início">⌂</button></header>
<main id="main"></main>
<footer><span id="ftr-status" class="online">● Serviço ativo</span><span class="spacer"></span><span id="ftr-lan"></span></footer>
</div><script>
const I18N = {
  'pt-BR': { users:'Usuários conectados', choose:'Selecione um usuário para inspecionar suas conexões', noUsers:'Nenhum usuário conectado no momento', global:'Telemetria global do serviço', dl:'Download total', ul:'Upload total', peers:'Swarm peers', local:'Conexões locais', conns:'Conexões', connsOf:'Conexões de', noConns:'Nenhuma conexão ativa (abra um Player ou Reader no site)', activeConns:'conexões ativas', active:'Conectado', connActive:'Conexão ativa', svcActive:'Serviço ativo', svcOffline:'Canal local desconectado', telemetry:'Telemetria', expand:'Expandir tudo', collapse:'Recolher tudo', unavailable:'Indisponível', shared:'Recurso compartilhado', identity:'Identidade e autorização', work:'Obra e contexto', addons:'Add-ons e descoberta', sources:'Fontes e inventário', video:'Vídeo', audio:'Áudio', subtitles:'Legendas', buffer:'Buffer e timeline', network:'Rede e transferências', cache:'Cache e armazenamento', delivery:'Entrega e diagnóstico', reader:'Contrato de telemetria do Reader ainda não identificado.' },
  'en-US': { users:'Connected users', choose:'Select a user to inspect connections', noUsers:'No connected users yet', global:'Global service telemetry', dl:'Total download', ul:'Total upload', peers:'Swarm peers', local:'Local connections', conns:'Connections', connsOf:'Connections of', noConns:'No active connections (open a Player or Reader on the site)', activeConns:'active connections', active:'Connected', connActive:'Active connection', svcActive:'Service active', svcOffline:'Local channel disconnected', telemetry:'Telemetry', expand:'Expand all', collapse:'Collapse all', unavailable:'Unavailable', shared:'Shared resource', identity:'Identity & authorization', work:'Work & context', addons:'Add-ons & discovery', sources:'Sources & inventory', video:'Video', audio:'Audio', subtitles:'Subtitles', buffer:'Buffer & timeline', network:'Network & transfers', cache:'Cache & storage', delivery:'Delivery & diagnostics', reader:'Reader telemetry contract not yet identified.' },
  'ja-JP': { users:'接続中のユーザー', choose:'ユーザーを選択して接続を確認', noUsers:'接続中のユーザーはいません', global:'サービス全体のテレメトリ', dl:'ダウンロード合計', ul:'アップロード合計', peers:'スウォームのピア', local:'ローカル接続', conns:'接続', connsOf:'接続:', noConns:'アクティブな接続はありません', activeConns:'件の接続', active:'接続中', connActive:'アクティブな接続', svcActive:'サービス稼働中', svcOffline:'切断されました', telemetry:'テレメトリ', expand:'すべて展開', collapse:'すべて折りたたむ', unavailable:'利用不可', shared:'共有リソース', identity:'識別と認証', work:'作品と再生', addons:'アドオンと検索', sources:'ソースと一覧', video:'映像', audio:'音声', subtitles:'字幕', buffer:'バッファ', network:'ネットワーク', cache:'キャッシュ', delivery:'配信と診断', reader:'Readerテレメトリは未対応です。' },
  'es-ES': { users:'Usuarios conectados', choose:'Selecciona un usuario para inspeccionar sus conexiones', noUsers:'Ningún usuario conectado', global:'Telemetría global del servicio', dl:'Descarga total', ul:'Subida total', peers:'Pares del swarm', local:'Conexiones locales', conns:'Conexiones', connsOf:'Conexiones de', noConns:'Sin conexiones activas', activeConns:'conexiones activas', active:'Conectado', connActive:'Conexión activa', svcActive:'Servicio activo', svcOffline:'Canal local desconectado', telemetry:'Telemetría', expand:'Expandir todo', collapse:'Contraer todo', unavailable:'No disponible', shared:'Recurso compartido', identity:'Identidad y autorización', work:'Obra y contexto', addons:'Complementos y búsqueda', sources:'Fuentes e inventario', video:'Vídeo', audio:'Audio', subtitles:'Subtítulos', buffer:'Búfer y línea de tiempo', network:'Red y transferencias', cache:'Caché y almacenamiento', delivery:'Entrega y diagnóstico', reader:'Contrato de telemetría del Reader aún no identificado.' },
  'fr-FR': { users:'Utilisateurs connectés', choose:'Sélectionnez un utilisateur pour examiner ses connexions', noUsers:'Aucun utilisateur connecté', global:'Télémétrie globale du service', dl:'Téléchargement total', ul:'Envoi total', peers:'Pairs du swarm', local:'Connexions locales', conns:'Connexions', connsOf:'Connexions de', noConns:'Aucune connexion active', activeConns:'connexions actives', active:'Connecté', connActive:'Connexion active', svcActive:'Service actif', svcOffline:'Canal local déconnecté', telemetry:'Télémétrie', expand:'Tout déplier', collapse:'Tout replier', unavailable:'Indisponible', shared:'Ressource partagée', identity:'Identité et autorisation', work:'Œuvre et contexte', addons:'Modules et recherche', sources:'Sources et inventaire', video:'Vidéo', audio:'Audio', subtitles:'Sous-titres', buffer:'Tampon', network:'Réseau et transferts', cache:'Cache et stockage', delivery:'Diffusion et diagnostic', reader:'Contrat de télémétrie Reader non identifié.' },
  'de-DE': { users:'Verbundene Benutzer', choose:'Benutzer auswählen, um Verbindungen zu prüfen', noUsers:'Keine verbundenen Benutzer', global:'Globale Dienst-Telemetrie', dl:'Download gesamt', ul:'Upload gesamt', peers:'Swarm-Peers', local:'Lokale Verbindungen', conns:'Verbindungen', connsOf:'Verbindungen von', noConns:'Keine aktiven Verbindungen', activeConns:'aktive Verbindungen', active:'Verbunden', connActive:'Aktive Verbindung', svcActive:'Dienst aktiv', svcOffline:'Lokaler Kanal getrennt', telemetry:'Telemetrie', expand:'Alle öffnen', collapse:'Alle schließen', unavailable:'Nicht verfügbar', shared:'Gemeinsame Ressource', identity:'Identität & Autorisierung', work:'Werk & Kontext', addons:'Add-ons & Suche', sources:'Quellen & Inventar', video:'Video', audio:'Audio', subtitles:'Untertitel', buffer:'Puffer', network:'Netzwerk & Transfers', cache:'Cache & Speicher', delivery:'Ausgabe & Diagnose', reader:'Reader-Telemetrievertrag noch nicht identifiziert.' }
};

const avatarSvg = '<svg viewBox="0 0 64 64" fill="none" stroke="currentColor" stroke-width="3"><circle cx="32" cy="21" r="11"/><path d="M12 55v-5a20 20 0 0 1 40 0v5"/></svg>';
const esc = v => String(v ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const rows = a => a.map(([k,v]) => '<div class="kv"><span class="muted">' + esc(k) + '</span><span>' + esc(v) + '</span></div>').join('');

let snapshot = null;
let wsConnected = false;
let uid = null, cid = null;
const expanded = new Map();
const main = document.querySelector('#main');

function stateSet() {
  if (!expanded.has(cid)) expanded.set(cid, new Set(['network']));
  return expanded.get(cid);
}
function detail(id, title, sub, content, nested = false) {
  return '<details data-key="' + esc(id) + '" class="' + (nested ? 'nested' : '') + '" ' + (stateSet().has(id) ? 'open' : '') + '><summary><div><strong>' + esc(title) + '</strong><small>' + esc(sub) + '</small></div></summary><div class="body">' + content + '</div></details>';
}
function applyTheme(t) {
  if (!t) return;
  const r = document.documentElement.style;
  if (t.bg) r.setProperty('--bg', t.bg);
  if (t.card) r.setProperty('--card', t.card);
  if (t.sub) r.setProperty('--sub', t.sub);
  if (t.gold) r.setProperty('--gold', t.gold);
  if (t.text) r.setProperty('--text', t.text);
  if (t.muted) r.setProperty('--muted', t.muted);
  if (t.green) r.setProperty('--green', t.green);
  if (t.border) r.setProperty('--border', t.border);
}

function buildUsers(data) {
  const map = new Map();
  for (const u of (data.users || [])) {
    map.set(u.accountId, { id: u.accountId, name: u.displayName || u.accountId, avatarUrl: u.avatarUrl || '', connections: [] });
  }
  for (const c of (data.connections || [])) {
    if (!map.has(c.accountId)) {
      map.set(c.accountId, { id: c.accountId, name: c.accountId, avatarUrl: '', connections: [] });
    }
    map.get(c.accountId).connections.push(c);
  }
  return Array.from(map.values());
}

function renderAvatar(u) {
  if (u.avatarUrl) {
    return '<span class="avatar"><img src="' + esc(u.avatarUrl) + '" alt="' + esc(u.name) + '" referrerpolicy="no-referrer" onerror="this.parentElement.innerHTML=avatarSvg"><span class="avatar-dot"></span></span>';
  }
  return '<span class="avatar">' + avatarSvg + '<span class="avatar-dot"></span></span>';
}

function render() {
  const delta = snapshot?.delta || {};
  const data = delta.inspector || {};
  const lang = I18N[delta.locale] ? delta.locale : 'pt-BR';
  const S = I18N[lang];
  applyTheme(data.theme);

  const ver = String(delta.version || '').replace(/^v/i, '').split(' ')[0];
  document.querySelector('#hdr-ver').textContent = ver ? ('Service v' + ver) : 'Service';
  const st = document.querySelector('#ftr-status');
  st.textContent = '● ' + (wsConnected ? S.svcActive : S.svcOffline);
  st.className = wsConnected ? 'online' : 'offline';
  document.querySelector('#ftr-lan').textContent = (delta.lanUrl || '').replace(/^https?:\/\//i, '');

  const users = buildUsers(data);
  let u = users.find(x => x.id === uid);
  if (uid && !u) { uid = null; cid = null; }
  let c = u?.connections.find(x => x.id === cid);
  if (cid && !c) { cid = null; }

  let h = '';
  if (!u) {
    h += '<div class="center"><h1>' + esc(S.users) + '</h1><p class="muted">' + esc(S.choose) + '</p></div>';
    if (users.length === 0) {
      h += '<div class="empty">' + esc(S.noUsers) + '</div>';
    } else {
      h += '<div class="profiles">' + users.map(x =>
        '<button class="profile" data-user="' + esc(x.id) + '">' + renderAvatar(x) + '<strong>' + esc(x.name) + '</strong><small>' + x.connections.length + ' ' + esc(S.activeConns) + '</small></button>'
      ).join('') + '</div>';
    }
    const metrics = [
      [S.dl, delta.totalDownloaded || '0.0 MB'],
      [S.ul, delta.totalUploaded || '0.0 MB'],
      [S.peers, String(delta.peers ?? 0)],
      [S.local, String(delta.activeSessions ?? 0)]
    ];
    h += '<h2>' + esc(S.global) + '</h2><div class="metrics">' + metrics.map(([k,v]) =>
      '<div class="metric"><small>' + esc(k) + '</small><strong>' + esc(v) + '</strong></div>'
    ).join('') + '</div>';
  } else {
    h += '<nav class="tabs"><button data-home>‹</button>' + users.map(x =>
      '<button data-user="' + esc(x.id) + '" class="' + (x.id === uid ? 'selected' : '') + '">' + esc(x.name) + '</button>'
    ).join('') + '</nav>';
    if (!c) {
      h += '<h1>' + esc(S.connsOf + ' ' + u.name) + '</h1>';
      if (u.connections.length === 0) {
        h += '<div class="hero muted">' + esc(S.noConns) + '</div>';
      } else {
        h += u.connections.map(x => {
          const kind = x.type === 'reader' ? 'Reader' : 'Player';
          const ep = x.episode > 0 ? (' • EP ' + String(x.episode).padStart(2, '0')) : '';
          return '<button class="connection" data-conn="' + esc(x.id) + '"><span class="tile">' + (kind === 'Player' ? '▣' : '▤') + '</span><span><small>' + esc(kind + ep) + '</small><strong>' + esc(x.title || S.unavailable) + '</strong><small class="online">● ' + esc(S.active) + '</small></span><span class="spacer"></span>›</button>';
        }).join('');
      }
    } else {
      const kind = c.type === 'reader' ? 'Reader' : 'Player';
      const ep = c.episode > 0 ? (' • EP ' + String(c.episode).padStart(2, '0')) : '';
      h += '<nav class="tabs"><button data-back>▦</button>' + u.connections.map((x, i) =>
        '<button data-conn="' + esc(x.id) + '" class="' + (x.id === cid ? 'selected' : '') + '">' + (x.type === 'reader' ? 'Reader ' : 'Player ') + (i + 1) + '</button>'
      ).join('') + '</nav>';
      h += '<div class="hero"><small>' + esc(kind + ep) + '</small><h1>' + esc(c.title || S.unavailable) + '</h1><span class="online">● ' + esc(S.connActive) + '</span></div>';
      if (kind === 'Reader') {
        h += '<div class="hero">' + esc(S.reader) + '</div>';
      } else {
        const res = data.resource || {};
        const shared = c.generation && c.generation === res.generation;
        const win = shared ? res.window : null;
        h += '<div class="toolbar"><h2>' + esc(S.telemetry) + '</h2><span class="spacer"></span><button data-all="1">' + esc(S.expand) + '</button><button data-all="0">' + esc(S.collapse) + '</button></div>';
        h += detail('identity', S.identity, c.accountId + ' • ' + c.id, rows([['Account ID', c.accountId], ['Session ID', c.id], ['Status', S.connActive], ['Generation', String(c.generation || 0)]]));
        h += detail('work', S.work, c.title || S.unavailable, rows([['Title', c.title || S.unavailable], ['Season', String(c.season || '—')], ['Episode', String(c.episode || '—')], ['Work ID', c.identity?.workId || '—'], ['Episode ID', c.identity?.episodeId || '—']]));
        const sources = shared ? (res.sources || []) : [];
        h += detail('sources', S.sources, sources.length + ' sources', rows([['Discovered', String(sources.length)], ['Discovery', res.discoveryComplete ? 'Complete' : 'Pending']]) + sources.map((src, i) => detail('src-' + i, src.infoHash || (src.id || '').slice(0, 12), src.fileName || '', rows([['Validated', src.validated ? 'Yes' : 'No'], ['Available', src.available ? 'Yes' : 'No']]), true)).join(''));
        h += detail('video', S.video, (res.qualities || []).join(', ') || S.unavailable, rows([['Selected', c.playback?.quality || win?.quality || S.unavailable], ['Available', (res.qualities || []).join(', ') || S.unavailable]]));
        h += detail('audio', S.audio, (res.audios || []).join(', ') || S.unavailable, rows([['Selected', c.playback?.audio || S.unavailable], ['Available', (res.audios || []).join(', ') || S.unavailable]]));
        h += detail('subtitles', S.subtitles, (res.subtitles || []).join(', ') || S.unavailable, rows([['Available', (res.subtitles || []).join(', ') || S.unavailable]]));
        h += detail('buffer', S.buffer, win ? (win.deliveredDuration.toFixed(1) + ' s') : S.unavailable, rows([['Position', c.playback ? (c.playback.position.toFixed(1) + ' s') : '—'], ['Window start', win ? (win.start.toFixed(1) + ' s') : '—'], ['Duration', win ? (win.duration.toFixed(1) + ' s') : '—'], ['Buffered', win ? (win.deliveredDuration.toFixed(1) + ' s') : '—']]));
        h += detail('network', S.network, (delta.peers ?? 0) + ' peers • P2P', rows([['Peers', String(delta.peers ?? 0)], ['Download', delta.downloadRate || '0 KB/s'], ['Upload', delta.uploadRate || '0 KB/s'], [S.dl, delta.totalDownloaded || '0.0 MB'], [S.ul, delta.totalUploaded || '0.0 MB']]));
        h += detail('cache', S.cache, S.shared, rows([['Cache bytes', win ? String(win.cacheBytes || 0) : '—']]));
        h += detail('delivery', S.delivery, win?.status || S.unavailable, rows([['Status', win?.status || S.unavailable], ['Log failures', String(data.logFailures || 0)]]));
      }
    }
  }
  main.innerHTML = h;
  main.querySelectorAll('details').forEach(d => d.addEventListener('toggle', () => {
    if (d.isConnected && cid) {
      if (d.open) stateSet().add(d.dataset.key); else stateSet().delete(d.dataset.key);
    }
  }));
}

document.querySelector('#home').onclick = () => { uid = cid = null; render(); };
main.addEventListener('click', e => {
  const b = e.target.closest('button');
  if (!b) return;
  if (b.hasAttribute('data-home')) { uid = cid = null; }
  else if (b.dataset.user) { uid = b.dataset.user; cid = null; }
  else if (b.hasAttribute('data-back')) { cid = null; }
  else if (b.dataset.conn) { cid = b.dataset.conn; }
  else if (b.dataset.all !== undefined) {
    main.querySelectorAll('details').forEach(d => {
      d.open = b.dataset.all === '1';
      if (d.open) stateSet().add(d.dataset.key); else stateSet().delete(d.dataset.key);
    });
    return;
  } else return;
  render();
  window.scrollTo(0, 0);
});

function connectWS() {
  const token = new URLSearchParams(location.search).get('token') || '';
  const ws = new WebSocket('ws://' + location.host + '/ws?token=' + encodeURIComponent(token));
  ws.onopen = () => { wsConnected = true; render(); };
  ws.onmessage = ev => {
    try { snapshot = JSON.parse(ev.data); render(); } catch {}
  };
  ws.onclose = () => { wsConnected = false; render(); setTimeout(connectWS, 1000); };
  ws.onerror = () => { try { ws.close(); } catch {} };
}
render();
connectWS();
</script></body></html>`
