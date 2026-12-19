//go:build js

package main

// inspectorCSS2 draws the open and closed marker of list items itself: a
// summary that is a flex box loses the browser's marker.
const inspectorCSS2 = `
.sc-summary { list-style: none; }
.sc-summary::-webkit-details-marker { display: none; }
.sc-summary::before { content: "\25B8"; display: inline-block; width: 1em; flex: none; }
.sc-item[open] > .sc-summary::before { content: "\25BE"; }
`

// inspectorCSS styles the block inspector. The sheet sits clear of the page
// controls: below the look toggle (top right) and above the feedback button
// (bottom right), so it never covers either. Every control is at least 44 CSS
// px high and wide, and text fields use 16 px type so phone browsers do not
// zoom on focus.
const inspectorCSS = `
.sc-sheet { position: fixed; z-index: 15; display: none; flex-direction: column; box-sizing: border-box;
  top: calc(68px + env(safe-area-inset-top)); right: calc(8px + env(safe-area-inset-right));
  bottom: calc(76px + env(safe-area-inset-bottom)); width: min(384px, calc(100vw - 16px));
  background: #faf7f0; color: #2b2b2b; border: 2px solid #2b2b2b; border-radius: 12px;
  box-shadow: 3px 4px 0 rgba(43,43,43,.35); font: 15px/1.35 system-ui, sans-serif; }
.sc-sheet.open { display: flex; }
.sc-sheet *, .sc-sheet *::before, .sc-sheet *::after { box-sizing: border-box; }
.sc-sheet-head { display: flex; align-items: center; gap: 8px; padding: 6px 6px 6px 14px; border-bottom: 2px solid #2b2b2b; flex: none; }
.sc-sheet-titles { flex: 1; min-width: 0; }
.sc-sheet-title { margin: 0; font-size: 17px; line-height: 1.2; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.sc-sheet-sub { font-size: 12px; color: #5b5648; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.sc-toast { position: fixed; z-index: 30; left: calc(12px + env(safe-area-inset-left)); top: calc(12px + env(safe-area-inset-top));
  max-width: calc(100vw - 120px); padding: 10px 14px; border: 2px solid #2b2b2b; border-radius: 10px; background: #fff3cd;
  color: #2b2b2b; font: 14px/1.35 system-ui, sans-serif; box-shadow: 2px 3px 0 #2b2b2b; }
.sc-toast[hidden] { display: none; }
.sc-notice { flex: none; padding: 8px 14px; font-size: 13px; background: #fff3cd; border-bottom: 2px solid #2b2b2b; }
.sc-notice[hidden] { display: none; }
.sc-sheet-body { flex: 1; min-height: 0; overflow-y: auto; overscroll-behavior: contain; -webkit-overflow-scrolling: touch;
  padding: 4px 14px 16px; }
.sc-sheet h3 { margin: 18px 0 6px; font-size: 13px; letter-spacing: .06em; text-transform: uppercase; color: #5b5648; }
.sc-sheet h3:first-child { margin-top: 10px; }
.sc-btn { min-height: 44px; min-width: 44px; padding: 0 14px; border-radius: 8px; border: 2px solid #2b2b2b; background: #fff;
  color: #2b2b2b; font: 600 14px system-ui, sans-serif; cursor: pointer; touch-action: manipulation; }
.sc-btn:disabled { opacity: .5; cursor: default; }
.sc-btn.primary { background: #2b2b2b; color: #faf7f0; }
.sc-btn.danger { border-color: #b91c1c; color: #b91c1c; }
.sc-sheet .sc-logic-link { display: block; width: 100%; margin-top: 6px; padding: 6px 10px;
  text-align: left; overflow-wrap: anywhere; white-space: normal; }
.sc-logic-link .sc-help { display: block; font-weight: normal; }
.sc-sheet input[type=text], .sc-sheet select, .sc-sheet textarea { display: block; width: 100%; min-height: 44px; padding: 8px 10px;
  border: 2px solid #2b2b2b; border-radius: 8px; background: #fff; color: #2b2b2b; font: 16px/1.3 system-ui, sans-serif; }
.sc-sheet textarea { resize: vertical; min-height: 5.5em; }
.sc-sheet textarea.mono { font: 14px/1.35 ui-monospace, monospace; }
.sc-sheet input:focus, .sc-sheet select:focus, .sc-sheet textarea:focus, .sc-btn:focus-visible, .sc-summary:focus-visible {
  outline: 3px solid #1d4ed8; outline-offset: 1px; }
.sc-field { margin: 10px 0; }
.sc-flabel { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 8px; min-height: 28px; margin-bottom: 4px; }
.sc-flabel > label, .sc-flabel > .sc-flabel-text { font-weight: 600; font-size: 14px; }
.sc-flabel .sc-reset { margin-left: auto; min-height: 44px; }
.sc-chip { display: inline-block; padding: 3px 8px; border-radius: 10px; border: 1.5px solid; font: 600 11px/1.2 ui-monospace, monospace; }
.sc-src-default { color: #5b5648; border-color: #9a9484; background: #efeadc; }
.sc-src-llm { color: #5b21b6; border-color: #7c3aed; background: #ede9fe; }
.sc-src-user { color: #14532d; border-color: #16a34a; background: #dcfce7; }
.sc-src-agent { color: #7c2d12; border-color: #ea580c; background: #ffedd5; }
.sc-src-system { color: #1e3a8a; border-color: #2563eb; background: #dbeafe; }
.sc-src-mixed { color: #134e4a; border-color: #0d9488; background: #ccfbf1; }
.sc-src-unknown { color: #5b5648; border: 1.5px dashed #9a9484; background: transparent; }
.sc-why { flex: 1 0 100%; font-size: 13px; line-height: 1.35; color: #5b21b6; overflow-wrap: anywhere; }
.sc-why[hidden] { display: none; }
.sc-check { display: flex; align-items: center; gap: 10px; min-height: 44px; min-width: 44px; cursor: pointer; }
.sc-check input { flex: none; width: 44px; height: 44px; margin: 0; accent-color: #2b2b2b; cursor: pointer; }
.sc-inherit { opacity: .8; border-style: dashed; }
.sc-addform { border-style: dashed; }
.sc-addform-title { padding: 10px 10px 0; font-weight: 600; }
.sc-problem { margin-top: 4px; font-size: 13px; color: #b91c1c; }
.sc-problem:empty { display: none; }
.sc-help { font-size: 12px; color: #5b5648; margin-top: 2px; }
.sc-group { margin: 12px 0; padding: 4px 10px 6px; border: 2px solid #cfc8b4; border-radius: 8px; min-width: 0; }
.sc-group > legend { padding: 0 6px; font-weight: 600; font-size: 14px; }
.sc-item { margin: 8px 0; border: 2px solid #2b2b2b; border-radius: 8px; background: #fff; }
.sc-summary { display: flex; align-items: center; gap: 8px; min-height: 44px; padding: 0 10px; cursor: pointer; font-weight: 600; }
.sc-item-sum { font-weight: 400; color: #5b5648; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; min-width: 0; }
.sc-itembody { padding: 2px 10px 10px; border-top: 2px solid #ece6d4; }
.sc-itembody .sc-btn { margin-top: 8px; }
.sc-entry { display: flex; align-items: flex-end; gap: 8px; margin: 8px 0; }
.sc-entry .sc-entry-main { flex: 1; min-width: 0; }
.sc-entry .sc-flabel { margin-bottom: 2px; }
.sc-add-row { display: flex; gap: 8px; margin-top: 8px; flex-wrap: wrap; }
.sc-row-select { display:flex; flex-wrap:wrap; gap:8px; }
.sc-row-select select { flex:1 1 9em; min-width:0; }
#sc-rows-list { max-height: min(36vh, 360px); overflow:auto; overflow-wrap:anywhere; user-select:text; }
#sc-rows-list dl { margin:8px 0 0; padding:8px 0; border-top:1px dashed #9a9484;
  display:grid; grid-template-columns: minmax(0, 30%) minmax(0, 1fr); gap:4px 8px; }
#sc-rows-list dt { font-weight:600; color:#5b5648; }
#sc-rows-list dd { margin:0; white-space:pre-wrap; }
#sc-rows-status,#sc-page-status { margin-top:6px; font-size:14px; }
.sc-add-row input { flex: 1 1 8em; min-width: 0; width: auto !important; }
.sc-notes { list-style: none; margin: 0; padding: 0; }
.sc-note { margin: 8px 0; padding: 8px 10px; border: 2px solid #2b2b2b; border-radius: 8px; background: #fff; }
.sc-note.resolved { border-color: #cfc8b4; background: #f3efe2; color: #5b5648; }
.sc-note-head { display: flex; align-items: center; flex-wrap: wrap; gap: 4px 8px; font-size: 12px; color: #5b5648; }
.sc-note-body { margin: 6px 0; white-space: pre-wrap; overflow-wrap: anywhere; }
.sc-note-foot { display: flex; align-items: center; gap: 8px; }
.sc-note-state { font-size: 12px; font-weight: 600; }
.sc-empty { color: #5b5648; font-size: 14px; margin: 6px 0; }
.sc-composer { margin-top: 10px; }
.sc-composer .sc-btn { margin-top: 8px; }
.sc-upload { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 10px; margin-top: 8px; }
.sc-upload input[type=file] { display: none; }
.sc-upload .sc-help { flex: 1 1 10em; min-width: 0; margin: 0; overflow-wrap: anywhere; }
.sc-upload .sc-help.err { color: #b91c1c; }
@media (max-width: 600px) {
  .sc-sheet { left: 0; right: 0; top: auto; width: auto; border-width: 2px 0 0; border-radius: 14px 14px 0 0;
    bottom: max(var(--sc-kb, 0px), calc(76px + env(safe-area-inset-bottom)));
    max-height: min(62dvh, calc(var(--sc-vvh, 100dvh) - 140px)); box-shadow: 0 -3px 0 rgba(43,43,43,.25); }
  .sc-sheet-head { padding-left: 16px; }
  .sc-sheet-body { padding: 4px 16px 16px; }
}
@media (prefers-reduced-motion: no-preference) { .sc-sheet.open { animation: sc-sheet-in .18s ease-out; } }
@keyframes sc-sheet-in { from { opacity: 0; transform: translateY(8px); } to { opacity: 1; transform: none; } }
`
