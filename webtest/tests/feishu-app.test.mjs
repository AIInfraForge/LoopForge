import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp, settle } from '../lib/load-app.mjs';

const base = '/api/me/feishu-app';
const blank = {ownerUserId:7, configured:false, enabled:false, version:0};
const saved = {ownerUserId:7, configured:true, enabled:true, version:1, appId:'cli_example'};
const url = 'https://example.feishu.cn/docx/Example';
const doc = {...saved, title:'文档 <img src=x>', text:'正文 <script>test()</script>'};

async function open(t, status, view = 'settings') {
  const app = await loadApp({ routes:[
    {path:'/api/auth/current', body:{user:{id:7,loginName:'reader'}}},
    {path:base, body:status},
  ]});
  t.after(app.close);
  const $ = selector => app.document.querySelector(selector);
  const click = async selector => { $(selector).click(); await settle(); };
  function fill(selector, value) {
    const field = $(selector);
    field.value = value;
    field.dispatchEvent(new app.window.Event('input', {bubbles:true}));
  }
  const calls = (method,path) => app.router.calls.filter(c => c.method === method && c.path === base + path);
  const read = async () => { fill('#fsRead input', url); await click('#fsRead button'); };
  app.evaluate(`settingsRouteMotion.matches=true; switchView('${view}')`);
  await settle();
  if (view === 'settings') await click('#feishuAppTab');
  return {...app, $, click, fill, calls, read};
}

test('only tested credentials can be saved, no secret or project is sent when binding', async t => {
  const {router, $, fill, click, calls, window} = await open(t, blank);
  router.post(base+'/test', {ownerUserId:7,ticket:'once'});
  router.put(base, saved);
  assert.equal($('#fsSecret').type, 'password');
  assert.ok($('#fsSave').disabled);
  assert.ok($('#fsTest').disabled);
  fill('#fsAppId','cli_first');
  fill('#fsSecret','example-secret');
  await click('#fsTest');
  assert.equal($('#fsSecret').value, '');
  assert.equal($('#fsSave').disabled, false);
  fill('#fsAppId',saved.appId);
  assert.ok($('#fsSave').disabled);
  fill('#fsSecret','example-secret');
  await click('#fsTest');
  assert.deepEqual(calls('POST','/test').at(-1).body, {ownerUserId:7,version:0,appId:saved.appId,appSecret:'example-secret'});
  await click('#fsSave');
  assert.deepEqual(calls('PUT','')[0].body, {ownerUserId:7,ticket:'once'});
  assert.equal($('#fsSecret'), null);
  assert.match($('#feishuAppPanel').textContent, /平台.*无需另装工具.*仅本人使用/);
  assert.match($('#feishuAppPanel').textContent, /所有项目/);
  assert.doesNotMatch($('#feishuAppPanel').innerHTML, /example-secret|once/);
  assert.ok(window.localStorage.getItem('agentflow.feishu-app-changed'));
  assert.doesNotMatch(JSON.stringify(window.localStorage), /example-secret|cli_example/);
});

test('duplicate binding and expired tickets require new verification and hide raw diagnostics', async t => {
  const {router, $, fill, click} = await open(t, blank);
  router.post(base+'/test', {code:'feishu_conflict',error:'other-account'},409);
  fill('#fsAppId',saved.appId);
  fill('#fsSecret','example-secret');
  await click('#fsTest');
  assert.match($('.fs-status').textContent, /已被绑定/);
  assert.doesNotMatch($('.fs-status').textContent, /other-account/);
  assert.ok($('#fsSave').disabled);
  router.post(base+'/test', {ownerUserId:7,ticket:'expired'});
  router.put(base, {code:'feishu_verification_expired'}, 409);
  fill('#fsSecret','another-value');
  await click('#fsTest');
  await click('#fsSave');
  assert.match($('.fs-status').textContent, /过期/);
  assert.ok($('#fsSave').disabled);
});

test('rotation keeps App ID fixed, disabling requires confirmation and re-enable uses the new version', async t => {
  const {router, $, fill, click, calls} = await open(t, saved);
  router.post(base+'/test', {ownerUserId:7,ticket:'rotate'});
  router.post(base+'/rotate', {...saved,version:2});
  router.post(base+'/disable', {...saved,version:3,enabled:false});
  router.post(base+'/enable', {...saved,version:4});
  await click('#fsRotate');
  assert.equal($('#fsAppId').value, saved.appId);
  assert.ok($('#fsAppId').readOnly);
  await click('#fsCancel');
  await click('#fsRotate');
  fill('#fsSecret','new-example');
  await click('#fsTest');
  await click('#fsSave');
  assert.deepEqual(calls('POST','/rotate')[0].body, {ownerUserId:7,ticket:'rotate'});
  await click('#fsToggle');
  assert.equal(calls('POST','/disable').length, 0);
  await click('#confirmOkBtn');
  assert.deepEqual(calls('POST','/disable')[0].body, {ownerUserId:7,version:2});
  assert.equal($('#fsOpenReader'), null);
  await click('#fsToggle');
  assert.deepEqual(calls('POST','/enable')[0].body, {ownerUserId:7,version:3});
  assert.ok($('#fsOpenReader'));
});

test('knowledge quick setup goes to the same settings tab, legacy connectors only offer deletion', async t => {
  const {router, $, click, evaluate} = await open(t, blank, 'knowledge');
  router.get('/api/knowledge/connectors', [{id:'old', name:'old', type:'feishu', enabled:true, config:{extra:{appId:'cli_legacy'}}}]);
  await evaluate('loadKnowledgeView()');
  const old = $('[data-kb-card="old"]');
  assert.equal(old.querySelectorAll('button').length, 1);
  assert.ok(old.querySelector('[data-kb-delete]'));
  assert.doesNotMatch(old.textContent, /cli_legacy/);
  assert.equal($('#fsRead'), null);
  await click('[data-kb-vendor-setup="feishu"]');
  for (let i = 0; i < 50 && !$('#fsSecret'); i++) await new Promise(resolve => setTimeout(resolve,20));
  assert.equal($('#feishuAppTab').getAttribute('aria-selected'), 'true');
  assert.ok($('#fsSecret'));
  assert.ok($('#kbConnDrawer').hidden);
});

test('reader escapes text, respects per-item limits, releases media and clears results on navigation', async t => {
  const {router, $, calls, click, window, read, evaluate} = await open(t, saved, 'knowledge');
  const revoked = [];
  window.URL.createObjectURL = () => 'blob:test';
  window.URL.revokeObjectURL = src => revoked.push(src);
  router.post(base+'/read', {...doc, partial:true, items:[
    {kind:'attachment',name:'附件',status:'denied',detail:'禁止导出'},
    {kind:'image',name:'图片',status:'available',mediaRef:'bound-reference'},
  ]});
  router.post(base+'/media', 'mock');
  await read();
  assert.deepEqual(calls('POST','/read')[0].body, {ownerUserId:7,version:1,url});
  assert.match($('#fsResult').textContent, /禁止导出/);
  assert.ok($('#fsResult').textContent.includes(doc.text));
  assert.equal($('#fsResult script, #fsResult img'), null);
  assert.equal($('#fsResult .fs-media').querySelector('button'), null);
  await click('#fsResult .fs-media:last-child button');
  assert.deepEqual(calls('POST','/media')[0].body, {ownerUserId:7,url,index:1,version:1,mediaRef:'bound-reference'});
  assert.equal($('#fsResult img').src, 'blob:test');
  evaluate("switchView('settings')");
  assert.deepEqual(revoked, ['blob:test']);
  assert.equal($('#kbFeishuApp').textContent, '');
  assert.doesNotMatch(JSON.stringify(window.localStorage), /feishu.cn|正文/);
});

test('denial, owner or version changes and late responses do not reveal documents', async t => {
  const {router, $, read, evaluate, window} = await open(t, saved, 'knowledge');
  router.post(base+'/read', {code:'feishu_denied',error:'private-name'},403);
  await read();
  assert.match($('#kbFeishuApp').textContent, /无权/);
  assert.doesNotMatch($('#kbFeishuApp').textContent, /private-name/);
  for (const changed of [{version:2},{ownerUserId:8},{appId:'cli_other'}]) {
    await evaluate('loadKnowledgeView()');
    router.post(base+'/read', {...doc, ...changed});
    await read();
    assert.match($('#kbFeishuApp').textContent, /刷新/);
    assert.doesNotMatch($('#kbFeishuApp').textContent, /正文/);
  }
  await evaluate('loadKnowledgeView()');
  let finish;
  router.post(base+'/read', () => new Promise(resolve => { finish = resolve; }));
  await read();
  window.dispatchEvent(new window.StorageEvent('storage',{key:'agentflow.feishu-app-changed'}));
  finish(doc);
  await settle();
  assert.doesNotMatch($('#kbFeishuApp').textContent, /正文/);
  assert.equal($('#fsRead'), null);
});

test('catalog loads on demand, pages and traverses only selected nodes, and reads supported wiki links', async t => {
  const {router, $, click, calls} = await open(t, saved, 'knowledge');
  const page = (items, next='') => ({...saved, items, next});
  router.post(base+'/catalog', ({body}) => {
    if (!body.spaceId) return body.cursor ? page([{id:'9',title:'资料库',type:'space'}]) : page([], 'second');
    if (!body.parent) return page([{id:'folder',type:'folder',title:'<img src=x>',hasChild:true}]);
    return page([{id:'Example',type:'docx',title:'文档'},{id:'Table',type:'sheet',title:'表格'}]);
  });
  router.post(base+'/read',doc);
  const request = () => calls('POST','/catalog').at(-1)?.body;
  assert.equal(request(), undefined);
  await click('#fsBrowse');
  const initial = {ownerUserId:7,version:1,spaceId:'',parent:'',cursor:''};
  assert.deepEqual(request(), initial);
  await click('.fs-catalog-pages button:last-child');
  assert.deepEqual(request(), {...initial,cursor:'second'});
  await click('.fs-catalog-pages button:first-child');
  assert.deepEqual(request(), initial);
  await click('.fs-catalog-pages button:last-child');
  await click('[data-fs-enter]');
  assert.deepEqual(request(), {...initial,spaceId:'9'});
  assert.equal($('#fsCatalog img, #fsCatalog [data-fs-read]'), null);
  assert.match($('#fsCatalog').textContent, /暂不支持/);
  await click('[data-fs-enter]');
  assert.deepEqual(request(), {...initial,spaceId:'9',parent:'folder'});
  assert.equal($('#fsCatalog').querySelectorAll('[data-fs-read]').length,2);
  await click('[data-fs-up]');
  assert.deepEqual(request(), {...initial,spaceId:'9'});
  await click('[data-fs-enter]');
  await click('[data-fs-read]');
  assert.deepEqual(calls('POST','/read')[0].body, {ownerUserId:7,version:1,url:'https://feishu.cn/wiki/Example'});
  assert.equal($('#fsCatalog').textContent,'');
  assert.match($('#fsResult').textContent,/正文/);
});

test('catalog denial preserves direct reads, and a stale catalog invalidates the entire preview', async t => {
  const {router, $, click, read} = await open(t, saved, 'knowledge');
  router.post(base+'/catalog',{code:'feishu_denied',error:'private-name'},403);
  router.post(base+'/read',doc);
  await click('#fsBrowse');
  assert.match($('#fsCatalog').textContent,/仍可粘贴链接/);
  assert.doesNotMatch($('#fsCatalog').textContent,/private-name/);
  await read();
  assert.match($('#fsResult').textContent,/正文/);
  router.post(base+'/catalog',{...saved,version:2,items:[{title:'private-name',type:'space',id:'1'}]});
  await click('#fsBrowse');
  assert.doesNotMatch($('#kbFeishuApp').textContent,/private-name|正文/);
  assert.match($('#kbFeishuApp').textContent,/刷新/);
});

test('a plain 401 from global authentication clears the open reader on media access', async t => {
  const {router, $, click, read} = await open(t, saved, 'knowledge');
  router.post(base+'/read', {...doc, items:[
    {kind:'image',name:'图片',status:'available',mediaRef:'bound-reference'},
  ]});
  router.post(base+'/media', {error:'authentication required'}, 401);
  await read();
  assert.ok($('#fsResult').textContent.includes(doc.text));
  await click('#fsResult .fs-media button');
  assert.equal($('#fsRead'), null);
  assert.match($('#kbFeishuApp').textContent, /刷新/);
  assert.doesNotMatch($('#kbFeishuApp').textContent, /正文/);
});
