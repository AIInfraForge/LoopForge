import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp, settle } from '../lib/load-app.mjs';

test('runner cards and authentication help need no Feishu setup or isolation probes', async t => {
  const app = await loadApp();
  t.after(app.close);
  app.router.get('/api/runners', [
    {id:'mine', name:'Laptop', ownerUserId:1, status:'online', runtimes:[{provider:'codex',status:'online',authMode:'local'}]},
    {id:'shared', name:'Shared', ownerUserId:1, status:'online', sharedProjectIds:['project-1']},
    {id:'offline', name:'Offline', ownerUserId:1, status:'offline'},
    {id:'other', name:'Other', ownerUserId:2, status:'online'},
  ]);
  app.router.get('/api/runners/default', {platformRunner:{name:'Platform runner',status:'online'}});
  app.router.post('/api/runners/bind-codes', { code:'BIND', expiresAt:'2099-01-01T00:00:00Z' });
  await app.evaluate("state.currentUser={id:1}; state.currentView='runners'; refreshRunners()");
  const $ = sel => app.document.querySelector(sel);
  assert.ok($('.runner-platform-card'));
  assert.ok($('[data-runner-workspace-root="mine"]'));
  assert.ok($('[data-runner-share="shared"]'));
  assert.ok($('[data-remove-runner="offline"]'));
  assert.equal($('[data-runner-feishu-check]'),null);
  for (const card of app.document.querySelectorAll('.runner-card')) {
    assert.doesNotMatch(card.textContent, /飞书|Feishu|lark-cli/i);
  }
  $('[data-runner-auth-help]').click();
  await settle();
  assert.match($('#confirmMessage').textContent,/LoopForge 平台.*个人配置.*飞书应用/);
  assert.doesNotMatch($('#confirmMessage').textContent,/lark-cli|隔离检查/);
  $('#confirmOkBtn').click();
  await settle();
  assert.equal(app.router.calls.some(c => c.path.startsWith('/api/me/feishu-app')),false);
});
