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
    max_history: get('max-history'),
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
    max_history: 100,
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
  let directorySubmitting = false;
  let directoryRequest = null;
  let directoryLoading = false;
  let directoryError = '';
  let directoryRefreshError = '';
  let directoryRefreshErrorReadAt = -Infinity;
  let directoryRuntime = '';
  let directoryReadAt = -Infinity;
  let clearingRecords = false;
  let manualSubmitting = false;
  let manualJobId = '';
  let manualSubmitError = '';
  let manualTargetId = null;
  const eligibleAccountIds = new Set();
  const accountPageSizes = [20, 50, 100];
  let accountPageSize = accountPageSizes[0];
  let accountPage = 1;
  let directoryAccounts = null;
  let renderedDirectoryKey = '';
  let stopped = false;
  let savedTimezone = defaults.timezone;
  let renderedStatusKey = '';
  const recordPageSize = 20;
  const recordPages = { history: 1, quarantine: 1 };
  const recordItems = { history: [], quarantine: [] };
  const recordLabels = { history: '巡检历史', quarantine: '自动调度记录' };
  let activeRecordKind = 'history';

  function selectTab(tab, focus = false) {
    const panel = get(tab.getAttribute('aria-controls'));
    if (panel.hidden) {
      for (const item of tabs) {
        const active = item === tab;
        item.setAttribute('aria-selected', String(active));
        item.tabIndex = active ? 0 : -1;
        get(item.getAttribute('aria-controls')).hidden = !active;
      }
      get('settings').hidden = !panel.closest('#settings');
      get('settings-actions').hidden = get('settings').hidden;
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
        : '清空全部自动调度记录？插件将继续按原规则处理账号调度。';
      recordMessage('');
      get('cancel-clear-records').focus();
    } else if (returnFocus) {
      button.focus();
    }
  }

  function text(value) {
    if (value == null || !['string', 'number'].includes(typeof value)) return '';
    return panel.redact(value);
  }

  function configMessage(message, kind = '') {
    const element = get('config-message');
    element.textContent = text(message);
    element.className = `hint ${kind}`;
    get('config-actions').hidden = !element.textContent;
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

  function markSettingsChanged() {
    if (formBusy) return;
    const message = get('settings-save-message');
    message.textContent = '有未保存的修改。';
    message.className = 'hint';
  }

  async function saveSettings() {
    if (formBusy) return;
    configMessage('');
    const message = get('settings-save-message');
    message.textContent = '正在保存…';
    message.className = 'hint';
    try {
      const result = await panel.save();
      message.textContent = text(result?.message);
      message.className = `hint ${result?.ok ? 'success' : 'error'}`;
      if (!get('settings').hidden) configMessage('');
    } catch (error) {
      message.textContent = text(error.message);
      message.className = 'hint error';
    }
  }

  function operationBusy() {
    return formBusy || manualSubmitting || Boolean(manualJobId) || hostRunning || clearingRecords ||
      directorySubmitting || Boolean(directoryRequest) || directoryLoading;
  }

  function detectionBusy() {
    return !runtimeReady || operationBusy();
  }

  function updateButtons() {
    const actionBusy = detectionBusy();
    get('refresh-status').disabled = operationBusy();
    get('run-now-all').disabled = actionBusy || !targetAvailable(null);
    for (const button of get('detect-account-rows').querySelectorAll('button[data-account-id]')) {
      const id = Number(button.dataset.accountId);
      button.disabled = actionBusy || !targetAvailable(id);
      const label = manualTargetId === id ? '检测中…' : '检测';
      if (button.textContent !== label) button.textContent = label;
    }
    const clearDisabled = actionBusy || recordItems[activeRecordKind].length === 0;
    get('clear-records').disabled = clearDisabled;
    get('confirm-clear-records').disabled = clearDisabled;
  }

  function setFormBusy(busy) {
    formBusy = busy;
    get('settings').disabled = busy;
    get('save-settings').disabled = busy;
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
    const matchControl = row.querySelector('[data-field="match"]');
    const updateAnswerLabel = () => {
      row.querySelector('[data-answer-label]').textContent = matchControl.value === 'regex' ? '正则表达式' : '答案';
    };
    matchControl.addEventListener('change', updateAnswerLabel);
    updateAnswerLabel();
    row.querySelector('[data-action="remove-question"]').addEventListener('click', () => {
      const target = row.nextElementSibling || row.previousElementSibling;
      row.remove();
      updateQuestionLegends();
      markSettingsChanged();
      (target?.querySelector('[data-field="name"]') || get('add-question')).focus();
    });
    questions.append(row);
    updateQuestionLegends();
    if (focus) {
      markSettingsChanged();
      row.querySelector('[data-field="name"]').focus();
    }
  }

  function updateScheduleControls() {
    const mode = controls.schedule_mode.value;
    get('interval-panel').hidden = mode !== 'interval';
    get('daily-panel').hidden = mode !== 'daily';
    get('cron-panel').hidden = mode !== 'cron';
  }

  function updateScheduleState() {
    get('schedule-disabled').checked = !controls.enabled.checked;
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
      markSettingsChanged();
      (neighbor?.querySelector('input') || get('add-daily-time')).focus();
    });
    row.append(time, remove);
    get('daily-times').append(row);
    updateDailyTimes();
    if (focus) {
      markSettingsChanged();
      time.focus();
    }
  }

  function updateActionControls() {
    const enabled = controls.disable_on_failure.checked;
    get('dispatch-disabled').checked = !enabled;
    get('failure-mode').disabled = !enabled;
    controls.consecutive_failures.disabled = !enabled;
    get('failure-count-panel').hidden = get('failure-mode').value !== 'consecutive';
  }

  const accountStateLabels = {
    abnormal: '异常',
    check_error: '检测异常',
    degraded: '降智',
    expired: '已到期',
    normal: '正常',
    overloaded: '过载',
    paused: '已停用',
    rate_limited: '限流',
    skipped: '已跳过',
    unchecked: '未检测',
    unknown: '状态未知',
    unsupported: '不支持检测',
  };

  function targetAvailable(accountId) {
    return accountId === null ? eligibleAccountIds.size > 0 : eligibleAccountIds.has(accountId);
  }

  function canDetectAccount(account) {
    return account.state === 'normal' && account.can_check === true;
  }

  function directoryRows(status) {
    if (!status || status.directory_error) return null;
    if (Object.hasOwn(status, 'account_rows')) {
      return Array.isArray(status.account_rows) ? status.account_rows : null;
    }
    if (!Array.isArray(status.accounts)) return null;
    const skipped = Array.isArray(status.skipped_accounts) ? status.skipped_accounts : [];
    return [
      ...status.accounts.filter(Boolean).map((account) => ({ ...account, state: 'normal', can_check: true })),
      ...skipped.filter(Boolean).map((account) => ({ ...account, can_check: false, skip_reason: account.reason })),
    ];
  }

  function accountStateCell(row, value, label, fallback) {
    const cell = document.createElement('td');
    const badge = document.createElement('span');
    const state = Object.hasOwn(accountStateLabels, value) ? value : fallback;
    badge.className = 'account-state';
    badge.dataset.state = state;
    badge.textContent = text(label) || accountStateLabels[state];
    cell.append(badge);
    row.append(cell);
    return cell;
  }

  function accountSubscriptionExpiry(value) {
    if (typeof value !== 'string' || !value || !Number.isFinite(Date.parse(value))) return '未知';
    if (/^\d{4}-\d{2}-\d{2}$/.test(value)) return value;
    return formatDate(value);
  }

  function accountPlatformUsage(usage) {
    const windows = [];
    for (const [key, label] of [['five_hour', '5小时'], ['seven_day', '7天']]) {
      const used = usage?.[key]?.utilization;
      if (Number.isFinite(used) && used >= 0) windows.push(`${label} ${used}%`);
    }
    return windows.join(' · ') || '未知';
  }

  function accountTableRow(account) {
    const row = document.createElement('tr');
    row.dataset.accountId = String(account.id);
    const name = text(account.name) || '账号';
    const accountLabel = name + ' (#' + account.id + ')';
    tableCell(row, accountLabel, 'detect-account-name');

    accountStateCell(row, account.state, account.state_label, 'unknown');
    tableCell(row, text(account.plan_type) || '未知', 'detect-account-plan');
    tableCell(row, accountSubscriptionExpiry(account.subscription_expires_at), 'record-time');
    tableCell(row, accountPlatformUsage(account.usage), 'detect-account-usage');
    row.lastElementChild.title = account.usage ? `平台已记录用量\n采样时间 ${formatDate(account.usage.checked_at)}` : '';
    const checkCell = accountStateCell(row, account.check_state, account.check_state_label, 'unchecked');
    if (account.check_state === 'skipped' || account.last_result === 'skipped') {
      const detail = document.createElement('small');
      detail.className = 'detect-check-reason';
      detail.textContent = text(account.check_reason).replace(/^已跳过模型检测[：:]\s*/, '') || '未记录具体原因，请重新检测';
      checkCell.append(detail);
    }

    tableCell(row, formatDate(account.last_checked_at), 'record-time');
    const reason = text(account.skip_reason) || (!canDetectAccount(account) ? '当前不可检测' :
      account.schedulable === false ? '已停调度，可复检' : '');
    tableCell(row, reason, 'detect-row-reason');
    const action = document.createElement('td');
    action.className = 'detect-row-action';
    const button = document.createElement('button');
    button.type = 'button';
    button.className = 'button detect-account-button';
    button.dataset.accountId = String(account.id);
    button.disabled = true;
    button.textContent = '检测';
    button.setAttribute('aria-label', '检测 ' + accountLabel);
    if (reason) button.title = reason;
    action.append(button);
    row.append(action);
    return row;
  }

  function renderAccountPage(requestedPage = accountPage) {
    const accounts = directoryAccounts || [];
    const pageCount = Math.max(1, Math.ceil(accounts.length / accountPageSize));
    const page = Math.min(pageCount, Math.max(1, requestedPage));
    const pageChanged = page !== accountPage;
    accountPage = page;

    const pageAccounts = accounts.slice((page - 1) * accountPageSize, page * accountPageSize);
    const key = JSON.stringify([savedTimezone, page, directoryAccounts === null, directoryError, pageAccounts]);
    if (key !== renderedDirectoryKey) {
      renderedDirectoryKey = key;
      const emptyMessage = directoryError || (directoryAccounts ? '宿主目录暂无账号。' : '暂未取得宿主目录账号。');
      showTable('detect-account-rows', 9, pageAccounts.map(accountTableRow), emptyMessage);
    }

    get('account-prev').disabled = page === 1;
    get('account-next').disabled = page === pageCount;
    get('account-page-size').disabled = accounts.length === 0;
    const pageStatus = `第 ${page} / ${pageCount} 页 · 共 ${accounts.length} 条`;
    const statusElement = get('account-page-status');
    if (statusElement.textContent !== pageStatus) statusElement.textContent = pageStatus;
    if (pageChanged) get('detect-table-area').scrollTop = 0;
    updateButtons();
  }

  function updateDirectory(status, fallback = '') {
    const availableRows = directoryRows(status);
    if (directoryRefreshError && availableRows !== null &&
        Date.parse(status.directory_last_read) > directoryRefreshErrorReadAt) {
      directoryRefreshError = '';
    }
    const rows = directoryRefreshError ? null : availableRows;
    directoryAccounts = rows?.filter((account) => Number.isSafeInteger(account?.id) && account.id > 0) ?? null;
    eligibleAccountIds.clear();
    for (const account of directoryAccounts || []) {
      if (canDetectAccount(account)) eligibleAccountIds.add(account.id);
    }
    directoryError = directoryRefreshError || text(status?.directory_error || fallback);
    renderAccountPage();
  }

  function applyForm(raw) {
    const previous = raw && typeof raw === 'object' && !Array.isArray(raw) ? raw : {};
    const config = { ...defaults, ...previous };
    if (!Object.hasOwn(previous, 'schedule_mode') && Object.hasOwn(previous, 'schedule')) config.schedule_mode = 'cron';
    savedTimezone = config.timezone || defaults.timezone;
    for (const [key, element] of Object.entries(controls)) {
      if (element.type === 'checkbox' || element.type === 'radio') element.checked = config[key] === true;
      else if (Array.isArray(config[key])) element.value = config[key].join(', ');
      else element.value = config[key] ?? '';
    }
    get('failure-mode').value = config.consecutive_failures > 1 ? 'consecutive' : 'immediate';
    if (config.consecutive_failures <= 1) controls.consecutive_failures.value = 2;
    get('daily-times').replaceChildren();
    for (const time of config.daily_times || []) addDailyTime(time);
    if (!get('daily-times').firstChild) addDailyTime('08:00');
    questions.replaceChildren();
    for (const question of config.questions || []) addQuestion(question);
    if (!questions.firstChild) addQuestion();
    updateScheduleControls();
    updateScheduleState();
    updateActionControls();
    get('settings-save-message').textContent = '';
    configMessage('');
  }

  function revealInvalidField(element) {
    panel.activate();
    const tabpanel = element.closest('[role="tabpanel"]');
    if (tabpanel) selectTab(get(tabpanel.getAttribute('aria-labelledby')));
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
      if (!answer) {
        const label = field('match').value === 'regex' ? '正则表达式' : '答案';
        invalid(field('answer'), `题目 ${index + 1} 缺少${label}。`);
      }
      return {
        name: field('name').value.trim() || `题目 ${index + 1}`,
        prompt,
        answer,
        match: field('match').value,
        case_sensitive: field('case_sensitive').checked,
      };
    });
  }

  function readForm(connection) {
    if (clearingRecords || manualSubmitting || manualJobId) throw new Error('请等待当前检测或清理完成后再保存。');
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

    if (controls.enabled.checked && controls.disable_on_failure.checked && !connection.admin_api_key) {
      panel.focusKey();
      throw new Error('开启自动停止和恢复调度时，请填写宿主管理密钥。');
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
      manual_account_ids: [],
      question_policy: controls.question_policy.value,
      request_error_policy: controls.request_error_policy.value,
      disable_on_failure: controls.disable_on_failure.checked,
      consecutive_failures: controls.disable_on_failure.checked && get('failure-mode').value === 'consecutive'
        ? readNumber('consecutive_failures') : 1,
      timeout_seconds: readNumber('timeout_seconds'),
      max_history: readNumber('max_history'),
      questions: readQuestions(),
    };
  }

  function readDraft(connection) {
    try {
      return readForm(connection);
    } catch (error) {
      configMessage(error.message, 'error');
      throw error;
    }
  }

  function revealConfigError(message) {
    const field = fieldForConfigError(message);
    if (field) revealInvalidField(field);
    else panel.activate();
    configMessage(message, 'error');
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
      showTable('quarantined', 3, renderQuarantined(pageItems), emptyMessage || '暂无自动调度记录');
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
      if (!renderedStatusKey) {
        renderRecordPage('history', '暂无可显示的巡检历史');
        renderRecordPage('quarantine', '暂无可显示的自动调度记录');
      }
      return;
    }
    runtimeMessage(status.last_error || '', status.last_error ? 'error' : '');

    const renderKey = `${savedTimezone}\n${result.status_json}`;
    if (renderKey === renderedStatusKey) return;
    renderedStatusKey = renderKey;
    const history = Array.isArray(status.history) ? status.history : [];
    const quarantined = Array.isArray(status.quarantined) ? status.quarantined : [];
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
        manualMessage('');
      } else if (ready && ['error', 'interrupted'].includes(jobStatus)) {
        const reason = job?.error || (status.last_job_id === manualJobId ? status.last_error : '');
        manualJobId = '';
        manualMessage(reason ? `立即检测未完成。${reason}` : '立即检测未完成，请查看检测记录。', 'error');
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
    if (!manualSubmitting && !manualJobId) manualTargetId = null;
    updateButtons();
  }

  function showDirectoryStatus(snapshot, readError = '') {
    if (directorySubmitting) return;
    const status = snapshot?.status;
    const runtimeId = status?.runtime_id;
    const refreshId = status?.directory_refresh_request_id;
    const refreshState = status?.directory_refresh_status;
    const refreshing = refreshState === 'running';
    directoryLoading = refreshing;

    if (directoryRequest) {
      const operation = directoryRequest;
      const changedRuntime = runtimeId && runtimeId !== operation.runtimeId;
      if (changedRuntime) {
        directoryRequest = null;
        updateDirectory(null, '插件运行实例已变化，请重新刷新。');
        return;
      }
      if (healthyRuntime(snapshot) && refreshId === operation.id) {
        if (refreshing) {
          operation.verifyUntil = Date.now() + 15000;
          return;
        }
        if (refreshState === 'done' || refreshState === 'failed') {
          directoryRequest = null;
          if (refreshState === 'failed') {
            updateDirectory(null, status.directory_error || '刷新宿主账号失败，请重试。');
            return;
          }
        }
      }
      if (directoryRequest) {
        if (Date.now() >= operation.verifyUntil) {
          directoryRequest = null;
          updateDirectory(null, '未能确认宿主账号已刷新，请重试。');
        }
        return;
      }
    }

    if (runtimeId && runtimeId !== directoryRuntime) {
      directoryRuntime = runtimeId;
      directoryReadAt = -Infinity;
    }
    if (refreshing) {
      return;
    }
    if (!status) {
      updateDirectory(null, readError || '启用插件后会自动读取宿主账号目录。');
      return;
    }
    const readAt = Date.parse(status.directory_last_read);
    if (Number.isFinite(readAt)) {
      if (readAt < directoryReadAt) return;
      directoryReadAt = readAt;
    }
    updateDirectory(status);
  }

  function schedulePoll() {
    clearTimeout(pollTimer);
    if (stopped) return;
    const active = manualSubmitting || manualJobId || hostRunning || directorySubmitting || directoryRequest || directoryLoading;
    pollTimer = setTimeout(() => void refreshStatus(), active ? 2000 : 10000);
  }

  function refreshStatus() {
    if (stopped) return Promise.resolve(null);
    if (statusRequest) return statusRequest;
    statusRequest = request('plugin.status').then(({ result }) => {
      if (stopped) return null;
      if (!result || typeof result !== 'object') throw new Error('宿主未返回插件状态。');
      const status = parseStatus(result.status_json);
      renderStatus(result, status);
      const snapshot = { result, status };
      showDirectoryStatus(snapshot);
      trackManualJob(snapshot);
      return snapshot;
    }).catch((error) => {
      if (!stopped) {
        runtimeMessage(error.message, 'error');
        showDirectoryStatus(null, '暂时无法读取宿主账号目录。');
        hostRunning = false;
        runtimeReady = false;
        if (manualJobId) manualMessage('暂时无法核对检测状态，正在重新读取。', 'error');
        updateButtons();
      }
      return null;
    }).finally(() => {
      statusRequest = null;
      schedulePoll();
    });
    return statusRequest;
  }

  function assertManualReady(snapshot, accountId) {
    if (!healthyRuntime(snapshot)) {
      throw new Error('请先在插件管理页启用插件并配置绑定，等待插件可用后再执行立即检测。');
    }
    if (snapshot.status.running) throw new Error('已有检测在运行，完成后可再次执行。');
    if (!targetAvailable(accountId)) {
      throw new Error(accountId === null ? '宿主目录当前没有可检测账号。' : '所选账号当前不可检测。');
    }
  }

  function newCommandId() {
    return Array.from(crypto.getRandomValues(new Uint8Array(16)),
      (byte) => byte.toString(16).padStart(2, '0')).join('');
  }

  async function requestDirectoryRefresh() {
    if (stopped || operationBusy()) return;
    directorySubmitting = true;
    directoryRefreshError = '';
    updateButtons();
    try {
      await statusRequest;
      if (stopped) return;
      const snapshot = await refreshStatus();
      if (stopped) return;
      if (!healthyRuntime(snapshot) || typeof snapshot.status.runtime_id !== 'string' || !snapshot.status.runtime_id) {
        throw new Error('插件尚未就绪，请启用插件并配置绑定后重试。');
      }
      const { runtime_id: runtimeId } = snapshot.status;
      if (snapshot.status.running || snapshot.status.directory_refresh_status === 'running') {
        throw new Error('插件已有任务正在运行，请稍后刷新。');
      }
      const previousId = snapshot.status.directory_refresh_request_id;
      const { result } = await request('iq.refresh', {}, 31000);
      // Drain any status read that started before the command returned.
      await statusRequest;
      if (stopped) return;
      const accepted = parseStatus(result?.status_json) || (await refreshStatus())?.status;
      if (stopped) return;
      if (accepted?.directory_refresh_accepted === false) {
        throw new Error(accepted.directory_refresh_error || '宿主未受理账号目录刷新，请重试。');
      }
      if (accepted?.runtime_id && accepted.runtime_id !== runtimeId) {
        throw new Error('插件运行实例已变化，请重新刷新。');
      }
      const id = accepted?.directory_refresh_request_id;
      if (accepted?.runtime_id !== runtimeId || typeof id !== 'string' || !id || id === previousId) {
        throw new Error(result?.message?.includes('智商检测：') ? result.message : '未能确认宿主账号刷新已启动，请重试。');
      }
      directoryRequest = { id, runtimeId, verifyUntil: Date.now() + 15000 };
    } catch (error) {
      directoryRequest = null;
      if (!stopped) {
        directoryRefreshError = text(error.message);
        directoryRefreshErrorReadAt = directoryReadAt;
        updateDirectory(null);
      }
    } finally {
      directorySubmitting = false;
      if (!stopped) {
        updateButtons();
        if (directoryRequest) await refreshStatus();
      }
    }
  }

  async function runNow(accountId = null) {
    if (stopped || detectionBusy() || !targetAvailable(accountId)) return;
    const targets = accountId === null ? [] : [accountId];
    manualTargetId = accountId;
    manualSubmitting = true;
    manualSubmitError = '';
    updateButtons();
    manualMessage('正在检查插件运行状态…');
    try {
      const snapshot = await refreshStatus();
      if (stopped) return;
      assertManualReady(snapshot, accountId);
      await statusRequest;
      if (stopped) return;
      const current = await refreshStatus();
      if (stopped) return;
      assertManualReady(current, accountId);
      const runtimeId = current.status.runtime_id;
      if (typeof runtimeId !== 'string' || !runtimeId) {
        throw new Error('当前插件未返回运行实例编号。请确认已安装支持立即检测的版本。');
      }
      const requestId = newCommandId();
      manualJobId = `manual-${requestId}`;
      manualMessage('正在提交立即检测。如宿主提示验证，请完成验证。');
      await request('iq.command', {
        manual_account_ids: targets,
        manual_request_id: requestId,
        manual_runtime_id: runtimeId,
      }, 31000);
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
      if (!manualJobId) manualTargetId = null;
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
        await request('iq.command', {
          clear_records_request_id: requestId,
          clear_records_runtime_id: current.status.runtime_id,
          clear_records_kind: kind,
        }, 31000);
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
    renderRecordPage('quarantine', '暂无可显示的自动调度记录');
    return;
  }

  window.addEventListener('pagehide', cleanup, { once: true });
  get('refresh-status').addEventListener('click', () => void requestDirectoryRefresh());
  get('run-now-all').addEventListener('click', () => void runNow());
  get('account-prev').addEventListener('click', () => renderAccountPage(accountPage - 1));
  get('account-next').addEventListener('click', () => renderAccountPage(accountPage + 1));
  get('account-page-size').addEventListener('change', (event) => {
    const size = Number(event.target.value);
    if (!accountPageSizes.includes(size) || size === accountPageSize) return;
    accountPageSize = size;
    renderAccountPage(1);
    get('detect-table-area').scrollTop = 0;
  });
  get('detect-account-rows').addEventListener('click', (event) => {
    const button = event.target.closest('button[data-account-id]');
    if (button && !button.disabled) void runNow(Number(button.dataset.accountId));
  });
  get('clear-records').addEventListener('click', () => {
    showClearRecordsConfirmation(get('clear-records-confirmation').hidden);
  });
  get('cancel-clear-records').addEventListener('click', () => showClearRecordsConfirmation(false, true));
  get('confirm-clear-records').addEventListener('click', () => void clearRecords());
  get('clear-records-confirmation').addEventListener('keydown', (event) => {
    if (event.key === 'Escape') showClearRecordsConfirmation(false, true);
  });
  get('add-question').addEventListener('click', () => addQuestion({}, true));
  get('save-settings').addEventListener('click', () => void saveSettings());
  get('settings').addEventListener('input', markSettingsChanged);
  get('settings').addEventListener('change', markSettingsChanged);
  controls.schedule_mode.addEventListener('change', updateScheduleControls);
  get('schedule-status').addEventListener('change', () => {
    if (formBusy) return;
    updateScheduleState();
  });
  get('add-daily-time').addEventListener('click', () => addDailyTime('', true));
  get('dispatch-status').addEventListener('change', () => {
    if (formBusy) return;
    updateActionControls();
  });
  get('failure-mode').addEventListener('change', updateActionControls);
  panel.registerDraft({
    read: readDraft,
    apply: applyForm,
    setBusy: setFormBusy,
    revealError: revealConfigError,
  });
  void refreshStatus();
})();
