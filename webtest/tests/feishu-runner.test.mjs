import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp, settle } from '../lib/load-app.mjs';

test('Feishu isolation probes only run on demand and show status from the pinned runner', async t => {
  const app = await loadApp();
  t.after(app.close);
  const endpoint = '/api/me/feishu-app/runner-check';
  app.router.get('/api/runners', [
    {id:'mine', name:'Laptop', ownerUserId:1, status:'online'},
    {id:'shared', name:'Shared', ownerUserId:1, status:'online', sharedProjectIds:['project-1']},
    {id:'offline', name:'Offline', ownerUserId:1, status:'offline'},
    {id:'other', name:'Other', ownerUserId:2, status:'online'},
  ]);
  app.router.get('/api/runners/default', {platformRunner:{name:'Platform runner',status:'online'}});
  app.router.post('/api/runners/bind-codes', { code:'BIND', expiresAt:'2099-01-01T00:00:00Z' });
  app.router.post(endpoint, ({body}) => ({
    ...body, version:'loopforge-lark/1', ready:body.mode==='docker', reason:body.mode==='docker'?'':'native_unavailable',
  }));
  await app.evaluate("state.currentUser={id:1}; state.currentView='runners'; refreshRunners()");
  const check = id => app.document.querySelector('[data-runner-feishu-check="'+id+'"]');
  const calls = () => app.router.calls.filter(c => c.path===endpoint).map(c=>c.body);
  assert.deepEqual(calls(),[]);
  assert.equal(check('other'),null);
  assert.ok(check('offline').disabled);
  assert.ok(check('shared').disabled);
  assert.ok(!check('mine').disabled);
  const mine = check('mine');
  mine.click();
  mine.click();
  await settle(5);
  assert.deepEqual(calls(), [
    {ownerUserId:1,runnerId:'mine',mode:'docker'},
    {ownerUserId:1,runnerId:'mine',mode:'native'},
  ]);
  const message = () => app.document.querySelector('#confirmMessage').textContent;
  assert.match(message(),/Laptop/);
  assert.match(message(),/Docker · loopforge-lark\/1 · 已就绪/);
  assert.match(message(),/系统轻量隔离不可用/);
  app.document.querySelector('#confirmOkBtn').click();
  await settle(5);
  app.router.post(endpoint, ({body}) => ({
    ...body, ownerUserId:2, version:'wrong-owner', ready:true,
  }));
  check('').click();
  await settle(5);
  assert.deepEqual(calls().slice(2),[
    {ownerUserId:1,runnerId:'',mode:'docker'},
    {ownerUserId:1,runnerId:'',mode:'native'},
  ]);
  assert.doesNotMatch(message(), /已就绪|wrong-owner/);
  assert.match(message(), /检查未完成/);
  app.document.querySelector('#confirmOkBtn').click();
  await settle(3);
  assert.equal(app.router.calls.filter(c => c.path.startsWith('/api/me/feishu-app') && c.path!==endpoint).length, 0);
});
