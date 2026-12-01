'use strict';

// Pure helpers for the settings pages: no DOM, so node --test can load
// them (see settings_logic_test.cjs).

// ---------- payment trust ----------

// The screenshot trust slider's three stops and the flags each one sets.
// Screenshots always count; a WhatsApp Pay notice with no amount is its own
// switch under Advanced (sell.accept_truncated_payments).
//   0 trust everything:  a screenshot the bot can't read counts, no name check
//   1 check screenshots: the bot must read the amount on a screenshot, no
//                        name check
//   2 check name too:    as 1, and a read screenshot must name the payee
const TRUST_STOPS = ['Trust everything', 'Check screenshots', 'Check name too'];

// trustStop returns the stop the flags in v match, or null when they match
// none (unreadable screenshots count but a name is set). The page keeps such a
// mix as it is until the slider moves.
function trustStop(v) {
  const blank = !!v['sell.accept_unreadable_payments'];
  const name = !!(v['sell.payee_name'] || '').trim();
  if (blank) return name ? null : 0;
  return name ? 2 : 1;
}

// trustPatch returns the settings that put the slider on stop. name is the
// banking name to use on stop 2.
function trustPatch(stop, name) {
  return {
    'sell.accept_unreadable_payments': stop === 0,
    'sell.payee_name': stop === 2 ? (name || '').trim() : '',
  };
}

// ---------- offer goes up ----------

// list_at is seconds from the meal's start, from -30m to +1h30m in 5
// minute steps.
const LIST_AT_MIN = -30 * 60;
const LIST_AT_MAX = 90 * 60;
const LIST_AT_STEP = 5 * 60;

// The time strip spans this window around a 2 hour meal, in seconds from
// its start.
const STRIP_FROM = -45 * 60;
const STRIP_TO = 135 * 60;
const MEAL_LEN = 120 * 60;

const clamp = (v, lo, hi) => Math.min(hi, Math.max(lo, v));
const stripFrac = (s) => (s - STRIP_FROM) / (STRIP_TO - STRIP_FROM);

// listAtFromFrac turns a spot on the strip (0 to 1) into a list_at value.
function listAtFromFrac(f) {
  const s = STRIP_FROM + clamp(f, 0, 1) * (STRIP_TO - STRIP_FROM);
  // + 0 turns -0 into 0.
  return clamp(Math.round(s / LIST_AT_STEP) * LIST_AT_STEP, LIST_AT_MIN, LIST_AT_MAX) + 0;
}

function dur(s) {
  const m = Math.round(Math.abs(s) / 60);
  if (m < 60) return `${m} min`;
  return `${Math.floor(m / 60)}h${m % 60 ? ` ${m % 60}m` : ''}`;
}

// listAtWords is how the sentence reads list_at.
function listAtWords(s) {
  if (s === 0) return 'as it starts';
  return `${dur(s)} ${s < 0 ? 'before' : 'after'} it starts`;
}

// ---------- smart haggle ----------

// haggleLine returns the sparkline's points, x and y from 0 to 1 with y 1
// the top (asking price). Smart haggle holds the usual price and drops to
// the floor in the last 2 hours; without it the price wanders between the
// floor and the top.
function haggleLine(smart, n = 24) {
  const pts = [];
  for (let i = 0; i <= n; i++) {
    const x = i / n;
    let y;
    if (smart) {
      // The last third stands for the last 2 hours.
      y = x < 2 / 3 ? 0.78 : 0.78 - 0.68 * ((x - 2 / 3) * 3) ** 1.6;
    } else {
      y = 0.5 + 0.4 * Math.sin(i * 1.9) * Math.cos(i * 0.7);
    }
    pts.push([x, Math.round(y * 1000) / 1000]);
  }
  return pts;
}

function sparkPath(pts, w, h) {
  return pts.map(([x, y], i) => `${i ? 'L' : 'M'}${(x * w).toFixed(1)} ${((1 - y) * h).toFixed(1)}`).join(' ');
}

// ---------- groups ----------

// groupsWords is the groups blank: "3 groups", "Hostel 5" or "no group".
function groupsWords(v, names) {
  const n = v['sell.group_count'] > 0 ? Math.min(v['sell.group_count'], names.length || v['sell.group_count']) : (v['sell.groups'] || []).length;
  if (!n) return 'no group yet';
  if (n === 1) return (v['sell.group_count'] > 0 ? '' : names[0]) || '1 group';
  return `${n} groups`;
}

// ---------- wording ----------

// insertToken puts token into text in place of start..end and returns the
// new text and where the caret goes.
function insertToken(text, start, end, token) {
  const a = start ?? text.length;
  const b = end ?? a;
  return { text: text.slice(0, a) + token + text.slice(b), caret: a + token.length };
}

// wrapOptional wraps start..end in [ ], or inserts [] with the caret inside
// when nothing is picked. It won't nest one [ ] in another, so it does
// nothing inside an open [ or around text that has a bracket.
function wrapOptional(text, start, end) {
  const a = start ?? text.length;
  const b = end ?? a;
  const open = (text.slice(0, a).match(/\[/g) || []).length > (text.slice(0, a).match(/\]/g) || []).length;
  if (open || /[[\]]/.test(text.slice(a, b))) return { text, caret: b };
  return { text: `${text.slice(0, a)}[${text.slice(a, b)}]${text.slice(b)}`, caret: b === a ? a + 1 : b + 2 };
}

// checkVariant matches internal/wording, which the server runs again on
// save. W is D.wording.
function checkVariant(slot, parts, W) {
  const errs = [];
  const allowed = slot.uses || [];
  if (slot.single && parts.length > 1) errs.push('must be a single message');
  if (parts.length > W.max_parts) errs.push(`at most ${W.max_parts} messages`);
  for (const p of parts) {
    if (!p.trim()) { errs.push('has an empty message'); continue; }
    if (p.length > W.max_len) errs.push(`a message is over ${W.max_len} characters`);
    let open = false;
    for (const c of p) {
      if (c === '[') { if (open) errs.push('has [ ] inside [ ]'); open = true; }
      if (c === ']') { if (!open) errs.push('has a ] without its ['); open = false; }
    }
    if (open) errs.push('has a [ without its ]');
    const names = [...p.matchAll(/\{([^{}]*)\}/g)].map((m) => m[1]);
    for (const n of names) if (!allowed.includes(n)) errs.push(`{${n}} isn't available here`);
    if ((p.match(/\{/g) || []).length !== names.length || (p.match(/\}/g) || []).length !== names.length) errs.push('has a { without its }');
    if (!p.replace(/\[[^\[\]]*\]/g, '').trim()) errs.push('a message is all optional, so it could come out empty');
    if (slot.needs_text && p.replace(/\[[^\[\]]*\]/g, '').replace(/\{[^{}]*\}/g, '').trim().length < 3) errs.push('needs some words of its own, not just variables');
  }
  const all = parts.join('\n');
  for (const r of slot.required || []) if (!all.includes(`{${r}}`)) errs.push(`needs {${r}} so the buyer sees it`);
  return [...new Set(errs)];
}

// fill renders a template like the bot does: an optional bit with an
// empty variable in it drops out.
function fill(tmpl, vals) {
  return tmpl
    .replace(/\[([^\[\]]*)\]/g, (_, inner) => ([...inner.matchAll(/\{(\w+)\}/g)].every((m) => vals[m[1]]) ? inner : ''))
    .replace(/\{([^{}]*)\}/g, (_, k) => vals[k] || '')
    .replace(/ {2,}/g, ' ').trim();
}

if (typeof module !== 'undefined') {
  module.exports = {
    TRUST_STOPS, trustStop, trustPatch,
    LIST_AT_MIN, LIST_AT_MAX, STRIP_FROM, STRIP_TO, MEAL_LEN, stripFrac, listAtFromFrac, listAtWords,
    haggleLine, sparkPath, groupsWords, insertToken, wrapOptional, checkVariant, fill,
  };
}
