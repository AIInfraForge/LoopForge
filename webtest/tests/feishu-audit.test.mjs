import test from 'node:test';
import assert from 'node:assert/strict';
import {loadApp, settle} from '../lib/load-app.mjs';

const base = '/api/me/feishu-app';
const path = base + '/audit';
const record = {
  id:'abcdefghijklmnopqrstuvwxyz', createdUs:Date.parse('2026-12-14T03:07:11.232Z')*1000+321,
  action:'analyze', source:'loop', version:2, sandbox:'native', stage:'model', success:false,
  appHash:'1111111111111111', projectHash:'abababababababab', resourceHash:'1234567890abcdef', runnerHash:'2222222222222222',
};
const heading = '#fsAudit > summary';
async function open(t, {lang='zh', configured=true}={}) {
  const app = await loadApp({lang,routes:[
    {path:'/api/auth/current',body:{user:{id:7,loginName:'reader'}}},
    {path:base,body:{ownerUserId:7,configured,enabled:configured,appId:configured?'cli_example':'',version:configured?2:0}},
  ]});
  t.after(app.close);
  const $ = selector => app.document.querySelector(selector);
  const click = async selector => { $(selector).click(); await settle(6); };
  const calls = () => app.router.calls.filter(c => c.path===path);
  app.evaluate("settingsRouteMotion.matches=true; switchView('settings')");
  await settle();
  await click('#feishuAppTab');
  return {...app,$,click,calls};
}

test('Feishu audit loads up to 50 personal events on expansion, excludes raw data and clears on collapse', async t => {
  const {router,$,click,calls,document,window} = await open(t);
  router.get(path,{ownerUserId:7,events:[
    {...record,url:'private-link',text:'private-text',secret:'private-secret'},
    {...record, action:'<img src=x>',stage:'private-stage',sandbox:'private-sandbox',id:'private-id',resourceHash:'private-name',source:'private-source'},
    ...Array.from({length:50},()=>({...record,action:'bind',success:true})),
  ]});
  assert.equal(calls().length,0);
  assert.match($(heading).textContent,/50.*30/);
  await click(heading);
  assert.equal(calls().length,1);
  assert.equal(calls()[0].method,'GET');
  assert.equal(calls()[0].options.cache,'no-store');
  assert.equal(calls()[0].search,'');
  assert.equal(document.querySelectorAll('.fs-audit-event').length,50);
  assert.equal($('.fs-audit-event time').dateTime,'2026-12-14T03:07:11.232Z');
  assert.match($('.fs-audit-event summary').textContent,/私有分析.*失败/s);
  await click('.fs-audit-event summary');
  assert.ok($('.fs-audit-event').open);
  assert.equal(calls().length,1);
  const text = $('.fs-audit-event dl').textContent;
  for (const field of ['定时 LOOP','模型分析','系统轻量隔离',record.id,record.projectHash,record.appHash,record.runnerHash,record.resourceHash]) {
    assert.ok(text.includes(field));
  }
  assert.equal($('#fsAudit img'),null);
  assert.doesNotMatch($('#fsAudit').textContent,/private-|<img/);
  await click(heading);
  assert.equal($('.fs-audit-events').textContent,'');
  assert.ok(!JSON.stringify(window.localStorage).includes(record.resourceHash));
  assert.ok(!JSON.stringify(window.sessionStorage).includes(record.id));
  router.get(path,{ownerUserId:7,events:[]});
  await click(heading);
  assert.equal(calls().length,2);
  assert.match($('.fs-audit-events').textContent,/暂无操作/);
});

test('platform events omit empty environment fields while past isolation checks stay readable', async t => {
  const {router,click,document} = await open(t);
  router.get(path,{ownerUserId:7,events:[
    {...record, sandbox:'',runnerHash:''},
    {...record, action:'runner-check',source:'browser',stage:'isolation',sandbox:'docker'},
  ]});
  await click(heading);
  const [current,legacy] = document.querySelectorAll('.fs-audit-event');
  assert.match(current.textContent,/私有分析.*模型分析/s);
  assert.doesNotMatch(current.textContent,/执行环境|隔离方式|机器哈希|Docker|系统轻量隔离/);
  assert.match(legacy.textContent,/检查执行环境.*环境隔离.*Docker.*机器哈希/s);
  assert.ok(legacy.textContent.includes(record.runnerHash));
});

test('Feishu audit retries privately and rejects late results after closing, switching views or changing accounts', async t => {
  const {router,$,click,evaluate,calls,window} = await open(t);
  let resolve;
  router.get(path,()=>new Promise(done=>{resolve=done;}));
  await click(heading);
  await click(heading);
  router.get(path,{ownerUserId:7,events:[]});
  await click(heading);
  resolve({ownerUserId:7,events:[record]});
  await settle();
  assert.match($('.fs-audit-events').textContent,/暂无操作/);
  await click(heading);
  router.get(path,()=>new Promise(done=>{resolve=done;}));
  await click(heading);
  evaluate("switchView('knowledge')");
  assert.ok(calls().at(-1).options.signal.aborted);
  resolve({ownerUserId:7,events:[record]});
  await settle();
  assert.equal($('#fsAudit'),null);
  evaluate("switchView('settings')");
  await click('#feishuAppTab');
  router.get(path,{ownerUserId:7,events:[record]});
  await click(heading);
  assert.ok($('.fs-audit-event'));
  window.dispatchEvent(new window.StorageEvent('storage',{key:'agentflow.feishu-app-changed'}));
  assert.equal($('#fsAudit'),null);
  assert.doesNotMatch($('#feishuAppPanel').textContent,/1234567890abcdef/);
});

test('English activity is available before binding and never displays a different owner’s data or server errors',async t=>{
  const {router,$,click} = await open(t,{lang:'en',configured:false});
  assert.match($(heading).textContent,/Recent activity/);
  router.get(path,{error:'private-detail'},500);
  await click(heading);
  assert.doesNotMatch($('#fsAudit').textContent,/private-detail/);
  router.get(path,{ownerUserId:7,events:[{...record,source:'browser',action:'test',success:true,stage:'complete'}]});
  await click('#fsAudit button');
  assert.match($('.fs-audit-event summary').textContent,/Test connection.*Success/s);
  assert.ok($('#fsSecret'));
  await click(heading);
  router.get(path,{ownerUserId:8,events:[record]});
  await click(heading);
  assert.equal($('#fsAudit'),null);
  assert.match($('#feishuAppPanel').textContent,/Reload/);
});
