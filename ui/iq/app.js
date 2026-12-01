(() => {
  'use strict';

  const panel = window.pluginWorkspace.panel('iq');
  const get = (id) => panel.root.getElementById(id);
  const request = panel.request;
  const hasHostBridge = panel.connected;
  const controls = {
    enabled: get('enabled'),
    schedule: get('schedule'),
    schedule_mode: get('schedule-mode'),
    interval_minutes: get('interval-minutes'),
    timezone: get('timezone'),
    model: get('model'),
    timeout_seconds: get('timeout-seconds'),
    consecutive_failures: get('consecutive-failures'),
    disable_on_failure: get('disable-on-failure'),
    question_policy: get('question-policy'),
    request_error_policy: get('request-error-policy'),
    admin_base_url: get('admin-base-url'),
    admin_api_key: get('admin-api-key'),
    max_history: get('max-history'),
    runner_hostname: get('runner-hostname'),
  };
  const questions = get('questions');
  const tabList = get('plugin-tabs');
  const tabs = Array.from(tabList.querySelectorAll('[role=tab]'));
  const mobileLayout = window.matchMedia('(max-width: 700px)');
  const initialQuestion = {
    name: '乘法',
    prompt: '只输出17乘以19的十进制结果，不要解释。',
    answer: '323',
    match: 'exact',
    case_sensitive: true,
  };
  const defaults = {
    enabled: false,
    schedule: '0 * * * *',
    schedule_mode: 'interval',
    interval_minutes: 60,
    daily_times: ['08:00'],
    timezone: 'Asia/Shanghai',
    model: 'gpt-5',
    timeout_seconds: 120,
    consecutive_failures: 1,
    disable_on_failure: true,
    question_policy: 'all',
    request_error_policy: 'record',
    admin_base_url: 'http://127.0.0.1:8080',
    admin_api_key: '',
    max_history: 100,
    runner_hostname: '',
    questions: [initialQuestion],
  };
  const names = {
    schedule: 'Cron 表达式',
    interval_minutes: '检测间隔',
    timezone: '调度时区',
    model: '模型 ID',
    timeout_seconds: '单题超时',
    consecutive_failures: '连续失败轮数',
    max_history: '保留历史条数',
  };
  let pollTimer;
  let statusRequest = null;
  let formBusy = true;
  let hostRunning = false;
  let runtimeReady = false;
  let clearingRecords = false;
  let manualSubmitting = false;
  let manualJobId = '';
  let manualSubmitError = '';
  let manualTargets = [];
  let directoryAccounts = null;
  let renderedTargetsKey = '';
  let renderedSkippedKey = '';
  let stopped = false;
  let storedKey = '';
  let savedTimezone = defaults.timezone;
  let renderedStatusKey = '';
  const recordPageSize = 20;
  const recordPages = { history: 1, quarantine: 1 };
  const recordItems = { history: [], quarantine: [] };
  const recordLabels = { history: '巡检历史', quarantine: '停调度记录' };
  let activeRecordKind = 'history';

  function selectTab(tab, focus = false) {
    const panel = get(tab.getAttribute('aria-controls'));
    get('config-actions').hidden = !panel.closest('#settings');
    if (panel.hidden) {
      for (const item of tabs) {
        const active = item === tab;
        item.setAttribute('aria-selected', String(active));
        item.tabIndex = active ? 0 : -1;
        get(item.getAttribute('aria-controls')).hidden = !active;
      }
      get('settings').hidden = !panel.closest('#settings');
      if (panel.id !== 'panel-records') showClearRecordsConfirmation(false);
      get('configuration').scrollTop = 0;
    }
    if (focus) tab.focus({ preventScroll: true });
    const strip = tabList.getBoundingClientRect();
    const button = tab.getBoundingClientRect();
    if (button.left < strip.left) tabList.scrollLeft -= strip.left - button.left + 5;
    else if (button.right > strip.right) tabList.scrollLeft += button.right - strip.right + 5;
  }

  function navigateTabs(event) {
    const index = tabs.indexOf(event.target);
    if (index < 0) return;
    let next;
    const vertical = tabList.getAttribute('aria-orientation') === 'vertical';
    switch (event.key) {
      case 'ArrowUp': if (!vertical) return; next = (index + tabs.length - 1) % tabs.length; break;
      case 'ArrowDown': if (!vertical) return; next = (index + 1) % tabs.length; break;
      case 'ArrowLeft': if (vertical) return; next = (index + tabs.length - 1) % tabs.length; break;
      case 'ArrowRight': if (vertical) return; next = (index + 1) % tabs.length; break;
      case 'Home': next = 0; break;
      case 'End': next = tabs.length - 1; break;
      default: return;
    }
    event.preventDefault();
    selectTab(tabs[next], true);
  }

  function updateNavigationLayout() {
    tabList.setAttribute('aria-orientation', mobileLayout.matches ? 'horizontal' : 'vertical');
    const active = tabs.find((tab) => tab.getAttribute('aria-selected') === 'true');
    if (active) selectTab(active);
  }

  function showRecord(kind) {
    if (kind !== activeRecordKind) showClearRecordsConfirmation(false);
    activeRecordKind = kind;
    get('clear-records').textContent = `清空${recordLabels[kind]}`;
    get('show-history').setAttribute('aria-pressed', String(kind === 'history'));
    get('show-quarantine').setAttribute('aria-pressed', String(kind === 'quarantine'));
    get('record-history').hidden = kind !== 'history';
    get('record-quarantine').hidden = kind !== 'quarantine';
    updateButtons();
  }

  function showClearRecordsConfirmation(open, returnFocus = false) {
    const button = get('clear-records');
    button.setAttribute('aria-expanded', String(open));
    get('clear-records-confirmation').hidden = !open;
    if (open) {
      get('clear-records-question').textContent = activeRecordKind === 'history'
        ? '清空全部巡检历史？清空后无法撤销。'
        : '清空全部停调度记录？插件将继续按原规则处理账号调度。';
      recordMessage('');
      get('cancel-clear-records').focus();
    } else if (returnFocus) {
      button.focus();
    }
  }

  function text(value) {
    if (value == null || !['string', 'number'].includes(typeof value)) return '';
    let result = String(value);
    for (const secret of [storedKey, controls.admin_api_key.value.trim()]) {
      if (secret) result = result.replaceAll(secret, '[已隐藏]');
    }
    return result;
  }

  function configMessage(message, kind = '') {
    const element = get('config-message');
    element.textContent = text(message);
    element.className = `hint ${kind}`;
  }

  function runtimeMessage(message, kind = '') {
    const element = get('runtime-message');
    element.textContent = text(message);
    element.className = `hint ${kind}`;
  }

  function manualMessage(message, kind = '') {
    const element = get('run-now-message');
    element.textContent = text(message);
    element.className = `hint ${kind}`;
  }

  function recordMessage(message, kind = '') {
    const element = get('clear-records-message');
    element.textContent = text(message);
    element.className = `hint ${kind}`;
  }

  function updateButtons() {
    const detecting = manualSubmitting || Boolean(manualJobId) || hostRunning;
    const actionBusy = formBusy || detecting || clearingRecords;
    const runNow = get('run-now');
    runNow.disabled = actionBusy || !targetAvailable();
    runNow.textContent = detecting ? '检测中…' : '立即检测';
    get('run-now-all').disabled = actionBusy;
    get('manual-account').disabled = actionBusy;
    get('save').disabled = formBusy || clearingRecords || manualSubmitting || Boolean(manualJobId);
    const clearDisabled = actionBusy || !runtimeReady || recordItems[activeRecordKind].length === 0;
    get('clear-records').disabled = clearDisabled;
    get('confirm-clear-records').disabled = clearDisabled;
  }

  function setFormBusy(busy) {
    formBusy = busy;
    get('settings').disabled = busy;
    updateButtons();
  }

  function updateQuestionLegends() {
    const entries = questions.querySelectorAll('.question');
    get('add-question').disabled = entries.length >= 30;
    entries.forEach((row, index) => {
      row.querySelector('legend').textContent = `题目 ${index + 1}`;
      row.querySelector('[data-action="remove-question"]').disabled = entries.length === 1;
    });
  }

  function addQuestion(data = {}, focus = false) {
    const row = get('question-template').content.firstElementChild.cloneNode(true);
    const { name = '', prompt = '', answer = '', match = 'exact', case_sensitive = true } = data;
    for (const [key, value] of Object.entries({ name, prompt, answer, match, case_sensitive })) {
      const element = row.querySelector(`[data-field="${key}"]`);
      if (element.type === 'checkbox') element.checked = value;
      else element.value = value;
    }
    row.querySelector('[data-action="remove-question"]').addEventListener('click', () => {
      const target = row.nextElementSibling || row.previousElementSibling;
      row.remove();
      updateQuestionLegends();
      (target?.querySelector('[data-field="name"]') || get('add-question')).focus();
    });
    questions.append(row);
    updateQuestionLegends();
    if (focus) row.querySelector('[data-field="name"]').focus();
  }

  function updateScheduleControls() {
    const mode = controls.schedule_mode.value;
    get('interval-panel').hidden = mode !== 'interval';
    get('daily-panel').hidden = mode !== 'daily';
    get('cron-panel').hidden = mode !== 'cron';
  }

  function updateDailyTimes() {
    const rows = get('daily-times').querySelectorAll('.daily-time');
    get('add-daily-time').disabled = rows.length >= 48;
    rows.forEach((row, index) => {
      row.querySelector('input').setAttribute('aria-label', `检测时间 ${index + 1}`);
      const remove = row.querySelector('button');
      remove.disabled = rows.length <= 1;
      remove.setAttribute('aria-label', `移除检测时间 ${index + 1}`);
    });
  }

  function addDailyTime(value = '', focus = false) {
    const row = document.createElement('div');
    row.className = 'daily-time';
    const time = document.createElement('input');
    time.type = 'time';
    time.step = 60;
    time.value = value;
    const remove = document.createElement('button');
    remove.type = 'button';
    remove.className = 'button subtle';
    remove.textContent = '移除';
    remove.addEventListener('click', () => {
      const neighbor = row.nextElementSibling || row.previousElementSibling;
      row.remove();
      updateDailyTimes();
      (neighbor?.querySelector('input') || get('add-daily-time')).focus();
    });
    row.append(time, remove);
    get('daily-times').append(row);
    updateDailyTimes();
    if (focus) time.focus();
  }

  function updateActionControls() {
    const enabled = controls.disable_on_failure.checked;
    get('stop-options').hidden = !enabled;
    get('stop-note').hidden = !enabled;
    get('failure-count-panel').hidden = get('failure-mode').value !== 'consecutive';
    const questionRule = controls.question_policy.value === 'all' ? '所有题目都答对才通过' : '至少答对一道题即可通过';
    const errorRule = controls.request_error_policy.value === 'record'
      ? '若请求异常使本轮结果无法确定，本轮不计失败并清零连续失败次数。'
      : '请求异常按该题答错处理。';
    get('rule-summary').textContent = `每轮都会检测全部题目。${questionRule}。${errorRule}`;
  }

  function savedManualTargets(config) {
    return Array.isArray(config?.manual_account_ids) ? config.manual_account_ids : [];
  }

  function targetAvailable() {
    if (manualTargets.length === 0) return true;
    return manualTargets.length === 1 && directoryAccounts?.some((account) => account.id === manualTargets[0]) === true;
  }

  function renderManualTargets() {
    const key = JSON.stringify([manualTargets, directoryAccounts]);
    if (key === renderedTargetsKey) return;
    renderedTargetsKey = key;
    const select = get('manual-account');
    select.replaceChildren(new Option('全部正常账号（含已停止调度）', ''));
    for (const { id, name, schedulable } of directoryAccounts || []) {
      const status = schedulable === false ? ' · 已停止调度' : '';
      select.add(new Option(`${text(name) || '账号'} (#${id})${status}`, String(id)));
    }
    const message = get('manual-account-message');
    message.textContent = '';
    if (manualTargets.length === 0) return;
    if (manualTargets.length > 1) {
      select.add(new Option('已保存多个账号（请重新选择）', 'multiple'));
      select.value = 'multiple';
      message.textContent = '请选择一个账号或全部账号。';
      return;
    }
    const id = manualTargets[0];
    const available = targetAvailable();
    if (!available) select.add(new Option(`账号 #${id}（当前不可检测）`, String(id)));
    select.value = String(id);
    if (!directoryAccounts) message.textContent = '等待宿主读取账号列表，已保留所选账号。';
    else if (!available) message.textContent = '所选账号不在当前可检测列表中。请重新选择。';
  }

  function updateDirectory(status, fallback = '') {
    const directoryAvailable = !status?.directory_error && Array.isArray(status?.accounts);
    directoryAccounts = directoryAvailable
      ? status.accounts.filter((account) => Number.isSafeInteger(account?.id) && account.id > 0)
        .map(({ id, name, schedulable }) => ({ id, name: text(name), schedulable }))
      : null;
    const total = directoryAvailable && Number.isSafeInteger(status.directory_total) && status.directory_total >= 0
      ? status.directory_total
      : null;
    const skipped = directoryAvailable && Array.isArray(status.skipped_accounts)
      ? status.skipped_accounts.filter((account) => account && typeof account === 'object')
      : null;
    get('directory-count').textContent = String(total ?? '—');
    get('account-count').textContent = String(directoryAccounts?.length ?? '—');
    get('skipped-account-count').textContent = String(skipped?.length ?? '—');
    const message = status?.directory_error || fallback || (directoryAccounts?.length === 0 ? '当前没有可检测账号。' : '');
    get('directory-message').textContent = text(message);
    renderSkippedAccounts(skipped ?? []);
    renderManualTargets();
  }

  function renderSkippedAccounts(accounts) {
    const entries = accounts.map(({ id, name, reason }) => {
      const label = text(name) || '账号';
      const accountId = Number.isSafeInteger(id) && id > 0 ? ` (#${id})` : '';
      return `${label}${accountId} · ${text(reason) || '原因未返回'}`;
    });
    const key = JSON.stringify(entries);
    if (key === renderedSkippedKey) return;
    renderedSkippedKey = key;
    const details = get('skipped-account-details');
    details.hidden = entries.length === 0;
    if (details.hidden) details.open = false;
    const items = document.createDocumentFragment();
    for (const entry of entries) {
      const item = document.createElement('li');
      item.textContent = entry;
      items.append(item);
    }
    get('skipped-accounts').replaceChildren(items);
  }

  function applyForm(raw) {
    const previous = raw && typeof raw === 'object' && !Array.isArray(raw) ? raw : {};
    const config = { ...defaults, ...previous };
    if (!Object.hasOwn(previous, 'schedule_mode') && Object.hasOwn(previous, 'schedule')) config.schedule_mode = 'cron';
    storedKey = typeof config.admin_api_key === 'string' ? config.admin_api_key : '';
    savedTimezone = config.timezone || defaults.timezone;
    manualTargets = savedManualTargets(config);
    renderManualTargets();
    for (const [key, element] of Object.entries(controls)) {
      if (key === 'admin_api_key') element.value = '';
      else if (element.type === 'checkbox') element.checked = config[key] === true;
      else if (Array.isArray(config[key])) element.value = config[key].join(', ');
      else element.value = config[key] ?? '';
    }
    get('failure-mode').value = config.consecutive_failures > 1 ? 'consecutive' : 'immediate';
    if (config.consecutive_failures <= 1) controls.consecutive_failures.value = 2;
    get('daily-times').replaceChildren();
    for (const time of config.daily_times || []) addDailyTime(time);
    if (!get('daily-times').firstChild) addDailyTime('08:00');
    get('clear-admin-key').checked = false;
    get('clear-key-row').hidden = !storedKey;
    get('key-state').textContent = storedKey ? '已保存密钥。留空保留，填写新值可替换。' : '';
    questions.replaceChildren();
    for (const question of config.questions || []) addQuestion(question);
    if (!questions.firstChild) addQuestion();
    updateScheduleControls();
    updateActionControls();
  }

  async function loadConfig() {
    get('reload-config').hidden = true;
    setFormBusy(true);
    configMessage('正在读取插件配置…');
    try {
      const result = await request('config.load');
      if (stopped) return;
      applyForm(result.config);
      setFormBusy(false);
      configMessage('');
    } catch (error) {
      if (stopped) return;
      configMessage(error.message, 'error');
      get('reload-config').hidden = false;
    }
  }

  function revealInvalidField(element) {
    const panel = element.closest('[role="tabpanel"]');
    if (panel) selectTab(get(panel.getAttribute('aria-labelledby')));
    for (let detail = element.closest('details'); detail; detail = detail.parentElement.closest('details')) {
      detail.open = true;
    }
    element.setAttribute('aria-invalid', 'true');
    element.focus({ preventScroll: true });
    element.scrollIntoView({ block: 'nearest', inline: 'nearest' });
  }

  function invalid(element, message) {
    revealInvalidField(element);
    throw new Error(message);
  }

  function fieldForConfigError(message) {
    const question = /第\s*(\d+)\s*题/u.exec(message);
    if (question) {
      const row = questions.querySelectorAll('.question')[Number(question[1]) - 1];
      if (row) return row.querySelector(message.includes('正则') ? '[data-field="answer"]' : '[data-field="prompt"]');
    }
    const rules = [
      [/管理员访问密钥|管理密钥/u, controls.admin_api_key],
      [/管理 API/u, controls.admin_base_url],
      [/时区无效/u, controls.timezone],
      [/Cron/u, controls.schedule],
      [/检测间隔/u, controls.interval_minutes],
      [/每日|每天/u, get('daily-times').querySelector('input')],
      [/检测计划/u, controls.schedule_mode],
      [/模型名称/u, controls.model],
      [/题目判定方式/u, controls.question_policy],
      [/请求异常处理方式/u, controls.request_error_policy],
      [/连续失败次数/u, controls.consecutive_failures],
      [/历史条数/u, controls.max_history],
      [/单题超时|超时必须/u, controls.timeout_seconds],
      [/hostname 过长/u, controls.runner_hostname],
    ];
    return rules.find(([pattern]) => pattern.test(message))?.[1];
  }

  function readDailyTimes(required) {
    const times = new Set();
    for (const input of get('daily-times').querySelectorAll('input')) {
      const value = input.value;
      if (!/^([01]\d|2[0-3]):[0-5]\d$/u.test(value)) {
        if (required) invalid(input, '请填写每日检测时间。');
        continue;
      }
      if (required && times.has(value)) invalid(input, `检测时间 ${value} 重复。`);
      times.add(value);
    }
    return times.size ? [...times].sort() : defaults.daily_times;
  }

  function readNumber(key, required = true) {
    const element = controls[key];
    const value = element.valueAsNumber;
    if (!Number.isSafeInteger(value) || value < Number(element.min) || value > Number(element.max)) {
      if (!required) return defaults[key];
      invalid(element, `${names[key]}必须是 ${element.min}–${element.max} 之间的整数。`);
    }
    return value;
  }

  function readQuestions() {
    return Array.from(questions.querySelectorAll('.question'), (row, index) => {
      const field = (key) => row.querySelector(`[data-field="${key}"]`);
      const prompt = field('prompt').value.trim();
      const answer = field('answer').value.trim();
      if (!prompt) invalid(field('prompt'), `题目 ${index + 1} 缺少问题。`);
      if (!answer) invalid(field('answer'), `题目 ${index + 1} 缺少标准答案。`);
      return {
        name: field('name').value.trim() || `题目 ${index + 1}`,
        prompt,
        answer,
        match: field('match').value,
        case_sensitive: field('case_sensitive').checked,
      };
    });
  }

  function readForm() {
    get('configuration').querySelectorAll('[aria-invalid]').forEach((element) => element.removeAttribute('aria-invalid'));
    const timezone = controls.timezone.value.trim();
    const model = controls.model.value.trim();
    if (!timezone) invalid(controls.timezone, '请输入调度时区。');
    if (!model) invalid(controls.model, '请输入模型 ID。');
    const mode = controls.schedule_mode.value;
    const schedule = controls.schedule.value.trim() || (mode === 'cron' ? '' : defaults.schedule);
    if (mode === 'cron' && schedule.split(/\s+/u).length !== 5) {
      invalid(controls.schedule, '请输入五字段 Cron 表达式（分、时、日、月、周）。');
    }

    const adminKey = controls.admin_api_key.value.trim() || (get('clear-admin-key').checked ? '' : storedKey);
    if (controls.enabled.checked && controls.disable_on_failure.checked && !adminKey) {
      invalid(controls.admin_api_key, '开启自动停止和恢复调度时，请填写受限管理员访问密钥。');
    }

    return {
      enabled: controls.enabled.checked,
      schedule_mode: mode,
      schedule,
      interval_minutes: readNumber('interval_minutes', mode === 'interval'),
      daily_times: readDailyTimes(mode === 'daily'),
      timezone,
      model,
      scope: 'all',
      account_ids: [],
      manual_account_ids: [...manualTargets],
      manual_request_id: '',
      manual_runtime_id: '',
      question_policy: controls.question_policy.value,
      request_error_policy: controls.request_error_policy.value,
      disable_on_failure: controls.disable_on_failure.checked,
      consecutive_failures: controls.disable_on_failure.checked && get('failure-mode').value === 'consecutive'
        ? readNumber('consecutive_failures') : 1,
      timeout_seconds: readNumber('timeout_seconds'),
      admin_base_url: controls.admin_base_url.value.trim() || defaults.admin_base_url,
      admin_api_key: adminKey,
      max_history: readNumber('max_history'),
      runner_hostname: controls.runner_hostname.value.trim(),
      questions: readQuestions(),
    };
  }

  async function saveConfig() {
    if (stopped || formBusy || clearingRecords || manualSubmitting || manualJobId) return;
    let config;
    try {
      config = readForm();
    } catch (error) {
      configMessage(error.message, 'error');
      return;
    }
    setFormBusy(true);
    configMessage('正在保存配置…');
    let invalidField;
    try {
      const result = await request('config.save', { config }, 31000);
      if (stopped) return;
      applyForm(result.config);
      configMessage('配置已保存。', 'success');
      void refreshStatus();
    } catch (error) {
      if (!stopped) {
        configMessage(error.message, 'error');
        invalidField = fieldForConfigError(error.message);
      }
    } finally {
      if (!stopped) {
        setFormBusy(false);
        if (invalidField) revealInvalidField(invalidField);
      }
    }
  }

  function formatDate(value) {
    if (!value || typeof value !== 'string' || value.startsWith('0001-')) return '—';
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return text(value);
    const options = { dateStyle: 'short', timeStyle: 'medium', timeZone: savedTimezone };
    try {
      return new Intl.DateTimeFormat('zh-CN', options).format(date);
    } catch {
      return date.toISOString();
    }
  }

  function tableCell(row, value, classes) {
    const cell = document.createElement('td');
    cell.textContent = text(value) || '—';
    if (classes) cell.className = classes;
    row.append(cell);
  }

  function showTable(id, width, rows, emptyMessage) {
    if (!rows.length) {
      const row = document.createElement('tr');
      tableCell(row, emptyMessage, 'empty');
      row.lastElementChild.colSpan = width;
      rows = [row];
    }
    get(id).replaceChildren(...rows);
  }

  function accountLabel(item) {
    const id = text(item.account_id);
    const name = text(item.account_name);
    return name && id ? `${name} (#${id})` : name || id;
  }

  function newestRecordsFirst(items) {
    return items.filter((item) => item && typeof item === 'object')
      .map((item, index) => {
        const timestamp = typeof item.time === 'string' ? Date.parse(item.time) : NaN;
        return { item, index, timestamp: Number.isFinite(timestamp) ? timestamp : -Infinity };
      })
      .sort((a, b) => b.timestamp - a.timestamp || b.index - a.index)
      .map(({ item }) => item);
  }

  function renderRecordPage(kind, emptyMessage) {
    const items = recordItems[kind];
    const pageCount = Math.max(1, Math.ceil(items.length / recordPageSize));
    const previousPage = recordPages[kind];
    const page = Math.min(previousPage, pageCount);
    recordPages[kind] = page;
    const pageItems = items.slice((page - 1) * recordPageSize, page * recordPageSize);
    if (kind === 'history') {
      showTable('history', 9, renderHistory(pageItems), emptyMessage || '暂无巡检历史');
    } else {
      showTable('quarantined', 3, renderQuarantined(pageItems), emptyMessage || '暂无停调度记录');
    }
    get(`${kind}-prev`).disabled = page === 1;
    get(`${kind}-next`).disabled = page === pageCount;
    const pageStatus = `第 ${page} / ${pageCount} 页 · 共 ${items.length} 条`;
    const statusElement = get(`${kind}-page-status`);
    if (statusElement.textContent !== pageStatus) statusElement.textContent = pageStatus;
    if (previousPage !== page) get(`record-${kind}`).querySelector('.table-area').scrollTop = 0;
  }

  function changeRecordPage(kind, delta) {
    const pageCount = Math.max(1, Math.ceil(recordItems[kind].length / recordPageSize));
    const page = Math.min(pageCount, Math.max(1, recordPages[kind] + delta));
    if (page === recordPages[kind]) return;
    recordPages[kind] = page;
    renderRecordPage(kind);
    get(`record-${kind}`).querySelector('.table-area').scrollTop = 0;
  }


  function renderHistory(items) {
    return items.map((item) => {
      const row = document.createElement('tr');
      const isError = Boolean(item.error);
      const skipped = item.skipped === true || item.round_result === 'skipped';
      const passed = item.passed === true;
      const verdict = skipped ? '已跳过' : isError ? '请求异常' : passed ? '正确' : item.passed === false ? '答错' : '—';
      const rawAction = text(item.action);
      const actionNames = {
        recovered: '已恢复调度（已核验）',
        restore_failed: '恢复调度失败',
        restore_unverified: '恢复调度待核验',
        stopped: '已停止调度',
        disabled: '已停止调度',
        quarantined: '已停止调度',
        stop_failed: '停止调度失败',
        disable_failed: '停止调度失败',
        skipped: '已跳过',
      };
      const translatedAction = Object.hasOwn(actionNames, rawAction) ? actionNames[rawAction] : rawAction;
      const details = [translatedAction, text(item.error)].filter(Boolean).join(' · ');
      const roundResult = { pass: '通过', fail: '失败', error: '未判定', skipped: '已跳过' };
      tableCell(row, accountLabel(item));
      tableCell(row, item.question);
      tableCell(row, verdict, `verdict ${isError ? 'problem' : passed ? 'pass' : ''}`);
      tableCell(row, roundResult[item.round_result]);
      tableCell(row, item.answer, 'response');
      tableCell(row, item.expected, 'response');
      tableCell(row, Number.isFinite(item.latency_ms) ? `${item.latency_ms} ms` : '');
      tableCell(row, details);
      tableCell(row, formatDate(item.time), 'record-time');
      return row;
    });
  }

  function renderQuarantined(items) {
    return items.map((item) => {
      const row = document.createElement('tr');
      tableCell(row, accountLabel(item));
      tableCell(row, item.reason);
      tableCell(row, formatDate(item.time), 'record-time');
      return row;
    });
  }

  function parseStatus(raw) {
    if (typeof raw !== 'string' || !raw) return null;
    let status;
    try {
      status = JSON.parse(raw);
    } catch {
      throw new Error('宿主返回的插件状态格式无效。');
    }
    if (!status || typeof status !== 'object' || Array.isArray(status)) {
      throw new Error('宿主返回的插件状态格式无效。');
    }
    return status;
  }

  function renderStatus(result, status) {
    if (!status) {
      runtimeMessage(result.message || '请在插件管理页启用插件并配置绑定。');
      get('hostname-panel').hidden = true;
      get('next-run').textContent = '—';
      updateDirectory(null, '启用宿主插件后会自动读取状态正常的账号。');
      if (!renderedStatusKey) {
        renderRecordPage('history', '暂无可显示的巡检历史');
        renderRecordPage('quarantine', '暂无可显示的停调度记录');
      }
      return;
    }
    runtimeMessage(status.last_error || '', status.last_error ? 'error' : '');
    get('hostname-panel').hidden = !status.hostname;
    get('runtime-hostname').textContent = text(status.hostname) || '—';

    updateDirectory(status);

    const renderKey = `${savedTimezone}\n${result.status_json}`;
    if (renderKey === renderedStatusKey) return;
    renderedStatusKey = renderKey;
    get('next-run').textContent = formatDate(status.next_run);
    const lastRun = formatDate(status.last_run);
    const source = status.running ? status.run_source : status.last_job_source;
    const sourceLabel = source === 'manual' ? '立即检测' : source === 'scheduled' ? '定时检测' : '';
    get('last-run').textContent = sourceLabel && lastRun !== '—' ? `${lastRun} (${sourceLabel})` : lastRun;
    const history = Array.isArray(status.history) ? status.history : [];
    const quarantined = Array.isArray(status.quarantined) ? status.quarantined : [];
    get('quarantine-count').textContent = String(quarantined.length);
    recordItems.history = newestRecordsFirst(history);
    recordItems.quarantine = newestRecordsFirst(quarantined);
    renderRecordPage('history');
    renderRecordPage('quarantine');
  }

  function healthyRuntime(snapshot) {
    return snapshot?.result.healthy === true && snapshot.status?.host_ready === true;
  }

  function trackManualJob(snapshot) {
    const ready = healthyRuntime(snapshot);
    const status = snapshot?.status;
    runtimeReady = ready;
    hostRunning = ready && status.running === true;
    if (!manualSubmitting && manualJobId) {
      const jobs = Array.isArray(status?.manual_jobs) ? status.manual_jobs : [];
      const job = jobs.find((item) => item?.job_id === manualJobId);
      const jobStatus = job?.status || (status?.last_job_id === manualJobId ? status.last_job_status : '');
      if (ready && jobStatus === 'done') {
        manualJobId = '';
        manualMessage('立即检测已完成，结果见巡检历史。', 'success');
      } else if (ready && ['error', 'interrupted'].includes(jobStatus)) {
        const reason = job?.error || (status.last_job_id === manualJobId ? status.last_error : '');
        manualJobId = '';
        manualMessage(reason ? `立即检测未完成。${reason}` : '立即检测未完成，请查看巡检状态。', 'error');
      } else if (hostRunning && status.current_job_id === manualJobId) {
        manualMessage('立即检测正在运行，巡检历史会随检测结果更新。');
      } else if (ready && jobStatus === 'queued') {
        manualMessage('立即检测已排队。');
      } else {
        manualJobId = '';
        const reason = manualSubmitError ? ` ${manualSubmitError}` : '';
        manualMessage(`未确认任务仍在运行。请在插件管理页确认插件已启用，刷新状态后再重试。${reason}`, 'error');
      }
    }
    updateButtons();
  }

  function schedulePoll() {
    clearTimeout(pollTimer);
    if (stopped) return;
    const interval = manualSubmitting || manualJobId || hostRunning ? 2000 : 10000;
    pollTimer = setTimeout(() => void refreshStatus(), interval);
  }

  function refreshStatus() {
    if (stopped) return Promise.resolve(null);
    if (statusRequest) return statusRequest;
    get('refresh-status').disabled = true;
    statusRequest = request('plugin.status').then(({ result }) => {
      if (stopped) return null;
      if (!result || typeof result !== 'object') throw new Error('宿主未返回插件状态。');
      const status = parseStatus(result.status_json);
      renderStatus(result, status);
      const snapshot = { result, status };
      trackManualJob(snapshot);
      return snapshot;
    }).catch((error) => {
      if (!stopped) {
        runtimeMessage(error.message, 'error');
        updateDirectory(null, '暂时无法读取宿主账号目录。');
        hostRunning = false;
        runtimeReady = false;
        if (manualJobId) manualMessage('暂时无法核对检测状态，正在重新读取。', 'error');
        updateButtons();
      }
      return null;
    }).finally(() => {
      statusRequest = null;
      if (!stopped) get('refresh-status').disabled = false;
      schedulePoll();
    });
    return statusRequest;
  }

  function assertManualReady(snapshot, allAccounts) {
    if (!healthyRuntime(snapshot)) {
      throw new Error('请先在插件管理页启用插件并配置绑定，等待插件可用后再执行立即检测。');
    }
    if (snapshot.status.running) throw new Error('已有检测在运行，完成后可再次执行。');
    if (!allAccounts && !targetAvailable()) throw new Error('所选账号当前不可检测，请重新选择。');
  }

  async function loadSavedCommandConfig() {
    const { config } = await request('config.load');
    if (!config || typeof config !== 'object' || Array.isArray(config)) {
      throw new Error('宿主未返回已保存的配置。');
    }
    const saved = { ...config, manual_request_id: '', manual_runtime_id: '' };
    delete saved.clear_records_request_id;
    delete saved.clear_records_runtime_id;
    delete saved.clear_records_kind;
    return saved;
  }

  function newCommandId() {
    return Array.from(crypto.getRandomValues(new Uint8Array(16)),
      (byte) => byte.toString(16).padStart(2, '0')).join('');
  }

  async function runNow(allAccounts = false) {
    const button = get(allAccounts ? 'run-now-all' : 'run-now');
    if (stopped || button.disabled) return;
    const targets = allAccounts ? [] : [...manualTargets];
    manualSubmitting = true;
    manualSubmitError = '';
    updateButtons();
    manualMessage('正在检查插件运行状态…');
    try {
      const snapshot = await refreshStatus();
      if (stopped) return;
      assertManualReady(snapshot, allAccounts);
      const config = await loadSavedCommandConfig();
      await statusRequest;
      if (stopped) return;
      const current = await refreshStatus();
      if (stopped) return;
      assertManualReady(current, allAccounts);
      const runtimeId = current.status.runtime_id;
      if (typeof runtimeId !== 'string' || !runtimeId) {
        throw new Error('当前插件未返回运行实例编号。请确认已安装支持立即检测的版本。');
      }
      const requestId = newCommandId();
      manualJobId = `manual-${requestId}`;
      manualMessage('正在提交立即检测。如宿主提示验证，请完成验证。');
      await request('config.save', { config: {
        ...config,
        manual_account_ids: targets,
        manual_request_id: requestId,
        manual_runtime_id: runtimeId,
      } }, 31000);
      if (!stopped) manualMessage('检测请求已提交，正在核对任务状态…');
    } catch (error) {
      if (!stopped && manualJobId) {
        manualSubmitError = error.message;
        manualMessage('正在核对任务状态…');
      } else if (!stopped) {
        manualMessage(error.message, 'error');
      }
    } finally {
      // A status request sent before the save settled may describe an earlier task.
      if (manualJobId) await statusRequest;
      manualSubmitting = false;
      if (!stopped) {
        updateButtons();
        if (manualJobId) await refreshStatus();
        else schedulePoll();
      }
    }
  }

  async function clearRecords() {
    if (stopped || get('clear-records-confirmation').hidden || get('confirm-clear-records').disabled) return;
    const kind = activeRecordKind;
    const label = recordLabels[kind];
    clearingRecords = true;
    showClearRecordsConfirmation(false);
    updateButtons();
    recordMessage(`正在提交清空${label}请求。如宿主提示验证，请完成验证。`);
    try {
      const config = await loadSavedCommandConfig();
      await statusRequest;
      if (stopped) return;
      const current = await refreshStatus();
      if (stopped) return;
      if (!healthyRuntime(current) || typeof current.status.runtime_id !== 'string' || !current.status.runtime_id) {
        throw new Error('插件尚未就绪，请刷新状态后重试。');
      }
      if (current.status.running) throw new Error('已有检测在运行，完成后可清空记录。');
      const requestId = newCommandId();
      let submitError = '';
      try {
        await request('config.save', { config: {
          ...config,
          clear_records_request_id: requestId,
          clear_records_runtime_id: current.status.runtime_id,
          clear_records_kind: kind,
        } }, 31000);
      } catch (error) {
        submitError = error.message;
      }
      await statusRequest;
      if (stopped) return;
      const completed = await refreshStatus();
      if (stopped) return;
      const status = completed?.status;
      if (healthyRuntime(completed) && status.last_clear_records_request_id === requestId && status.last_clear_records_kind === kind) {
        recordPages[kind] = 1;
        renderRecordPage(kind);
        get(`record-${kind}`).querySelector('.table-area').scrollTop = 0;
        recordMessage(`${label}已清空。`, 'success');
      } else {
        recordMessage(`未能确认${label}已清空。${submitError || '请刷新状态后查看。'}`, 'error');
      }
    } catch (error) {
      if (!stopped) recordMessage(error.message, 'error');
    } finally {
      clearingRecords = false;
      if (!stopped) updateButtons();
    }
  }

  function cleanup() {
    stopped = true;
    clearTimeout(pollTimer);

    mobileLayout.removeEventListener('change', updateNavigationLayout);
    storedKey = '';
    controls.admin_api_key.value = '';
  }

  for (const tab of tabs) tab.addEventListener('click', () => selectTab(tab));
  tabList.addEventListener('keydown', navigateTabs);
  mobileLayout.addEventListener('change', updateNavigationLayout);
  updateNavigationLayout();
  get('show-history').addEventListener('click', () => showRecord('history'));
  get('show-quarantine').addEventListener('click', () => showRecord('quarantine'));
  for (const kind of ['history', 'quarantine']) {
    get(`${kind}-prev`).addEventListener('click', () => changeRecordPage(kind, -1));
    get(`${kind}-next`).addEventListener('click', () => changeRecordPage(kind, 1));
  }

  if (!hasHostBridge) {
    configMessage('配置页需要通过 Sub2API 的插件管理打开。');
    get('refresh-status').disabled = true;
    renderRecordPage('history', '暂无可显示的巡检历史');
    renderRecordPage('quarantine', '暂无可显示的停调度记录');
    return;
  }

  window.addEventListener('pagehide', cleanup, { once: true });
  get('save').addEventListener('click', saveConfig);
  get('reload-config').addEventListener('click', loadConfig);
  get('refresh-status').addEventListener('click', refreshStatus);
  get('run-now').addEventListener('click', () => void runNow());
  get('run-now-all').addEventListener('click', () => void runNow(true));
  get('clear-records').addEventListener('click', () => {
    showClearRecordsConfirmation(get('clear-records-confirmation').hidden);
  });
  get('cancel-clear-records').addEventListener('click', () => showClearRecordsConfirmation(false, true));
  get('confirm-clear-records').addEventListener('click', () => void clearRecords());
  get('clear-records-confirmation').addEventListener('keydown', (event) => {
    if (event.key === 'Escape') showClearRecordsConfirmation(false, true);
  });
  get('manual-account').addEventListener('change', (event) => {
    const value = event.target.value;
    const id = Number(value);
    if (!value) manualTargets = [];
    else if (directoryAccounts?.some((account) => account.id === id)) manualTargets = [id];
    renderManualTargets();
    manualMessage('');
    updateButtons();
  });
  get('add-question').addEventListener('click', () => addQuestion({}, true));
  controls.schedule_mode.addEventListener('change', updateScheduleControls);
  get('add-daily-time').addEventListener('click', () => addDailyTime('', true));
  for (const input of [controls.question_policy, controls.request_error_policy, controls.disable_on_failure, get('failure-mode')]) {
    input.addEventListener('change', updateActionControls);
  }
  get('clear-admin-key').addEventListener('change', (event) => {
    if (event.target.checked) controls.admin_api_key.value = '';
  });
  controls.admin_api_key.addEventListener('input', () => {
    if (controls.admin_api_key.value) get('clear-admin-key').checked = false;
  });
  void loadConfig();
  void refreshStatus();
})();
