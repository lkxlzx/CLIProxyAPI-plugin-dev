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

async function runFlowAndActivityAudit() {
  const usage = 'accounts/usage', auto = 'growth/auto-claim', batch = 'growth/batch/status';
  async function fixture(reply) {
    const page = panel((route, url, init) => {
      if (route === 'accounts') return { accounts: [{ ...row(1), credit_history: [{ note: 'unfiltered' }] }] };
      return reply(route, init, url);
    });
    page.run('const notices = []; toast = (...args) => notices.push(args); refreshActivityData = async () => {}');
    await page.run('hydrateFromManagement()');
    await turn();
    page.run('notices.length = 0'); // ignore unrelated startup probes
    return page;
  }
  const setupFlow = `state.accountModalId = 'idx-1'; state.usageFlow = {accountId:'idx-1',range:'7d'};
    document.getElementById('accountModalMask').classList.add('open');
    document.querySelector = () => ({dataset:{amPanel:'credits'}}); amRerenderAccountModal = () => {}`;
  const table = 'amCreditHistoryTable(accounts[0])';
  for (const oldFirst of [true, false]) await check('流水失效合并重查，旧响应' + (oldFirst ? '先回' : '后回'), async () => {
    const old = deferred(), fresh = deferred();
    let reads = 0;
    const { run, count } = await fixture(route => route === usage ? (++reads === 1 ? old : fresh).promise : undefined);
    run(setupFlow);
    const pending = run('hydrateAccountUsage("idx-1", "7d")');
    run('invalidateAccountUsage("idx-1"); invalidateAccountUsage("idx-1")');
    await turn();
    run('hydrateAccountUsage("idx-1", "7d")');
    assert.equal(count(usage), 2);
    const obsolete = { snapshot_id: 'old', items: [{ note: 'prior' }] };
    if (oldFirst) {
      old.resolve(obsolete); await pending;
      assert.ok(run('state.usageFlow.loading && !state.usageFlow.loaded'));
    }
    fresh.resolve({ snapshot_id: 'new', items: [], complete: true }); await turn();
    old.resolve(obsolete); await pending;
    assert.ok(run('state.usageFlow.loaded && !state.usageFlow.stale && state.usageFlow.snapshotId === "new"'));
    assert.doesNotMatch(run(table), /unfiltered|prior/);
    assert.match(run(table), /共 0 条/);
    assert.equal(count(usage), 2);
  });
  await check('切换时间窗后丢弃晚到结果，关闭弹窗不触发重新查询', async () => {
    const slow = deferred();
    const { run, count } = await fixture((route, init, url) => {
      if (route === usage) return url.includes('range=7d') ? slow.promise : {range:'30d', items:[], complete:false, snapshot_id:'month'};
    });
    run(setupFlow);
    const first = run('hydrateAccountUsage("idx-1", "7d")');
    await run('hydrateAccountUsage("idx-1", "30d")');
    slow.resolve({items:[{note:'old-week'}], snapshot_id:'week'}); await first;
    assert.equal(run('state.usageFlow.snapshotId'), 'month');
    assert.match(run(table), /不完整/);
    assert.doesNotMatch(run(table), /old-week|暂无积分流水数据/);
    run('invalidateAccountUsage("idx-1"); closeAccountModal()'); await turn();
    assert.equal(count(usage), 2);
  });
  await check('后台失效、切换窗口、跨日和失败不展示未过滤历史', async () => {
    const slow = deferred();
    let n = 0;
    const { run, count } = await fixture(route => {
      if (route !== usage) return;
      if (++n === 1) return slow.promise;
      if (n === 2) return { snapshot_id: 'today', items: [{ note: 'day-one' }] };
      return { ok: false, error: 'offline' };
    });
    run(setupFlow);
    run('Date.now = () => Date.parse("2026-12-25T15:59:59Z"); hydrateAccountUsage("idx-1", "7d")');
    run('document.hidden = true; invalidateAccountUsage("idx-1")');
    slow.resolve({ snapshot_id: 'old', items: [{ note: 'prior' }] }); await turn();
    assert.equal(count(usage), 1);
    assert.doesNotMatch(run(table), /unfiltered|prior/);
    await run('document.hidden = false; hydrateAccountUsage("idx-1", "today")');
    assert.match(run(table), /day-one/);
    await run('Date.now = () => Date.parse("2026-12-25T16:00:01Z"); hydrateAccountUsage("idx-1", "today")');
    assert.equal(count(usage), 3);
    assert.doesNotMatch(run(table), /day-one|unfiltered/);
    assert.match(run(table), /offline.*data-am-usage-retry/);
    assert.ok(!run('state.usageFlow.snapshotId'));
  });
  await check('流水展示部分福利包、未知消费总数和截断原因；不将过期快照作为部分导出', async () => {
    const { run } = await fixture(route => route === usage ? {
      items: [{ note: 'trusted-row' }], snapshot_id: 'partial', truncated: true, complete: false,
      usage_fetched: 4000, usage_total: null, usage_total_known: false,
      sources: { usage: { ok: true, fetched: 4000, complete: false, error: 'budget' },
        grants: { ok: true, fetched: 1, complete: false, error: 'missing <date>' } }
    } : undefined);
    run(setupFlow);
    await run('hydrateAccountUsage("idx-1", "7d")');
    const text = run(table);
    for (const pattern of [/trusted-row/, /4000/, /总数未知/, /budget/, /福利包.*不完整/, /missing &lt;date&gt;/]) assert.match(text, pattern);
    run(`let prompts = 0; window.confirm = () => { prompts++; return false };
      managementFetch = async (url,init) => url.includes('format=csv') ?
        {status:409, json:async () => ({snapshot_id:'replacement',expected_snapshot_id:'partial'})} : __http(url,init)`);
    await run('exportAccountUsage("idx-1")');
    assert.equal(run('prompts'), 0);
    await turn();
    run(`const exports = []; window.confirm = () => true;
    URL = {createObjectURL:() => 'blob:fixture', revokeObjectURL() {}};
    managementFetch = async url => {
      exports.push(url); return url.includes('allow_partial=1') ? {ok:true, blob:async () => ({})} :
        {status:409, json:async () => ({snapshot_id:'partial',complete:false})};
    }`);
    await run('exportAccountUsage("idx-1")');
    assert.equal(run('exports.length'), 2);
    assert.equal(run('notices.at(-1)[0]'), '已导出');
    assert.equal(run('exports[1] === exports[0] + "&allow_partial=1" && exports[0].includes("snapshot_id=partial")'), true);
  });
  await check('后台批次处理中不报成功，单账号 partial 无 error 仍按部分完成', async () => {
    const finish = deferred();
    let reads = 0;
    const { run } = await fixture(route => {
      if (route === batch) return ++reads === 1 ? {run_state:'running'} : finish.promise;
      if (route === 'growth/tasks/run/status') return {run_id:'single',run_state:'partial',running:false,earned:8};
    });
    const pending = run('pollGrowthBatchStatus("b", "任务")');
    await turn();
    assert.equal(run('notices.length'), 0);
    finish.resolve({run_state:'failed',running:false,error:'job failure',total:2});
    await pending;
    assert.match(run('notices[0].join(" ")'), /job failure/);
    await run('state.growthAccountId="idx-1"; pollGrowthRunStatus("idx-1", "single")');
    assert.match(run('notices[1].join(" ")'), /部分完成.*8/);
  });
  await check('同索引替换账号后，挂起的自动领取不回写也不提示', async () => {
    const gate = deferred();
    let polling = false;
    const { run } = await fixture((route, init) => {
      if (route !== auto) return;
      if (init.method === 'POST') { polling = true; return {run_triggered:true,run_id:'r'}; }
      if (polling) { polling = false; return gate.promise; }
    });
    await run('saveAutoClaim(accounts[0], {run_now:true})'); await turn();
    run(`commitAccountSnapshot({accounts:[${JSON.stringify({...row(1),identity_version:'replacement'})}]},accountSync.epoch)`);
    assert.equal(run('accounts[0].identityVersion'), 'replacement');
    gate.resolve({items:[{auth_index:'idx-1',run_id:'r',run_state:'failed',last_result:'obsolete'}]}); await turn();
    assert.equal(run('notices.length'), 0);
    assert.notEqual(run('accounts[0].autoClaim.last'), 'obsolete');
  });
  await check('批量状态区分查询成功、失败、跳过、部分、完成和未知', async () => {
    let result;
    const { run } = await fixture(route => route === batch ? result : undefined);
    for (const [status, ok_count, failed, skipped, expected] of [
      ['failed',0,2,0,/失败/], ['succeeded',0,2,0,/失败/], ['failed',0,0,0,/失败/], ['skipped',0,0,2,/跳过/],
      ['partial',1,1,0,/部分完成/], ['succeeded',1,0,1,/完成.*跳过/], ['unknown',0,0,0,/未知/]
    ]) {
      result = { ok: true, found: true, running: false, run_state: status, ok_count, failed, skipped, total: ok_count + failed + skipped };
      await run('notices.length = 0; pollGrowthBatchStatus("b", "任务", "")');
      const msg = run('notices[0].join(" ")');
      assert.match(msg, expected);
      if (!ok_count && status !== 'partial') assert.doesNotMatch(msg, /批量完成/);
    }
  });
  for (const [terminal, expected] of [['failed',/失败/], ['succeeded',/完成/], ['partial',/部分/], ['unknown',/未确认|未知/]]) {
    await check('首次自动领取按运行编号等待终态 ' + terminal, async () => {
      const gate = deferred();
      const first = { auth_index: 'idx-1', configured: true, last_result: '', last_run_at: '' };
      let started = false, reads = 0;
      const { run } = await fixture((route, init) => {
        if (route !== auto) return;
        if (init.method === 'POST') { started = true; return { run_triggered: true, run_id: 'new', item: { ...first, run_id: 'new', run_state: 'running' } }; }
        if (!started) return {items:[first]};
        if (++reads === 1) return {items:[{...first, run_id:'new', run_state:'running'}]};
        if (reads === 2) return {items:[{...first, run_id:'old', run_state:'succeeded', last_result:'prior'}]};
        if (reads === 3) return {items:[{...first, run_state:'succeeded', last_result:'unbound'}]};
        return gate.promise;
      });
      await run('saveAutoClaim(accounts[0], {run_now:true})'); await turn();
      assert.equal(reads, 4);
      assert.equal(run('notices.length'), 0);
      gate.resolve({items:[{...first, run_id:'new', run_state:terminal, last_result:'final'}]}); await turn();
      assert.match(run('notices[0].join(" ")'), expected);
      assert.equal(run('notices.length'), 1);
    });
  }
  await check('自动领取完成后迟到的计划读取不覆盖结果', async () => {
    let started = false, reads = 0;
    const terminal = deferred(), stale = deferred();
    const { run } = await fixture((route, init) => {
      if (route !== auto) return;
      if (init.method === 'POST') { started = true; return {run_triggered:true,run_id:'r'}; }
      if (started) return ++reads === 1 ? terminal.promise : stale.promise;
    });
    await run('saveAutoClaim(accounts[0], {run_now:true})'); await turn();
    const schedule = run('hydrateAutoClaim()');
    const item = {auth_index:'idx-1', run_id:'r', configured:true};
    terminal.resolve({items:[{...item, run_state:'succeeded', last_result:'done'}]}); await turn();
    stale.resolve({items:[{...item, run_state:'running', last_result:''}]}); await schedule;
    assert.equal(run('accounts[0].autoClaim.last'), 'done');
  });
  await check('旧协议空结果不等于占位，超时不宣称完成', async () => {
    let started = false, reads = 0;
    const { run } = await fixture((route, init) => {
      if (route !== auto) return;
      if (init.method === 'POST') { started = true; return { run_triggered:true }; }
      if (started) reads++;
      return {items:[{auth_index:'idx-1', configured:true, last_result:'', last_run_at:''}]};
    });
    await run('saveAutoClaim(accounts[0], {run_now:true})'); await turn();
    assert.equal(reads, 60);
    assert.match(run('notices[0].join(" ")'), /未确认|未知|超时/);
  });
}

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
    const detMissing = { ok: true, account: { auth_index: 'idx1', name: '冒烟', region: 'cn', provider: 'workbuddy-cn', status: 'active', credits: { remain: 1, used: 1, size: 2 } } };
    vm.runInContext('managementFetch = async () => ({ ok: true, json: async () => __detM })', Object.assign(sandbox, { __detM: detMissing }));
    const ok1 = await vm.runInContext('refreshAccountDetail("idx1")', sandbox);
    let val = vm.runInContext('accounts.find(a => a.id === "idx1").tokenExpiresAt', sandbox);
    if (!ok1 || val !== 1800000000) { fail('详情缺有效期时未保留旧值: ' + val); return; }

    const detFresh = { ok: true, account: { auth_index: 'idx1', name: '冒烟', region: 'cn', provider: 'workbuddy-cn', status: 'active', token_expires_at: 1900000000, credits: { remain: 1, used: 1, size: 2 } } };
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

// 12) Isolate the real page from earlier tests' renderer stubs. Only the HTTP,
// DOM and timer boundaries are simulated; no test writes into accounts.
const assert = require('node:assert/strict');
const turn = () => new Promise(resolve => setImmediate(resolve));
function deferred() {
  let resolve;
  const promise = new Promise(r => { resolve = r; });
  return { promise, resolve };
}
function panel(handler) {
  const nodes = new Map(), calls = [];
  // Keep both button listeners and the document's delegated card actions.
  const clicks = new Map(), inputs = new Map();
  function clickable(node) {
    const listeners = [];
    clicks.set(node, listeners);
    inputs.set(node, []);
    node.addEventListener = (type, fn) => {
      if (type === 'click') listeners.push(fn);
      if (type === 'input') inputs.get(node).push(fn);
    };
    return node;
  }
  const el = id => {
    if (!nodes.has(id)) nodes.set(id, clickable(mkEl()));
    return nodes.get(id);
  };
  const doc = clickable({ ...document, getElementById: el });
  const click = target => Promise.all([target, doc].flatMap(currentTarget =>
    (clicks.get(currentTarget) || []).map(fn => fn({ target, currentTarget }))));
  const ctx = vm.createContext({ ...sandbox, URL, Date: class extends Date {}, window: { ...window },
    document: doc,
    __http: async (url, init) => {
      const route = url.split('/plugins/')[1].split('/').slice(1).join('/').split('?')[0];
      calls.push({ route, url, init });
      const data = await handler(route, url, init);
      return { ok: true, json: async () => data || {} };
    }
  });
  const run = text => vm.runInContext(text, ctx);
  run(script.slice(0, script.indexOf('const previewParams =')));
  run('managementFetch = __http');
  const input = target => Promise.all(inputs.get(target).map(fn => fn({target})));
  return { run, el, calls, click, input, count: route => calls.filter(c => c.route === route).length };
}
const row = (n, region = 'cn') => ({ auth_index: 'idx-' + n, row_key: 'row-' + n,
  auth_id: n + '.json', name: n + '.json', nickname: '账号-' + n, status: 'active', disabled: false,
  region, provider: region === 'cn' ? 'workbuddy-cn' : region === 'intl' ? 'workbuddy' : 'codearts' });
const version = (revision, instance_id = 'runtime-a') => ({ revision, instance_id });
const saved = (account, revision) => ({ ...version(revision), account, saved: true, status: 'success' });
async function runOAuthSuccessAudit() {
  for (const manual of [false, true]) {
    const gate = deferred(), old = Array.from({ length: 30 }, (_, i) => row(i + 1));
    const added = row(31, manual ? 'codearts' : 'intl');
    let slow = false;
    const { run, el, count } = panel(async route => {
      if (route === 'oauth/poll') return saved(added, 108);
      if (slow) await gate.promise;
      if (route === 'accounts') return { ...version(105), accounts: old, ui_summary: { account_count: 30 } };
      if (route === 'accounts/status') return { ...version(105), items: old };
      if (route === 'accounts/credits') return { items: [], ui_summary: { account_count: 30 } };
      if (route === 'accounts/changes') return { ...version(105), changes: [] };
    });
    try {
      run('state.sort = "default"; hydrateFromManagement()');
      await turn();
      assert.equal(run('accounts.length'), 30);
      slow = true;
      const pending = run('Promise.all([hydrateFromManagement(),syncAccountStatuses(),syncAccountCredits(),hydrateAutoClaim(),hydrateModelCatalog()])');
      await turn();
      for (const route of ['accounts','accounts/status','accounts/credits','growth/auto-claim','models']) assert.ok(count(route), route);
      const before = count('accounts');
      const mask = el('modalMask').classList;
      mask.add('open');
      const remove = mask.remove.bind(mask);
      let atClose;
      mask.remove = name => {
        if (name === 'open') atClose = [run('accounts.length'), ...['sumAccounts','realmCountAll','accountsTabCount',manual ? 'sumCa' : 'sumIntl'].map(id => Number(el(id).textContent)),
          ...['accountGrid','accountTableBody'].map(id => el(id).innerHTML.includes('账号-31'))];
        remove(name);
      };
      el('callbackUrlInput').value = 'demo-code';
      run('window.__caOauthState = "demo-state"');
      const login = run(manual ? 'submitManualCallback("codearts")' : 'pollOAuthState("demo-state",oauthPollToken,"intl")');
      await turn();
      assert.equal(count('oauth/poll'), 1);
      assert.deepEqual(atClose, [31,31,31,31,1,true,true], '关闭时实际状态 ' + JSON.stringify(atClose));
      assert.match(el('oauthLoginStatus').textContent, /账号已加入/);
      assert.equal(run('state.page'), 4);
      assert.equal(count('accounts'), before);
      gate.resolve();
      await Promise.all([pending, login]);
      await turn();
      assert.equal(run('accounts.length'), 31);
      assert.equal(Number(el('sumAccounts').textContent), 31);
      assert.equal(count('accounts'), before);
      pass('OAuth ' + (manual ? '手动' : '自动') + ' 30→31：慢请求未释放时已渲染，旧响应不回退');
    } catch (e) { fail('OAuth ' + (manual ? '手动' : '自动') + ' 30→31: ' + e.message); }
    finally { gate.resolve(); }
  }
}

// 13) Old servers have no receipt row. Exercise real reconciliation and retries.
async function runOAuthListedAudit() {
  let reads = 0;
  const { run } = panel(route => {
    if (route === 'accounts/status') return { items: [row(1)] };
    if (route === 'accounts') return { accounts: ++reads < 3 ? [row(1)] : [row(1), row(2)] };
  });
  try {
    await run('confirmOAuthAccountListed({auth_index:"idx-2"})');
    assert.equal(reads, 3);
    assert.equal(run('accounts.length'), 2);
    await run('confirmOAuthAccountListed({auth_index:"idx-2"})');
    assert.equal(reads, 4);
    pass('旧后端 OAuth 有界重试，命中后停止');
  } catch (e) { fail('OAuth 兼容确认: ' + e.message); }
}

const upsert = (revision, account) => ({ revision, op: 'upsert', account });
const remove = (revision, n) => ({ revision, op: 'remove', row_key: 'row-' + n, auth_index: 'idx-' + n, auth_id: n + '.json' });
const pendingRow = n => ({ ...row(n), auth_index: '', credential_state: 'pending_index' });
function freshDetailRead(call, id) {
  if (call.route !== 'accounts/detail' || (call.init?.method || 'GET') !== 'GET') return false;
  const query = new URLSearchParams(call.url.split('?')[1]);
  return query.get('auth_index') === id && query.get('fresh') === '1';
}
async function check(name, test) {
  try { await test(); pass(name); }
  catch (e) { fail(name + ': ' + e.stack); }
}
async function runIdentityAudit() {
  const rich = { ...row(1), identity_version:'first', credits:{ remain:97, packages:[{size:100}] },
    note:'former', proxy_url:'http://old.invalid', plan:{name:'Pro'}, uid_masked:'a…z' };
  for (const path of ['delta','receipt','full','fast','restart','cache']) {
    await check('同索引同脱敏 UID 换号不继承资料：' + path, async () => {
      const gate = deferred();
      const { run } = panel(async route => {
        if (route === 'accounts/detail') { await gate.promise; return { account:rich }; }
      });
      run(`commitAccountSnapshot(${JSON.stringify({...version(1), accounts:[rich]})}, 0)`);
      assert.equal(run('accounts[0].credits.remain'), 97);
      if (path === 'cache') {
        run(`localStorage = {setItem(k,v){this.raw=v},getItem(){return this.raw}};
          saveAccountCache();accounts.splice(0);accountSync.instance='';accountSync.cursor=null`);
        assert.equal(run('restoreAccountCache()'),true);
      }
      run(`state.accountModalId='idx-1';state.usageFlow={accountId:'idx-1',items:['former']};
           accounts[0].growth={old:true};state.creditExpanded['idx-1']=true`);
      const slow = run('refreshAccountDetail("idx-1")');
      const next = {...row(1), uid_masked:'a…z', identity_version:path === 'restart' ? 'first' : 'second'};
      if (path === 'delta') run(`applyAccountChanges(${JSON.stringify({...version(2), changes:[upsert(2,next)]})},1)`);
      else if (path === 'receipt') run(`applyAccountReceipts([${JSON.stringify(saved(next,2))}])`);
      else {
        const snap = {...version(2, path === 'restart' ? 'runtime-b' : 'runtime-a'), [path === 'fast' ? 'items':'accounts']:[next]};
        assert.equal(run(`commitAccountSnapshot(${JSON.stringify(snap)},accountSync.epoch,${path === 'fast'})`),true);
      }
      gate.resolve(); await slow; await turn();
      assert.equal(run('accounts.length'),1);
      assert.equal(run('accounts[0].creditsPending && accounts[0].planPending'),true);
      assert.equal(run('!!(accounts[0].note || accounts[0].proxy || accounts[0].growth || state.accountModalId || state.usageFlow.accountId || state.creditExpanded["idx-1"])'),false);
    });
  }
  await check('同身份缺失积分包保留、明确空数组清除', async () => {
    const { run } = panel(() => ({}));
    run(`commitAccountSnapshot(${JSON.stringify({...version(1),accounts:[rich]})},0)`);
    const update = credits => run(`applyAccountDetail(${JSON.stringify({...row(1),identity_version:'first',credits})})`);
    update({remain:0});
    assert.equal(run('accounts[0].credits.packages.length'),1);
    update({remain:0,packages:[]});
    assert.equal(run('accounts[0].credits.packages.length'),0);
  });
  await check('状态同版本更新、缺失保留、显式零值和空串清除', async () => {
    let patch = {success:7,failed:2,note:'new',domain:'demo',proxy_url:'http://new.invalid',last_message:'busy',last_status:'error'};
    const { run } = panel(route => route === 'accounts/status' ? {...version(1),items:[{...row(1),identity_version:'first',...patch}]} : {});
    run(`commitAccountSnapshot(${JSON.stringify({...version(1),accounts:[{...rich, unavailable:true, status_message:'host'}]})},0)`);
    assert.equal(await run('refreshStatusOnly()'),true);
    assert.equal(run('const a = accounts[0];[a.success,a.failed,a.proxy,a.note,a.domain,a.lastMessage,a.latestRequestStatus,a.unavailable,a.statusMessage].join()'),'7,2,http://new.invalid,new,demo,busy,error,true,host');
    patch = {success:0,failed:0,note:'',proxy_url:'',unavailable:false,status_message:''};
    assert.equal(await run('refreshStatusOnly()'),true);
    assert.equal(run('[a.success,a.failed,a.proxy,a.note,a.unavailable,a.statusMessage].join()'),'0,0,,,false,');
  });
  await check('更高版本的状态必须在增量成功提交后确认', async () => {
    const gate = deferred();
    const { run } = panel(async route => {
      if (route === 'accounts/status') return {...version(2),items:[row(1),{...row(2), success:8}]};
      if (route === 'accounts/changes') { await gate.promise; return {...version(2),changes:[upsert(2,row(2))]}; }
    });
    run(`commitAccountSnapshot(${JSON.stringify({...version(1),accounts:[row(1)]})},0)`);
    let done = false;
    const wait = run('refreshStatusOnly()').then(ok => { done=true; return ok; });
    await turn(); assert.equal(done,false); gate.resolve();
    assert.equal(await wait,true);
    assert.equal(run('accounts[1].success'),8);
  });
}

async function runReceiptAudit() {
  await runIdentityAudit();
  await check('跨版本回执、筛选定位、只读详情、正式索引接管和有序删除', async () => {
    let changes = [], revision = 105;
    const { run, el, count, calls } = panel(route => {
      if (route === 'accounts/status') return { ...version(105), items: [] };
      if (route === 'accounts') return { ...version(105), accounts: [row(1)] };
      if (route === 'oauth/poll') return saved(pendingRow(4), 108);
      if (route === 'accounts/changes') return { ...version(revision), changes };
    });
    await run('hydrateFromManagement()');
    await run('state.search = "unmatched"; state.realm = "intl"; state.sort = "name"; pollOAuthState("s",oauthPollToken,"cn")');
    assert.equal(run('accountSync.cursor'), 105);
    assert.equal(run('state.search'), 'unmatched');
    assert.equal(run('state.realm'), 'intl');
    assert.equal(el('locateAccountBtn').hidden, false);
    assert.match(el('locateAccountBtn').textContent, /CN/);
    assert.match(el('accountListSub').textContent, /0 个/);
    run('locateAccount()');
    assert.equal(run('state.sort'), 'name');
    assert.match(el('accountGrid').innerHTML, /account-highlight/);
    const table = el('accountTableBody').innerHTML.split('data-id="row-4"')[1].split('</tr>')[0];
    assert.match(table, /等待正式索引/);
    assert.doesNotMatch(table, /data-toggle-account|免费版|0[.]00|data-product-switch/);
    assert.doesNotMatch(el('accountGrid').innerHTML, /今日未签到/);
    const before = calls.length;
    await run('openAccountModal("row-4"); state.creditExpanded["row-4"] = true; Promise.all([refreshAccountDetail("row-4"),doTestAccount("row-4"),hydrateAccountUsage("row-4"),hydrateGrowthFor("row-4")])');
    assert.equal(calls.length, before);
    assert.match(el('accountModalBody').innerHTML, /4[.]json/);
    assert.doesNotMatch(el('accountModalBody').innerHTML, /data-am-quota-save/);
    changes = [upsert(106,row(2)),upsert(107,row(3)),upsert(108,pendingRow(4)),upsert(109,row(4))];
    revision = 109;
    await run('syncAccountChanges()');
    assert.match(calls.find(c => c.route === 'accounts/changes').url, /since=105&instance_id=runtime-a/);
    assert.equal(run('accounts.map(a=>a.id).sort().join()'), 'idx-1,idx-2,idx-3,idx-4');
    assert.equal(run('state.accountModalId'), 'idx-4');
    assert.equal(run('state.creditExpanded["idx-4"]'), true);
    assert.match(el('accountModalBody').innerHTML, /data-am-quota-save/);
    assert.ok(calls.some(c => freshDetailRead(c, 'idx-4')));
    changes = [remove(110,4), remove(111,2), upsert(112,row(2))];
    revision = 112;
    await run('syncAccountChanges()');
    assert.equal(run('state.accountModalId'), '');
    assert.equal(el('accountModalMask').classList.contains('open'), false);
    await run('pollOAuthState("old",oauthPollToken,"cn")');
    assert.equal(run('accounts.length'), 3);
    assert.equal(run('accountSync.cursor'), 112);
    assert.equal(count('accounts'), 1);
  });

  await check('导入批量回执、按唯一文件接管、跨 Provider 不合并', async () => {
    const { run, count, el } = panel(route => {
      if (route === 'accounts') return { ...version(1), accounts: [] };
      if (route === 'import') return { imported: 3, receipts: [saved(pendingRow(1), 2), saved(row(2), 3),
        saved({ ...row(3,'intl'), name: '1.json', auth_id: '1.json' }, 4)] };
      if (route === 'accounts/changes') return { ...version(5), changes: [upsert(2,pendingRow(1)),upsert(3,row(2)),
        upsert(4,{ ...row(3,'intl'), name: '1.json', auth_id: '1.json' }),upsert(5,{ ...row(1), row_key: 'official' })] };
    });
    await run('hydrateFromManagement()');
    await run('importAccountsRaw("[]")');
    assert.equal(Number(el('sumAccounts').textContent), 3);
    await run('syncAccountChanges()');
    assert.equal(run('accounts.map(a=>a.id).sort().join()'), 'idx-1,idx-2,idx-3');
    assert.equal(count('accounts'), 1);
  });
}

async function runCreditRefreshAudit() {
  const account = row(1, 'intl');
  const zero = { remain: 0, used: 0, size: 0, updated_at: '2026-12-27T10:20:00', packages: [] };
  const fresh = { ok: true, credits_refreshed: true, account: { ...account, credits: zero } };
  const detail = 'accounts/detail';
  await check('国际版新账号先入列，后台立即取积分，零余额也结束加载', async () => {
    const gate = deferred();
    const { run, calls, el } = panel(route => {
      if (route === 'accounts') return { ...version(1), accounts: [] };
      if (route === 'import') return { imported: 1, receipts: [saved(account, 2)] };
      if (route === detail) return gate.promise;
    });
    await run('hydrateFromManagement()');
    const importing = run('importAccountsRaw("[]")');
    await turn();
    assert.match(el('accountTableBody').innerHTML, /账号-1/);
    assert.equal(run('accounts[0].creditsPending'), true);
    assert.ok(calls.some(c => freshDetailRead(c, account.auth_index)));
    gate.resolve(fresh);
    await importing; await turn();
    assert.equal(run('accounts[0].creditsPending'), false);
    assert.match(run('amCreditSummaryCard(accounts[0])'), /0[.]00<small>积分/);
  });
  for (const modal of [true, false]) await check((modal ? '详情弹窗' : '账号卡片') + '刷新仅在本次获取到积分时提示成功', async () => {
    const prior = { ...account, credits: { remain: 52, used: 3, size: 55, packages: [{ size: 55 }] } };
    let reply;
    const { run, el, calls, click } = panel(route => {
      if (route === 'accounts') return { ...version(1), accounts: [prior] };
      if (route === detail) return reply;
    });
    await run('hydrateFromManagement()'); await turn();
    run('const notices = []; toast = (...args) => notices.push(args)');
    const button = modal ? el('accountModalRefreshBtn') : mkEl();
    if (modal) run('openAccountModal("idx-1")');
    else {
      button.dataset = { action: 'refresh', id: 'idx-1' };
      button.closest = selector => selector === '[data-action]' ? button : null;
    }
    const stale = { ...account, credits: { remain: 11, used: 44, size: 55, packages: [] } };
    const failures = [
      { ok: true, credits_refreshed: true, account },
      { ok: true, account: stale },
      { ok: true, credits_refreshed: false, account: stale },
      { ok: false, error: 'offline' }
    ];
    for (reply of failures) {
      run('notices.length = 0');
      await click(button); await turn();
      assert.equal(run('notices.length'), 1);
      assert.equal(run('notices[0][2]'), 'err');
      assert.equal(run('accounts[0].credits.remain'), 52);
      assert.equal(run('accounts[0].credits.packages.length'), 1);
      assert.equal(button.disabled, false);
    }
    const gate = deferred();
    reply = gate.promise;
    const pending = click(button);
    if (modal) run('closeAccountModal()');
    gate.resolve(fresh);
    await pending; await turn();
    const reads = calls.filter(c => c.route === detail);
    assert.equal(reads.length, failures.length + 1);
    assert.ok(reads.every(c => freshDetailRead(c, account.auth_index)));
    assert.equal(run('notices.at(-1)[0]'), '已刷新');
    assert.equal(run('accounts[0].credits.remain'), 0);
    assert.equal(run('accounts[0].credits.packages.length'), 0);
    assert.equal(el('accountModalMask').classList.contains('open'), false);
  });
  await check('未取得积分时提示重试，轮询恢复后同步零余额与弹窗更新时间', async () => {
    let result = { ...account, credits_unavailable: true };
    const { run, el } = panel(route => {
      if (route === 'accounts') return { ...version(1), accounts: [account] };
      if (route === 'accounts/credits') return { ...version(1), items: [result] };
    });
    await run('hydrateFromManagement()');
    run('openAccountModal("idx-1")');
    await run('syncAccountCredits()');
    assert.match(run('amCreditSummaryCard(accounts[0])'), /自动重试/);
    result = { ...account, ...zero };
    await run('syncAccountCredits()');
    assert.equal(run('accounts[0].creditsPending'), false);
    assert.equal(run('accounts[0].credits.updated'), '12-27 10:20');
    assert.match(el('accountModalRefresh').innerHTML, /最近刷新 12-27 10:20/);
    assert.match(el('accountModalFootStatus').innerHTML, /上次刷新 12-27 10:20/);
  });
  await check('较早发出的积分轮询不会覆盖手动刷新，后续轮询仍可更新', async () => {
    const gate = deferred();
    let result = gate.promise;
    const { run } = panel(route => {
      if (route === 'accounts') return { ...version(1), accounts: [account] };
      if (route === 'accounts/credits') return result;
      if (route === detail) return fresh;
    });
    await run('hydrateFromManagement()');
    const poll = run('syncAccountCredits()');
    assert.equal(await run('refreshAccountDetail("idx-1", true)'), true);
    gate.resolve({ ...version(1), items: [{ ...account, remain: 42 }] });
    await poll;
    assert.equal(run('accounts[0].credits.remain'), 0);
    result = { ...version(1), items: [{ ...account, remain: 25 }] };
    await run('syncAccountCredits()');
    assert.equal(run('accounts[0].credits.remain'), 25);
  });
  await check('批量刷新跳过禁用及待分配索引的账号，正确报告部分失败', async () => {
    const { run, el, click, calls } = panel((route, url) => {
      if (route === 'accounts') return { ...version(1), accounts: [account, row(2), { ...row(3), disabled: true }, pendingRow(4)] };
      if (route === detail) return url.includes('idx-1') ? fresh : { ok: false, error: 'offline' };
    });
    await run('hydrateFromManagement()');
    run('const notices = []; toast = (...args) => notices.push(args)');
    await click(el('creditsRefreshBtn'));
    const reads = calls.filter(c => c.route === detail);
    assert.equal(reads.length, 2);
    assert.ok(reads.some(c => freshDetailRead(c, 'idx-1')) && reads.some(c => freshDetailRead(c, 'idx-2')));
    assert.equal(run('notices.at(-1)[0]'), '积分刷新部分完成');
    assert.equal(run('notices.at(-1)[2]'), 'err');
    assert.equal(run('accounts.find(a => a.id === "idx-2").creditsUnavailable'), true);
  });
}

async function runSchedulingAudit() {
  const candidate = (n, priority, weight, requests) => ({ ...row(n), priority, weight,
    ui: { effective_status: 'active', scheduling_eligible: true, priority, weight, requests } });
  await check('调度推荐只看可用账号的优先级和权重，不随排序、翻页或过期汇总改变', async () => {
    const entries = [candidate(1, 30, 63, 99), candidate(2, 80, 1, 20), candidate(3, 80, 9, 1),
      { ...candidate(4, 100, 9, 1), disabled: true }, { ...candidate(5, 100, 9, 1), ...pendingRow(5) },
      { ...candidate(6, 100, 9, 1), unavailable: true }, candidate(7, 100, 9, 1),
      candidate(8, 100, 9, 1), candidate(9, 100, 9, 1)];
    entries[6].ui.floor_triggered = true;
    entries[7].ui.scheduling_eligible = false;
    entries[8].ui.effective_status = 'pending';
    const { run, el } = panel(route => route === 'accounts' ? { ...version(1), accounts: entries,
      ui_summary: { sched_active: 99, sched_requests: 999 } } : {});
    await run('hydrateFromManagement()');
    run('state.schedSortKey="requests"; state.schedSortDir="desc"; state.schedPageSize=1; renderScheduling()');
    assert.match(el('schedTableBody').innerHTML, /账号-1/);
    const cards = () => [...el('schedSummary').innerHTML.matchAll(/class="summary-value"[^>]*>([^<]*)</g)].map(m => m[1]);
    assert.deepEqual(cards().slice(0, 3), ['账号-3', '3', '124']);
    run('state.schedSortKey="priority"; state.schedSortDir="asc"; state.schedPage=2; renderScheduling()');
    assert.equal(cards()[0], '账号-3');
    run('state.schedPageSize=20; renderScheduling()');
    assert.match(el('schedTableBody').innerHTML, /已触底/);
    assert.doesNotMatch(el('schedTableBody').innerHTML, /账号-[45]/);
  });
  await check('调度资格跟随积分触底、状态轮询及解除保护实时更新', async () => {
    const account = candidate(1, 80, 1, 2);
    let floor = 10, balance = { remain: 10, size: 100 };
    const { run, el } = panel(route => {
      if (route === 'accounts') return { ...version(1), accounts: [account] };
      if (route === 'accounts/status') return { ...version(1), items: [account] };
      const triggered = floor > 0 && balance.remain <= floor;
      if (route === 'accounts/credits') return { ...version(1), items: [{ auth_index: account.auth_index,
        credits_floor: floor, ...balance, ui: { floor_active: !!floor, floor_triggered: triggered, scheduling_eligible: !triggered } }] };
    });
    await run('state.tab="sched"; hydrateFromManagement()');
    await run('syncAccountCredits()');
    assert.equal(run('accounts[0].creditsFloor'), 10);
    assert.match(el('schedSummary').innerHTML, /暂无可用账号/);
    assert.equal(await run('refreshStatusOnly()'), true);
    assert.equal(run('accounts[0].ui.scheduling_eligible'), false);
    assert.equal(run('accounts[0].ui.floor_triggered'), true);
    balance = {};
    await run('syncAccountCredits()');
    assert.equal(run('accounts[0].ui.scheduling_eligible'), false, '缓存缺失不等于解除保护');
    balance = { remain: 11, size: 100 };
    await run('syncAccountCredits()');
    assert.equal(run('accounts[0].ui.scheduling_eligible'), true);
    assert.match(el('schedSummary').innerHTML, /账号-1/);
    floor = 0;
    await run('syncAccountCredits()');
    assert.equal(run('accounts[0].creditsFloor'), 0);
    assert.equal(run('accounts[0].ui.scheduling_eligible'), true);
    assert.match(el('schedSummary').innerHTML, /账号-1/);
  });
}

async function runStaleAudit() {
  await check('重登保留富字段并拒绝旧详情、状态、积分和快照', async () => {
    const gate = deferred();
    const rich = { ...row(1), credits: { remain: 73, packages: [{name:'套餐'}] }, plan:{ name:'Pro',paid:true },
      token_expires_at: 1900000000, priority: 8, note:'备注', credits_floor:5, proxy_url:'demo', ui:{ remain_percent:73 } };
    let slow = false, details = 0;
    const { run, el } = panel(async route => {
      if (route === 'oauth/poll') return saved({ ...row(1), nickname:'重新登录' }, 8);
      if (route === 'accounts/detail' && ++details > 1) return {};
      if (slow) await gate.promise;
      if (route === 'accounts') return { ...version(5), accounts:[rich] };
      if (route === 'accounts/detail') return { account:{ ...row(1), credits:{ remain:0 } } };
      if (route === 'accounts/status') return { ...version(5), items:[{...row(1),disabled:true}] };
      if (route === 'accounts/credits') return { items:[{ auth_index:'idx-1',remain:0 }], ui_summary:{account_count:99,cn_count:99} };
    });
    await run('hydrateFromManagement()');
    slow = true;
    const pending = run('Promise.all([refreshAccountDetail("idx-1"),syncAccountStatuses(),syncAccountCredits(),hydrateFromManagement()])');
    await run('pollOAuthState("demo",oauthPollToken,"cn")');
    gate.resolve();
    await pending;
    await run('hydrateFromManagement()'); // even a later request can read a stale snapshot
    const a = run('accounts[0]');
    assert.equal(a.nickname,'重新登录');
    assert.equal(a.disabled,false);
    assert.equal(a.credits.remain,73);
    assert.equal(a.credits.packages.length,1);
    assert.equal(a.ui.remain_percent,73);
    assert.equal(a.tokenExpiresAt,1900000000);
    assert.equal(a.creditsFloor,5);
    assert.equal(a.note,'备注');
    assert.equal(a.proxy,'demo');
    assert.equal(a.priority,8);
    assert.equal(a.plan.paid,true);
    await run('syncAccountCredits()');
    assert.equal(Number(el('sumAccounts').textContent),1);
    assert.equal(Number(el('sumCn').textContent),1);
  });

  await check('状态快照空索引不向业务接口发送文件名，pending_verify 正式索引可操作', async () => {
    const gate = deferred();
    const base = { ...pendingRow(1), row_key:'1.json' };
    const formal = { ...base, auth_index:'idx-1', credential_state:'pending_verify' };
    const { run, calls, el } = panel(async route => {
      if (route === 'accounts/status') return { ...version(10), items:[base] };
      if (route === 'accounts') { await gate.promise; return { ...version(10), accounts:[base] }; }
      if (route === 'accounts/changes') return { ...version(11), changes:[upsert(11,formal)] };
    });
    const loading = run('hydrateFromManagement()');
    await turn();
    assert.equal(run('accounts[0].pendingIndex'),true);
    await run('syncAccountStatuses()');
    await run(`openAccountModal("1.json"); Promise.all([refreshAccountDetail("1.json"),doCheckin("1.json"),
      doTestAccount("1.json"),doRenewAccount("1.json"),switchProduct("1.json","ide"),hydrateAccountUsage("1.json"),
      exportAccountUsage("1.json"),hydrateGrowthFor("1.json"),pollGrowthRunStatus("1.json","demo")])`);
    assert.equal(calls.some(c => c.url.includes('1.json') || String(c.init?.body).includes('1.json')),false);
    await run('syncAccountChanges()');
    gate.resolve();
    await loading;
    assert.equal(run('accounts.length'),1);
    assert.equal(run('state.accountModalId'),'idx-1');
    assert.match(el('accountTableBody').innerHTML,/data-toggle-account="idx-1"/);
    assert.ok(calls.some(c => c.url.includes('accounts/detail?auth_index=idx-1')));
  });

  await check('同一文件拆分为多条正式账号，不按非唯一名称迁移临时详情', async () => {
    let snapshot = { ...version(1), accounts: [pendingRow(1)] };
    const { run } = panel(route => route === 'accounts' ? snapshot : {});
    await run('hydrateFromManagement()');
    run('openAccountModal("row-1")');
    snapshot = { ...version(4), accounts: [2,3].map(n => ({ ...row(n), name:'1.json', auth_id:'1.json' })) };
    await run('hydrateFromManagement()');
    assert.equal(run('accounts.map(a=>a.id).sort().join()'), 'idx-2,idx-3');
    assert.equal(run('state.accountModalId'), '');
  });

  await check('冷启动状态在途时先入列，无版本回执只在短期内保留', async () => {
    const gate = deferred();
    const { run, el, count } = panel(async route => {
      if (route === 'accounts/status') { await gate.promise; return { items: [row(1)] }; }
      if (route === 'oauth/poll') return { status:'success', saved:true, account:pendingRow(2) };
      if (route === 'accounts') return { accounts: [row(1)] };
    });
    const initial = run('hydrateFromManagement()');
    await run('pollOAuthState("demo",oauthPollToken,"cn")');
    assert.equal(count('accounts'),0);
    assert.match(el('accountGrid').innerHTML,/账号-2/);
    gate.resolve();
    await initial;
    assert.equal(run('accounts.length'),2);
    run('const now = Date.now(); Date.now = () => now + 11000');
    await run('hydrateFromManagement()');
    assert.equal(run('accounts.length'),1);
    assert.equal(run('accountSync.pending.size'),0);
  });

  await check('同一实例更新全量快照后，旧详情不回写', async () => {
    const gate = deferred();
    let snapshot = { ...version(1), accounts:[row(1)] };
    const { run } = panel(async route => {
      if (route === 'accounts') return snapshot;
      if (route === 'accounts/detail') { await gate.promise; return { account:row(1) }; }
    });
    await run('hydrateFromManagement()');
    const slow = run('refreshAccountDetail("idx-1")');
    snapshot = { ...version(2), accounts:[{...row(1), nickname:'新版'}] };
    await run('hydrateFromManagement()');
    gate.resolve();
    await slow;
    assert.equal(run('accounts[0].nickname'),'新版');
  });

  await check('增量历史断档、跨实例重置与旧实例迟到响应', async () => {
    let snapshot = { ...version(5), accounts:[row(1)] };
    let delta = { ...version(7), changes:[upsert(7,row(7))] };
    let receipt = saved(row(3), 9);
    const gate = deferred();
    const { run, count } = panel(async route => {
      if (route === 'accounts') return snapshot;
      if (route === 'accounts/changes') return delta;
      if (route === 'accounts/detail') { await gate.promise; return { account:row(1) }; }
      if (route === 'oauth/poll') return receipt;
    });
    await run('hydrateFromManagement()');
    snapshot = { ...version(8), accounts:[row(1),row(2)] };
    await run('syncAccountChanges()');
    assert.equal(run('accountSync.cursor'),8);
    const old = run('refreshAccountDetail("idx-1")');
    delta = { ...version(1,'runtime-b'), reset_required:true };
    snapshot = { ...version(1,'runtime-b'), accounts:[{...row(1), nickname:'新实例'}] };
    await run('syncAccountChanges()');
    gate.resolve();
    await old;
    await run('pollOAuthState("demo",oauthPollToken,"cn")');
    assert.equal(run('accountSync.instance'),'runtime-b');
    assert.equal(run('accounts[0].nickname'),'新实例');
    assert.equal(run('accounts.length'),1);
    assert.equal(count('accounts'),3);
  });

  await check('自动领取挂起不占用快照单飞，未保存不入列，失效回调不关闭新弹窗', async () => {
    const gate = deferred();
    const { run, el, count } = panel(async route => {
      if (route === 'growth/auto-claim') await gate.promise;
      if (route === 'accounts/status') return { ...version(0), items:[row(1)] };
      if (route === 'accounts') return { ...version(1), accounts:[row(1)] };
      if (route === 'oauth/poll') {
        if (count(route) === 1) return { ...saved(row(2),2), saved:false };
        await gate.promise;
        return saved(row(2),2);
      }
    });
    let finished = false;
    run('hydrateFromManagement()').then(() => { finished = true; });
    await turn();
    assert.equal(finished,true);
    assert.equal(count('growth/auto-claim'),2);
    await run('pollOAuthState("demo",oauthPollToken,"cn")');
    assert.equal(run('accounts.length'),1);
    el('callbackUrlInput').value = 'demo';
    const manual = run('window.__caOauthState="demo";submitManualCallback("codearts")');
    run('openConfirm("新弹窗","",null)');
    gate.resolve();
    await manual;
    assert.ok(el('modalMask').classList.contains('open'));
    assert.doesNotMatch(el('oauthLoginStatus').textContent,/已加入/);
  });
}

async function runRepairAudit() {
  const account = { ...row(1), identity_version: 'v1', credits_floor: 0, credits: { remain: 5, size: 100 } };
  async function fixture(handler, rows = [account]) {
    const p = panel((route, url, init) => route === 'accounts'
      ? { ...version(1), accounts: rows } : handler(route, url, init));
    await p.run('hydrateFromManagement()');
    await turn();
    p.run('const notices = []; toast = (...args) => notices.push(args); upgradeNativeSelect = () => {}');
    return p;
  }
  function modalClick(p, selector) {
    const btn = p.el('accountModalBody');
    btn.hasAttribute = () => false;
    btn.closest = s => s === selector ? btn : null;
    return p.click(btn);
  }
  for (const ordinaryFirst of [true, false]) {
    await check('手动刷新优先于' + (ordinaryFirst ? '早发晚到的旧详情' : '随后命中的后台详情请求'), async () => {
      const fresh = deferred(), stale = deferred();
      const {run, count} = await fixture((route, url) => {
        if (route === 'accounts/detail') return url.includes('fresh=1') ? fresh.promise : stale.promise;
        if (route === 'accounts/credits') return { ...version(1), items: [{...account, refresh_account:true, remain:5, size:100}] };
      });
      const prior = ordinaryFirst && run('refreshAccountDetail("idx-1")');
      const manual = run('refreshAccountDetail("idx-1", true)');
      await run('syncAccountCredits()');
      await turn();
      assert.equal(count('accounts/detail'), ordinaryFirst ? 2 : 1);
      fresh.resolve({...version(1), ok:true, credits_refreshed:true, account:{...account, credits:{remain:75,size:100}}});
      assert.equal(await manual, true);
      stale.resolve({...version(1), ok:true, account});
      if (prior) assert.equal(await prior, false);
      assert.equal(run('accounts[0].credits.remain'), 75);
    });
  }
  await check('额度和保底支持千分位，拒绝空值、非法数值和重复模型', async () => {
    const sent = [];
    const p = await fixture((r,u,i) => {
      if (i.method === 'POST') {
        sent.push([r,JSON.parse(i.body)]);
        return {ok:true,account:{enabled:true,limit_tokens:2000}};
      }
    });
    p.run('state.accountModalId="idx-1"; const fields={"[data-am-floor]":{value:"1,000"},"[data-am-quota-limit]":{value:"2,000"},"[data-am-quota-period]":{dataset:{value:"monthly"}}}; const modelRow=(name,v)=>({querySelector:q=>q==="[data-am-model-name]"?{dataset:{value:name}}:{value:v}});let limits=[modelRow("demo","1,000")];document.querySelector=s=>fields[s]||null;document.querySelectorAll=s=>s===".am-model-limit-row"?limits:[]');
    await modalClick(p, '[data-am-floor-save]');
    await modalClick(p, '[data-am-quota-save]');
    assert.equal(sent[0][1].floor, 1000);
    assert.equal(sent[1][1].limit_tokens, 2000);
    assert.equal(sent[0][1].identity_version, 'v1');
    assert.equal(sent[1][1].identity_version, 'v1');
    assert.deepEqual(sent[1][1].model_limits, {demo:1000});
    for (const values of ['[modelRow("demo","1"),modelRow("DEMO","0")]','[modelRow("demo","")]','[modelRow("","1")]','[modelRow("demo","1.5")]']) {
      p.run('limits=' + values);
      await modalClick(p, '[data-am-quota-save]');
    }
    p.run('limits=[]');
    for (const invalid of ['', '-1', '1,2', 'abc', 'Infinity']) {
      p.run('fields["[data-am-floor]"].value=fields["[data-am-quota-limit]"].value=' + JSON.stringify(invalid));
      await modalClick(p, '[data-am-floor-save]');
      await modalClick(p, '[data-am-quota-save]');
    }
    assert.equal(sent.length, 2);
    assert.equal(p.run('parseLimitInput({value:"0"})'), 0);
    assert.equal(p.run('parseLimitInput({value:"1.25"},false)'), 1.25);
  });
  await check('同身份出口增量不打断积分刷新，旧详情只回填积分', async () => {
    const gate = deferred();
    const p = await fixture(r => r === 'accounts/detail' ? gate.promise : undefined);
    const refresh = p.run('refreshAccountDetail("idx-1",true)');
    const delta = {...version(2),changes:[upsert(2,{...account,product:'ide'})]};
    assert.equal(p.run('applyAccountChanges(' + JSON.stringify(delta) + ',1)'),true);
    gate.resolve({...version(1),ok:true,credits_refreshed:true,account:{...account,product:'workbuddy',credits:{remain:150,size:200}}});
    assert.equal(await refresh,true);
    assert.equal(p.count('accounts/detail'),1);
    assert.equal(p.run('accounts[0].product'),'ide');
    assert.equal(p.run('accounts[0].credits.remain'),150);
  });
  await check('较慢的旧全量列表和积分轮询不覆盖已刷新余额与清零结果', async () => {
    const snapshot = deferred(), poll = deferred();
    const old = {...account, token_quota:{enabled:true,limit_tokens:1000,used_tokens:1000},ui:{token_quota_exhausted:true}};
    let slow = false;
    const p = panel(r => {
      if (r === 'accounts') return slow ? snapshot.promise : {...version(1),accounts:[old]};
      if (r === 'accounts/credits') return poll.promise;
      if (r === 'accounts/detail') return {...version(1),ok:true,credits_refreshed:true,account:{...old,credits:{remain:200,size:300}}};
    });
    await p.run('hydrateFromManagement()'); await turn();
    slow = true;
    const pending = p.run('hydrateFromManagement()');
    assert.equal(await p.run('refreshAccountDetail("idx-1",true)'),true);
    const credits = p.run('syncAccountCredits()');
    await p.run('applyQuotaChange(accounts[0],{account:{enabled:true,limit_tokens:1000,used_tokens:0}})');
    poll.resolve({...version(1),items:[{...old,remain:5,size:100}]});
    await credits;
    assert.equal(p.run('accounts[0].tokenQuota.used_tokens'),0);
    snapshot.resolve({...version(1),accounts:[old]});
    assert.equal(await pending,true);
    assert.equal(p.run('accounts[0].credits.remain'),200);
    assert.equal(p.run('accounts[0].tokenQuota.used_tokens'),0);
    assert.equal(p.run('accounts[0].ui.token_quota_exhausted'),false);
  });
  await check('首屏状态尚未包含配置时不能提交默认值，完整数据到达后补齐编辑框', async () => {
    const p = await fixture(()=>{}, [row(1)]);
    p.run('openAccountModal("idx-1")');
    assert.match(p.el('accountModalBody').innerHTML,/正在读取账号配置/);
    await modalClick(p,'[data-am-quota-reset]');
    assert.equal(p.count('token-quota/reset'),0);
    p.run('applyAccountDetail({auth_index:"idx-1",credits_floor:150,token_quota:{limit_tokens:25000,model_limits:{m1:1500}}})');
    const body = p.el('accountModalBody').innerHTML;
    assert.doesNotMatch(body,/正在读取账号配置/);
    assert.match(body,/data-am-floor value="150"/);
    assert.match(body,/data-am-quota-limit value="25000"/);
    assert.match(body,/data-am-model-limit value="1500"/);
  });
  await check('代理请求携带身份版本，旧响应不能修改替换后的账号或重新打开弹窗', async () => {
    const gate = deferred();
    const p = await fixture(r => r === 'accounts/proxy' ? gate.promise : undefined);
    p.run('state.accountModalId="idx-1"; const reopens=[];openAccountModal=id=>reopens.push(id);document.querySelector=q=>q==="[data-am-proxy]"?{value:"http://example.invalid"}:null;');
    const pending = modalClick(p, '[data-am-proxy-save]');
    await turn();
    const payload = JSON.parse(p.calls.find(c => c.route === 'accounts/proxy').init.body);
    assert.equal(payload.identity_version, 'v1');
    p.run('accounts[0]=reconcileAccountOwner({auth_index:"idx-1",identity_version:"v2",proxy_url:"",nickname:"B"},accounts[0]);state.accountModalId=""');
    gate.resolve({ok:true});
    await pending;
    assert.equal(p.run('accounts[0].proxy'), '');
    assert.equal(p.run('reopens.length'), 0);
  });
  await check('已用尽账号不推荐，清零时整体替换额度、比例和模型明细并恢复资格', async () => {
    const quota = {enabled:true,limit_tokens:1000,used_tokens:1000,used_percent:100,effective_remaining:0,models:{demo:{requests:7}}};
    const reset = {...quota,used_tokens:0,used_percent:0,effective_remaining:1000,models:{},model_usage:[]};
    const p = await fixture(r => r === 'token-quota/reset' ? {ok:true,account:reset} : undefined,
      [{...account,ui:{effective_status:'active',scheduling_eligible:true},token_quota:quota,model_usage:[{model:'demo',total_tokens:1000}]}]);
    assert.equal(p.run('schedEligible(accounts[0])'), false);
    p.run('state.accountModalId="idx-1";accounts[0].ui.scheduling_eligible=false;accounts[0].ui.token_quota_exhausted=true');
    await modalClick(p, '[data-am-quota-reset]');
    assert.deepEqual(JSON.parse(p.run('JSON.stringify(accounts[0].tokenQuota)')),reset);
    assert.equal(p.run('accounts[0].modelUsage.length'),0);
    assert.equal(p.run('schedEligible(accounts[0])'),true);
    assert.doesNotMatch(p.run('amLiveHtml("quota-preview", accounts[0])'),/已用尽|width:100%|demo/);
  });
  await check('测试中重绘仍禁止重复提交，状态轮询同步健康结果与实际出口', async () => {
    const gate = deferred();
    const p = await fixture(r => {
      if (r === 'accounts/test') return gate.promise;
      if (r === 'accounts/status') return {...version(1),items:[{...account,product:'ide',last_status:'auth',ui:{effective_status:'error'}}]};
    }, [{...account,ui:{effective_status:'active',health_result:{cls:'ok',text:'正常'}}}]);
    const job = p.run('state.tab="health";doTestAccount("idx-1")');
    p.run('renderAccountTable()');
    assert.match(p.el('accountTableBody').innerHTML,/data-action="test-account"[^>]+disabled/);
    await p.run('doTestAccount("idx-1")');
    assert.equal(p.count('accounts/test'),1);
    gate.resolve({ok:true});
    await job;
    await turn();
    assert.equal(p.run('accountTestRunning(accounts[0])'),false);
    assert.equal(p.run('accounts[0].productLabel'),'IDE');
    assert.match(p.el('healthBody').innerHTML,/需要处理/);
    assert.doesNotMatch(p.el('healthBody').innerHTML,/>正常</);
  });
  await check('模型排行按用量降序，搜索和筛选交集在轮询后保留', async () => {
    const usage = [1,2,3,4,1000].map((n,i) => ({model:'m'+i,name:'Name'+i,total_tokens:n,requests:i,status_key:i===2?'warn':i===4?'exhausted':'ok'}));
    const p = await fixture(()=>{},[{...account,model_usage:usage}]);
    const top = p.run('amLiveHtml("top-models",accounts[0])');
    assert.ok(top.indexOf('Name4') >= 0 && top.indexOf('Name4') < top.indexOf('Name3'));
    assert.doesNotMatch(top,/Name0/);
    const body = p.el('accountModalBody');
    body.parentElement = body;
    body.dataset.amModelFilter = 'limit';
    await modalClick(p,'[data-am-model-filter]');
    assert.equal(p.run('amFilteredModelRows(accounts[0]).length'),2);
    body.value = 'nAmE4';
    body.closest = s => s === '[data-am-model-search]' ? body : null;
    await p.input(body);
    assert.equal(p.run('amFilteredModelRows(accounts[0])[0].model'),'m4');
    assert.doesNotMatch(p.run('amLiveHtml("models-table",accounts[0])'),/Name2/);
    assert.equal(p.run('state.modelQuery="";state.modelFilter="requests";amFilteredModelRows(accounts[0]).length'),4);
  });
  await check('仅含计数的额度轮询保留目录名称、无请求的模型和已下架模型的用量', async () => {
    const catalog = [{model:'first',name:'Long Name'},{model:'second',name:'Idle'}];
    const item = {auth_index:'idx-1',identity_version:'v1',model_usage:[{model:'first',total_tokens:10}],models:{removed:{used_tokens:99}}};
    const p = await fixture(r => r === 'token-quota' ? {items:[{...item}]} : undefined,[{...account,model_usage:catalog}]);
    await p.run('state.modelQuery="long";syncTokenQuota()');
    assert.equal(p.run('amFilteredModelRows(accounts[0]).length'),1);
    assert.equal(p.run('amModelRows(accounts[0]).length'),3);
    assert.equal(p.run('amTopModelRows(accounts[0])[0].model'),'removed');
    item.identity_version = 'replacement';
    item.used_tokens = 300;
    await p.run('syncTokenQuota()');
    assert.notEqual(p.run('accounts[0].tokenQuota.used_tokens'),300);
  });
  await check('不限量积分和积分包不展示负值或虚假百分比，CodeArts 签到显示正确平台', async () => {
    const p = await fixture(()=>{},[{...row(1,'codearts'),credits:{remain:-1,size:-1,packages:[{name:'企业包',remain:-1,size:-1,used:8}]},ui:{unlimited:true},checkin:{supported:true}}]);
    const summary = p.run('amCreditSummaryCard(accounts[0])');
    assert.match(summary,/不限量/);
    assert.doesNotMatch(summary,/-1\.00|可用 0\.0%/);
    assert.match(p.run('amPackageTable(accounts[0])'),/企业包/);
    assert.match(p.run('amPackageTable(accounts[0])'),/不限量/);
    assert.doesNotMatch(p.run('amPackageTable(accounts[0])'),/-1\.00|零余额积分包已隐藏/);
    assert.match(p.run('amDailyCard(accounts[0])'),/CodeArts 签到/);
  });
  await check('签到未确认时只重新核对，不标记成功或重复提交', async () => {
    const p = await fixture(r => r === 'checkin' ? {ok:false,status:'unconfirmed',credit_added:0} : undefined,
      [{...account,checkin:{supported:true,today_checked_in:false}}]);
    await p.run('doCheckin("idx-1")');
    assert.equal(p.count('checkin'),1);
    assert.equal(p.count('accounts/detail'),1);
    assert.equal(p.run('accounts[0].checkin.done'),false);
    assert.match(p.run('notices[0][0]'),/未确认/);
  });
  await check('成长汇总只在当前标签页加载，失败停止，手动重试后更新', async () => {
    let ok = false;
    const p = await fixture(r => r === 'growth/tasks' ? (ok ? {summary:{},tasks:[]} : {error:'offline'}) : undefined);
    p.run('state.tab="activity"; state.growthAccountId="all";renderGrowth()');
    await turn();
    assert.equal(p.count('growth/tasks'),0);
    p.el('activityGrowth').classList.add('active');
    p.run('renderGrowth()'); await turn();
    p.run('renderGrowth()'); await turn();
    assert.equal(p.count('growth/tasks'),1);
    assert.equal(p.el('growthRetryBtn').hidden,false);
    ok = true;
    await p.click(p.el('growthRetryBtn')); await turn();
    assert.equal(p.count('growth/tasks'),2);
    assert.equal(p.el('growthRetryBtn').hidden,true);
    assert.equal(p.count('growth/ui-focus'),0);
  });
  await check('成长任务的领取状态优先于进度，错误账号或空结果不能判定成功', async () => {
    let results = [];
    const p = await fixture(r => r === 'growth/travel' ? {ok:true, results} : undefined);
    for (const [state, current, expected] of [['unknown',1,false],['locked',1,false],['claimable',0,true],['claimed',1,false],['',1,true]]) {
      const task = JSON.stringify({state,current,target:1});
      assert.equal(p.run('growthClaimable('+task+')'),expected);
      assert.equal(p.run('growthStatus('+task+').text === "待领奖"'),expected);
    }
    const command = 'runGrowthCommand("/v0/management/plugins/workbuddy/growth/travel",accounts[0])';
    await assert.rejects(p.run(command),/未收到该账号/);
    results = [{auth_index:'idx-2',ok:true}];
    await assert.rejects(p.run(command),/未收到该账号/);
    results.push({auth_index:'idx-1',ok:true});
    assert.equal((await p.run(command)).auth_index,'idx-1');
  });
  await check('立即执行仅发送账号索引与触发标志，长间隔计划等待真实终态', async () => {
    const posts = [];
    let started = false, reads = 0;
    const item = {auth_index:'idx-1',time:'15:20',enabled:true,interval_seconds:300,actions:['checkin','daily_bonus']};
    const p = await fixture((r,u,i) => {
      if (r !== 'growth/auto-claim') return;
      if (i.method === 'POST') {
        const body = JSON.parse(i.body); posts.push(body);
        if (!body.run_now) return {ok:true,item};
        started = true;
        return {ok:true,run_triggered:true,run_id:'long',item};
      }
      if (!started) return {items:[item]};
      return {items:[{...item,run_id:'long',run_state:++reads > 100 ? 'succeeded' : 'running'}]};
    });
    await p.run('saveAutoClaim(accounts[0],{time:"15:20"})');
    await p.run('saveAutoClaim(accounts[0],{run_now:true,enabled:false,time:"09:00"})');
    await turn();
    assert.deepEqual(posts,[{auth_index:'idx-1',time:'15:20'},{auth_index:'idx-1',run_now:true}]);
    assert.equal(reads,101);
    assert.equal(p.run('accounts[0].autoClaim.runState'),'succeeded');
  });
  await check('保存响应中断后只回读计划，按后台实际值恢复时间与间隔', async () => {
    let saves = 0, reads = 0;
    const p = await fixture((r,u,i) => {
      if (r !== 'growth/auto-claim') return;
      if (i.method === 'POST') { saves++; throw new Error('offline'); }
      reads++;
      return {items:[{auth_index:'idx-1', configured:true, time:saves?'18:30':'09:00', interval_seconds:saves?30:1}]};
    });
    const initialReads = reads;
    await p.run('commitAutoTime(accounts[0],{value:"1830"},true)'); await turn();
    assert.equal(saves,1);
    assert.equal(reads,initialReads+1);
    assert.equal(p.run('accounts[0].autoClaim.time'),'18:30');
    assert.equal(p.run('accounts[0].autoClaim.intervalSeconds'),30);
  });
  await check('自动领取转为低频查询后能从短暂断线恢复，持续断线会解除等待', async () => {
    for (const recover of [true,false]) {
      let reads = 0, starts = 0;
      const p = await fixture((r,u,i) => {
        if (r !== 'growth/auto-claim') return;
        if (i.method === 'POST') { starts++; return {run_triggered:true,run_id:'slow'}; }
        if (!starts) return {items:[]};
        if (++reads > 60 && (!recover || reads === 61)) throw new Error('offline');
        return {items:[{auth_index:'idx-1',actions:['checkin'],run_id:'slow',run_state:reads>60?'succeeded':'running'}]};
      });
      await p.run('saveAutoClaim(accounts[0],{run_now:true})'); await turn();
      assert.equal(starts,1);
      assert.equal(reads,recover?62:63);
      assert.equal(p.run('accounts[0].autoClaim.runState'),recover?'succeeded':'unknown');
      assert.equal(p.run('accounts[0].autoClaim.pendingRun'),undefined);
    }
  });
  await check('重新打开页面时按正在执行的运行编号恢复查询', async () => {
    let reads = 0;
    const p = await fixture(r => r === 'growth/auto-claim' ? {items:[{auth_index:'idx-1',configured:false,run_id:'running-job',run_state:++reads>1?'partial':'running'}]} : undefined);
    assert.equal(p.run('accounts[0].autoClaim.runState'),'partial');
    assert.equal(reads,2);
  });
  await check('授权轮询在暂时断线后继续，超时后提供明确操作', async () => {
    let query = 0;
    const p = await fixture(r => {
      if (r !== 'oauth/poll') return;
      if (++query === 1) throw new Error('offline');
      if (query === 2) return {status:'error',message:'已取消授权'};
      return {status:'pending'};
    });
    await p.run('pollOAuthState("a",oauthPollToken,"cn")');
    assert.equal(query,2);
    assert.match(p.el('oauthLoginStatus').textContent,/已取消授权/);
    await p.run('pollOAuthState("b",oauthPollToken,"cn")');
    assert.match(p.el('oauthLoginStatus').textContent,/超时/);
    assert.match(p.el('modalConfirm').textContent,/重新生成/);
  });
  await check('状态未知时可独立重试调度与自动旅行，成功后才允许切换', async () => {
    let enabled = true;
    const p = await fixture(r => ['scheduling','growth/auto-travel'].includes(r) ? {ok:true,enabled} : undefined);
    for (const [retry, toggle] of [['schedRetryBtn','schedToggle'],['travelRetryBtn','autoTravelToggle']]) {
      assert.equal(p.el(toggle).disabled,true);
      assert.equal(p.el(retry).hidden,false);
      await p.click(p.el(retry)); await turn();
      assert.equal(p.el(toggle).disabled,false);
      assert.equal(p.el(toggle).checked,true);
      assert.equal(p.el(retry).hidden,true);
    }
    enabled = false;
    await p.run('syncSchedToggle()');
    assert.match(p.el('schedSummary').innerHTML,/手动调度/);
  });
}

// A silently unresolved Promise must fail CI rather than let Node exit 0.
setTimeout(() => { fail('前端回归超时'); process.exit(1); }, 15000);
Promise.all([detailPending, modelPending, creditsPending]).then(() => historyPending && historyPending.run && historyPending.run()).then(() => runExpiryAudit()).then(() => runGrowthAudit()).then(() => runSyncAudit()).then(() => runOAuthSuccessAudit()).then(() => runOAuthListedAudit()).then(runReceiptAudit).then(runCreditRefreshAudit).then(runSchedulingAudit).then(runStaleAudit).then(runFlowAndActivityAudit).then(runRepairAudit).catch(e => fail(e.stack)).finally(() => {
  console.log(failures === 0 ? '\nALL PASS' : `\n${failures} FAILURE(S)`);
  process.exit(failures === 0 ? 0 : 1);
});
