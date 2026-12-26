// Unit tests for api() in web/app.js: what a page gets for each kind of answer. Run with: node testing/js/api_test.js
'use strict';
const fs = require('fs'), path = require('path'), vm = require('vm');
const app = fs.readFileSync(path.join(__dirname, '..', '..', 'web', 'app.js'), 'utf8');
const pick = (re) => re.exec(app)[0];
const box = { answer: null, logins: 0, fetch: async () => box.answer };
vm.createContext(box);
vm.runInContext(`let signIns = 0; const noteClock = () => {}; const showLogin = () => { logins++; };
${pick(/^const SIGNED_OUT = .*$/m)}
${pick(/^const NO_ANSWER = .*$/m)}
${pick(/^function httpFail\(status\) \{[\s\S]*?^\}/m)}
${pick(/^const failText = .*$/m)}
${pick(/^async function send\([\s\S]*?^\}/m)}
${pick(/^async function api\([\s\S]*?^\}/m)}
this.api = api; this.NO_ANSWER = NO_ANSWER; this.SIGNED_OUT = SIGNED_OUT; this.SyntaxError = SyntaxError;`, box);

const err = (name) => Object.assign(new Error(name), { name });
const answer = (status, text, type = 'application/json') => ({
  status, ok: status >= 200 && status < 300, headers: { get: (h) => (h === 'Content-Type' ? type : null) },
  text: async () => { if (text instanceof Error) throw text; return text; },
  json: async () => { if (text instanceof Error) throw text; return JSON.parse(text); },
});
let failed = 0, n = 0;
async function check(name, a, want) {
  n++; box.answer = a;
  let got;
  try { got = JSON.stringify(await box.api('/api/x')); } catch (e) { got = 'error: ' + (e.name === 'AbortError' ? 'stopped' : e.message); }
  if (got !== want) { failed++; console.error(`FAIL ${name}\n  want ${want}\n  got  ${got}`); }
}
(async () => {
  await check('an ordinary answer', answer(200, '{"a":1}'), '{"a":1}');
  await check('no text at all', answer(204, '', ''), 'null');
  await check('text that is not JSON', answer(200, 'ok', 'text/plain'), 'null');
  await check('the link broke while the answer came', answer(200, err('TypeError')), 'error: ' + box.NO_ANSWER);
  await check('half of the answer', answer(200, '{"a":'), 'error: ' + box.NO_ANSWER);
  await check('stopped by the page', answer(200, err('AbortError')), 'error: stopped');
  await check('a refusal keeps its words', answer(400, '{"error":"no"}'), 'error: no');
  await check('signed out, the text broke off', answer(401, err('TypeError')), 'error: ' + box.SIGNED_OUT);
  if (box.logins !== 1) { failed++; console.error(`FAIL sign-in page shown ${box.logins} times, want 1`); }
  console.log(`${n - failed}/${n} api() tests passed`);
  process.exit(failed ? 1 : 0);
})();
