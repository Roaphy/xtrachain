
const $ = (id) => document.getElementById(id);
let state = null, selected = null, formFilled = false, watchedJob = null;
// The panel always shows the running job, or the latest finished job when idle.
let logShownId = null, warnedMysql = false;

function toast(message, bad, detail) {
  const box = $('toasts');
  const el = document.createElement('div');
  const warn = bad === 'warn';
  el.className = 'toast' + (warn ? ' warn' : bad ? ' bad' : '');
  el.setAttribute('role', bad === true ? 'alert' : 'status');

  const dot = document.createElement('span');
  dot.className = 'dot';
  dot.textContent = bad === true ? '\u2715' : warn ? '!' : '\u2713';

  const body = document.createElement('div');
  const msg = document.createElement('div');
  msg.className = 'msg';
  msg.textContent = message;
  body.appendChild(msg);
  if (detail) {
    const sub = document.createElement('div');
    sub.className = 'sub';
    sub.textContent = detail;
    body.appendChild(sub);
  }

  const close = document.createElement('button');
  close.type = 'button';
  close.className = 'x';
  close.setAttribute('aria-label', 'Dismiss');
  close.textContent = '\u00d7';
  close.onclick = () => el.remove();

  el.append(dot, body, close);
  // Newest first, so a result lands on top of the "started" line it answers.
  box.prepend(el);
  while (box.children.length > 5) box.lastChild.remove();

  // It clears itself: four seconds is enough to read one good line, a failure
  // stays long enough to be acted on.
  setTimeout(() => { el.classList.add('out'); setTimeout(() => el.remove(), 320); },
             bad ? 12000 : 5000);
  return el;
}

// A job this page started is reported when it leaves the running slot, so the
// reader is told that it finished or failed without watching the log panel.
function reportFinished() {
  if (!watchedJob) return;
  if (state.job && state.job.id === watchedJob) return;
  const done = (state.history || []).find((job) => job.id === watchedJob);
  if (!done) return;
  watchedJob = null;
  const label = done.label || done.kind || 'job';
  const took = done.seconds ? ' in ' + dur(done.seconds) : '';
  const title = label.charAt(0).toUpperCase() + label.slice(1);
  if (done.status === 'ok') toast(title + ' finished' + took, false, 'The backup list and the log are up to date.');
  else toast(title + ' failed' + took, true, 'Open the Job log panel for the reason.');
}

async function api(path, body) {
  const res = await fetch(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-Requested-With': 'xtrachain' },
    body: JSON.stringify(body || {})
  });
  const text = await res.text();
  let data = {};
  try { data = JSON.parse(text); } catch (e) { data = { error: text.trim() }; }
  if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
  return data;
}

function dur(seconds) {
  seconds = Math.max(0, Math.round(seconds));
  if (seconds < 60) return seconds + 's';
  const m = Math.floor(seconds / 60), s = seconds % 60;
  if (m < 60) return m + 'm ' + s + 's';
  const h = Math.floor(m / 60);
  return h + 'h ' + (m % 60) + 'm';
}

// A running backup's duration counts up between polls. Only the cell text
// changes: replacing the row would take the button out from under the cursor.
function tickDurations() {
  const now = Math.floor(Date.now() / 1000);
  for (const el of document.querySelectorAll('td[data-start]')) {
    const start = Number(el.dataset.start);
    if (start) el.textContent = dur(now - start);
  }
}

function until(ts) {
  if (!ts) return '—';
  const diff = ts - Math.floor(Date.now() / 1000);
  return diff <= 0 ? 'due now' : 'in ' + dur(diff);
}

function setStatus(text, cls) {
  const el = $('status');
  el.textContent = text;
  el.className = 'pill ' + (cls || '');
}

function render() {
  const tool = state.xtrabackup_name || 'xtrabackup';
  const maria = /maria/i.test(tool);
  const manager = maria ? 'MariaDB Backup manager' : 'Percona XtraBackup manager';
  document.querySelector('.brand .sub').textContent =
    manager + ' · ' + tool + ': ' + (state.xtrabackup || '?');
  document.title = 'xtrachain — ' + (maria ? 'MariaDB Backup manager' : 'XtraBackup manager');

  // the running build, so a server running old code is obvious at a glance
  $('app-version').textContent = 'xtrachain ' + (state.version || '?');

  // A replica backup carries the source position, so say so in the header and
  // in the form: an operator must know which way the machine points.
  const replica = state.replica || { on: 0, mode: 'auto', why: '' };
  $('replica-pill').hidden = !replica.on;
  $('replica-pill').title = 'This server copies from another one (' + replica.why +
    '), so every backup gets --slave-info.';
  const replicaNote = $('replica-state');
  if (replicaNote) {
    // The tick forces the flag on; unticked is the default, which looks on
    // this host. A config that still says "off" is shown as it is.
    const mode = (state.config && state.config.replica) || 'auto';
    if (mode === 'on') {
      replicaNote.textContent = 'forced on';
    } else if (mode === 'off') {
      replicaNote.textContent = 'off';
    } else {
      replicaNote.textContent = 'auto: ' + (replica.on ? 'replica' : 'not a replica');
    }
    // The full reason stays in the tooltip: the line has to stay one line.
    replicaNote.title = mode === 'on'
      ? 'Every backup gets --slave-info --safe-slave-backup.'
      : 'Detected here: ' + (replica.why || 'not checked yet');
  }

  if (state.job) {
    setStatus(state.job.label + ' — ' + dur(state.now - state.job.started), 'busy');
    $('btn-cancel').disabled = false;
  } else {
    setStatus('idle', 'ok');
    $('btn-cancel').disabled = true;
  }
  // Nothing that talks to MySQL may start before its password is stored.
  const needsMysql = !!state.needs_mysql_password;
  $('btn-full').disabled = !!state.job || needsMysql;
  $('btn-inc').disabled = !!state.job || needsMysql;
  $('btn-validate-newest').disabled = needsMysql;
  $('btn-prune').disabled = needsMysql;
  $('mysql-required').hidden = !needsMysql;
  $('c-password').placeholder = needsMysql
    ? 'required: the MySQL password must be stored before any job runs'
    : 'leave empty to keep the saved one';
  if (needsMysql && !warnedMysql) {
    warnedMysql = true;
    toast('MySQL password required', true,
          'Enter it under Configuration \u2192 MySQL password and save, then run jobs.');
  }

  const s = state.schedule;
  // The same lines twice: on the main page and in the configuration form.
  renderSchedule($('sched-top'), s);
  renderSchedule($('sched-info'), s);
  $('sched-state').textContent = s.enabled ? 'running' : 'paused';

  renderBackups();
  renderActivity();
  if (!formFilled) fillForm();
  refreshLog();
}

const PAGE_SIZE = 10;
let backupPage = 0;
let backupKey = null;

function renderBackups() {
  const host = $('backups');
  const list = state.backups || [];
  $('chain-info').textContent = list.length
    ? list.length + ' backups · ' + list.filter(b => b.type === 'full').length + ' full · '
      + list.filter(b => b.type === 'inc').length + ' incremental'
    : '';

  if (!list.length) {
    if (backupKey !== 'empty') {
      backupKey = 'empty';
      host.innerHTML = '<div class="empty">No backups yet. Use <b>Full backup</b> to create the first one.</div>';
    }
    return;
  }

  const table = document.createElement('table');
  const head = document.createElement('thead');
  const hr = document.createElement('tr');
  for (const label of ['Name', 'Type', 'Stored', 'Time', 'Duration', 'Size', 'To LSN', 'Status', 'Log', '']) {
    const th = document.createElement('th');
    th.textContent = label;
    hr.appendChild(th);
  }
  head.appendChild(hr);
  table.appendChild(head);

  // Newest first, ten rows a page: one screen instead of a wall of rows.
  const rows = list.slice().reverse();
  const pages = Math.max(1, Math.ceil(rows.length / PAGE_SIZE));
  if (backupPage > pages - 1) backupPage = pages - 1;
  if (backupPage < 0) backupPage = 0;
  const start = backupPage * PAGE_SIZE;

  // The page is polled once a second. Rebuilding an identical table on every
  // poll throws away the button under the reader's cursor, so a click can be
  // lost: render only when the rows or the page actually changed.
  const key = backupPage + '|' + rows
    .map((b) => [b.name, b.type, b.status, b.size, b.time, b.to_lsn, b.log,
      b.compress, b.encrypt, b.started_at, b.finished_at, b.seconds,
      state.needs_mysql_password ? 1 : 0].join(':'))
    .join('|');
  if (key === backupKey) return;
  backupKey = key;

  const body = document.createElement('tbody');
  for (const b of rows.slice(start, start + PAGE_SIZE)) {
    const tr = document.createElement('tr');

    const name = document.createElement('td');
    name.className = 'mono';
    name.textContent = b.name;
    tr.appendChild(name);

    const type = document.createElement('td');
    const tag = document.createElement('span');
    tag.className = 'tag ' + b.type;
    tag.textContent = b.type;
    type.appendChild(tag);
    tr.appendChild(type);

    // What the backup was written with: plain, or a compressor and/or cipher.
    // The values come from the backup's own manager.json, not the current
    // config, so an old row keeps saying how it really is on disk.
    const stored = document.createElement('td');
    stored.style.whiteSpace = 'nowrap';
    const zip = b.compress && b.compress !== 'none' ? b.compress : '';
    const enc = b.encrypt && b.encrypt !== 'none' ? b.encrypt : '';
    if (!zip && !enc) {
      stored.className = 'muted';
      stored.textContent = 'plain';
    } else {
      if (zip) {
        const z = document.createElement('span');
        z.className = 'tag zip';
        z.textContent = zip;
        z.title = 'compressed with ' + zip;
        stored.appendChild(z);
      }
      if (enc) {
        const e = document.createElement('span');
        e.className = 'tag enc';
        e.textContent = enc;
        e.title = 'encrypted with ' + enc;
        stored.appendChild(e);
      }
    }
    tr.appendChild(stored);

    const when = document.createElement('td');
    when.className = 'mono';
    when.textContent = b.time ? new Date(b.time * 1000).toLocaleString() : '—';
    when.title = b.time ? new Date(b.time * 1000).toString() : 'time unknown';
    tr.appendChild(when);

    // How long the backup took, or the time so far for one still being written.
    // A running row is ticked in place by tickDurations(), so the table is not
    // rebuilt every second just because the number grew.
    const took = document.createElement('td');
    took.className = 'mono';
    if (b.status === 'running' && b.started_at) {
      took.dataset.start = b.started_at;
      took.textContent = dur(state.now - b.started_at);
      took.title = 'started ' + new Date(b.started_at * 1000).toLocaleString()
        + ' \u2014 still running';
    } else {
      const secs = (b.started_at && b.finished_at)
        ? b.finished_at - b.started_at
        : b.seconds;
      if (typeof secs === 'number' && secs >= 0) {
        took.textContent = dur(secs);
      } else {
        took.textContent = '\u2014';
        took.className = 'mono muted';
      }
      took.title = b.started_at
        ? 'started ' + new Date(b.started_at * 1000).toLocaleString()
          + (b.finished_at
            ? ', finished ' + new Date(b.finished_at * 1000).toLocaleString()
            : '')
        : 'no timing recorded for this backup';
    }
    tr.appendChild(took);

    const size = document.createElement('td');
    size.className = 'mono';
    size.textContent = b.size_human;
    tr.appendChild(size);

    const lsn = document.createElement('td');
    lsn.className = 'mono';
    lsn.textContent = b.to_lsn || '—';
    tr.appendChild(lsn);

    const status = document.createElement('td');
    const st = document.createElement('span');
    const statusText = b.status || 'ok';
    st.className = 'tag ' + (statusText === 'ok' ? 'ok'
      : statusText === 'running' ? 'running'
      : statusText === 'incomplete' ? 'incomplete' : 'failed');
    st.textContent = statusText;
    st.title = statusText === 'running'
      ? 'this backup is being written right now'
      : statusText === 'incomplete'
        ? 'the job stopped before the backup recorded itself; it cannot be restored'
        : statusText;
    status.appendChild(st);
    tr.appendChild(status);

    // This backup's own log, and only its own: the icon is a download link, so
    // one click saves that backup's log and nothing else.
    const logCell = document.createElement('td');
    if (b.log) {
      const get = document.createElement('a');
      get.className = 'btn icon';
      get.href = '/api/log/download?id=' + encodeURIComponent(b.name);
      get.setAttribute('download', b.name + '.log');
      get.title = 'Download the log of ' + b.name;
      get.setAttribute('aria-label', get.title);
      get.innerHTML = '<svg viewBox="0 0 16 16" aria-hidden="true"><path d="M7.25 1.75a.75.75 0 0 1 1.5 0v6.19l1.72-1.72a.75.75 0 1 1 1.06 1.06l-3 3a.75.75 0 0 1-1.06 0l-3-3a.75.75 0 1 1 1.06-1.06l1.72 1.72V1.75zM2 12.5a.75.75 0 0 1 .75-.75h10.5a.75.75 0 0 1 0 1.5H2.75A.75.75 0 0 1 2 12.5z"/></svg>';
      logCell.appendChild(get);
    } else {
      logCell.className = 'muted';
      logCell.textContent = '\u2014';
      logCell.title = 'no job log was kept for this backup';
    }
    tr.appendChild(logCell);

    const actions = document.createElement('td');
    actions.style.whiteSpace = 'nowrap';
    const v = document.createElement('button');
    v.className = 'small';
    v.textContent = 'Validate';
    v.onclick = () => run('validate', b.name);
    v.disabled = !!state.needs_mysql_password;
    v.title = v.disabled ? 'Store the MySQL password first' : 'Check this backup and its chain';
    const r = document.createElement('button');
    r.className = 'small accent';
    r.style.marginLeft = '6px';
    r.textContent = 'Restore';
    r.onclick = () => openRestore(b);
    r.disabled = !!state.needs_mysql_password;
    r.title = r.disabled ? 'Store the MySQL password first' : 'Reopen this backup into a datadir';
    const del = document.createElement('button');
    del.className = 'small danger';
    del.style.marginLeft = '6px';
    del.textContent = 'Delete';
    del.title = 'Delete this backup and its directory';
    del.onclick = () => deleteBackup(b);
    del.disabled = !!state.needs_mysql_password;
    actions.appendChild(v);
    actions.appendChild(r);
    actions.appendChild(del);
    tr.appendChild(actions);

    body.appendChild(tr);
  }
  table.appendChild(body);
  host.innerHTML = '';
  host.appendChild(table);

  if (pages > 1) {
    const pager = document.createElement('div');
    pager.className = 'pager';

    const info = document.createElement('span');
    info.className = 'muted';
    info.textContent = 'Showing ' + (start + 1) + '\u2013'
      + Math.min(start + PAGE_SIZE, rows.length) + ' of ' + rows.length;
    pager.appendChild(info);

    const prev = document.createElement('button');
    prev.className = 'small';
    prev.textContent = '\u2039 Newer';
    prev.disabled = backupPage === 0;
    prev.onclick = () => { backupPage -= 1; renderBackups(); };
    pager.appendChild(prev);

    const next = document.createElement('button');
    next.className = 'small';
    next.textContent = 'Older \u203a';
    next.disabled = backupPage >= pages - 1;
    next.onclick = () => { backupPage += 1; renderBackups(); };
    pager.appendChild(next);

    const label = document.createElement('span');
    label.className = 'muted';
    label.style.marginRight = '0';
    label.textContent = 'Page ' + (backupPage + 1) + ' of ' + pages;
    pager.appendChild(label);

    host.appendChild(pager);
  }
}

// renderSchedule writes what happened and what comes next into one host.
function renderSchedule(host, s) {
  if (!host) return;
  host.textContent = '';

  const when = (ts) => ts ? new Date(ts * 1000).toLocaleString() : 'never';
  // Two lines: what happened, then what is coming.
  const lines = [
    [['last full', when(s.last_full)], ['last inc', when(s.last_inc)]],
    [['next full', s.enabled ? until(s.next_full_at) : 'paused'],
     ['next inc', s.enabled ? until(s.next_inc_at) : 'paused']]
  ];
  for (const line of lines) {
    const row = document.createElement('div');
    row.className = 'sched-line';
    for (const [k, v] of line) {
      const span = document.createElement('span');
      span.textContent = k + ' ';
      const b = document.createElement('b');
      b.textContent = v;
      span.appendChild(b);
      row.appendChild(span);
    }
    host.appendChild(row);
  }

  if (s.full_required) {
    const reset = document.createElement('div');
    reset.className = 'sched-line';
    reset.style.color = 'var(--warn)';
    reset.textContent = 'chain reset (' + s.full_required + ') — the next backup will be a full one';
    host.appendChild(reset);
  }
}

let activityKey = null;

// The activity log lists the actions taken here, newest first. It is small, so
// the table is rebuilt only when an entry or its status changed.
function renderActivity() {
  const host = $('activity');
  if (!host) return;
  const list = state.activity || [];
  const key = list.map((e) => [e.time, e.user, e.action, e.status, e.job || '', e.detail]
    .join(':')).join('|');
  if (key === activityKey) return;
  activityKey = key;

  if (!list.length) {
    host.innerHTML = '<div class="empty">No activity yet. Backups, validations, restores, deletes and configuration changes will appear here.</div>';
    return;
  }

  const table = document.createElement('table');
  const head = document.createElement('thead');
  const hr = document.createElement('tr');
  for (const label of ['Time', 'User', 'Action', 'Detail', 'Status']) {
    const th = document.createElement('th');
    th.textContent = label;
    hr.appendChild(th);
  }
  head.appendChild(hr);
  table.appendChild(head);

  const body = document.createElement('tbody');
  for (const e of list) {
    const tr = document.createElement('tr');

    const when = document.createElement('td');
    when.className = 'mono';
    when.textContent = e.time ? new Date(e.time * 1000).toLocaleString() : '\u2014';
    tr.appendChild(when);

    const who = document.createElement('td');
    who.textContent = e.user || '\u2014';
    tr.appendChild(who);

    const action = document.createElement('td');
    const tag = document.createElement('span');
    tag.className = 'tag';
    tag.textContent = e.action || 'action';
    action.appendChild(tag);
    tr.appendChild(action);

    const detail = document.createElement('td');
    detail.className = 'mono';
    detail.textContent = e.detail || '\u2014';
    tr.appendChild(detail);

    const status = document.createElement('td');
    const st = document.createElement('span');
    const value = e.status || 'started';
    st.className = 'tag ' + (value === 'ok' ? 'ok' : value === 'failed' ? 'failed' : 'running');
    st.textContent = value;
    status.appendChild(st);
    tr.appendChild(status);

    body.appendChild(tr);
  }
  table.appendChild(body);
  host.innerHTML = '';
  host.appendChild(table);
}

function fillForm() {
  const c = state.config;
  $('c-backup_root').value = c.backup_root || '';
  // Like the socket: an empty field means "auto", so the placeholder shows the
  // datadir and owner read from the running MySQL server.
  $('c-datadir').value = c.datadir_set ? (c.datadir || '') : '';
  $('c-datadir').placeholder = c.datadir || '/var/lib/mysql';
  $('c-mysql_restart_command').value = (c.mysql_restart_command || []).join(', ');
  $('c-datadir_owner').value = c.datadir_owner_set ? (c.datadir_owner || '') : '';
  $('c-datadir_owner').placeholder = c.datadir_owner_resolved || 'mysql:mysql';
  // Like the socket: an empty field means "auto", so the placeholder shows the
  // tool the service resolves for this server without pinning it.
  $('c-xtrabackup_bin').value = c.xtrabackup_bin_set ? (c.xtrabackup_bin || '') : '';
  $('c-xtrabackup_bin').placeholder = c.xtrabackup_bin_resolved || 'auto';
  $('c-defaults_file').value = c.defaults_file || '';
  // Like the staging dir: an empty field means "find it", not "none", so the
  // placeholder shows the socket the service resolves without pinning it.
  $('c-socket').value = c.socket_set ? (c.socket || '') : '';
  $('c-socket').placeholder = c.socket
    ? c.socket : 'auto: SHOW VARIABLES socket, my.cnf, then <datadir>/mysql.sock';
  $('c-user').value = c.user || '';
  $('c-parallel').value = c.parallel || '';
  $('c-compress').value = c.compress || 'none';
  $('c-encrypt').value = c.encrypt || 'none';
  $('c-encrypt_key_file').value = c.encrypt_key_file || '';
  // Empty means "follow backup_root": a value that is just the default is not
  // shown, so changing the root moves the staging dir unless one was typed.
  $('c-stage_root').value = c.stage_root_set ? (c.stage_root || '') : '';
  // A root typed with a trailing slash would otherwise print "…//.stage" in
  // the hint, which reads like a path the tool would really use.
  $('c-stage_root').placeholder = c.backup_root
    ? c.backup_root.replace(/\/+$/, '') + '/.stage' : '(default: backup_root/.stage)';
  $('c-replica').checked = c.replica === 'on';
  $('c-extra_args').value = (c.extra_args || []).join(', ');
  $('c-full_backups').value = c.retention.full_backups ?? '';
  $('c-max_age_days').value = c.retention.max_age_days ?? '';
  $('c-enabled').checked = !!c.schedule.enabled;
  $('c-inc_every_minutes').value = c.schedule.inc_every_minutes ?? 15;
  $('c-full_every_days').value = c.schedule.full_every_days ?? 7;

  const pw = $('password-state');
  if (state.password_set) {
    pw.textContent = 'stored encrypted (' + (state.password_encryption || 'RSA-4096') + ') · key file ' + state.password_key_file;
  } else if (state.password_source === 'env') {
    pw.textContent = 'no password stored — using MYSQL_PWD from the environment';
  } else {
    pw.textContent = 'no password stored — enter it here (it is encrypted before saving) '+
                     'or leave it empty and let the service export MYSQL_PWD';
  }
  formFilled = true;
  refreshSteppers();
}
// Every number field gets its own stepper: the browser's is a white box on this
// dark form, and these two buttons stop at the field's min and max.
function addSteppers() {
  document.querySelectorAll('input[type=number]').forEach((input) => {
    const wrap = document.createElement('div');
    wrap.className = 'num';
    input.parentNode.insertBefore(wrap, input);
    wrap.appendChild(input);

    const make = (sign, label) => {
      const b = document.createElement('button');
      b.type = 'button';
      b.className = 'step';
      b.textContent = sign;
      b.title = label;
      b.setAttribute('aria-label', label);
      b.onclick = () => stepNumber(input, sign === '+' ? 1 : -1);
      return b;
    };

    wrap.appendChild(make('\u2212', 'One less'));
    wrap.appendChild(make('+', 'One more'));
    input.addEventListener('input', refreshSteppers);
  });
  refreshSteppers();
}

// stepNumber moves one number field by one step, clamped to its min and max.
// An empty field starts from its placeholder, so + on a blank box is not 1.
function stepNumber(input, dir) {
  const min = input.min === '' ? -Infinity : Number(input.min);
  const max = input.max === '' ? Infinity : Number(input.max);
  const by = Number(input.step) || 1;

  let now = input.value.trim() === '' ? NaN : Number(input.value);
  if (!Number.isFinite(now)) now = Number(input.placeholder);
  if (!Number.isFinite(now)) now = Number.isFinite(min) ? min : 0;

  let next = now + dir * by;
  if (next < min) next = min;
  if (next > max) next = max;
  input.value = String(next);
  refreshSteppers();
}

// refreshSteppers greys the minus at the minimum and the plus at the maximum.
function refreshSteppers() {
  document.querySelectorAll('.num').forEach((wrap) => {
    const input = wrap.querySelector('input[type=number]');
    const buttons = wrap.querySelectorAll('.step');
    if (!input || buttons.length !== 2) return;

    const min = input.min === '' ? -Infinity : Number(input.min);
    const max = input.max === '' ? Infinity : Number(input.max);
    const now = Number(input.value.trim() === '' ? input.placeholder : input.value);

    buttons[0].disabled = Number.isFinite(now) && now <= min;
    buttons[1].disabled = Number.isFinite(now) && now >= max;
  });
}


async function refreshLog() {
  const latest = state.history && state.history.length
    ? state.history[state.history.length - 1] : null;
  const running = state.job && state.job.id ? state.job : null;
  const id = running ? running.id : (latest ? latest.id : null);
  const status = running ? 'running' : (latest && latest.status === 'failed' ? 'failed' : '');
  $('log-name').textContent = id
    ? id + ' · ' + (status || 'latest') : '';
  const dl = $('log-download');
  if (id) {
    dl.href = '/api/log/download?id=' + encodeURIComponent(id);
    dl.hidden = false;
  } else {
    dl.hidden = true;
  }
  if (!id) return;
  const pre = $('log');
  if (logShownId !== id) {
    logShownId = id;
    pre.textContent = '';
  }
  try {
    const res = await fetch('/api/log?id=' + encodeURIComponent(id));
    const text = await res.text();
    if (logShownId !== id) return;   // a newer job replaced this one meanwhile
    const pinned = pre.scrollTop + pre.clientHeight >= pre.scrollHeight - 30;
    if (pre.textContent !== text) {
      pre.textContent = text || '(no output yet)';
      if (pinned) pre.scrollTop = pre.scrollHeight;
    }
  } catch (e) { /* transient */ }
}

// The page is polled every two seconds, so a server restart, a closed laptop or
// a page opened as a file must be a temporary state, never a dead-end error:
// the last data stays on screen and the next successful poll takes over again.
async function refresh() {
  let res;
  try {
    res = await fetch('/api/state', { headers: { Accept: 'application/json' } });
  } catch (e) {
    setStatus('server not reachable — retrying…', 'busy');
    return;
  }

  if (res.status === 401) {
    // The session expired (twelve hours of no requests), so ask for the login
    // again instead of showing a parse error over a page that cannot load data.
    setStatus('signed out — back to the login…', 'busy');
    window.location = '/login';
    return;
  }

  if (res.status === 403) {
    // Everything but the change form is closed while the default password
    // stands. Saying so once, on the form, is better than a new notice on
    // every poll of a page that can never load data.
    const text = await res.text().catch(() => '');
    if (/password change required/i.test(text)) {
      setStatus('password change required — opening the form…', 'busy');
      window.location = '/password';
      return;
    }
    setStatus('refused: ' + (text.trim() || res.status), 'bad');
    return;
  }

  if (!res.ok) {
    // A 404 is what a page opened as a file gets: there is no service behind it.
    setStatus(res.status === 404
      ? 'this page is not served by xtrachain — open the service address'
      : 'server error ' + res.status + ' — retrying…', 'bad');
    return;
  }

  let next;
  try {
    next = await res.json();
  } catch (e) {
    setStatus('server sent an unexpected answer — retrying…', 'busy');
    return;
  }

  state = next;
  render();
  reportFinished();
}

async function run(action, backup) {
  try {
    if (action === 'validate') {
      const job = await api('/api/validate', { backup });
      watchedJob = job.id || null;
      toast('Validation started' + (backup ? ' for ' + backup : ''), false,
            'You will be told here how it went.');
      refresh();
      return;
    }
    if (action === 'full' || action === 'inc') {
      const kind = action === 'inc' ? 'Incremental' : 'Full';
      const job = await api('/api/backup', { type: action });
      watchedJob = job.id || null;
      toast(kind + ' backup started', false, 'You will be told here how it went.');
      refresh();
    }
  } catch (e) { toast(e.message, true); }
}

async function deleteBackup(b) {
  if (!confirm('Delete backup ' + b.name + '? Its files are removed for good.')) return;
  try {
    const job = await api('/api/delete', { backup: b.name });
    watchedJob = job.id || null;
    toast('Deleting ' + b.name, false, 'You will be told here how it went.');
    refresh();
  } catch (e) { toast(e.message, true); }
}

function renderRestoreMeta(b, note) {
  $('restore-meta').innerHTML = '';
  const meta = [['type', b.type || '—'], ['size', b.size_human || '—'],
                ['to_lsn', b.to_lsn || '—'], ['status', b.status || 'ok']];
  for (const [k, v] of meta) {
    const span = document.createElement('span');
    span.textContent = k + ' ';
    const val = document.createElement('b');
    val.textContent = v;
    span.appendChild(val);
    $('restore-meta').appendChild(span);
  }
  if (note) {
    const span = document.createElement('span');
    span.style.color = 'var(--warn)';
    span.textContent = note;
    $('restore-meta').appendChild(span);
  }
}

// withPoint: opened from the point-in-time panel, so restore by that moment.
function openRestore(b, withPoint) {
  selected = b;
  restoreAt = withPoint ? pitrAt : null;
  $('restore-card').hidden = false;
  $('restore-name').textContent = b.name;
  renderRestoreMeta(b, restoreAt
    ? 'restore point ' + new Date(restoreAt * 1000).toLocaleString() + ' → nearest backup'
    : null);
  if (!$('restore-datadir').value) $('restore-datadir').value = state.config.datadir || '';

  const cmds = state.config.mysql_restart_command || [];
  $('restore-restart').disabled = !cmds.length;
  $('restore-restart').checked = !!cmds.length;
  $('restart-hint').textContent = cmds.length
    ? 'MySQL will be started again with: ' + cmds.join(' ')
    : 'No restart command configured: set one under Configuration, or start MySQL yourself afterwards.';

  $('restore-card').scrollIntoView({ block: 'center' });
}

$('btn-full').onclick = () => run('full');
$('btn-inc').onclick = () => run('inc');
$('btn-validate-newest').onclick = () => run('validate', null);
$('btn-cancel').onclick = async () => {
  try { await api('/api/cancel', {}); toast('Cancel requested'); refresh(); }
  catch (e) { toast(e.message, true); }
};
$('restore-close').onclick = () => { $('restore-card').hidden = true; };
let restoreAt = null;
let pitrAt = null;

async function searchPointInTime() {
  const value = $('pitr-at').value;
  if (!value) { toast('Pick a date and time first', true); return; }
  const ms = new Date(value).getTime();
  if (isNaN(ms)) { toast('That date and time is not valid', true); return; }
  try {
    const r = await api('/api/pitr', { at: Math.floor(ms / 1000) });
    pitrAt = r.at;
    renderPitr(r);
  } catch (e) {
    const host = $('pitr-result');
    host.className = 'empty';
    host.textContent = e.message;
    toast(e.message, true);
  }
}

// gap says how far a moment is from another in words a person reads fast.
function gapWords(seconds) {
  const s = Math.abs(seconds);
  if (s < 90) return Math.round(s) + ' seconds';
  if (s < 5400) return Math.round(s / 60) + ' minutes';
  if (s < 172800) return Math.round(s / 3600) + ' hours';
  return (s / 86400).toFixed(1) + ' days';
}

function renderPitr(r) {
  const host = $('pitr-result');
  host.className = '';
  while (host.firstChild) host.removeChild(host.firstChild);

  const nearest = r.backups.find(b => b.name === r.nearest) || { name: r.nearest };

  // Only the nearest backup is offered: the rest are not what was asked for.
  const found = document.createElement('div');
  found.className = 'pitr-found';

  const label = document.createElement('div');
  label.className = 'pitr-label';
  label.textContent = 'Nearest to ' + new Date(r.at * 1000).toLocaleString();

  const name = document.createElement('div');
  name.className = 'pitr-name';
  name.textContent = r.nearest;

  const detail = document.createElement('div');
  detail.className = 'pitr-meta';
  const parts = [];
  if (nearest.time) {
    parts.push('Taken ' + new Date(nearest.time * 1000).toLocaleString());
    const diff = nearest.time - r.at;
    parts.push(gapWords(diff) + (diff < 0 ? ' before' : ' after') + ' your moment');
  } else {
    parts.push(r.nearest_delta_human);
  }
  parts.push('LSN ' + (nearest.to_lsn || '?'));
  detail.textContent = parts.join(' · ');

  const go = document.createElement('button');
  go.className = 'small accent';
  go.textContent = 'Restore this';
  go.onclick = () => {
    const entry = (state.backups || []).find(b => b.name === r.nearest) || nearest
               || { name: r.nearest, type: '—' };
    openRestore(entry, true);
  };

  found.append(label, name, detail, go);
  host.appendChild(found);
}

$('btn-pitr').onclick = searchPointInTime;

// The picker closes as soon as a moment is chosen: the change event is the
// moment it commits, so blur the field (which closes the popup) and search at
// once, instead of waiting for a second click on Search.
let pitrTimer = null;
$('pitr-at').addEventListener('change', () => {
  $('pitr-at').blur();
  if ($('pitr-at').value) searchPointInTime();
});
$('pitr-at').addEventListener('input', () => {
  clearTimeout(pitrTimer);
  if (!$('pitr-at').value) return;
  // A short pause means the picking is done: close the popup and search, so
  // nobody has to press Search after the calendar.
  pitrTimer = setTimeout(() => {
    $('pitr-at').blur();
    searchPointInTime();
  }, 900);
});
$('pitr-at').addEventListener('keydown', e => {
  if (e.key === 'Enter') { e.preventDefault(); $('pitr-at').blur(); searchPointInTime(); }
});

$('restore-go').onclick = async () => {
  const datadir = $('restore-datadir').value.trim();
  if (!datadir) { toast('Enter a target datadir', true); return; }
  const payload = {
    datadir,
    force: $('restore-force').checked,
    verify: $('restore-verify').checked,
    preserve: $('restore-preserve').checked,
    restart: $('restore-restart').checked
  };
  if (restoreAt) { payload.at = restoreAt; } else { payload.backup = selected ? selected.name : null; }
  try {
    const job = await api('/api/restore', payload);
    watchedJob = job.id || null;
    toast(restoreAt ? 'Restore started for ' + new Date(restoreAt * 1000).toLocaleString()
                    : 'Restore started into ' + datadir, false,
          'You will be told here how it went.');
    refresh();
  } catch (e) { toast(e.message, true); }
};

// The eye only switches masking: it never clears or changes the typed value.
$('btn-eye').onclick = () => {
  const input = $('c-password');
  const show = input.type === 'password';
  input.type = show ? 'text' : 'password';
  $('btn-eye').classList.toggle('on', show);
  $('btn-eye').title = show ? 'Hide the password' : 'Show the password';
};

$('btn-clear-password').onclick = async () => {
  if (!state.password_set) { toast('No stored password to clear'); return; }
  try {
    await api('/api/config', { clear_password: true });
    toast('Stored password removed');
    refresh();
  } catch (e) { toast(e.message, true); }
};

$('btn-save').onclick = async () => {
  const payload = {
    backup_root: $('c-backup_root').value.trim(),
    datadir: $('c-datadir').value.trim(),
    xtrabackup_bin: $('c-xtrabackup_bin').value.trim() || 'auto',
    defaults_file: $('c-defaults_file').value.trim(),
    socket: $('c-socket').value.trim(),
    user: $('c-user').value.trim(),
    compress: $('c-compress').value,
    encrypt: $('c-encrypt').value,
    encrypt_key_file: $('c-encrypt_key_file').value.trim(),
    stage_root: $('c-stage_root').value.trim(),
    datadir_owner: $('c-datadir_owner').value.trim(),
    mysql_restart_command: $('c-mysql_restart_command').value.trim(),
    extra_args: $('c-extra_args').value,
    replica: $('c-replica').checked ? 'on' : 'auto',
    parallel: $('c-parallel').value ? Number($('c-parallel').value) : null,
    retention: {},
    schedule: {
      enabled: $('c-enabled').checked,
      inc_every_minutes: Number($('c-inc_every_minutes').value || 15),
      full_every_days: Number($('c-full_every_days').value || 7)
    }
  };
  const savedKeep = Number(state.config?.retention?.full_backups || 7);
  const savedAge = Number(state.config?.retention?.max_age_days || 30);
  const nextKeep = $('c-full_backups').value.trim() === '' ? savedKeep : Number($('c-full_backups').value);
  const nextAge = $('c-max_age_days').value.trim() === '' ? savedAge : Number($('c-max_age_days').value);
  if ($('c-full_backups').value) payload.retention.full_backups = nextKeep;
  if ($('c-max_age_days').value) payload.retention.max_age_days = nextAge;
  if ($('c-password').value) payload.password = $('c-password').value;

  const purgeNow = nextKeep < savedKeep || nextAge < savedAge;
  if (purgeNow && !confirm(
    'Retention changed: keep ' + nextKeep + ' full chain(s), max age ' + nextAge + ' day(s).\n\n' +
    'Old backup chains beyond these limits will be deleted now. This cannot be undone.\n\n' +
    'Proceed to save and purge old backups? Cancel keeps the current configuration.')) return;

  try {
    const answer = await api('/api/config', payload);
    if ($('c-password').value) {
      $('c-password').value = '';
      $('c-password').type = 'password';
      $('btn-eye').classList.remove('on');
      formFilled = false;
    }
    const warnings = Array.isArray(answer.warnings) ? answer.warnings : [];
    if (purgeNow) {
      try {
        const job = await api('/api/prune', { apply: true });
        watchedJob = job.id || null;
        toast('Configuration saved; purging old backups', false,
              'Chains beyond the new retention limits are removed.');
      } catch (e) {
        toast('Configuration saved, but purge did not start', true,
              e.message + ' The next scheduled backup will apply retention.');
      }
    }
    if (warnings.length) toast('Configuration saved with warning', 'warn', warnings.join(' '));
    else if (!purgeNow) toast('Configuration saved');
    refresh();
  } catch (e) { toast(e.message, true); }
};

$('btn-clear-activity').onclick = async () => {
  if (!confirm('Clear the activity log? Past actions are removed; the backups themselves are not touched.')) return;
  try {
    await api('/api/activity/clear', {});
    activityKey = null;
    toast('Activity log cleared');
    refresh();
  } catch (e) { toast(e.message, true); }
};

$('btn-prune').onclick = async () => {
  const keep = Number($('c-full_backups').value || 7);
  if (!confirm('Delete all backup chains beyond the newest ' + keep + '? This cannot be undone.')) return;
  try {
    await api('/api/prune', { keep, apply: true });
    toast('Prune started (keeping ' + keep + ' chains)');
    refresh();
  } catch (e) { toast(e.message, true); }
};

// Two tabs: one panel at a time, and the choice is kept in the address hash.
function showTab(name) {
  const wanted = ['backups', 'config', 'activity'].includes(name) ? name : 'backups';

  document.querySelectorAll('.tabs .tab').forEach((tab) => {
    const on = tab.dataset.tab === wanted;
    tab.classList.toggle('on', on);
    tab.setAttribute('aria-selected', on ? 'true' : 'false');
  });
  document.querySelectorAll('.tab-panel').forEach((panel) => {
    panel.hidden = panel.id !== 'panel-' + wanted;
  });
  if (location.hash !== '#' + wanted) {
    history.replaceState(null, '', '#' + wanted);
  }
}

document.querySelectorAll('.tabs .tab').forEach((tab) => {
  tab.onclick = () => showTab(tab.dataset.tab);
});
$('btn-open-schedule').onclick = () => {
  showTab('config');
  $('sched-info').scrollIntoView({ block: 'center' });
};

// Signing out is a POST like every other action, so no other page can do it
// with a link. The server clears the cookie and sends the browser to the form.
$('signout').onclick = async () => {
  try { await api('/logout', {}); } catch (e) { /* the session may be gone already */ }
  window.location = '/login';
};

addSteppers();
showTab((location.hash || '').replace('#', '') || 'backups');
refresh();
setInterval(refresh, 2000);
setInterval(tickDurations, 1000);
setInterval(() => { if (state && state.job) refreshLog(); }, 1000);
