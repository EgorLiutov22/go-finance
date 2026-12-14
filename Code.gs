/**
 * Google Таблица как UI для Expense Tracker.
 *
 * Листы (создаются пунктом меню «1. Создать листы»):
 *   Настройки   — адрес API, email, период отчёта
 *   Транзакции  — Дата | Категория | Сумма | Описание | Статус | ID
 *   Бюджеты     — Категория | Лимит в месяц | Статус
 *   Отчёт       — заполняется из GET /api/reports/summary
 *
 * Токен хранится в UserProperties (не в ячейках). Пароль спрашивается диалогом
 * и никуда не сохраняется.
 */

const SHEET = { settings: 'Настройки', tx: 'Транзакции', budgets: 'Бюджеты', report: 'Отчёт' };
const TX_COL = { date: 1, category: 2, amount: 3, description: 4, status: 5, id: 6 };
const BUDGET_COL = { category: 1, limit: 2, status: 3 };

function onOpen() {
  SpreadsheetApp.getUi()
    .createMenu('💰 Финансы')
    .addItem('1. Создать листы', 'setupSheets')
    .addItem('2. Регистрация', 'register')
    .addItem('3. Войти (получить токен)', 'login')
    .addSeparator()
    .addItem('Отправить новые транзакции', 'syncTransactions')
    .addItem('Отправить бюджеты', 'syncBudgets')
    .addItem('Сформировать отчёт', 'loadReport')
    .addSeparator()
    .addItem('Включить автоотправку при вводе', 'installAutoSync')
    .addItem('Выключить автоотправку', 'removeAutoSync')
    .addToUi();
}

// ---------- setup ----------

function setupSheets() {
  const ss = SpreadsheetApp.getActive();
  const settings = getOrCreate_(ss, SHEET.settings);
  if (!settings.getRange('A1').getValue()) {
    const now = new Date();
    const first = new Date(now.getFullYear(), now.getMonth(), 1);
    const last = new Date(now.getFullYear(), now.getMonth() + 1, 0);
    settings.getRange('A1:B4').setValues([
      ['API URL', 'https://YOUR-TUNNEL.trycloudflare.com'],
      ['Email', 'user@example.com'],
      ['Отчёт с', first],
      ['Отчёт по', last],
    ]);
    settings.getRange('B3:B4').setNumberFormat('yyyy-mm-dd');
    settings.getRange('A1:A4').setFontWeight('bold');
    settings.setColumnWidth(2, 360);
  }
  header_(getOrCreate_(ss, SHEET.tx), ['Дата', 'Категория', 'Сумма', 'Описание', 'Статус', 'ID']);
  ss.getSheetByName(SHEET.tx).getRange('A2:A').setNumberFormat('yyyy-mm-dd');
  header_(getOrCreate_(ss, SHEET.budgets), ['Категория', 'Лимит в месяц', 'Статус']);
  getOrCreate_(ss, SHEET.report);
  toast_('Листы готовы. Заполните «Настройки», затем «Регистрация» или «Войти».');
}

// ---------- auth ----------

function register() {
  const email = setting_('Email');
  const password = askPassword_('Регистрация ' + email + ': придумайте пароль (минимум 8 символов)');
  if (!password) return;
  const res = request_('post', '/api/auth/register', { email: email, password: password }, false);
  if (res.code === 201) {
    saveToken_(email, password);
  } else {
    alert_('Ошибка регистрации: ' + errorText_(res));
  }
}

function login() {
  const email = setting_('Email');
  const password = askPassword_('Пароль для ' + email);
  if (!password) return;
  saveToken_(email, password);
}

function saveToken_(email, password) {
  const res = request_('post', '/api/auth/login', { email: email, password: password }, false);
  if (res.code !== 200) {
    alert_('Не удалось войти: ' + errorText_(res));
    return;
  }
  PropertiesService.getUserProperties().setProperties({
    token: res.body.access_token,
    tokenExp: String(res.body.expires_at),
  });
  toast_('Вход выполнен, токен сохранён до ' + new Date(res.body.expires_at * 1000).toLocaleString());
}

// ---------- transactions ----------

/** Sends every row that has data but no ID yet. */
function syncTransactions() {
  const sh = SpreadsheetApp.getActive().getSheetByName(SHEET.tx);
  const last = sh.getLastRow();
  let sent = 0, failed = 0;
  for (let row = 2; row <= last; row++) {
    const r = sendTransactionRow_(sh, row);
    if (r === true) sent++;
    if (r === false) failed++;
  }
  toast_('Транзакции: отправлено ' + sent + ', ошибок ' + failed);
}

/** @return true — saved, false — rejected, null — row skipped */
function sendTransactionRow_(sh, row) {
  const v = sh.getRange(row, 1, 1, 6).getValues()[0];
  const date = v[TX_COL.date - 1], category = v[TX_COL.category - 1], amount = v[TX_COL.amount - 1];
  const id = v[TX_COL.id - 1];
  if (id || !category || amount === '' || amount === null) return null;

  const payload = {
    amount: typeof amount === 'number' ? amount : String(amount),
    category: String(category),
    description: String(v[TX_COL.description - 1] || ''),
  };
  if (date) payload.date = formatDate_(date);

  const res = request_('post', '/api/transactions', payload, true);
  const status = sh.getRange(row, TX_COL.status);
  if (res.code === 201) {
    sh.getRange(row, TX_COL.id).setValue(res.body.id);
    status.setValue('✅ сохранено').setBackground('#e6f4ea');
    return true;
  }
  const prefix = res.code === 409 ? '⛔ превышен бюджет: ' : '❌ ';
  status.setValue(prefix + errorText_(res)).setBackground(res.code === 409 ? '#fde7e9' : '#fff4e5');
  return false;
}

// ---------- budgets ----------

function syncBudgets() {
  const sh = SpreadsheetApp.getActive().getSheetByName(SHEET.budgets);
  let ok = 0, failed = 0;
  for (let row = 2; row <= sh.getLastRow(); row++) {
    const r = sendBudgetRow_(sh, row);
    if (r === true) ok++;
    if (r === false) failed++;
  }
  toast_('Бюджеты: сохранено ' + ok + ', ошибок ' + failed);
}

function sendBudgetRow_(sh, row) {
  const v = sh.getRange(row, 1, 1, 2).getValues()[0];
  if (!v[0] || v[1] === '') return null;
  const res = request_('post', '/api/budgets', {
    category: String(v[0]),
    limit: typeof v[1] === 'number' ? v[1] : String(v[1]),
  }, true);
  const status = sh.getRange(row, BUDGET_COL.status);
  if (res.code === 201) {
    status.setValue('✅ ' + new Date().toLocaleString()).setBackground('#e6f4ea');
    return true;
  }
  status.setValue('❌ ' + errorText_(res)).setBackground('#fff4e5');
  return false;
}

// ---------- report ----------

function loadReport() {
  const from = formatDate_(setting_('Отчёт с'));
  const to = formatDate_(setting_('Отчёт по'));
  const res = request_('get', '/api/reports/summary?from=' + from + '&to=' + to, null, true);
  if (res.code !== 200) {
    alert_('Отчёт не получен: ' + errorText_(res));
    return;
  }
  const r = res.body;
  const sh = SpreadsheetApp.getActive().getSheetByName(SHEET.report);
  sh.clear();
  sh.getCharts().forEach(function (c) { sh.removeChart(c); });

  sh.getRange('A1').setValue('Отчёт по тратам ' + r.from + ' — ' + r.to).setFontSize(14).setFontWeight('bold');
  sh.getRange('A2:B5').setValues([
    ['Всего потрачено', r.total],
    ['Транзакций', r.transactions_count],
    ['Бюджет за период', r.total_budget],
    ['Использовано бюджета, %', r.budget_used_percent],
  ]);
  sh.getRange('A6').setValue('Источник: ' + (r.cached ? 'кеш Redis (HIT)' : 'PostgreSQL (MISS)') + ', ' + new Date().toLocaleString())
    .setFontColor('#777777');

  const rows = [['Категория', 'Потрачено', 'Бюджет', '% бюджета', 'Превышен', 'Транзакций']];
  r.categories.forEach(function (c) {
    rows.push([c.category, c.spent, c.budget === null ? '—' : c.budget,
      c.budget_used_percent === null ? '—' : c.budget_used_percent, c.exceeded ? 'ДА' : '', c.transactions_count]);
  });
  const table = sh.getRange(8, 1, rows.length, rows[0].length);
  table.setValues(rows);
  sh.getRange(8, 1, 1, rows[0].length).setFontWeight('bold').setBackground('#eeeeee');
  sh.getRange('B2:B4').setNumberFormat('#,##0.00');
  if (rows.length > 1) {
    sh.getRange(9, 2, rows.length - 1, 2).setNumberFormat('#,##0.00');
    r.categories.forEach(function (c, i) {
      if (c.exceeded) sh.getRange(9 + i, 1, 1, rows[0].length).setBackground('#fde7e9');
    });
    const chart = sh.newChart().asPieChart()
      .addRange(sh.getRange(8, 1, rows.length, 2))
      .setOption('title', 'Траты по категориям')
      .setPosition(2, 8, 0, 0)
      .build();
    sh.insertChart(chart);
  }
  sh.autoResizeColumns(1, 6);
  toast_('Отчёт обновлён');
}

// ---------- auto sync on edit (installable trigger: simple onEdit cannot call UrlFetch) ----------

function installAutoSync() {
  removeAutoSync();
  ScriptApp.newTrigger('onEditAutoSync').forSpreadsheet(SpreadsheetApp.getActive()).onEdit().create();
  toast_('Автоотправка включена: строка отправится, когда заполнены Дата/Категория/Сумма');
}

function removeAutoSync() {
  ScriptApp.getProjectTriggers()
    .filter(function (t) { return t.getHandlerFunction() === 'onEditAutoSync'; })
    .forEach(function (t) { ScriptApp.deleteTrigger(t); });
}

function onEditAutoSync(e) {
  const sh = e.range.getSheet();
  const row = e.range.getRow();
  if (row < 2) return;
  if (sh.getName() === SHEET.tx && e.range.getColumn() <= TX_COL.description) {
    sendTransactionRow_(sh, row);
  } else if (sh.getName() === SHEET.budgets && e.range.getColumn() <= BUDGET_COL.limit) {
    sendBudgetRow_(sh, row);
  }
}

// ---------- helpers ----------

function request_(method, path, payload, withAuth) {
  const base = String(setting_('API URL')).replace(/\/+$/, '');
  const headers = { 'ngrok-skip-browser-warning': '1' };
  if (withAuth) {
    const p = PropertiesService.getUserProperties();
    const token = p.getProperty('token');
    if (!token || Number(p.getProperty('tokenExp')) * 1000 < Date.now()) {
      throw new Error('Нет действующего токена: выполните «Войти»');
    }
    headers.Authorization = 'Bearer ' + token;
  }
  const opts = { method: method, headers: headers, muteHttpExceptions: true };
  if (payload) {
    opts.contentType = 'application/json';
    opts.payload = JSON.stringify(payload);
  }
  const resp = UrlFetchApp.fetch(base + path, opts);
  let body = null;
  try { body = JSON.parse(resp.getContentText()); } catch (err) { body = { raw: resp.getContentText() }; }
  if (resp.getResponseCode() === 401 && withAuth) {
    PropertiesService.getUserProperties().deleteProperty('token');
  }
  return { code: resp.getResponseCode(), body: body };
}

function errorText_(res) {
  const e = res.body && res.body.error;
  if (!e) return 'HTTP ' + res.code;
  let text = e.message;
  if (e.fields) {
    text += ' (' + Object.keys(e.fields).map(function (k) { return k + ': ' + e.fields[k]; }).join('; ') + ')';
  }
  return text;
}

function setting_(name) {
  const sh = SpreadsheetApp.getActive().getSheetByName(SHEET.settings);
  if (!sh) throw new Error('Сначала выполните «Создать листы»');
  const values = sh.getRange('A1:B10').getValues();
  for (let i = 0; i < values.length; i++) {
    if (values[i][0] === name) return values[i][1];
  }
  throw new Error('В листе «Настройки» нет параметра ' + name);
}

function formatDate_(d) {
  if (d instanceof Date) return Utilities.formatDate(d, Session.getScriptTimeZone(), 'yyyy-MM-dd');
  return String(d).trim();
}

function getOrCreate_(ss, name) { return ss.getSheetByName(name) || ss.insertSheet(name); }

function header_(sh, cols) {
  sh.getRange(1, 1, 1, cols.length).setValues([cols]).setFontWeight('bold').setBackground('#eeeeee');
  sh.setFrozenRows(1);
}

function askPassword_(title) {
  const ui = SpreadsheetApp.getUi();
  const r = ui.prompt(title, ui.ButtonSet.OK_CANCEL);
  return r.getSelectedButton() === ui.Button.OK ? r.getResponseText() : '';
}

function toast_(msg) { SpreadsheetApp.getActive().toast(msg, 'Expense Tracker', 6); }

function alert_(msg) {
  try { SpreadsheetApp.getUi().alert(msg); } catch (e) { toast_(msg); }
}
