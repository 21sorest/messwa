'use strict';

// markAttention shows how many things need the seller without opening the
// page: "(2) " before the tab title, a red dot on the favicon, and the
// count on the installed app's icon. Pages that load the attention list
// call it with the number of open items.

function attentionTitle(title, n) {
  const t = String(title).replace(/^\(\d+\+?\) /, '');
  if (!(n > 0)) return t;
  return `(${n > 99 ? '99+' : n}) ${t}`;
}

// dotFavicon adds a red dot to the top right of the 12x12 favicon.
function dotFavicon(svg) {
  return svg.replace(/<\/svg>\s*$/, '<circle cx="9.5" cy="2.5" r="2.5" fill="#ff4d3d" stroke="#0b0d12" stroke-width=".7"/></svg>');
}

if (typeof module !== 'undefined') module.exports = { attentionTitle, dotFavicon };

let attnIcon = null; // {link, plain, dot: Promise<string|null>}
let attnLast = 0;    // the newest count; an older call that finishes late yields to it
async function markAttention(n) {
  if (typeof document === 'undefined') return;
  attnLast = n;
  document.title = attentionTitle(document.title, n);
  if ('setAppBadge' in navigator) {
    (n > 0 ? navigator.setAppBadge(n) : navigator.clearAppBadge()).catch(() => {});
  }
  if (!attnIcon) {
    const link = document.querySelector('link[rel="icon"]');
    if (!link) return;
    const dot = fetch(link.href)
      .then((r) => (r.ok ? r.text() : null))
      .then((svg) => (svg && svg.includes('<svg') ? 'data:image/svg+xml,' + encodeURIComponent(dotFavicon(svg)) : null))
      .catch(() => null);
    attnIcon = { link, plain: link.href, dot };
  }
  const dot = await attnIcon.dot;
  const want = attnLast > 0 && dot ? dot : attnIcon.plain;
  if (attnIcon.link.href !== want) attnIcon.link.href = want;
}
