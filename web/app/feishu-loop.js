// Personal schedules live only in this account-bound view. In particular, no
// URL, draft, result or task identifier is written to browser storage.
window.FeishuLoops = (() => {
  'use strict';
  const t = (zh, en) => lfT(zh, en);
  const text = value => escapeHTML(String(value ?? ''));
  const changed = 'agentflow.feishu-schedules-changed';
  const post = data => ({method:'POST', body:JSON.stringify(data)});
  const date = value => new Date(value).toLocaleString(undefined, {dateStyle:'medium', timeStyle:'short'});
  const period = minutes => minutes % 1440 === 0 ? t(`每 ${minutes / 1440} 天`, `Every ${minutes / 1440} days`)
    : minutes % 60 === 0 ? t(`每 ${minutes / 60} 小时`, `Every ${minutes / 60} hours`)
    : t(`每 ${minutes} 分钟`, `Every ${minutes} minutes`);
  function project() {
    const id = state.projectFilter;
    return (state.data.projects || []).find(p => p.id === id && !p.restricted && !p.archivedAt);
  }
  function day(offset) {
    const now = new Date();
    now.setDate(now.getDate() + offset);
    return `${now.getFullYear()}-${String(now.getMonth()+1).padStart(2,'0')}-${String(now.getDate()).padStart(2,'0')}`;
  }
  function errorMessage(error) {
    switch (error.code) {
      case 'feishu_loop_input':
      case 'feishu_loop_scope':
      case 'feishu_loop_limit':
      case 'feishu_loop_time':
      case 'feishu_loop_denied':
      case 'feishu_loop_missing':
      case 'feishu_key_unavailable':
      case 'feishu_busy':
        return error.message;
      default:
        return t('操作未完成，请刷新列表后再试。','Could not complete the request. Refresh the list and try again.');
    }
  }

  function mount(ctx, binding, prefill = () => '') {
    const {root, request, owner, active, signal} = ctx;
    const box = document.createElement('section');
    box.className = 'fs-card fsl';
    box.innerHTML = `<div class="fs-line">
      <h2>${t('私有定时 LOOP', 'Private scheduled LOOPs')}</h2>
      <span class="fs-note">${t('仅本人可见，任务和结果不进入共享历史。', 'Only you can see these schedules and results. They stay out of shared history.')}</span>
      <button class="button small" type="button" id="fsLoops" aria-expanded="false" aria-controls="fsLoopPanel"></button>
      </div><div id="fsLoopPanel" hidden></div>`;
    root.append(box);
    const toggle = box.querySelector('#fsLoops'), panel = box.querySelector('#fsLoopPanel');
    const valid = () => active() && box.isConnected && !panel.hidden;
    let serial = 0, timer;
    function reset(close) {
      serial++;
      clearTimeout(timer);
      panel.replaceChildren();
      panel.hidden = close;
      toggle.setAttribute('aria-expanded', String(!close));
      toggle.textContent = close ? t('管理任务','Manage schedules') : t('收起','Collapse');
      return serial;
    }
    reset(true);
    signal.addEventListener('abort', () => reset(true), {once:true});
    window.addEventListener('storage', e => {
      if (e.key === changed && valid()) reset(true);
    }, {signal});
    toggle.onclick = () => panel.hidden ? list() : reset(true);

    async function call(path, data, epoch) {
      const response = await request('/loops' + path, data ? post({ownerUserId:owner, ...data}) : {silent:true});
      if (!valid() || serial !== epoch) return null;
      if (response?.ownerUserId !== owner) { reset(true); return null; }
      return response;
    }
    function notify() {
      try { localStorage.setItem(changed, String(Date.now())); } catch {}
    }

    async function list() {
      const epoch = reset(false);
      panel.innerHTML = `<div class="fs-line">
        <span class="fs-note">${binding.enabled ? t('所有项目 · 只保留最新一次结果', 'All projects · Latest result only') : t('应用已停用。重新启用后需重新创建任务。', 'App disabled. Create new schedules after re-enabling it.')}</span>
        <button type="button" class="button small" id="fsLoopRefresh">${t('刷新','Refresh')}</button>
        ${binding.enabled ? `<button type="button" class="button primary small" id="fsLoopNew">${t('新建任务','New schedule')}</button>` : ''}
      </div><div role="status" class="fs-note" data-loop-message>${t('正在读取任务…','Loading schedules…')}</div><div class="fsl-rows"></div>`;
      const note = panel.querySelector('[data-loop-message]'), rows = panel.querySelector('.fsl-rows');
      panel.querySelector('#fsLoopRefresh').onclick = list;
      if (binding.enabled) panel.querySelector('#fsLoopNew').onclick = create;
      try {
        const data = await call('', null, epoch);
        if (!data) return;
        const items = data.items || [];
        note.textContent = items.length ? '' : t('还没有私有任务。可按固定周期分析一篇飞书文档。','No private schedules yet. Analyze a Feishu document at a fixed interval.');
        for (const task of items) rows.append(row(task, epoch));
        const nextExpiry = Math.min(...items.filter(item => item.enabled).map(item => Date.parse(item.expiresAt)));
        const pending = items.some(task => ['pending','running'].includes(task.state));
        if (Number.isFinite(nextExpiry)) timer = setTimeout(() => {
          if (valid() && epoch === serial && (nextExpiry <= Date.now() || !panel.contains(document.activeElement))) list();
        }, Math.max(1000, Math.min(nextExpiry - Date.now(), pending ? 15000 : 300000)));
      } catch (err) {
        if (valid() && epoch === serial) note.textContent = errorMessage(err);
      }
    }

    function row(task, epoch) {
      const label = {
        pending:t('待运行','Pending'), running:t('运行中','Running'), ready:t('已完成','Ready'),
        failed:t('执行失败，下个周期重试','Failed, retry next cycle'), stopped:t('已停止','Stopped'),
        expired:t('已到期','Expired'), revoked:t('授权已失效','Access revoked'),
      }[task.state] || t('暂不可用','Unavailable');
      const tone = {ready:'success',running:'info',failed:'error',revoked:'warn'}[task.state] || 'muted';
      const node = document.createElement('article');
      node.innerHTML = `<div class="fs-line"><strong>${text(task.projectName || t('私有任务','Private schedule'))}</strong>
          <span class="hui-badge" data-size="sm" data-tone="${tone}">${label}</span>
          <span class="fs-note">${period(task.intervalMinutes)} · ${t('截止','Until')} ${text(date(task.expiresAt))}</span>
        </div>
        ${task.question ? `<p class="fsl-question">${text(task.question)}</p>
          <div class="fs-note">${text(task.model)} · ${task.sandbox === 'native' ? t('系统轻量隔离','Native sandbox') : 'Docker'} · ${text(task.runnerId || t('云端','Cloud'))}</div>
          <div class="fs-note">${text(task.url)}</div>` : ''}
        <div class="fs-line fsl-actions">
          <span class="fs-note">${task.nextRunAt && Date.parse(task.nextRunAt) < Date.parse(task.expiresAt) ? t('下次运行','Next run')+' '+text(date(task.nextRunAt)) : task.lastRunAt ? t('上次运行','Last run')+' '+text(date(task.lastRunAt)) : ''}</span>
          ${task.hasResult ? `<button class="button small hui-btn-soft" type="button" data-result>${t('查看结果','View result')}</button>` : ''}
          ${task.enabled ? `<button class="button small" type="button" data-stop>${t('停止','Stop')}</button>` : ''}
          <button type="button" class="button small danger-outline" data-delete>${t('删除','Delete')}</button>
        </div><div role="status" class="fs-note"></div>`;
      const path = '/' + encodeURIComponent(task.id);
      const msg = node.querySelector('[role=status]');
      const result = node.querySelector('[data-result]');
      if (result) result.onclick = async () => {
        const current = reset(false);
        panel.innerHTML = `<div class="fs-line"><strong>${t('私有结果','Private result')}</strong>
          <button type="button" class="button small" data-back>${t('返回任务','Back to schedules')}</button></div>
          <p data-question></p><p role="status">${t('正在核对原文和当前权限…','Rechecking the document and your access…')}</p>`;
        panel.querySelector('[data-back]').onclick = list;
        const message = panel.querySelector('[role=status]');
        try {
          const data = await call(path + '/result', {}, current);
          if (!data || data.id !== task.id) return;
          const remaining = Date.parse(task.expiresAt) - Date.now();
          if (!(remaining > 0)) return list();
          panel.querySelector('strong').textContent = task.projectName;
          panel.querySelector('[data-question]').textContent = task.question;
          message.textContent = [date(data.lastRunAt), data.model, ...(data.warnings || [])].join(' · ');
          const answer = document.createElement('div');
          answer.className = 'fs-text';
          answer.textContent = data.answer;
          panel.append(answer);
          timer = setTimeout(() => reset(true), Math.min(remaining, 300000));
        } catch (error) {
          if (current === serial && valid()) message.textContent = errorMessage(error);
        }
      };
      for (const button of node.querySelectorAll('[data-stop],[data-delete]')) button.onclick = async () => {
        clearTimeout(timer);
        const remove = button.hasAttribute('data-delete');
        if (!await afConfirm({danger:true,
          title:remove ? t('删除私有任务？','Delete private schedule?') : t('停止私有任务？','Stop private schedule?'),
          message:t('本次和后续执行都将停止，任务内容与结果将清除。此操作无法撤销。','Current and future runs will stop. Task content and results will be cleared permanently.'),
          confirmText:button.textContent})) return;
        if (!valid() || epoch !== serial) return;
        button.disabled = true;
        try {
          const data = await call(path + (remove ? '/delete' : '/stop'), {}, epoch);
          notify();
          if (data) list();
        } catch (error) {
          if (valid() && epoch === serial) msg.textContent = errorMessage(error);
        } finally { button.disabled = false; }
      };
      return node;
    }

    function create() {
      const epoch = reset(false);
      const selected = project();
      panel.innerHTML = `<div class="fs-line"><h3>${t('新建私有任务','New private schedule')}</h3>
        <button type="button" class="button small" id="fsLoopCancel">${t('取消','Cancel')}</button></div>`;
      panel.querySelector('#fsLoopCancel').onclick = list;
      if (!selected) {
        const note = document.createElement('p');
        note.textContent = t('请在工作台选择你有权访问的项目，再创建任务。','Choose an accessible project in the workbench before creating a schedule.');
        panel.append(note);
        return;
      }
      const form = document.createElement('form');
      form.id = 'fsLoopForm';
      form.autocomplete = 'off';
      form.innerHTML = `<p>${t('当前项目','Current project')} · <strong>${text(selected.name)}</strong></p>
        <div class="fs-fields">
          <label class="fsl-wide">${t('固定飞书链接','Fixed Feishu link')}
            <input name="url" type="url" required spellcheck="false" maxlength="2048" placeholder="https://…feishu.cn/docx/…"></label>
          <label class="fsl-wide">${t('每次分析的问题','Question for every run')}
            <textarea name="question" rows="2" maxlength="4000" required spellcheck="false" placeholder="${t('例如，列出本周到期的课程准备事项','List preparation tasks due this week')}"></textarea></label>
          <label>${t('执行机器','Execution machine')}<select name="runner" class="select">
            <option value="">${t('LoopForge 云端','LoopForge cloud')}</option></select></label>
          <label>${t('沙箱','Sandbox')}<select name="sandbox" class="select"><option value="docker">Docker</option>
            <option value="native">${t('系统轻量隔离','Native sandbox')}</option></select></label>
          <label class="fsl-wide">${t('个人模型','Personal model')}
            <select name="modelPicker" class="select"><option value="">${t('手动填写模型 ID','Enter a model ID')}</option></select>
            <input name="model" required maxlength="256" placeholder="codex:gpt-5.4" spellcheck="false" aria-label="${t('个人模型 ID','Personal model ID')}"></label>
          <label>${t('执行周期','Frequency')}<select class="select" name="interval">
            ${[15,30,60,120,360,720,1440,4320,10080].map(n => `<option value="${n}" ${n === 1440 ? 'selected' : ''}>${period(n)}</option>`).join('')}</select></label>
          <label>${t('截止日（本地时间 23:59）','End date (23:59 local time)')}
            <input type="date" name="end" required min="${day(0)}" max="${day(89)}" value="${day(7)}"></label>
        </div>
        <p class="fs-note" data-env-message>${t('仅使用云端或本人未共享的机器。无法执行时不会自动换机器。','Use the cloud or your own unshared machine. No automatic fallback.')}</p>
        <p>${t('创建后立即安排首次运行。只读取正文，不读取附件和工作区。即使退出登录也会继续执行，截止后清除内容与结果。','The first run is queued immediately. Only document text is read. Files and workspaces are excluded. Runs continue after sign-out. Task content and results are cleared on expiry.')}</p>
        <label class="fsl-consent"><input type="checkbox" name="consent" required>
          ${t('我同意定期将正文和问题发送给所选个人模型，可能产生费用。','I authorize sending the document text and question to this personal model on schedule. Charges may apply.')}</label>
        <div class="fs-line"><span class="fs-note fs-error" role="alert"></span>
          <button type="submit" class="button primary small">${t('创建并启用','Create and enable')}</button></div>`;
      panel.append(form);
      const control = name => form.elements.namedItem(name);
      const message = form.querySelector('[role=alert]');
      const submit = form.querySelector('[type=submit]');
      const picker = control('modelPicker'), model = control('model');
      control('url').value = prefill();
      control('url').focus();
      const current = () => valid() && serial === epoch && form.isConnected;
      const resetConsent = event => { if (event.target !== control('consent')) control('consent').checked = false; };
      form.addEventListener('input', resetConsent);
      form.addEventListener('change', resetConsent);
      picker.onchange = () => {
        model.hidden = !!picker.value;
        model.disabled = !!picker.value;
      };
      const opts = {silent:true, signal, cache:'no-store'};
      api('/api/runners?mine=1', opts).then(items => {
        if (!current()) return;
        for (const machine of items || []) {
          if (!machine.id || machine.ownerUserId !== owner || machine.sharedProjectIds?.length) continue;
          const suffix = machine.status === 'online' ? '' : t(' · 离线',' · Offline');
          control('runner').append(new Option((machine.name || machine.id) + suffix, machine.id));
        }
      }).catch(() => {
        if (current()) form.querySelector('[data-env-message]').textContent = t('个人机器列表暂不可用。可取消创建并稍后重试。','Personal machines could not be loaded. Cancel and try again later.');
      });
      api('/api/assistant/models', opts).then(data => {
        if (!current()) return;
        const engines = window.AgentFlowAssistantModels?.featureExecutors(data) || [];
        for (const engine of engines) {
          if (['codebuddy','cursor'].includes(engine.id)) continue;
          for (const item of engine.models || []) {
            if (!/:(?:default|auto)$/i.test(item.id)) picker.append(new Option(item.id, item.id));
          }
        }
      }).catch(() => {}); // Explicit IDs also support models absent from the catalog.
      form.onsubmit = async event => {
        event.preventDefault();
        if (submit.disabled || !current()) return;
        if (project()?.id !== selected.id) {
          message.textContent = t('当前项目已变更，请取消后重新创建。','The current project changed. Cancel and create a new schedule.');
          return;
        }
        const intervalMinutes = Number(control('interval').value);
        const end = new Date(control('end').value + 'T23:59:59');
        if (!(end.getTime() > Date.now() + intervalMinutes * 60000)) {
          message.textContent = t('截止时间须超过一个执行周期。','The end date must allow at least one full interval.');
          return;
        }
        const modelID = picker.value || model.value.trim();
        if (!/^[a-z0-9-]+:[^\s]+$/i.test(modelID)) {
          message.textContent = t('请输入带执行器前缀的具体模型 ID，例如 codex:gpt-5.4。','Enter a model ID with an executor prefix, such as codex:gpt-5.4.');
          return;
        }
        if (!control('consent').checked) return;
        const data = {url:control('url').value.trim(), question:control('question').value.trim(), projectId:selected.id,
          runnerId:control('runner').value, sandbox:control('sandbox').value, model:modelID,
          intervalMinutes, expiresAt:end.toISOString(), version:binding.version};
        const cancel = panel.querySelector('#fsLoopCancel');
        cancel.disabled = true;
        for (const el of form.elements) el.disabled = true;
        message.textContent = t('正在检查文档和执行权限…','Checking document and execution access…');
        try {
          const response = await call('', data, epoch);
          notify();
          if (response) list();
        } catch (error) {
          if (!current()) return;
          message.textContent = errorMessage(error);
          for (const el of form.elements) el.disabled = false;
          cancel.disabled = false;
          picker.onchange();
        }
      };
    }
  }
  return {mount};
})();
