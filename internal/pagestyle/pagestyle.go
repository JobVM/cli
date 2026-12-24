// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package pagestyle has the shared stylesheet and the logo of the HTML pages
// of the controller: the setup pages and the console. The pages put them
// inline. They load no font, no file and no script, so the
// Content-Security-Policy needs no source for them.
//
// The colors are the colors of the website (brand A, "Fresh Box"). The
// contrast test of this package computes each pair.
//   - --primary (pine green) is for links, buttons, the logo and neutral
//     chart bars. It is not a status.
//   - --success, --warning and --error are for a status, always with a word.
//     --success and --primary have almost the same brightness, so PASS is
//     quiet text, and only WARN and FAIL are filled labels.
//   - --amber is the amber of the logo. The website calls it --accent. Never
//     use it for text on a light background.
//   - The old names (--card, --line, --ctl, --link, --accent, --accent-fg,
//     --pass, --warn, --warn-bg, --fail, --skip) are aliases. --accent is
//     still the button color, not amber. New rules use the new names.
//
// The rules make a page good on a phone (360 CSS pixels wide) and on a
// desktop:
//   - The text is 16 px or larger, and a long URL or code wraps.
//   - A button, an input and a navigation link have a minimum height of
//     44 px on a touch screen.
//   - The border of an input and of a select (--border-control) has a
//     contrast of 3:1 or more against the page.
//   - The page follows the light or dark preference of the system.
//
// A page adds its own rules after Base. The setup pages put a hash of the
// full style text in their Content-Security-Policy, so a change here
// changes that hash too (setup.styleHash).
package pagestyle

// Logo is the brand lockup (symbol and name) as inline SVG. The letters are
// outlines, so it needs no font. The classes take the colors from Base. The
// element around it gives the name to a screen reader.
const Logo = `<svg viewBox="0 0 189.39 48" width="118" height="30" aria-hidden="true" focusable="false"><g transform="translate(0 0) scale(1.5)"><path d="M16 2 27 7.5 16 13 5 7.5Z" class="logo-a"/><path d="M4.4 11.5 15.4 17V29L4.4 23.5Z" class="logo-m"/><path d="M27.6 11.5 16.6 17V29L27.6 23.5Z" class="logo-m"/></g><path d="M73.61 37.98Q69.47 37.98 67.03 35.71Q64.59 33.45 64.59 29.38V26.84H69.66V29.38Q69.66 31.18 70.66 32.2Q71.65 33.22 73.46 33.22Q75.15 33.22 76.09 32.22Q77.03 31.22 77.03 29.38V15.17H72.42V10.56H85.17V15.17H82.1V29.38Q82.1 33.56 79.83 35.77Q77.57 37.98 73.61 37.98ZM96.69 37.98Q93.85 37.98 91.58 36.83Q89.32 35.67 88.01 33.48Q86.71 31.3 86.71 28.22V27.61Q86.71 24.54 88.01 22.35Q89.32 20.16 91.58 19.01Q93.85 17.86 96.69 17.86Q99.53 17.86 101.8 19.01Q104.06 20.16 105.37 22.35Q106.68 24.54 106.68 27.61V28.22Q106.68 31.3 105.37 33.48Q104.06 35.67 101.8 36.83Q99.53 37.98 96.69 37.98ZM96.69 33.68Q98.92 33.68 100.38 32.24Q101.84 30.8 101.84 28.11V27.72Q101.84 25.04 100.4 23.6Q98.96 22.16 96.69 22.16Q94.46 22.16 93 23.6Q91.55 25.04 91.55 27.72V28.11Q91.55 30.8 93 32.24Q94.46 33.68 96.69 33.68ZM122.19 37.98Q119.62 37.98 118.23 37.09Q116.85 36.21 116.2 35.14H115.51V37.44H110.75V10.56H115.58V20.58H116.28Q116.7 19.89 117.41 19.28Q118.12 18.66 119.29 18.26Q120.46 17.86 122.19 17.86Q124.49 17.86 126.45 18.99Q128.41 20.12 129.6 22.31Q130.79 24.5 130.79 27.61V28.22Q130.79 31.33 129.6 33.52Q128.41 35.71 126.45 36.84Q124.49 37.98 122.19 37.98ZM120.73 33.75Q122.96 33.75 124.45 32.31Q125.95 30.87 125.95 28.11V27.72Q125.95 24.96 124.47 23.52Q123 22.08 120.73 22.08Q118.5 22.08 117 23.52Q115.51 24.96 115.51 27.72V28.11Q115.51 30.87 117 32.31Q118.5 33.75 120.73 33.75Z" class="logo-t"/><path d="M139.7 37.44 132.86 10.56H138.09L143.77 34.18H144.31L149.99 10.56H155.21L148.38 37.44ZM158.05 37.44V10.56H167.46L172.11 33.98H172.8L177.45 10.56H186.85V37.44H181.94V14.28H181.25L176.64 37.44H168.27L163.66 14.28H162.97V37.44Z" class="logo-m"/></svg>`

// Base is the shared stylesheet text, without the style element.
const Base = `:root{color-scheme:light dark;
--bg:#fff;--surface:#f2f6f4;--border:#d3ddd9;--fg:#0f1a17;--muted:#4a5a55;--primary:#0b6b58;--on-primary:#fff;--primary-soft:#e9f2f0;--amber:#c47f00;--border-control:#7d8885;--focus:#8f5500;
--success:#2e7a1f;--warning:#8f5500;--warning-soft:#f7eddb;--error:#be2f28;--error-soft:#f8eaea;
--card:var(--surface);--line:var(--border);--ctl:var(--border-control);--link:var(--primary);--accent:var(--primary);--accent-fg:var(--on-primary);--pass:var(--success);--warn:var(--warning);--warn-bg:var(--warning-soft);--fail:var(--error);--skip:var(--muted);
--radius:10px;--radius-button:8px;--radius-small:6px;--target:1.5rem}
@media (prefers-color-scheme:dark){:root{
--bg:#0c1412;--surface:#14201c;--border:#28382f;--fg:#e4ece9;--muted:#9db0aa;--primary:#4fd1b0;--on-primary:#06201a;--primary-soft:#142b25;--amber:#f5b544;--border-control:#697873;--focus:#f5b544;
--success:#86d872;--warning:#f0b13e;--warning-soft:#2d2b19;--error:#ff8f84;--error-soft:#24201d}}
@media (pointer:coarse){:root{--target:2.75rem}}
*,::before,::after{box-sizing:border-box}
html{-webkit-text-size-adjust:100%;text-size-adjust:100%}
body{margin:0 auto;max-width:48rem;padding:1rem;font:1rem/1.6 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;background:var(--bg);color:var(--fg);overflow-wrap:break-word}
h1,h2,h3{line-height:1.2;letter-spacing:-.015em;text-wrap:balance}h1{font-size:1.5625rem;margin:.5rem 0 1rem}h2{font-size:1.25rem;margin:1.75rem 0 .5rem}
p,li{text-wrap:pretty}ul,ol{padding-left:1.4rem}li{margin:.3rem 0}
a{color:var(--primary);text-underline-offset:.15em}a:hover{text-decoration-thickness:2px}:where(a,code){overflow-wrap:anywhere}
code{font:.9em/1.4 ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;background:var(--surface);padding:.05rem .3rem;border:1px solid var(--border);border-radius:5px}:is(th,td) code{padding:0;border:0;background:none}
button,a.button{display:inline-flex;align-items:center;justify-content:center;min-height:2.75rem;padding:.5rem 1.25rem;font:inherit;font-weight:600;line-height:1.2;text-align:center;text-decoration:none;border:1px solid var(--primary);border-radius:var(--radius-button);background:var(--primary);color:var(--on-primary);cursor:pointer}
button:hover,a.button:hover{filter:brightness(1.1)}
button:focus-visible,a:focus-visible,input:focus-visible,select:focus-visible{outline:3px solid var(--focus);outline-offset:2px}
input:not([type=hidden]),select{font:inherit;min-height:2.75rem;padding:.4rem .6rem;width:100%;max-width:28rem;border:1px solid var(--border-control);border-radius:var(--radius-button);background:var(--bg);color:var(--fg)}
table{border-collapse:collapse;width:100%;margin:.5rem 0 1.5rem;font-variant-numeric:tabular-nums}th,td{text-align:left;vertical-align:top;padding:.5rem .75rem;border-bottom:1px solid var(--border)}th{color:var(--muted);font-weight:600}
.muted{color:var(--muted)}
.warn{border-left:4px solid var(--warning);background:var(--warning-soft);padding:.6rem .8rem;border-radius:0 var(--radius-small) var(--radius-small) 0}
.wrap{overflow-x:auto}
.logo{display:block;width:118px;margin:0 0 1.25rem}.logo svg{display:block;width:100%;height:auto}.logo-a{fill:var(--amber)}.logo-m{fill:var(--primary)}.logo-t{fill:var(--fg)}
`
