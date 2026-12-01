const { test } = require('node:test');
const assert = require('node:assert/strict');
const { nextPage } = require('./static/login.js');

test('sign-in goes back to one of our pages', () => {
  assert.equal(nextPage('', ''), './');
  assert.equal(nextPage('?next=sales.html', ''), 'sales.html');
  assert.equal(nextPage('?next=admin-settings.html', ''), 'admin-settings.html');
  for (const bad of ['https://evil.test/', '//evil.test/x.html', '/etc/passwd', 'javascript:alert(1)', '../x.html', 'Sales.html', 'sales.html?x=1']) {
    assert.equal(nextPage('?next=' + encodeURIComponent(bad), ''), './', bad);
  }
});

test('a tapped push keeps its item through sign-in', () => {
  assert.equal(nextPage('', '#attn-3f9a'), './#attn-3f9a');
  assert.equal(nextPage('?next=sales.html', '#attn-meal%7C2026-11-26'), 'sales.html#attn-meal%7C2026-11-26');
  // Any other hash is dropped.
  // A sell reminder or sale opens the sales page on that meal.
  assert.equal(nextPage('?next=sales.html', '#sell=2026-11-30%7Clunch'), 'sales.html#sell=2026-11-30%7Clunch');
  assert.equal(nextPage('?next=sales.html', '#sell=2026-11-30%7Cdinner%23e1'), 'sales.html#sell=2026-11-30%7Cdinner%23e1');
  assert.equal(nextPage('?next=sales.html', '#extras=2026-11-30%7Cdinner'), 'sales.html#extras=2026-11-30%7Cdinner');
  for (const bad of ['#sell=', '#extras=', '#sell=<x>', '#sell=a b', '#notify', '#attn-', '#attn-<img src=x>', '#attn-a b', '#attn-x"y', '#javascript:alert(1)', '#attn-' + 'a'.repeat(300)]) {
    assert.equal(nextPage('', bad), './', bad);
  }
});
