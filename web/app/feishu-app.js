// The credential editor and reader share one short-lived, account-bound view.
// Keep test tickets, pasted links and document data out of application state.
window.FeishuApp = (() => {
  'use strict';
  const endpoint = '/api/me/feishu-app';
  const changeKey = 'agentflow.feishu-app-changed';
  let current;
  const userId = () => state.currentUser?.isGuest ? null : state.currentUser?.id;
  const stale = () => lfT('账号或应用已变更，请刷新页面。', 'Your account or app changed. Reload the page.');
  const post = (data, method = 'POST') => ({method, body: JSON.stringify(data)});
  function notify() {
    $('#chatNextFrame')?.contentWindow?.postMessage({type: 'agentflow-feishu-app-changed'}, location.origin);
    try { localStorage.setItem(changeKey, String(Date.now())); } catch {}
  }
  function clear() {
    if (!current) return;
    current.controller.abort();
    current.root.replaceChildren();
    current = null;
  }
  function invalidateView() {
    if (!current) return;
    const root = current.root;
    clear();
    root.textContent = stale();
  }
  window.addEventListener('storage', event => { if (!event.key || event.key === changeKey) invalidateView(); });
  window.addEventListener('pagehide', invalidateView);

  async function mount(root, render) {
    clear();
    const owner = userId();
    if (!owner || !root) return;
    const controller = new AbortController();
    const active = () => current?.controller === controller && root.isConnected && userId() === owner;
    current = {root, controller};
    const request = async (path, options) => {
      try {
        return await api(endpoint + path, {...options, cache:'no-store', redirect:'error', signal:controller.signal});
      } catch (error) {
        if (active() && (error.status === 401 || ['feishu_account_changed', 'feishu_session', 'feishu_version'].includes(error.code))) {
          invalidateView();
        }
        throw error;
      }
    };
    root.innerHTML = `<p class="fs-note" role="status">${lfT('正在读取飞书应用…', 'Loading Feishu app…')}</p>`;
    let status;
    try {
      status = await request('', {silent:true});
    } catch {
      if (!active()) return;
      root.innerHTML = `<div class="fs-line"><span role="alert">${lfT('无法获取飞书应用状态。','Unable to load Feishu app status.')}</span>
        <button class="button small" type="button">${lfT('重试','Retry')}</button></div>`;
      root.querySelector('button').onclick = () => mount(root, render);
      return;
    }
    if (!active()) return;
    if (status?.ownerUserId !== owner) {
      root.textContent = stale();
      return;
    }
    render({root, owner, request, active, signal:controller.signal}, status);
  }

  function mountTabs(panel) {
    clear();
    panel.insertAdjacentHTML('beforebegin', `<div class="credential-filter fs-tabs" role="tablist" aria-label="${lfT('个人配置','Personal settings')}">
      <button type="button" role="tab" class="active" id="credentialTab" aria-selected="true" aria-controls="credentialPanel">${lfT('Git 与执行器','Git and executors')}</button>
      <button type="button" role="tab" id="feishuAppTab" aria-selected="false" aria-controls="feishuAppPanel">${lfT('飞书应用','Feishu app')}</button>
    </div>`);
    panel.setAttribute('role', 'tabpanel');
    panel.setAttribute('aria-labelledby', 'credentialTab');
    panel.insertAdjacentHTML('afterend', '<section id="feishuAppPanel" role="tabpanel" aria-labelledby="feishuAppTab" data-i18n-skip hidden></section>');
    const feishu = panel.nextElementSibling;
    const tabs = panel.previousElementSibling.querySelectorAll('button');
    for (const tab of tabs) tab.onclick = () => {
      if (tab.classList.contains('active')) return;
      for (const button of tabs) {
        button.classList.toggle('active', button === tab);
        button.setAttribute('aria-selected', String(button === tab));
      }
      panel.hidden = tab.id === 'feishuAppTab';
      feishu.hidden = !panel.hidden;
      if (feishu.hidden) clear();
      else mount(feishu, settings);
    };
  }

  function errorText(error, fallback) {
    switch (error.code) {
      case 'feishu_conflict': return lfT('该 App ID 已被绑定，或应用状态已变更。请刷新后重试。','The App ID is already bound or the app changed. Reload and retry.');
      case 'feishu_verification_expired': return lfT('验证已过期，请重新测试连接。','Verification expired. Test the connection again.');
      case 'feishu_denied': return lfT('应用无权读取或内容已变更。请核对原文和应用已有的访问权限。','Access was denied or the content changed. Check the original document and existing app access.');
      case 'feishu_key_unavailable': return lfT('服务端加密密钥不可用，请联系平台管理员。','The encryption key is unavailable. Contact your administrator.');
      case 'feishu_busy':
      case 'feishu_unavailable': return lfT('服务暂不可用，请稍后重试。','Service temporarily unavailable. Try again later.');
      default: return fallback;
    }
  }
  function mountAudit({root, request, owner, active}) {
    const box = document.createElement('details');
    box.id = 'fsAudit';
    box.className = 'fs-card';
    box.innerHTML = `<summary><strong>${lfT('近期操作','Recent activity')}</strong>
      <span class="fs-note">${lfT('仅本人可见 · 最近 50 条 · 保留 30 天','Only you · Last 50 events · Retained for 30 days')}</span></summary>
      <div class="fs-audit-events"></div>`;
    root.append(box);
    const list = box.querySelector('.fs-audit-events');
    async function load() {
      // Every expansion gets a new node. A late reply cannot repopulate a
      // collapsed, replaced or freshly reopened list in the same account.
      const pending = document.createElement('p');
      pending.setAttribute('role','status');
      pending.textContent = lfT('正在加载操作记录…','Loading activity…');
      list.replaceChildren(pending);
      const data = await request('/audit', {silent:true}).catch(() => null);
      if (!active() || !box.open || !pending.isConnected) return;
      if (data && data.ownerUserId !== owner) return invalidateView();
      if (!Array.isArray(data?.events)) {
        list.innerHTML = `<div class="fs-line"><span role="alert">${lfT('无法获取操作记录。','Could not load activity.')}</span>
          <button type="button" class="button small">${lfT('重试','Retry')}</button></div>`;
        list.querySelector('button').onclick = load;
        return;
      }
      const events = data.events.slice(0,50).filter(event => event && typeof event.success === 'boolean');
      if (!events.length) {
        pending.textContent = lfT('最近 30 天暂无操作记录。','No activity in the last 30 days.');
        return;
      }
      list.innerHTML = auditRows(events);
    }
    box.ontoggle = () => {
      if (box.open && active() && box.isConnected) load();
      else list.replaceChildren();
    };
  }

  // Only known labels, bounded numbers and opaque identifiers are displayed.
  function auditRows(events) {
    const actions = {
      test:lfT('测试连接','Test connection'), bind:lfT('绑定应用','Connect app'), rotate:lfT('更换密钥','Replace secret'),
      enable:lfT('启用应用','Enable app'), disable:lfT('停用应用','Disable app'), read:lfT('读取文档','Read document'),
      media:lfT('获取图片或附件','Fetch media'), catalog:lfT('浏览知识空间','Browse spaces'),
      'runner-check':lfT('检查执行环境','Check isolation'), analyze:lfT('私有分析','Private analysis'),
      'loop-create':lfT('创建定时 LOOP','Create schedule'), 'loop-stop':lfT('停止定时 LOOP','Stop schedule'),
      'loop-delete':lfT('删除定时 LOOP','Delete schedule'), 'loop-result':lfT('查看 LOOP 结果','View LOOP result'),
    };
    const stages = {
      authorize:lfT('权限校验','Authorization'), isolation:lfT('环境隔离','Isolation'), read:lfT('读取资料','Reading'),
      model:lfT('模型分析','Model analysis'), delivery:lfT('交付结果','Delivery'), complete:lfT('完成','Complete'),
    };
    const hashes = {
      appHash:lfT('应用哈希','App hash'), projectHash:lfT('项目哈希','Project hash'),
      resourceHash:lfT('资源哈希','Resource hash'), runnerHash:lfT('机器哈希','Runner hash'),
    };
    const date = new Intl.DateTimeFormat(lfT('zh-CN','en-US'), {dateStyle:'medium',timeStyle:'medium'});
    const field = (label, value) => value ? `<dt>${label}</dt><dd>${escapeHTML(value)}</dd>` : '';
    return events.map(event => {
      const time = Number.isSafeInteger(event.createdUs) && event.createdUs > 0 ? new Date(Math.floor(event.createdUs/1000)) : null;
      const action = Object.hasOwn(actions,event.action) ? actions[event.action] : lfT('其他操作','Other activity');
      const stage = Object.hasOwn(stages,event.stage) ? stages[event.stage] : '';
      const source = event.source === 'loop' ? lfT('定时 LOOP','Scheduled LOOP') : event.source === 'browser' ? lfT('浏览器','Browser') : '';
      const sandbox = event.sandbox === 'docker' ? 'Docker' : event.sandbox === 'native' ? lfT('系统轻量隔离','Native isolation') : '';
      return `<details class="fs-audit-event">
        <summary><span>${action}</span>${time ? `<time datetime="${time.toISOString()}">${date.format(time)}</time>` : '<time>—</time>'}
          <span class="hui-badge" data-size="sm" data-tone="${event.success?'success':'error'}">${event.success?lfT('成功','Success'):lfT('失败','Failed')}</span></summary>
        <dl>
          ${field(lfT('来源','Source'),source)}
          ${field(lfT('阶段','Stage'),stage)}
          ${field(lfT('隔离方式','Isolation'),sandbox)}
          ${Number.isSafeInteger(event.version) && event.version > 0 ? field(lfT('应用版本','App version'),event.version) : ''}
          ${Object.entries(hashes).map(([key,label]) => /^[0-9a-f]{16}$/i.test(event[key]) ? field(label,event[key]) : '').join('')}
          ${/^[a-z2-7]{26}$/i.test(event.id) ? field(lfT('事件 ID','Event ID'),event.id) : ''}
        </dl>
      </details>`;
    }).join('');
  }

  function settings(ctx, status, editing = !status.configured) {
    const {root, owner, request, active} = ctx;
    const {configured, enabled, version, appId} = status;
    const title = !configured ? lfT('绑定我的飞书应用','Connect my Feishu app')
      : editing ? lfT('更换密钥','Replace secret') : lfT('我的飞书应用','My Feishu app');
    const label = !configured ? lfT('待配置','Not set up') : enabled ? lfT('已启用','Enabled') : lfT('已停用','Disabled');
    const saveText = configured ? lfT('保存新密钥','Save new secret') : lfT('保存并启用','Save and enable');
    const scope = configured && !enabled
      ? lfT('所有项目已暂停使用。App ID 仍归你独占，重新启用后在所有项目恢复。','Paused in all projects. The App ID remains yours. Enabling restores access in all projects.')
      : lfT('一次绑定，在所有项目中自动生效，包括新建和后来加入的项目。','Connect once for all projects, including those you create or join later.');
    root.innerHTML = `<section class="fs-card">
      <div class="fs-section">
        <div class="fs-line"><h2>${title}</h2><span class="hui-badge" data-size="sm" data-tone="${enabled?'success':'muted'}">${label}</span></div>
        <p>${lfT('LoopForge 平台通过你的应用读取飞书文档，无需另装工具。每个 App ID 只能绑定一个账号，仅本人使用。','LoopForge reads Feishu documents through your app. No extra installation is needed. Each App ID belongs to one account and only you can use it.')}</p>
      </div>
      <div class="fs-section">
        ${editing ? `<h3>${lfT('填写应用凭据','Enter app credentials')}</h3>
          <p>${lfT('在','Open the')} <a href="https://open.feishu.cn/app" target="_blank" rel="noopener noreferrer">${lfT('飞书开发者后台','Feishu Developer Console')}</a>${lfT('打开自己的企业自建应用，从「凭证与基础信息」获取凭据。',' and find Credentials & Basic Info in your custom enterprise app.')}</p>
          <div class="fs-fields">
            <label>App ID<input id="fsAppId" autocomplete="off" spellcheck="false" placeholder="cli_…" ${configured?`readonly value="${escapeHTML(appId)}"`:''}></label>
            <label>App Secret<input id="fsSecret" type="password" autocomplete="new-password" placeholder="${lfT('仅用于测试和加密保存','For verification and encrypted storage')}"></label>
          </div>
          <div class="fs-line">
            <span class="fs-note">${lfT('测试只验证凭据，不代表能读取具体文档。','Testing verifies credentials only. Document access is checked separately.')}</span>
            <button type="button" class="button small" id="fsTest" disabled>${lfT('测试连接','Test connection')}</button>
          </div>`
        : `<div class="fs-line"><strong>App ID</strong><code>${escapeHTML(appId)}</code>
          <button type="button" id="fsRotate" class="button small">${lfT('更换密钥','Replace secret')}</button></div>
          <p>${lfT('App Secret 已加密保存，不可查看。','App Secret is encrypted and cannot be displayed.')}</p>`}
        <div role="status" class="fs-status"></div>
      </div>
      <div class="fs-section">
        <h3>${lfT('只用现有权限','Existing access only')}</h3>
        <p>${lfT('仅按应用在飞书中已有的权限读取，不申请新权限。应用可读的文档和知识空间可能与你个人能打开的不同。图片、附件单独检查。','Read-only access uses existing app permissions. No new permissions are requested. The app may see different documents and spaces than you do. Images and attachments are checked separately.')}</p>
        <h3>${lfT('所有项目','All projects')}</h3><p>${scope}</p>
      </div>
      <footer class="fs-line">
        ${editing ? `${configured?`<button type="button" class="button" id="fsCancel">${lfT('取消','Cancel')}</button>`:''}
          <button type="button" class="button primary" id="fsSave" disabled>${saveText}</button>`
        : `<button type="button" id="fsToggle" class="button ${enabled?'danger-outline':'primary'}">${enabled?lfT('停用应用','Disable app'):lfT('重新启用','Enable app')}</button>
          ${enabled?`<button type="button" id="fsOpenReader" class="button primary">${lfT('读取飞书文档','Read a Feishu document')}</button>`:''}`}
      </footer>
    </section>`;
    const find = selector => root.querySelector(selector);
    const message = find('.fs-status');
    mountAudit(ctx);
    function show(text, error = false) {
      message.textContent = text;
      message.classList.toggle('fs-error', error);
    }
    function busy(value) {
      root.querySelectorAll('button,input').forEach(el => { el.disabled = value; });
    }
    async function save(path, options) {
      if (!active()) return;
      busy(true);
      show(lfT('正在保存…','Saving…'));
      try {
        const next = await request(path, options);
        notify();
        if (!active()) return;
        if (next.ownerUserId !== owner) { root.textContent = stale(); return; }
        settings(ctx, next);
        toast(next.enabled ? lfT('飞书应用已在所有项目生效。','Feishu app enabled in all projects.') :
          lfT('飞书应用已在所有项目停用。','Feishu app disabled in all projects.'), 'ok');
      } catch (error) {
        if (!active()) return;
        busy(false);
        if (editing) invalidate();
        show(errorText(error, lfT('未能保存，请刷新页面检查当前状态后重试。','Could not save. Reload and check the app status before retrying.')), true);
      }
    }
    if (!editing) {
      window.FeishuLoops?.mount(ctx, status);
      find('#fsRotate').onclick = () => settings(ctx, status, true);
      if (enabled) find('#fsOpenReader').onclick = () => switchView('knowledge');
      find('#fsToggle').onclick = async () => {
        if (enabled && !await afConfirm({danger:true, title:lfT('停用飞书应用？','Disable Feishu app?'),
          message:lfT('所有项目将停止使用此应用。App ID 仍归你独占。','All projects will stop using this app. The App ID will remain yours.'),
          confirmText:lfT('停用应用','Disable app')})) return;
        return save(enabled ? '/disable' : '/enable', post({ownerUserId:owner, version}));
      };
      return;
    }

    const id = find('#fsAppId'), secret = find('#fsSecret'), test = find('#fsTest'), submit = find('#fsSave');
    let ticket;
    function invalidate() {
      ticket = null;
      show('');
      submit.disabled = true;
      test.disabled = !id.value.trim() || !secret.value.trim();
    }
    id.oninput = secret.oninput = invalidate;
    if (configured) find('#fsCancel').onclick = () => settings(ctx, status);
    test.onclick = async () => {
      if (!active()) return;
      const options = post({ownerUserId:owner, appId:id.value.trim(), appSecret:secret.value.trim(), version});
      secret.value = '';
      busy(true);
      show(lfT('正在测试连接…','Testing connection…'));
      try {
        const result = await request('/test', options);
        if (!active()) return;
        if (result?.ownerUserId !== owner) { root.textContent = stale(); return; }
        if (!result?.ticket) throw new Error();
        ticket = result.ticket;
        show(lfT('连接成功，点击保存以完成配置。','Connected. Save to finish setup.'));
      } catch (error) {
        if (active()) show(errorText(error, lfT('连接失败，请检查 App ID 和 App Secret 后重试。','Connection failed. Check the App ID and App Secret.')), true);
      } finally {
        if (active()) {
          busy(false);
          test.disabled = true;
          submit.disabled = !ticket;
        }
      }
    };
    submit.onclick = () => {
      if (!ticket) return;
      const options = post({ownerUserId:owner, ticket}, configured ? 'POST' : 'PUT');
      ticket = null;
      return save(configured ? '/rotate' : '', options);
    };
  }

  function mountCatalog(ctx, status, accept, openDocument) {
    const {root, owner, active, request} = ctx;
    const toggle = root.querySelector('#fsBrowse'), panel = root.querySelector('#fsCatalog');
    const browse = lfT('浏览可见知识空间', 'Browse accessible spaces');
    function close() {
      panel.replaceChildren();
      panel.hidden = true;
      toggle.setAttribute('aria-expanded', 'false');
      toggle.textContent = browse;
    }

    // Keep only the current branch and page cursors, never prefetch children.
    async function load(page) {
      const {spaceId, parent, title, up, cursors} = page;
      const cursor = cursors.at(-1);
      panel.innerHTML = `<div class="fs-line">
        ${up ? `<button type="button" class="kb-btn xs" data-fs-up>${lfT('返回上层', 'Up one level')}</button>` : ''}
        <strong>${escapeHTML(title)}</strong>
      </div><div class="fs-catalog-items" role="status">${lfT('正在读取目录…','Loading…')}</div>`;
      if (up) panel.querySelector('[data-fs-up]').onclick = () => load(up);
      const list = panel.querySelector('.fs-catalog-items');
      let data;
      try {
        data = await request('/catalog', post({ownerUserId:owner, version:status.version, spaceId, parent, cursor}));
      } catch (error) {
        if (!active() || !list.isConnected) return;
        // A denied catalog can also mean that the binding changed on another device.
        if (error.code === 'feishu_denied') {
          const latest = await request('', {silent:true}).catch(() => null);
          if (!active() || !list.isConnected || (latest && !accept(latest))) return;
        }
        list.innerHTML = `<div class="fs-line"><span>${lfT('应用无法列出此目录。仍可粘贴链接读取有权访问的文档。','The app cannot list this folder. You can still paste a link to a document it can read.')}</span>
          <button type="button" class="kb-btn xs">${lfT('重试','Retry')}</button></div>`;
        list.querySelector('button').onclick = () => load(page);
        return;
      }
      if (!active() || !list.isConnected || !accept(data)) return;
      list.textContent = data.items?.length ? '' : lfT('没有可见条目。','No items are visible.');
      for (const item of data.items || []) {
        const space = item.type === 'space';
        const readable = ['docx','sheet'].includes(item.type);
        const type = space ? lfT('知识空间','Space') : item.type === 'docx' ? lfT('文档','Document')
          : item.type === 'sheet' ? lfT('电子表格','Sheet') : `${item.type} · ${lfT('暂不支持读取','Unsupported')}`;
        const row = document.createElement('div');
        row.className = 'fs-line fs-catalog-item';
        row.innerHTML = `<span>${escapeHTML(item.title)} <small class="fs-note">${escapeHTML(type)}</small></span>
          ${readable ? `<button type="button" class="kb-btn xs soft" data-fs-read>${lfT('读取','Read')}</button>` : ''}
          ${space || item.hasChild ? `<button type="button" class="kb-btn xs" data-fs-enter>${space?lfT('进入','Open'):lfT('查看下级','Browse children')}</button>` : ''}`;
        list.append(row);
        if (space || item.hasChild) row.querySelector('[data-fs-enter]').onclick = () => load({
          spaceId:space ? item.id : spaceId, parent:space ? '' : item.id, title:item.title, up:page, cursors:[''],
        });
        if (readable) row.querySelector('[data-fs-read]').onclick = () => openDocument('https://feishu.cn/wiki/' + encodeURIComponent(item.id));
      }
      if (data.next || cursor) {
        const nav = document.createElement('div');
        nav.className = 'fs-line fs-catalog-pages';
        nav.innerHTML = `<button type="button" class="kb-btn xs" ${cursor?'':'disabled'}>${lfT('上一页','Previous')}</button>
          <span>${lfT(`第 ${cursors.length} 页`,`Page ${cursors.length}`)}</span>
          <button type="button" class="kb-btn xs" ${data.next?'':'disabled'}>${lfT('下一页','Next')}</button>`;
        nav.firstElementChild.onclick = () => load({...page, cursors:cursors.slice(0,-1)});
        nav.lastElementChild.onclick = () => load({...page, cursors:[...cursors,data.next]});
        panel.append(nav);
      }
    }
    toggle.onclick = () => {
      if (!panel.hidden) return close();
      panel.hidden = false;
      toggle.setAttribute('aria-expanded','true');
      toggle.textContent = lfT('收起目录', 'Close browser');
      load({spaceId:'', parent:'', title:lfT('应用可见的知识空间','Spaces visible to this app'), cursors:['']});
    };
    close();
    return close;
  }

  function reader(ctx, status) {
    const {root, owner, active, request, signal} = ctx;
    if (!status.configured || !status.enabled) {
      root.replaceChildren();
      return;
    }
    root.innerHTML = `<section class="fs-card fs-reader">
      <div class="fs-line"><h2>${lfT('读取飞书文档','Read a Feishu document')}</h2>
        <span class="fs-note">${lfT('仅本人可见','Visible only to you')} · <code>${escapeHTML(status.appId)}</code></span>
        <button class="kb-btn xs" type="button" id="fsManage">${lfT('管理应用','Manage app')}</button>
      </div>
      <form class="fs-line" id="fsRead">
        <input type="url" required autocomplete="off" spellcheck="false" aria-label="${lfT('飞书链接','Feishu link')}" placeholder="${lfT('粘贴飞书云文档或知识库链接','Paste a Feishu document or wiki link')}">
        <button type="submit" class="kb-btn primary">${lfT('读取','Read')}</button>
      </form>
      <button id="fsBrowse" type="button" class="kb-btn xs soft" aria-expanded="false" aria-controls="fsCatalog"></button>
      <div id="fsCatalog" hidden></div>
      <div class="fs-status" role="status"></div>
      <div id="fsResult"></div>
    </section>`;
    root.querySelector('#fsManage').onclick = () => gotoCredential('feishuApp');
    const form = root.querySelector('form'), input = form.querySelector('input'), button = form.querySelector('button');
    const result = root.querySelector('#fsResult'), message = root.querySelector('.fs-status');
    function accept(data) {
      if (data?.ownerUserId === owner && data.version === status.version && data.appId === status.appId) return true;
      invalidateView();
      return false;
    }
    const browse = root.querySelector('#fsBrowse');
    window.FeishuLoops?.mount(ctx, status, () => input.value);
    const closeCatalog = mountCatalog(ctx, status, accept, url => {
      if (button.disabled) return;
      input.value = url;
      form.requestSubmit();
    });
    const objectURLs = new Set();
    function reset() {
      for (const url of objectURLs) URL.revokeObjectURL(url);
      objectURLs.clear();
      result.replaceChildren();
      message.textContent = '';
      message.classList.remove('fs-error');
    }
    signal.addEventListener('abort', reset, {once:true});
    input.oninput = reset;
    form.onsubmit = async event => {
      event.preventDefault();
      const url = input.value.trim();
      if (!active() || !url || button.disabled) return;
      closeCatalog();
      reset();
      button.disabled = input.disabled = browse.disabled = true;
      message.textContent = lfT('正在读取…','Reading…');
      try {
        const doc = await request('/read', post({ownerUserId:owner, version:status.version, url}));
        if (!active() || !accept(doc)) return;
        message.textContent = doc.partial ? lfT('部分内容未读取，已显示可读部分。','Some content was unavailable. Showing what could be read.') : '';
        result.innerHTML = `<div class="fs-line"><h3>${escapeHTML(doc.title || lfT('飞书文档','Feishu document'))}</h3>
          <button type="button" class="kb-btn xs">${lfT('清除','Clear')}</button></div>
          <div class="fs-text">${escapeHTML(doc.text)}</div>`;
        result.querySelector('button').onclick = () => { reset(); input.value = ''; input.focus(); };
        (doc.items || []).forEach((item, index) => {
          const image = item.kind === 'image';
          const available = (image || item.kind === 'attachment') && item.status === 'available' && item.mediaRef;
          const row = document.createElement('div');
          row.className = 'fs-line fs-media';
          row.innerHTML = `<span>${escapeHTML(item.name || item.kind)}</span>
            <span class="fs-note">${escapeHTML(item.detail || (available ? '' : lfT('未读取','Not read')))}</span>
            ${available ? `<button class="kb-btn xs" type="button">${image ? lfT('查看图片','View image') : lfT('下载附件','Download')}</button>` : ''}`;
          result.append(row);
          if (!available) return;
          const action = row.querySelector('button');
          action.onclick = async () => {
            if (!active() || !row.isConnected) return;
            action.disabled = true;
            try {
              const blob = await request('/media', {...post({ownerUserId:owner, url, version:doc.version, index, mediaRef:item.mediaRef}), responseType:'blob'});
              if (!active() || !row.isConnected) return;
              const src = URL.createObjectURL(blob);
              objectURLs.add(src);
              if (image) {
                const preview = new Image();
                preview.alt = item.name || lfT('文档图片','Document image');
                preview.onload = () => { row.querySelector('.fs-note').textContent = lfT('已加载','Loaded'); };
                preview.onerror = () => { row.querySelector('.fs-note').textContent = lfT('无法预览此图片。','Cannot preview this image.'); };
                preview.src = src;
                row.append(preview);
                action.remove();
              } else {
                const a = document.createElement('a');
                a.download = item.name || 'attachment';
                a.href = src;
                a.click();
                row.querySelector('.fs-note').textContent = lfT('已请求下载','Download requested');
                setTimeout(() => { URL.revokeObjectURL(src); objectURLs.delete(src); }, 1000);
              }
            } catch (error) {
              if (active() && row.isConnected) row.querySelector('.fs-note').textContent =
                errorText(error, lfT('下载失败，请重新读取文档。','Download failed. Read the document again.'));
            } finally {
              action.disabled = false;
            }
          };
        });
      } catch (error) {
        if (!active()) return;
        message.classList.add('fs-error');
        message.textContent = errorText(error, lfT('读取失败，请检查飞书链接和应用状态。','Could not read the document. Check the link and app status.'));
      } finally {
        if (active()) button.disabled = input.disabled = browse.disabled = false;
      }
    };
  }

  return {mountTabs, mountReader:root => mount(root, reader), clear, signedOut() { clear(); notify(); }};
})();
