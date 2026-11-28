const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('fs');
const vm = require('vm');

// common.js touches the DOM as it loads, so take just the pure check out of it.
const src = fs.readFileSync(require.resolve('./static/common.js'), 'utf8');
const body = src.slice(src.indexOf('// ISOWN-START'), src.indexOf('// ISOWN-END'));
const ctx = vm.createContext({ URL });
vm.runInContext(body + '\nthis.isOwnRegistration = isOwnRegistration;', ctx);
const { isOwnRegistration } = ctx;

const reg = (scope, script, slot = 'active') => ({ scope, [slot]: script ? { scriptURL: script } : null });

test('only the dashboard\'s own worker counts', () => {
  const base = 'https://host.test/messwa/settings.html';
  assert.equal(isOwnRegistration(reg('https://host.test/messwa/', 'https://host.test/messwa/sw.js'), base), true);
  assert.equal(isOwnRegistration(reg('https://host.test/messwa/', 'https://host.test/messwa/sw.js', 'waiting'), base), true);
  // Another app's worker scoped to the site root.
  assert.equal(isOwnRegistration(reg('https://host.test/', 'https://host.test/sw.js'), base), false);
  assert.equal(isOwnRegistration(reg('https://host.test/', 'https://host.test/messwa/sw.js'), base), false);
  // Our scope but someone else's script.
  assert.equal(isOwnRegistration(reg('https://host.test/messwa/', 'https://host.test/messwa/other.js'), base), false);
  // Still installing, or nothing at all.
  assert.equal(isOwnRegistration(reg('https://host.test/messwa/', 'https://host.test/messwa/sw.js', 'installing'), base), false);
  assert.equal(isOwnRegistration(null, base), false);
  // At the site root.
  assert.equal(isOwnRegistration(reg('https://host.test/', 'https://host.test/sw.js'), 'https://host.test/'), true);
});
