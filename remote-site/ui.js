'use strict';
(() => {
  const $ = id => document.getElementById(id);
  const names = {codex:'Codex', dsh:'DSH'};
  const labels = {
    queued:'已排队', pending:'待 Mac 确认', running:'执行中', done:'已完成',
    failed:'未完成', canceled:'已取消', expired:'已过期'
  };
  const modes = {local:'仅 Mac 确认', read:'手机可确认只读任务', write:'手机可确认读写任务'};
  const hints = {
    queued:'等待电脑领取。电脑离线时，任务会保留到过期。',
    pending:'请在接收任务的 Mac 上核对并确认。', running:'正在执行，完成后自动更新。',
    done:'任务已完成，没有返回文字。', failed:'任务未完成，请在 Mac 上检查。',
    canceled:'这项任务已取消。', expired:'任务已过期，请先在 Mac 核对执行记录。'
  };
  const drafts = new Map(), cards = new Map();
  const api = window.desk;
  let devices = [], active = '', state = null, engine = '', review = null;
  let epoch = 0, fetching = false, sending = false, stale = false, toastTimer;
  const dialogs = [...document.querySelectorAll('dialog')];

  function notice(text) {
    clearTimeout(toastTimer);
    $('toast').textContent = text;
    $('toast').hidden = false;
    toastTimer = setTimeout(() => { $('toast').hidden = true; }, 2700);
  }

  function message(id, text) {
    $(id).textContent = text;
    $(id).hidden = !text;
  }

  function guide(title, info, steps = false, retry = false) {
    $('workspace').hidden = true;
    $('manage').hidden = true;
    $('pairPanel').hidden = false;
    $('pairTitle').textContent = title;
    $('pairInfo').textContent = info;
    $('guide').hidden = !steps;
    $('retry').hidden = !retry;
  }

  function stamp(ms) {
    const date = new Date(ms);
    if (!ms || Number.isNaN(date.getTime())) return '';
    return date.toLocaleString('zh-CN', {month:'numeric',day:'numeric',hour:'2-digit',minute:'2-digit',hour12:false});
  }

  function renderDevices() {
    $('deviceCount').textContent = devices.length > 1 ? String(devices.length) : '';
    $('deviceList').replaceChildren();
    for (const item of devices) {
      const button = document.createElement('button');
      button.dataset.id = item.id;
      button.setAttribute('aria-pressed', String(item.id === active));
      const content = document.createElement('span');
      const title = document.createElement('b'), mode = document.createElement('small');
      title.textContent = item.name || 'Mac';
      mode.textContent = modes[item.mode] || modes.local;
      content.append(title, mode);
      button.append(content);
      button.addEventListener('click', () => {
        $('devices').close();
        if (item.id !== active) selectDevice(item.id);
      });
      $('deviceList').append(button);
    }
  }

  function selectDevice(id) {
    if (sending) return;
    if (active) drafts.set(active, $('prompt').value);
    epoch++;
    active = id;
    fetching = stale = false;
    state = review = null;
    engine = '';
    $('approved').checked = $('write').checked = false;
    $('prompt').value = drafts.get(id) || '';
    $('engines').replaceChildren();
    $('machine').textContent = devices.find(d => d.id === id)?.name || 'Mac';
    $('presence').textContent = '正在同步';
    $('presence').className = '';
    $('pairPanel').hidden = true;
    $('workspace').hidden = false;
    $('manage').hidden = false;
    message('issue', '');
    message('network', '');
    cards.clear();
    $('jobs').replaceChildren();
    $('count').textContent = '';
    $('empty').hidden = true;
    $('refresh').classList.remove('busy');
    renderDevices();
    validate();
    refresh();
  }

  async function start() {
    const segment = location.hash.slice(1);
    if (segment) history.replaceState(null, '', location.pathname + location.search);
    const seq = ++epoch;
    sending = fetching = false;
    dialogs.forEach(d => d.close());
    if (!api) {
      guide('未能加载远程服务', '请检查网络并重新打开配对二维码。');
      return;
    }
    guide(segment ? '正在配对电脑' : '正在连接', '请稍候。');
    let paired, pairFailed = false;
    if (segment) {
      try { paired = await api.pair(segment); }
      catch { pairFailed = true; }
    }
    if (seq !== epoch) return;
    try {
      const saved = await api.devices();
      if (seq !== epoch) return;
      if (!Array.isArray(saved)) throw new Error();
      devices = saved.filter(d => d && typeof d.id === 'string' && d.id);
    } catch {
      guide('暂时无法读取配对', '请允许浏览器保存网站数据，并检查网络后重试。', false, true);
      return;
    }
    if (!devices.length) {
      active = '';
      guide(pairFailed ? '未能配对这台电脑' : '将电脑带在身边',
        pairFailed ? '请检查网络，并在 Mac 上生成新的二维码。' : '在外面也能把任务交给 Mac 上的 Codex 或 DSH，完成后回到这里看结果。',
        true);
      return;
    }
    const chosen = devices.find(d => d.id === paired?.id) || devices.find(d => d.id === active) || devices[0];
    selectDevice(chosen.id);
    if (pairFailed) message('issue', '新电脑未能配对，当前显示的是已配对电脑。请重新扫码。');
  }

  function renderEngines(ids) {
    const available = [...new Set(ids.filter(id => Object.hasOwn(names, id)))];
    if (!available.includes(engine)) {
      engine = available[0] || '';
      $('approved').checked = $('write').checked = false;
    }
    if ($('engines').dataset.list !== available.join(',') || !$('engines').children.length) {
      $('engines').replaceChildren();
      $('engines').dataset.list = available.join(',');
      for (const id of available) {
        const b = document.createElement('button');
        b.type = 'button';
        b.dataset.engine = id;
        b.textContent = names[id];
        b.addEventListener('click', () => {
          if (engine !== id) $('approved').checked = $('write').checked = false;
          engine = id;
          validate();
        });
        $('engines').append(b);
      }
    }
    $('toolLabel').textContent = available.length ? '执行工具' : '这台 Mac 暂无可用工具';
  }

  function validate() {
    const count = Array.from($('prompt').value).length;
    $('counter').textContent = count + ' / 8000';
    $('counter').classList.toggle('over', count > 8000);
    const remote = state?.mode === 'read' || state?.mode === 'write';
    if (!remote) $('approved').checked = false;
    const approved = $('approved').checked;
    const allowWrite = approved && state?.mode === 'write';
    if (!allowWrite) $('write').checked = false;
    $('approved').hidden = !remote;
    $('approved').disabled = sending || !remote;
    $('write').disabled = sending || !allowWrite;
    $('writeRow').hidden = !allowWrite;
    $('approvalLabel').textContent = remote ? '在手机上确认运行' : '在 Mac 上确认';
    $('approvalHint').textContent = approved
      ? '仅授权本次任务。' + ($('write').checked ? '已允许写入独立任务目录。' : '默认只读。')
      : '任务发到电脑后，仍需在 Mac 上确认。';
    for (const b of $('engines').children) {
      b.setAttribute('aria-pressed', String(b.dataset.engine === engine));
      b.disabled = sending;
    }
    $('deviceButton').disabled = $('manage').disabled = $('prompt').readOnly = sending;
    $('review').disabled = !state || stale || !engine || sending || !$('prompt').value.trim() || count > 8000;
    $('review').textContent = sending ? '正在发送…' : '核对任务';
    $('timing').textContent = !state || stale ? '' : !state.online
      ? '电脑离线，发送后将排队等候。过期后需重新派单。'
      : approved ? '确认后，电脑领取任务即可运行。' : '结果会显示在「我的任务」中。';
  }

  async function copyResult(text) {
    try {
      if (navigator.clipboard?.writeText) await navigator.clipboard.writeText(text);
      else {
        const box = document.createElement('textarea');
        box.value = text;
        box.className = 'clipboard';
        box.readOnly = true;
        document.body.append(box);
        try {
          box.select();
          box.setSelectionRange(0, text.length);
          if (!document.execCommand('copy')) throw new Error();
        } finally { box.remove(); }
      }
      notice('结果已复制');
    } catch { notice('请长按结果文字复制'); }
  }

  function renderJobs(jobs) {
    const rows = [...jobs].sort((a,b) => b.created - a.created);
    const keep = new Set(rows.map(j => j.id));
    for (const [id, row] of cards) {
      if (!keep.has(id)) { row.remove(); cards.delete(id); }
    }
    rows.forEach((job, i) => {
      let row = cards.get(job.id);
      if (!row) {
        row = $('jobTemplate').content.firstElementChild.cloneNode(true);
        cards.set(job.id, row);
        row.querySelector('.copy').addEventListener('click', () => copyResult(row.querySelector('.result').textContent));
        row.open = i === 0 && !!job.result;
      }
      if ($('jobs').children[i] !== row) $('jobs').insertBefore(row, $('jobs').children[i] || null);
      const status = Object.hasOwn(labels, job.status) ? job.status : 'unknown';
      if (i === 0 && row.dataset.status && row.dataset.status !== status && job.result) row.open = true;
      row.dataset.status = status;
      const set = (selector, value) => {
        const field = row.querySelector(selector);
        if (field.textContent !== value) field.textContent = value;
      };
      set('.engine', names[job.engine] || 'Mac');
      set('time', stamp(job.created));
      const authorized = status === 'pending' && job.approved;
      set('.status', authorized ? '待执行' : labels[status] || '状态待同步');
      set('.prompt', job.prompt || '');
      set('.access', (job.approved ? '手机确认' : 'Mac 确认') + ' · ' + (job.write ? '可写入任务目录' : '只读'));
      set('.result', job.result || (authorized ? '已在手机确认，正在等待 Mac 开始执行。' : hints[status]) || '正在核对任务状态。');
      row.querySelector('.copy').hidden = !job.result;
    });
    $('empty').hidden = rows.length > 0;
    $('count').textContent = rows.length || '';
  }

  async function refresh(manual = false) {
    if (!active || fetching || sending || dialogs.some(d => d.open) || $('workspace').hidden) return;
    const seq = epoch;
    fetching = true;
    if (manual) $('refresh').classList.add('busy');
    try {
      const next = await api.state(active);
      if (seq !== epoch) return;
      if (!next || !Array.isArray(next.engines)) throw new Error();
      const target = devices.find(d => d.id === active);
      const effective = ['local','read','write'];
      const permission = Math.min(effective.indexOf(target.mode), effective.indexOf(next.mode));
      const mode = effective[permission] || 'local';
      if (state?.mode !== mode) $('approved').checked = $('write').checked = false;
      state = {...next, mode};
      stale = false;
      $('machine').textContent = state.name || target.name || 'Mac';
      const seen = stamp(state.lastSeen);
      $('presence').textContent = state.online ? '在线' : '离线' + (seen ? ' · 上次在线 ' + seen : '');
      $('presence').classList.toggle('online', !!state.online);
      message('network', '');
      renderEngines(state.engines);
      renderJobs(state.jobs || []);
      validate();
      if (manual) notice('任务已刷新');
    } catch {
      if (seq !== epoch) return;
      stale = true;
      $('presence').textContent = '同步中断';
      $('presence').className = '';
      message('network', '暂时无法同步。请检查网络和 Mac 上的配对授权，页面会自动重试。');
      validate();
    } finally {
      if (seq === epoch) {
        fetching = false;
        $('refresh').classList.remove('busy');
      }
    }
  }

  function beginReview(event) {
    event.preventDefault();
    if ($('review').disabled || review || sending) return;
    const approved = state.mode !== 'local' && $('approved').checked;
    const write = approved && state.mode === 'write' && $('write').checked;
    const task = {engine, prompt:$('prompt').value.trim(), write, approved};
    review = {id:active, mode:state.mode, name:$('machine').textContent, task};
    $('toMachine').textContent = review.name;
    $('toEngine').textContent = names[engine];
    $('toApproval').textContent = approved ? '手机确认，无需回到 Mac' : '等待 Mac 确认';
    $('toAccess').textContent = write ? '可写入本任务独立目录' : state.mode === 'local' ? '默认只读，由 Mac 确认' : '只读';
    $('toPrompt').textContent = task.prompt;
    $('toPrompt').scrollTop = 0;
    $('consequence').textContent = (state.online ? '' : '电脑离线，任务将排队。') +
      (approved ? '确认后，电脑领取即可运行，可能消耗模型额度。' : '发送后仍需在 Mac 上确认，才会开始运行。');
    $('send').textContent = approved ? '确认并授权' : '确认发送';
    $('reviewPanel').showModal();
  }

  async function send() {
    const confirmed = review;
    if (!confirmed || sending || !$('reviewPanel').open) return;
    review = null;
    $('reviewPanel').close();
    if (stale || confirmed.id !== active || confirmed.mode !== state?.mode ||
        confirmed.name !== $('machine').textContent || confirmed.task.engine !== engine ||
        confirmed.task.approved !== $('approved').checked || confirmed.task.write !== $('write').checked) {
      message('issue', '电脑状态或权限已更改，请重新核对。');
      return;
    }
    const seq = ++epoch;
    fetching = false;
    sending = true;
    $('refresh').classList.remove('busy');
    message('issue', '');
    validate();
    try {
      const ack = await api.submit(confirmed.id, confirmed.task);
      if (seq !== epoch) return;
      if (!ack?.id) throw new Error();
      $('prompt').value = '';
      drafts.delete(active);
      $('approved').checked = $('write').checked = false;
      notice('任务已提交，可在下方查看进度');
    } catch {
      if (seq === epoch) message('issue', '没有收到提交确认。请先刷新任务记录，核对后再决定是否重发。');
    } finally {
      if (seq === epoch) {
        sending = false;
        validate();
        refresh();
      }
    }
  }

  $('deviceButton').onclick = $('manage').onclick = () => {
    if (sending) return;
    renderDevices();
    $('devices').showModal();
  };
  $('closeDevices').onclick = () => $('devices').close();
  $('forget').onclick = () => {
    $('devices').close();
    $('removeDetail').textContent = '此浏览器将忘记「' + $('machine').textContent + '」。如需再次连接，请重新扫码。已提交的任务不会因此取消。';
    $('removePanel').showModal();
  };
  $('cancelRemove').onclick = () => $('removePanel').close();
  $('confirmRemove').onclick = async () => {
    if (!active || sending) return;
    const id = active;
    const seq = ++epoch;
    fetching = false;
    sending = true;
    $('removePanel').close();
    validate();
    try {
      await api.forget(id);
      if (seq !== epoch) return;
      drafts.delete(id);
      active = '';
      $('prompt').value = '';
      $('jobs').replaceChildren();
      cards.clear();
      await start();
    } catch {
      if (seq === epoch) message('issue', '无法移除配对，请稍后重试。');
    } finally {
      if (seq === epoch) {
        sending = false;
        validate();
      }
    }
  };
  $('prompt').addEventListener('input', validate);
  $('approved').addEventListener('change', validate);
  $('write').addEventListener('change', validate);
  $('composer').addEventListener('submit', beginReview);
  $('reviewPanel').addEventListener('close', () => { review = null; });
  $('edit').onclick = () => $('reviewPanel').close();
  $('send').onclick = send;
  $('retry').onclick = start;
  $('refresh').onclick = () => refresh(true);
  document.addEventListener('visibilitychange', () => { if (!document.hidden) refresh(); });
  window.addEventListener('hashchange', () => { if (location.hash) start(); });
  setInterval(() => { if (!document.hidden) refresh(); }, 8000);
  start();
})();
