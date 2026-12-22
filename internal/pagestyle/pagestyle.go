// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package pagestyle has the shared stylesheet of the HTML pages of the
// controller: the setup pages and the console. The pages put it in one
// inline style element. They load no font, no file and no script from
// another origin.
//
// The rules make a page good on a phone (360 CSS pixels wide) and on a
// desktop:
//   - The text is 16 px or larger, and a long URL or code wraps.
//   - A button, an input and a navigation link have a minimum height of
//     44 px on a touch screen.
//   - The border of an input and of a select (--ctl) has a contrast of 3:1
//     or more against the page.
//   - The page follows the light or dark preference of the system.
//
// A page adds its own rules after Base. The setup pages put a hash of the
// full style text in their Content-Security-Policy, so a change here
// changes that hash too (setup.styleHash).
package pagestyle

// Base is the shared stylesheet text, without the style element.
const Base = `:root{color-scheme:light dark;--bg:#fff;--fg:#1b1f24;--muted:#59636e;--line:#d1d9e0;--ctl:#818b98;--card:#f6f8fa;--link:#0969da;--accent:#1f6feb;--accent-fg:#fff;--pass:#1a7f37;--warn:#9a6700;--warn-bg:#fff8c5;--fail:#cf222e;--skip:#59636e;--target:1.5rem}
@media (prefers-color-scheme:dark){:root{--bg:#0d1117;--fg:#e6edf3;--muted:#9198a1;--line:#3d444d;--ctl:#656c76;--card:#151b23;--link:#4493f8;--accent:#1f6feb;--accent-fg:#fff;--pass:#3fb950;--warn:#d29922;--warn-bg:#bb800926;--fail:#f85149;--skip:#9198a1}}
@media (pointer:coarse){:root{--target:2.75rem}}
*,::before,::after{box-sizing:border-box}
html{-webkit-text-size-adjust:100%;text-size-adjust:100%}
body{margin:0 auto;max-width:48rem;padding:1rem;font:1rem/1.55 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;background:var(--bg);color:var(--fg);overflow-wrap:break-word}
h1,h2,h3{line-height:1.25;text-wrap:balance}h1{font-size:1.5rem;margin:.5rem 0 1rem}h2{font-size:1.2rem;margin:1.75rem 0 .5rem}
p,li{text-wrap:pretty}ul,ol{padding-left:1.4rem}li{margin:.3rem 0}
a{color:var(--link)}:where(a,code){overflow-wrap:anywhere}
code{font:.9em/1.4 ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;background:#8882;padding:.05rem .3rem;border-radius:4px}
button,a.button{display:inline-flex;align-items:center;justify-content:center;min-height:max(var(--target),2.5rem);padding:.5rem 1.1rem;font:inherit;font-weight:600;line-height:1.2;text-align:center;text-decoration:none;border:1px solid transparent;border-radius:6px;background:var(--accent);color:var(--accent-fg);cursor:pointer}
button:focus-visible,a:focus-visible,input:focus-visible,select:focus-visible{outline:2px solid var(--link);outline-offset:2px}
input:not([type=hidden]),select{font:inherit;min-height:max(var(--target),2.5rem);padding:.4rem .6rem;width:100%;max-width:28rem;border:1px solid var(--ctl);border-radius:6px;background:var(--bg);color:var(--fg)}
table{border-collapse:collapse;width:100%;margin:.5rem 0 1.5rem}th,td{text-align:left;vertical-align:top;padding:.4rem .5rem;border-bottom:1px solid var(--line)}th{color:var(--muted);font-weight:600}
.muted{color:var(--muted)}
.warn{border-left:4px solid var(--warn);background:var(--warn-bg);padding:.6rem .8rem;border-radius:0 6px 6px 0}
.wrap{overflow-x:auto}
`
