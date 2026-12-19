//go:build js

package main

const chromeCSS = `
:root { --sc-top:64px; --sc-sheet-bottom:16px; --sc-target:44px; }
.sc-topbar { position:fixed; z-index:18; inset:env(safe-area-inset-top) 0 auto; min-height:64px; box-sizing:border-box; display:flex; align-items:center; gap:8px; padding:8px 12px; border-bottom:2px solid #2b2b2b; background:#faf7f0; color:#2b2b2b; font:15px system-ui,sans-serif; }
.sc-topbar .sc-btn,.sc-toolbar .sc-btn,.sc-chrome-panel .sc-btn { box-sizing:border-box; min-width:var(--sc-target); min-height:var(--sc-target); }
.sc-identity,.sc-actions { display:flex; align-items:center; gap:8px; min-width:0; }
.sc-identity { flex:1; }
.sc-project { flex:1; min-width:60px; overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }
.sc-environment { border:1.5px solid #5b5648; border-radius:20px; padding:6px 10px; font-size:13px; white-space:nowrap; }
.sc-topbar .sc-btn { flex:none; }
.sc-topbar:has(#sc-more-toggle[aria-expanded=true]) { z-index:19; }
.sc-topbar .sc-btn:focus-visible,#sc-apps .sc-btn:focus-visible { outline:3px solid #1d4ed8; outline-offset:1px; }
.sc-agent-indicator { max-width:min(36%,220px); overflow:hidden; text-overflow:ellipsis; white-space:nowrap; color:#7c2d12; font-size:12px; font-weight:600; }
.sc-topbar .sc-plan-chip,.sc-topbar .sc-prod-chip { white-space:pre; }
.sc-more { position:absolute; top:calc(100% + 6px); right:8px; width:192px; max-height:calc(100dvh - var(--sc-top) - 24px); overflow:auto; box-sizing:border-box; padding:6px; border:2px solid #2b2b2b; border-radius:12px; background:#faf7f0; box-shadow:3px 4px 0 #2b2b2b55; }
.sc-more:not([hidden]) { display:grid; gap:4px; }
.sc-more .sc-btn { text-align:left; border-color:transparent; }
.sc-more .sc-btn:hover { border-color:#2b2b2b; }
#sc-more-toggle[aria-expanded=true],#sc-promote:enabled { color:#faf7f0; background:#2b2b2b; }
.sc-toolbar { position:fixed; box-sizing:border-box; z-index:18; top:calc(var(--sc-top) + 12px + env(safe-area-inset-top)); left:calc(12px + env(safe-area-inset-left)); display:grid; grid-auto-flow:column; grid-template-rows:repeat(auto-fit,var(--sc-target)); grid-auto-columns:max-content; gap:6px; padding:6px; border:2px solid #2b2b2b; border-radius:12px; background:#faf7f0; max-height:calc(100dvh - var(--sc-top) - 40px); overflow:auto; }
.sc-toolbar .sc-btn { padding:0 8px; min-width:60px; flex:none; }
.sc-btn[aria-pressed=true] { background:#2b2b2b; color:#faf7f0; }
.sc-chrome-panel { position:fixed; display:flex; flex-direction:column; z-index:17; top:calc(var(--sc-sheet-top) + env(safe-area-inset-top)); bottom:calc(16px + env(safe-area-inset-bottom)); box-sizing:border-box; width:320px; max-width:calc(100vw - var(--sc-left,100px) - 20px); overflow:auto; padding:12px; border:2px solid #2b2b2b; border-radius:12px; background:#faf7f0; color:#2b2b2b; font:15px/1.4 system-ui,sans-serif; box-shadow:3px 4px 0 #2b2b2b55; }
.sc-chrome-panel[hidden], .sc-editing-badge[hidden] { display:none; }
.sc-chrome-panel h2 { font-size:18px; margin:0; }
.sc-panel-head { display:flex; align-items:center; justify-content:space-between; gap:8px; margin-bottom:10px; }
#sc-palette { left:var(--sc-left,100px); gap:8px; }
#sc-palette .sc-btn { text-align:left; overflow-wrap:anywhere; flex:none; }
#sc-palette select { width:100%; min-height:44px; font:16px system-ui; }
#sc-timeline { left:var(--sc-left,100px); }
#sc-timeline-entries { display:flex; flex-direction:column; gap:8px; }
.sc-timeline-entry { display:flex; flex-direction:column; align-items:flex-start; width:100%; min-height:72px; height:auto; padding:8px 10px; text-align:left; overflow-wrap:anywhere; white-space:normal; }
.sc-timeline-entry[aria-current=true] { border-color:#2563eb; background:#dbeafe; }
.sc-timeline-actor { font:600 12px/1.4 ui-monospace,monospace; color:#7c2d12; max-width:100%; overflow-wrap:anywhere; }
.sc-timeline-time { font-size:12px; font-weight:400; color:#5b5648; }
.sc-timeline-why { font-size:13px; font-weight:400; line-height:1.35; color:#5b21b6; overflow-wrap:anywhere; }
#sc-timeline-more { margin-top:12px; flex:none; }
.sc-editing-badge { position:fixed; z-index:9; pointer-events:none; max-width:220px; overflow:hidden; text-overflow:ellipsis; white-space:nowrap; padding:3px 7px; border:1px solid #c2410c; border-radius:8px; background:#ffedd5; color:#7c2d12; font:600 12px system-ui; }
.sc-chrome-notice { position:fixed; z-index:14; left:calc(var(--sc-left,100px) + 4px); top:calc(var(--sc-top) + 8px + env(safe-area-inset-top)); max-width:min(520px,calc(100vw - var(--sc-left,100px) - 28px)); max-height:160px; overflow:auto; box-sizing:border-box; border:2px solid #b91c1c; border-radius:8px; background:#fff3cd; padding:10px; font:14px/1.4 system-ui; overflow-wrap:anywhere; }
.sc-chrome-panel .sc-chrome-notice { position:static; max-width:none; flex:none; margin-top:8px; }
.sc-chrome-notice[data-tone=info] { border-color:#5b5648; background:#fff; }
.sc-chrome-notice[hidden] { display:none; }
.sc-sheet { top:calc(var(--sc-sheet-top) + env(safe-area-inset-top)); bottom:calc(var(--sc-sheet-bottom) + env(safe-area-inset-bottom)); }
.sc-toast { top:calc(var(--sc-top) + 8px + env(safe-area-inset-top)); left:calc(var(--sc-left,100px) + 4px); max-width:min(520px,calc(100vw - var(--sc-left,100px) - 28px)); }
.sc-dialog p { font:14px/1.4 system-ui; }
#sc-account { width:min(440px,100% - 24px); max-height:calc(100dvh - 24px); }
#sc-account .sc-row { flex-wrap:wrap; }
@media(max-width:1240px) { .sc-actions > .sc-btn { padding:0 7px; } }
@media(max-width:900px) {
 .sc-topbar { min-height:88px; gap:4px; flex-direction:column; padding:5px 8px; justify-content:center; }
 .sc-identity,.sc-actions { width:100%; }
 .sc-environment { font-size:12px; padding:3px 8px; }
 .sc-actions { gap:4px; }
 .sc-actions > .sc-btn { flex:1 1 auto; padding:0 3px; font-size:13px; }
 .sc-actions > .sc-plan-chip,.sc-actions > .sc-prod-chip { font-size:12px; line-height:1.28; }
}
@media(max-width:374px) { .sc-actions > .sc-btn { padding:0 1px; font-size:12px; } }
@media(min-width:601px) { .sc-sheet { width:min(384px,calc(100vw - var(--sc-left,100px) - 16px)); } }
@media(max-width:600px) {
 /* Leave a 96px block and two 12px margins when space permits.
    --sc-room already excludes the header, prompt and two 8px gaps. */
 #sc-inspector:not(.sc-edge-view) { max-height:min(var(--sc-sheet-max),var(--sc-room),max(240px,calc(var(--sc-room) - 104px))); }
 body:has(#sc-agent-indicator:not([hidden])):has(#sc-inspector.open) .sc-editing-badge { display:none; }
 .sc-toolbar { top:auto; left:0; right:0; bottom:max(var(--sc-kb,0px),env(safe-area-inset-bottom)); height:var(--sc-toolbar-height); max-height:none; display:flex; flex-direction:row; gap:2px; padding:6px 4px; border-width:2px 0 0; border-radius:0; overflow-x:auto; }
 .sc-toolbar .sc-btn { flex:1 1 44px; min-width:44px; min-height:44px; padding:0 2px; font-size:11px; }
 .sc-sheet { top:auto; bottom:max(calc(var(--sc-kb,0px) + var(--sc-sheet-bottom)),calc(var(--sc-sheet-bottom) + env(safe-area-inset-bottom))); max-height:min(var(--sc-sheet-max),calc(var(--sc-vvh,100dvh) - var(--sc-top) - 88px)); }
 #sc-timeline,#sc-palette { left:4px; right:4px; top:calc(var(--sc-top) + 8px + env(safe-area-inset-top)); bottom:max(calc(var(--sc-kb,0px) + 72px),calc(72px + env(safe-area-inset-bottom))); width:auto; max-width:none; }
 .sc-chrome-notice,.sc-toast { left:8px; max-width:calc(100vw - 16px); }
 .sc-version { bottom:calc(66px + env(safe-area-inset-bottom)); }
}
@media(max-width:400px) { .sc-toolbar .sc-btn { font-size:10px; } }
`
