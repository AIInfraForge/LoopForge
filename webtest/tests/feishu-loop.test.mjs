import test from 'node:test';
import assert from 'node:assert/strict';
import {loadApp, settle} from '../lib/load-app.mjs';

const base = '/api/me/feishu-app';
const loops = base + '/loops';
const binding = {ownerUserId:7, configured:true, enabled:true, version:5, appId:'cli_private'};
const url = 'https://company.feishu.cn/wiki/PrivateLink';
const task = {id:'tsk', projectId:'edu', projectName:'课程', url, question:'Private question', enabled:true, state:'ready',
  intervalMinutes:60, model:'codex:test', expiresAt:new Date(Date.now()+4*3600000).toISOString(),
  lastRunAt:new Date().toISOString(), hasResult:true};

async function open(t,view = 'settings',tasks = []) {
  const app = await loadApp({routes:[
    {path:'/api/auth/current', body:{user:{id:7,loginName:'reader'}}},
    {path:base, body:binding},
    {path:loops, body:{ownerUserId:7,items:tasks}},
  ]});
  t.after(app.close);
  const $ = sel => app.document.querySelector(sel);
  const click = async sel => { $(sel).click(); await settle(); };
  app.evaluate("settingsRouteMotion.matches=true; switchView('"+view+"')");
  await settle();
  if (view === 'settings') await click('#feishuAppTab');
  app.evaluate("state.data.projects=[{id:'edu',name:'课程'},{id:'other',name:'其他'}]; state.projectFilter='edu'");
  assert.ok($('#fsLoops'));
  assert.ok(!app.router.calls.some(c=>c.path===loops));
  const before = app.router.calls.length;
  t.after(() => {
    const network = app.router.calls.slice(before);
    assert.deepEqual(network.filter(c => c.path.startsWith('/api/runners') || c.path === base + '/runner-check').map(c => c.path), []);
  });
  await click('#fsLoops');
  return {...app,$,click};
}

test('creating a private LOOP only submits explicit fixed fields in the current project', async t => {
  const a=await open(t,'knowledge');
  a.router.post(loops,{ownerUserId:7,id:'tsk'});
  a.$('#fsRead input').value=url;
  await a.click('#fsLoopNew');
  const get = name => a.$('#fsLoopForm').elements.namedItem(name);
  assert.equal(get('url').value,url);
  assert.equal(get('runner'),null);
  assert.equal(get('sandbox'),null);
  assert.match(a.$('#fsLoopForm').textContent,/平台使用你的飞书应用/);
  assert.doesNotMatch(a.$('#fsLoopForm').textContent,/执行机器|沙箱|Docker|系统轻量隔离/);
  assert.ok(a.router.calls.some(c => c.path === '/api/assistant/models'));
  get('model').value='codex:test';
  get('question').value='Private question';
  get('interval').value='60';
  const send = '#fsLoopForm button[type=submit]';
  const writes = () => a.router.calls.filter(c=>c.path===loops && c.method==='POST');
  await a.click(send);
  assert.equal(writes().length,0);
  await a.click('#fsLoopForm input[name=consent]');
  a.evaluate("state.projectFilter='other'");
  await a.click(send);
  assert.equal(writes().length,0);
  assert.match(a.$('#fsLoopForm [role=alert]').textContent,/项目已变更/);
  a.evaluate("state.projectFilter='edu'");
  await a.click(send);
  assert.equal(writes().length,1);
  const {expiresAt,...payload}=writes()[0].body;
  assert.ok(Date.parse(expiresAt)>Date.now()+3600000);
  assert.deepEqual(payload,{projectId:'edu',url,question:'Private question',model:'codex:test',intervalMinutes:60,version:5,ownerUserId:7});
  assert.doesNotMatch(JSON.stringify(a.window.localStorage),/PrivateLink|Private question/);
});

test('results are fetched on demand, rendered as plain text, and cleared on account change', async t => {
  const a=await open(t,'settings',[task]);
  assert.match(a.$('#fsLoopPanel').textContent,/codex:test.*由平台处理/);
  assert.doesNotMatch(a.$('#fsLoopPanel').textContent,/Docker|系统轻量隔离|云端|重新创建并确认/);
  const endpoint=loops+'/tsk/result';
  a.router.post(endpoint,{ownerUserId:7,id:'tsk',answer:'<img src=x> Private reply',model:'codex:test',lastRunAt:task.lastRunAt});
  assert.equal(a.router.calls.some(c=>c.path===endpoint),false);
  await a.click('#fsLoopPanel [data-result]');
  assert.equal(a.$('#fsLoopPanel .fs-text').textContent,'<img src=x> Private reply');
  assert.equal(a.$('#fsLoopPanel img'),null);
  assert.doesNotMatch(a.$('#fsLoopPanel').textContent,/Docker|系统轻量隔离|云端/);
  assert.deepEqual(a.router.calls.find(c=>c.path===endpoint).body,{ownerUserId:7});
  a.window.dispatchEvent(new a.window.StorageEvent('storage',{key:'agentflow.feishu-app-changed'}));
  assert.equal(a.$('#fsLoopPanel'),null);
  assert.doesNotMatch(JSON.stringify(a.window.localStorage),/Private reply|Private question/);
});

test('revoked entries hide private fields, stop and delete require owner confirmation', async t => {
  const a=await open(t,'settings',[task]);
  const endpoint=loops+'/tsk';
  a.router.post(endpoint+'/stop',{ownerUserId:7,id:'tsk'});
  a.router.post(endpoint+'/delete',{ownerUserId:7,id:'tsk'});
  a.router.get(loops,{ownerUserId:7,items:[{...task,projectName:'',state:'revoked',enabled:false,runnerId:'old-host',sandbox:'native',driver:'old-driver'}]});
  await a.click('#fsLoopPanel [data-stop]');
  assert.equal(a.router.calls.some(c=>c.path===endpoint+'/stop'),false);
  await a.click('#confirmOkBtn');
  assert.deepEqual(a.router.calls.find(c=>c.path===endpoint+'/stop').body,{ownerUserId:7});
  assert.ok(a.$('#fsLoopPanel [data-delete]'));
  assert.equal(a.$('#fsLoopPanel [data-result]'),null);
  assert.equal(a.$('#fsLoopPanel [data-stop]'),null);
  assert.match(a.$('#fsLoopPanel').textContent,/授权已失效，请重新创建并确认/);
  assert.doesNotMatch(a.$('#fsLoopPanel').textContent,/old-host|old-driver|系统轻量隔离/);
  assert.doesNotMatch(a.$('#fsLoopPanel').textContent,/Private question|课程|PrivateLink/);
  await a.click('#fsLoopPanel [data-delete]');
  await a.click('#confirmOkBtn');
  assert.deepEqual(a.router.calls.find(c=>c.path===endpoint+'/delete').body,{ownerUserId:7});
});

test('no project disables creation and a different owner cannot populate the view', async t => {
  const a=await open(t);
  a.evaluate("state.projectFilter=''");
  await a.click('#fsLoopNew');
  assert.match(a.$('#fsLoopPanel').textContent,/选择.*项目/);
  assert.equal(a.$('#fsLoopForm'),null);
  a.router.get(loops,{ownerUserId:8,items:[task]});
  await a.click('#fsLoopCancel');
  assert.ok(a.$('#fsLoopPanel').hidden);
  assert.doesNotMatch(a.$('#fsLoopPanel').textContent,/Private question|PrivateLink/);
});

test('a fresh denial removes previous project and task details before displaying an error', async t => {
  const a=await open(t,'settings',[task]);
  a.router.post(loops+'/tsk/result',{code:'feishu_loop_denied',error:'已失效'},403);
  await a.click('#fsLoopPanel [data-result]');
  assert.match(a.$('#fsLoopPanel').textContent,/已失效/);
  assert.doesNotMatch(a.$('#fsLoopPanel').textContent,/Private question|课程|PrivateLink/);
  assert.equal(a.$('#fsLoopPanel .fs-text'),null);
});
