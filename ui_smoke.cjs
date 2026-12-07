// ui_smoke.cjs — 前端渲染冒烟回归。
// 把 index.html 的 <script> 装进一个最小 DOM 沙箱，逐个调用渲染入口，
// 断言不抛异常且产出非空。目的是拦住「语法合法但运行时未定义变量」这类
// 只有真实执行才会暴露的缺陷（v3.0.9 的 accounts 未声明即属此类）。
//
// 用法: node ui_smoke.cjs ui/preview/index.html
const fs = require('fs');
const vm = require('vm');

const file = process.argv[2] || 'ui/preview/index.html';
const html = fs.readFileSync(file, 'utf8');
const script = html.slice(html.indexOf('<script>') + 8, html.lastIndexOf('</script>'));

function mkEl() {
  const el = {
    textContent: '', innerHTML: '', value: '', disabled: false,
    style: { setProperty() {}, removeProperty() {} },
    dataset: {},
    // 脚本会遍历 <select>.options / .children / .childNodes，桩必须可迭代。
    options: [], children: [], childNodes: [], length: 0,
    classList: {
      _s: new Set(),
      add(...c) { c.forEach((x) => this._s.add(x)); },
      remove(...c) { c.forEach((x) => this._s.delete(x)); },
      toggle(c, on) { on ? this._s.add(c) : this._s.delete(c); },
      contains(c) { return this._s.has(c); },
    },
    addEventListener() {}, removeEventListener() {},
    appendChild() {}, removeChild() {}, insertBefore() {}, replaceChildren() {},
    querySelector() { return null; }, querySelectorAll() { return []; },
    setAttribute() {}, getAttribute() { return null; }, removeAttribute() {},
    click() {}, focus() {}, blur() {}, closest() { return null; },
    scrollIntoView() {},
    [Symbol.iterator]() { return [][Symbol.iterator](); },
  };
  return el;
}

const els = {};
const document = {
  getElementById(id) { return (els[id] = els[id] || mkEl()); },
  querySelector() { return mkEl(); },
  querySelectorAll() { return []; },
  addEventListener() {},
  createElement(tag) { return mkEl(); },
  body: mkEl(),
  documentElement: { dataset: {}, style: { setProperty() {} } },
};
const window = {
  addEventListener() {}, removeEventListener() {},
  matchMedia: () => ({ addEventListener() {}, matches: false }),
  location: { hash: '', search: '' },
};

const sandbox = {
  document, window, navigator: { userAgent: '' }, location: window.location,
  console, JSON, Math, Date, Number, String, Object, Array, Set, Map, RegExp,
  URLSearchParams, Promise, parseInt, parseFloat, isNaN, isFinite, encodeURIComponent,
  setTimeout: (f) => typeof f === 'function' && f(),
  clearTimeout() {}, setInterval: () => 0, clearInterval() {},
  localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
  sessionStorage: { getItem: () => null, setItem() {}, removeItem() {} },
  fetch: async () => ({ ok: true, json: async () => ({}) }),
  managementFetch: async () => ({ ok: true, json: async () => ({}) }),
  _els: els,
};
vm.createContext(sandbox);

let failures = 0;
function fail(msg) { failures++; console.log('FAIL  ' + msg); }
function pass(msg) { console.log('PASS  ' + msg); }

// 1) 装载脚本。只跑到页面启动代码之前：尾部是 hydrateFromManagement / setInterval
//    等需要完整 DOM 的启动逻辑，不属于渲染函数的可测范围。截断点选在
//    hydrateFromManagement 的定义处，这样 normalizeTimeShort 等辅助函数都包含在内。
const cut = script.indexOf('async function hydrateFromManagement(');
const definitions = cut > 0 ? script.slice(0, cut) : script;

try {
  new Function(script); // 全脚本语法检查（不执行）
  pass('全脚本语法');
} catch (e) {
  fail('全脚本语法: ' + e.message);
}

try {
  vm.runInContext(definitions, sandbox);
  pass('函数定义区装载');
} catch (e) {
  fail('函数定义区装载: ' + e.constructor.name + ': ' + e.message);
  process.exit(1);
}

// 2) 关键标识符必须已声明（防止再出现「被引用但从未声明」的变量）
for (const id of ['accounts', 'modelCatalogDemo', 'modelCatalogLoaded', 'state']) {
  const declared = vm.runInContext(`typeof ${id} !== 'undefined'`, sandbox);
  declared ? pass(`已声明 ${id}`) : fail(`未声明 ${id}`);
}

// 3) 灌入一个账号，逐个渲染入口冒烟
const seed = [{
  id: 'idx1', region: 'cn', nickname: '冒烟', uid: 'u***1',
  plan: { name: '体验版', paid: false, trial: false },
  credits: { remain: 1234, used: 10, size: 2000, percent: 60, updated: '', packages: [] },
  creditsFloor: 300,
  tokenQuota: {}, modelUsage: [], creditHistory: [], todayConsumed: 0,
  status: 'active', disabled: false, success: 10, failed: 1,
  product: 'workbuddy', domain: '', platform: '', chatEndpoint: '', proxy: '',
  tokenExpiresAt: 0, latestRequestStatus: 'ok', lastRequestAt: '', createdAt: '',
  checkin: { supported: true, done: false }, daily: {},
}];
vm.runInContext('modelCatalogLoaded = true', sandbox);
vm.runInContext('modelCatalogDemo.cn = { plan: "体验版", paid: false, models: [] }', sandbox);
try {
  vm.runInContext('accounts.splice(0, accounts.length, ...__seed)', Object.assign(sandbox, { __seed: seed }));
} catch (e) {
  // accounts 未声明时会走到这里：记为失败，但仍跑完后续检查，让报告完整。
  fail('注入账号: ' + e.constructor.name + ': ' + e.message);
}

const entries = [
  ['renderAccountTable', '账号表格'],
  ['renderAccounts', '账号卡片'],
  ['renderSummary', '汇总'],
  ['renderModels', '模型中心'],
  ['renderCredits', '积分明细'],
  ['renderCheckin', '签到'],
  ['renderScheduling', '调度'],
  ['renderHealth', '健康'],
];
// 说明：renderGrowth / renderAll 依赖 hydrateGrowthFor（发起真实网络请求并
// 读 DOM 子树），超出纯渲染冒烟的范围，故不纳入；它们由手工端到端验证覆盖。

for (const [fn, label] of entries) {
  try {
    const exists = vm.runInContext(`typeof ${fn} === 'function'`, sandbox);
    if (!exists) { fail(`${label} (${fn}) 不存在`); continue; }
    vm.runInContext(`${fn}()`, sandbox);
    pass(label);
  } catch (e) {
    fail(`${label} (${fn}): ${e.constructor.name}: ${e.message}`);
  }
}

// 4) 账号表格必须真的产出数据行（v3.0.9 的症状是计数对但行为空）
try {
  vm.runInContext('renderAccountTable()', sandbox);
  const body = els['accountTableBody'];
  const rows = body ? (body.innerHTML.match(/<tr/g) || []).length : 0;
  rows > 0 ? pass(`账号表格产出行数 ${rows}`) : fail('账号表格未产出任何行');
} catch (e) {
  fail('账号表格行检查: ' + e.message);
}

console.log(failures === 0 ? '\nALL PASS' : `\n${failures} FAILURE(S)`);
process.exit(failures === 0 ? 0 : 1);