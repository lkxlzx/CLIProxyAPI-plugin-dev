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
    remove() {}, contains() { return false; },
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
  createElement(tag) {
    // toast() does el.querySelector(".t").textContent on a created node.
    return Object.assign(mkEl(), { querySelector() { return mkEl(); } });
  },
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
  requestAnimationFrame: (f) => { if (typeof f === 'function') f(0); return 1; },
  cancelAnimationFrame() {},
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

// 5) 详情刷新（/plugins/accounts/detail）必须解包 {ok:true,account:{...}}，且
//    合并而非整体替换：详情接口是列表的子集，缺字段不得把已有 disabled/
//    priority/weight/packages 等清零。（曾出现点详情后使用率变 0%）
let detailPending = null;
try {
  vm.runInContext('renderAccountTable()', sandbox);
  // renderAll 会调用 renderGrowth → 依赖完整页面 DOM；本沙箱是纯函数冒烟，
  // 因此只 stub 掉 renderAll，聚焦 applyAccountDetail 的解包/合并契约。
  vm.runInContext('renderAll = () => {}', sandbox);
  const det = {
    ok: true,
    account: {
      auth_index: 'idx1', auth_id: 'idx1', name: '冒烟', nickname: '冒烟',
      region: 'cn', provider: 'workbuddy-cn', status: 'active',
      // 故意不带 disabled/priority/weight/packages，模拟详情子集
      credits: { remain: 294.67, used: 55.33, size: 350, percent: 84 },
    },
  };
  const origFetch = sandbox.managementFetch;
  vm.runInContext('managementFetch = async () => ({ ok: true, json: async () => __det })', Object.assign(sandbox, { __det: det }));
  detailPending = vm.runInContext('refreshAccountDetail("idx1")', sandbox).then((ok) => {
    if (!ok) { fail('详情刷新返回 false'); return; }
    const acc = vm.runInContext('accounts.find(a => a.id === "idx1")', sandbox);
    if (!acc || acc.nickname !== '冒烟' || !acc.credits) { fail('详情刷新后账号丢失或被壳覆盖'); return; }
    const checks = [
      ['credits.percent', Number(acc.credits.percent) === 84],
      ['credits.remain', Number(acc.credits.remain) === 294.67],
      ['preserved disabled', acc.disabled === false],
      ['preserved packages array', Array.isArray(acc.credits.packages)],
    ];
    let okAll = true;
    for (const [name, cond] of checks) {
      if (!cond) { fail(`详情刷新 ${name} 不符`); okAll = false; }
    }
    if (okAll) pass('详情刷新解包并保留字段');
  }).catch((e) => fail('详情刷新异常: ' + e.message)).finally(() => { sandbox.managementFetch = origFetch; });
} catch (e) {
  fail('详情刷新检查: ' + e.message);
}

// 6) 模型中心汇总卡片（免费/付费/Pro/活动）读后端 counts，不能恒为 0。
//    hydrateModelCatalog 必须把 realms[*].counts 带进 modelCatalogDemo。
let modelPending = null;
try {
  const payload = { realms: {
    cn: { plan: '体验版', paid: false, counts: { total: 2, free: 1, paid: 1, pro: 1, promo: 1, available_paid: 2, available_free: 1 },
          models: [{ id: 'a', name: 'A', creditsValue: 1.0 }, { id: 'b', name: 'B', creditsValue: 0 }] },
    intl: { models: [], counts: {} }, codearts: { models: [], counts: {} }
  } };
  const origFetch2 = sandbox.managementFetch;
  vm.runInContext('managementFetch = async () => ({ ok: true, status: 200, json: async () => __mp })', Object.assign(sandbox, { __mp: payload }));
  modelPending = vm.runInContext('hydrateModelCatalog()', sandbox).then(() => {
    const counts = vm.runInContext('modelCatalogDemo.cn.counts', sandbox);
    if (!counts || counts.free !== 1 || counts.paid !== 1 || counts.pro !== 1 || counts.promo !== 1) {
      fail('模型中心 counts 未从后端传入: ' + JSON.stringify(counts));
      return;
    }
    const html = els['modelSummary'].innerHTML || '';
    const values = [...html.matchAll(/class="summary-value">(\d+)</g)].map((m) => Number(m[1]));
    const want = [2, 1, 1, 1, 1];
    if (values.length !== want.length || values.some((v, i) => v !== want[i])) {
      fail('模型中心卡片计数不符: ' + JSON.stringify(values) + ' want ' + JSON.stringify(want));
      return;
    }
    pass('模型中心卡片计数来自后端 counts');
  }).catch((e) => fail('模型中心卡片检查异常: ' + e.message)).finally(() => { sandbox.managementFetch = origFetch2; });
} catch (e) {
  fail('模型中心卡片检查: ' + e.message);
}

// 7) 活动中心积分账户「使用率」进度条必须按剩余比例填充（与标签"剩余X%"同向），
//    不能反向用 used_progress_width。
let creditsPending = null;
try {
  const seed2 = JSON.parse(JSON.stringify(seed));
  const a0 = seed2[0];
  a0.ui = Object.assign({}, a0.ui || {}, { remain_percent: 80, used_percent: 20, progress_width: 80, progress_class: "", used_progress_width: 20, used_progress_class: "" });
  a0.credits = Object.assign({}, a0.credits, { remain: 800, used: 200, size: 1000, packages: [] });
  vm.runInContext('accounts.splice(0, accounts.length, ...__seed2)', Object.assign(sandbox, { __seed2: seed2 }));
  vm.runInContext('renderCredits()', sandbox);
  const html = els['creditsBody'].innerHTML || '';
  const m = html.match(/class="mini-bar[^"]*"><i style="width:(\d+)%/);
  if (!m || Number(m[1]) !== 80) {
    fail('积分账户使用率进度条方向错误: ' + JSON.stringify(m && m[1]) + ' (want 80)');
  } else {
    pass('积分账户使用率进度条方向正确');
  }
} catch (e) {
  fail('积分账户使用率进度条检查: ' + e.message);
}

// 8) 积分流水必须随积分轮询（credit_history 字段）刷新进账号对象，不能只在
//    初次 /accounts 加载时写死。
let historyPending = null;
try {
  const payload = { server_date: '2026-12-18', items: [{
    auth_index: 'idx1',
    remain: 700, used: 300, size: 1000, remain_percent: 70, usedPercent: 30,
    updated_at: '2026-12-18 22:00:00', packages: [],
    ui: { remain_percent: 70, used_percent: 30 },
    today_consumed: 300,
    credit_history: [
      { time: '2026-12-18 20:00:00', type: 'snapshot', amount: 0, balance: 1000, used: 0, note: '初始余额' },
      { time: '2026-12-18 22:00:00', type: 'consume', amount: -300, balance: 700, used: 300, note: '积分消耗' }
    ]
  }] };
  const origFetch3 = sandbox.managementFetch;
  vm.runInContext('managementFetch = async () => ({ ok: true, json: async () => __cred })', Object.assign(sandbox, { __cred: payload }));
  // load the credit-poll section (it lives after the hydrateFromManagement cut)
  // into the sandbox so syncAccountCredits can be exercised directly.
  const creditStart = script.indexOf('let creditSyncInFlight = false;');
  const creditEnd = script.indexOf('async function hydrateAutoClaim()');
  if (creditStart < 0 || creditEnd < 0) throw new Error('credit poll section not found');
  vm.runInContext(script.slice(creditStart, creditEnd), sandbox);
  const runHistoryAudit = () => {
    vm.runInContext('managementFetch = async () => ({ ok: true, json: async () => __cred })', Object.assign(sandbox, { __cred: payload }));
    return vm.runInContext('syncAccountCredits()', sandbox).then(() => {
    const acc = vm.runInContext('accounts.find(a => a.id === "idx1")', sandbox);
    const h = (acc && acc.creditHistory) || [];
    if (h.length !== 2 || h[1].type !== 'consume') {
      fail('积分流水未随轮询刷新: ' + JSON.stringify(h));
    } else {
      pass('积分流水随轮询刷新');
    }
    }).catch((e) => fail('积分流水刷新检查异常: ' + e.message)).finally(() => { sandbox.managementFetch = origFetch3; });
  };
  historyPending = { run: runHistoryAudit };
} catch (e) {
  fail('积分流水刷新检查: ' + e.message);
}

// 9) 凭证有效期：detail 缺 token_expires_at 时不得把已有值清零；携带新值时
//    必须更新；积分轮询的 token_expires_at 也要合并进账号对象。
const runExpiryAudit = async () => {
  const origFetch = sandbox.managementFetch;
  try {
    vm.runInContext('accounts.find(a => a.id === "idx1").tokenExpiresAt = 1800000000', sandbox);
    const detMissing = { ok: true, account: { auth_index: 'idx1', name: '冒烟', region: 'intl', provider: 'workbuddy', status: 'active', credits: { remain: 1, used: 1, size: 2 } } };
    vm.runInContext('managementFetch = async () => ({ ok: true, json: async () => __detM })', Object.assign(sandbox, { __detM: detMissing }));
    const ok1 = await vm.runInContext('refreshAccountDetail("idx1")', sandbox);
    let val = vm.runInContext('accounts.find(a => a.id === "idx1").tokenExpiresAt', sandbox);
    if (!ok1 || val !== 1800000000) { fail('详情缺有效期时未保留旧值: ' + val); return; }

    const detFresh = { ok: true, account: { auth_index: 'idx1', name: '冒烟', region: 'intl', provider: 'workbuddy', status: 'active', token_expires_at: 1900000000, credits: { remain: 1, used: 1, size: 2 } } };
    vm.runInContext('managementFetch = async () => ({ ok: true, json: async () => __detF })', Object.assign(sandbox, { __detF: detFresh }));
    await vm.runInContext('refreshAccountDetail("idx1")', sandbox);
    val = vm.runInContext('accounts.find(a => a.id === "idx1").tokenExpiresAt', sandbox);
    if (val !== 1900000000) { fail('详情新有效期未更新: ' + val); return; }

    // 积分轮询携带的新有效期覆盖旧值
    const cred = { server_date: '2026-12-21', items: [{ auth_index: 'idx1', remain: 1, used: 1, size: 2, remain_percent: 50, usedPercent: 50, token_expires_at: 2000000000 }] };
    vm.runInContext('managementFetch = async () => ({ ok: true, json: async () => __credE })', Object.assign(sandbox, { __credE: cred }));
    await vm.runInContext('syncAccountCredits()', sandbox);
    val = vm.runInContext('accounts.find(a => a.id === "idx1").tokenExpiresAt', sandbox);
    if (val !== 2000000000) { fail('积分轮询有效期未更新: ' + val); return; }
    pass('凭证有效期在详情/轮询合并中不丢失');
  } catch (e) {
    fail('凭证有效期回归检查: ' + e.message);
  } finally {
    sandbox.managementFetch = origFetch;
  }
};

// 10) 成长面板按钮门禁与「今日已获取福利积分」口径：
//     猫猫旅行 idle+dailyLimit 必须禁用（今日已完成）、arrived 才可点；
//     已签到账号的 Buddy 加油站签到按钮必须禁用；福利积分只累计今天
//     （CST）grantSource 为福利来源的积分包，不含历史包与付费包。
const runGrowthAudit = async () => {
  try {
    const today = new Date(Date.now() + 8 * 3600 * 1000).toISOString().slice(0, 10);
    const growthSeed = {
      streakDays: 1, makeupCards: 0, lotteryChances: 0, energy: 0,
      buddyQuota: { affordable: 0, cost: 10, maxOpen: 1 },
      taskAvail: { actionable: 0 },
      todayGranted: 109, totalGranted: 209,
      travel: { state: 'idle', dailyLimit: true, canDepart: false, canClaim: false, reward: 0 },
      tiers: [], tasks: [],
    };
    vm.runInContext('accounts[0].checkin.done = true; accounts[0].growth = __g; accounts[0].credits.packages = __p; state.growthAccountId = "idx1"',
      Object.assign(sandbox, { __g: growthSeed, __p: [
        { name: 'today-checkin', size: 100, cycleStart: today + ' 08:00:00', grantSource: 'daily_checkin' },
        { name: 'today-travel', size: 9, cycleStart: today + ' 09:00:00', grantSource: 'growth_travel' },
        { name: 'old-checkin', size: 100, cycleStart: '2026-12-01 08:00:00', grantSource: 'daily_checkin' },
        { name: 'paid', size: 500, cycleStart: today + ' 00:00:00', grantSource: 'purchase' },
      ] }));
    vm.runInContext('syncGrowthBatchButtons(false)', sandbox);
    if (!els['growthTravelBtn'].disabled) fail('猫猫旅行今日已完成时按钮仍可点击');
    if (!els['growthCheckinBtn'].disabled) fail('今日已签到时 Buddy 加油站签到按钮仍可点击');
    vm.runInContext('accounts[0].growth.travel = {state:"arrived",dailyLimit:false,canDepart:false,canClaim:true,reward:8}; syncGrowthBatchButtons(false)', sandbox);
    if (els['growthTravelBtn'].disabled) fail('猫猫旅行待领奖时按钮被禁用');
    const sum = vm.runInContext('welfareCreditFromPackages(accounts[0])', sandbox);
    if (sum !== 109) fail('今日福利积分口径错误: ' + sum + ' (want 109)');
    if (!els['growthTravelBtn'].disabled) pass('成长按钮门禁与今日福利积分口径');
  } catch (e) {
    fail('成长按钮门禁检查: ' + e.message);
  }
};

// 11) 账号列表与宿主凭证管理同步回归：
//     - /accounts 响应慢于轮询周期时，旧的「seq 不再当前就丢弃」逻辑会让列表
//       永远停在旧数据（宿主删掉的账号不消失、新增的账号不出现），而 tab 计数
//       已被 /accounts/credits 的 ui_summary 更新，出现计数与列表不一致；
//     - 删除全部账号后必须清空列表；
//     - 同一时刻只允许一个 /accounts 请求在飞（单飞 + 至多一次强制重跑）。
const runSyncAudit = async () => {
  const syncStart = script.indexOf('async function hydrateFromManagement(');
  const syncEnd = script.indexOf('let tokenSyncInFlight = false;');
  if (syncStart < 0 || syncEnd < 0) { fail('账号同步回归: 找不到同步函数区段'); return; }
  const origSyncFetch = vm.runInContext('managementFetch', sandbox);
  let hostAccounts = [];
  let accountsDelay = 0;
  let accountsInFlight = 0;
  let maxInFlight = 0;
  let accountsFetches = 0;
  const rawAcct = (idx, provider) => ({
    auth_index: idx, auth_id: 'id-' + idx, name: idx + '.json', label: idx,
    provider, region: provider === 'codearts' ? 'codearts' : 'cn',
    disabled: false, status: 'active', nickname: idx, uid_masked: '***',
    credits: { remain: 1, used: 1, size: 2 }, plan: { name: '体验版' }, ui: {}, token_expires_at: 0,
  });
  const mock = async (url) => {
    const u = String(url);
    if (u.includes('/accounts/status')) {
      return { ok: true, json: async () => ({ items: hostAccounts.map((a) => rawAcct(a.idx, a.provider)) }) };
    }
    if (u.includes('/plugins/workbuddy/accounts')) {
      accountsInFlight++; accountsFetches++;
      maxInFlight = Math.max(maxInFlight, accountsInFlight);
      if (accountsDelay > 0) await new Promise((r) => setTimeout(r, accountsDelay));
      accountsInFlight--;
      return { ok: true, json: async () => ({ accounts: hostAccounts.map((a) => rawAcct(a.idx, a.provider)), ui_summary: { account_count: hostAccounts.length } }) };
    }
    return { ok: true, json: async () => ({}) };
  };
  const ids = () => vm.runInContext('accounts.map(a => a.id).join(",")', sandbox);
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  try {
    vm.runInContext(script.slice(syncStart, syncEnd), sandbox);
    vm.runInContext('hydrateAutoClaim = async () => false; renderScheduling = () => {}; renderModels = () => {}; renderAccountDataViews = () => {};', sandbox);
    vm.runInContext('managementFetch = __syncMock', Object.assign(sandbox, { __syncMock: mock }));
    vm.runInContext('accounts.splice(0, accounts.length)', sandbox);

    // a) 初始加载
    hostAccounts = [
      { idx: 'ca1', provider: 'codearts' }, { idx: 'ca2', provider: 'codearts' },
      { idx: 'ca3', provider: 'codearts' }, { idx: 'cn1', provider: 'workbuddy-cn' },
    ];
    await vm.runInContext('hydrateFromManagement(true)', sandbox);
    if (ids() !== 'ca1,ca2,ca3,cn1') { fail('同步回归: 初始列表不符 ' + ids()); return; }

    // b) 宿主删 ca1/ca3、加 ca4；/accounts 25ms 慢于 5ms 轮询
    accountsDelay = 25;
    hostAccounts = [
      { idx: 'ca2', provider: 'codearts' }, { idx: 'cn1', provider: 'workbuddy-cn' },
      { idx: 'ca4', provider: 'codearts' },
    ];
    for (let i = 0; i < 10; i++) {
      await vm.runInContext('syncAccountStatuses()', sandbox);
      await sleep(5);
    }
    await sleep(80);
    await vm.runInContext('hydrateFromManagement(false)', sandbox);
    if (ids() !== 'ca2,cn1,ca4') { fail('同步回归: 慢 /accounts 下列表未同步 -> ' + ids()); return; }
    if (maxInFlight !== 1) { fail('同步回归: /accounts 出现并发请求 maxInFlight=' + maxInFlight); return; }

    // c) 删除全部账号后列表必须清空（空 items 是权威结果）
    accountsDelay = 0;
    hostAccounts = [];
    await vm.runInContext('syncAccountStatuses()', sandbox);
    await sleep(10);
    await vm.runInContext('hydrateFromManagement(false)', sandbox);
    if (ids() !== '') { fail('同步回归: 删除全部账号后列表未清空 -> ' + ids()); return; }
    if (accountsFetches < 3) { fail('同步回归: /accounts 请求次数异常 ' + accountsFetches); return; }
    pass('账号列表与宿主增删同步（单飞、慢响应、清空）');
  } catch (e) {
    fail('账号同步回归检查: ' + e.message);
  } finally {
    vm.runInContext('managementFetch = __syncOrig', Object.assign(sandbox, { __syncOrig: origSyncFetch }));
  }
};

// 12) OAuth 授权成功（手动提交回调路径）：弹窗内必须立即显示成功状态并自动
//     关闭，且不能被慢速的 /accounts 或 /models 刷新阻塞（曾经 toast 已弹出
//     但弹窗仍停在“正在用回调 code 换取凭证...”）。
const runOAuthSuccessAudit = async () => {
  const origFetch = vm.runInContext('managementFetch', sandbox);
  const origHydrate = vm.runInContext('hydrateFromManagement', sandbox);
  const origHydrateModels = vm.runInContext('hydrateModelCatalog', sandbox);
  try {
    sandbox.window.__caOauthState = 'state-1';
    const cbInput = document.getElementById('callbackUrlInput');
    cbInput.value = 'http://127.0.0.1:8788/oauth/callback?code=abc&state=state-1';
    const modalMask = document.getElementById('modalMask');
    modalMask.classList.add('open');
    const loginStatus = document.getElementById('oauthLoginStatus');
    loginStatus.textContent = '正在用回调 code 换取凭证...';
    // 模拟 /accounts 与 /models 刷新长期不返回：弹窗仍须立即给出成功提示并关闭
    vm.runInContext('hydrateFromManagement = () => new Promise(() => {}); hydrateModelCatalog = () => new Promise(() => {});', sandbox);
    vm.runInContext('managementFetch = async () => ({ ok: true, json: async () => ({ status: "success", saved: true }) })', sandbox);
    await vm.runInContext('submitManualCallback("codearts")', sandbox);
    const statusText = loginStatus.textContent;
    if (!String(statusText).includes('登录成功')) { fail('OAuth 成功状态未写入弹窗: ' + statusText); return; }
    if (modalMask.classList.contains('open')) { fail('OAuth 成功后弹窗未自动关闭'); return; }
    pass('OAuth 成功提示并自动关闭（不被慢刷新阻塞）');
  } catch (e) {
    fail('OAuth 成功关闭回归检查: ' + e.message);
  } finally {
    vm.runInContext('managementFetch = __origFetch', Object.assign(sandbox, { __origFetch: origFetch }));
    vm.runInContext('hydrateFromManagement = __origHydrate', Object.assign(sandbox, { __origHydrate: origHydrate }));
    vm.runInContext('hydrateModelCatalog = __origHydrateModels', Object.assign(sandbox, { __origHydrateModels: origHydrateModels }));
  }
};

// 13) OAuth 成功后的列表确认必须带重试：宿主首次 /accounts 可能仍返回旧集合
//     （保存/重载竞态），只拉一次会让新凭证一直不显示，直到用户手动点刷新。
const runOAuthListedAudit = async () => {
  const origHydrate = vm.runInContext('hydrateFromManagement', sandbox);
  const origHydrateModels = vm.runInContext('hydrateModelCatalog', sandbox);
  try {
    // 首次 hydrate 返回旧列表，第 3 次才带上新凭证；断言会持续重试直到出现。
    vm.runInContext(`
      __oauthAudit = { calls: 0 };
      accounts.splice(0, accounts.length, { id: "old1", region: "cn", credits: { remain: 1, used: 0, size: 1, percent: 100, updated: "", packages: [] }, plan: { name: "免费版" }, checkin: { supported: true }, tokenQuota: {}, modelUsage: [], creditHistory: [], autoClaim: { enabled: false, time: "09:00", intervalSeconds: 1, actions: "" }, ui: {} });
      hydrateFromManagement = async () => {
        __oauthAudit.calls += 1;
        if (__oauthAudit.calls >= 3 && !accounts.some((a) => a.id === "new1")) {
          accounts.push({ id: "new1", authId: "workbuddy-cn-new.json", region: "cn", credits: { remain: 1, used: 0, size: 1, percent: 100, updated: "", packages: [] }, plan: { name: "免费版" }, checkin: { supported: true }, tokenQuota: {}, modelUsage: [], creditHistory: [], autoClaim: { enabled: false, time: "09:00", intervalSeconds: 1, actions: "" }, ui: {} });
        }
        return true;
      };
      hydrateModelCatalog = async () => true;
    `, sandbox);
    await vm.runInContext('confirmOAuthAccountListed({ auth_index: "new1", auth_name: "workbuddy-cn-new.json" })', sandbox);
    const calls = vm.runInContext('__oauthAudit.calls', sandbox);
    const listed = vm.runInContext('accounts.some((a) => a.id === "new1")', sandbox);
    if (!listed) { fail('OAuth 列表确认: 重试后新凭证仍未出现'); return; }
    if (calls < 3) { fail('OAuth 列表确认: 未重试（calls=' + calls + '）'); return; }
    // 首次命中时不得额外重试空转。
    vm.runInContext(`
      __oauthAudit.calls = 0;
      accounts.push({ id: "new2", authId: "workbuddy-cn-new2.json", region: "cn", credits: { remain: 1, used: 0, size: 1, percent: 100, updated: "", packages: [] }, plan: { name: "免费版" }, checkin: { supported: true }, tokenQuota: {}, modelUsage: [], creditHistory: [], autoClaim: { enabled: false, time: "09:00", intervalSeconds: 1, actions: "" }, ui: {} });
      hydrateFromManagement = async () => { __oauthAudit.calls += 1; return true; };
    `, sandbox);
    await vm.runInContext('confirmOAuthAccountListed({ auth_index: "new2" })', sandbox);
    const oneCall = vm.runInContext('__oauthAudit.calls', sandbox);
    if (oneCall !== 1) { fail('OAuth 列表确认: 已出现仍重复拉取（calls=' + oneCall + '）'); return; }
    pass('OAuth 成功后新凭证未即时出现会重试拉取');
  } catch (e) {
    fail('OAuth 列表确认回归检查: ' + e.message);
  } finally {
    vm.runInContext('hydrateFromManagement = __origHydrate', Object.assign(sandbox, { __origHydrate: origHydrate }));
    vm.runInContext('hydrateModelCatalog = __origHydrateModels', Object.assign(sandbox, { __origHydrateModels: origHydrateModels }));
  }
};

Promise.all([detailPending, modelPending, creditsPending]).then(() => historyPending && historyPending.run && historyPending.run()).then(() => runExpiryAudit()).then(() => runGrowthAudit()).then(() => runSyncAudit()).then(() => runOAuthSuccessAudit()).then(() => runOAuthListedAudit()).finally(() => {
  console.log(failures === 0 ? '\nALL PASS' : `\n${failures} FAILURE(S)`);
  process.exit(failures === 0 ? 0 : 1);
});
