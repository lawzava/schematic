//go:build js

package main

const launchCSS = `
/* Reuse the measured boundaries above the prompt and below the notices.
   The form itself, not a viewport-sized backing layer, accepts input. */
#sc-welcome,#sc-apps {
  bottom:var(--sc-pbar); height:fit-content; max-height:calc(var(--sc-room) - 16px);
  overscroll-behavior:contain; overflow-wrap:anywhere; background:#faf7f0;
}
#sc-welcome {
  z-index:10; left:var(--sc-left); right:var(--sc-left); margin:auto;
  width:448px; max-width:calc(100vw - 2 * var(--sc-left) - 24px);
  padding:18px 28px 22px; border-radius:16px; box-shadow:4px 5px 0 #2b2b2b;
}
#sc-welcome > *,#sc-apps > * { flex:none; }
#sc-welcome .sc-panel-head { margin:0 -12px 4px 0; }
.sc-kicker { font:700 12px/1.4 ui-monospace,monospace; letter-spacing:.09em; text-transform:uppercase; color:#7c2d12; }
#sc-welcome-close,#sc-apps-close { padding:0; font-size:22px; border-color:transparent; background:transparent; }
#sc-welcome-close:hover,#sc-apps-close:hover { background:#efeadc; }
#sc-welcome h2 { font:700 34px/1.14 Georgia,serif; letter-spacing:-.03em; }
#sc-welcome p { margin:8px 0 20px; color:#5b5648; }
#sc-welcome label { font-size:14px; font-weight:650; margin-bottom:6px; }
#sc-starter,#sc-question { box-sizing:border-box; width:100%; min-height:46px; padding:8px 10px; font:16px system-ui,sans-serif;
  border:2px solid #2b2b2b; border-radius:8px; background:white; color:#2b2b2b; }
#sc-starter:focus,#sc-question:focus,#sc-apps a:focus-visible { outline:3px solid #1d4ed8; outline-offset:1px; }
#sc-starter { margin:16px 0; }
#sc-question-count { text-align:right; font-size:13px; margin-top:4px; color:#5b5648; }
#sc-starters-reopen { position:fixed; z-index:10; left:50%; top:calc(50% + 40px); transform:translateX(-50%); }
body:has(.sc-sheet.open,.sc-chrome-panel:not([hidden]),#sc-plan-panel:not([hidden])) #sc-starters-reopen { display:none; }
#sc-apps #sc-starter-tip { margin:4px 0 16px; }
#sc-poll-error { font-size:14px; color:#b91c1c; }
#sc-poll-error:not(:empty) { margin-top:8px; }
#sc-create-poll { margin-top:12px; min-height:48px; font-size:16px; }
#sc-create-poll:hover:not(:disabled) { background:#5b5648; }
#sc-welcome small,#sc-welcome footer { text-align:center; font-size:13px; color:#5b5648; }
#sc-welcome small { margin-top:8px; }
#sc-welcome footer { border-top:1px dashed #5b5648; margin-top:18px; padding-top:14px; }
body:has(.sc-sheet.open,.sc-chrome-panel:not([hidden],#sc-welcome),#sc-plan-panel:not([hidden]),.sc-prompt-result:not([hidden])) #sc-welcome { display:none; }
#sc-apps-toggle[data-new],#sc-apps-toggle[aria-expanded=true] { color:#faf7f0; background:#2b2b2b; }
#sc-apps-toggle[data-new] { box-shadow:0 3px 0 #d97706; }
#sc-apps { left:var(--sc-left); width:320px; padding:12px 18px 20px; }
#sc-apps .sc-panel-head { margin:0 -8px 4px 0; }
#sc-apps h3 { margin:0 0 6px; }
#sc-apps h3:not(:first-child) { margin-top:16px; padding-top:16px; border-top:1px dashed #5b5648; }
#sc-apps p { margin:0; font-size:14px; color:#5b5648; }
#sc-apps a,#sc-apps code { display:block; font:14px/1.5 ui-monospace,monospace; overflow-wrap:anywhere; }
#sc-apps p.sc-local { color:#7c2d12; background:#ffedd5; padding:8px; border-radius:6px; }
#sc-apps .sc-copy { display:flex; flex-wrap:wrap; gap:8px; align-items:center; font-size:14px; }
#sc-apps .sc-copy textarea { width:100%; min-height:72px; box-sizing:border-box; font-size:16px; }
#sc-apps a { box-sizing:border-box; min-height:44px; padding:12px 0; color:#1d4ed8; text-underline-offset:4px; }
#sc-apps a:hover { color:#7c2d12; }
@media(max-width:600px) {
  #sc-welcome,#sc-apps { left:12px; right:12px; max-width:calc(100vw - 28px); }
  #sc-welcome { padding:10px 20px 16px; }
  #sc-welcome h2 { font-size:30px; }
  #sc-welcome p { margin-bottom:16px; }
  #sc-apps { width:auto; }
}
`
