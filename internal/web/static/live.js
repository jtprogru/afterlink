const interval = document.querySelector('#interval');
const sync = document.querySelector('#sync');
const notice = document.querySelector('#notice');
const limit = document.querySelector('#limit');
let timer;
let pending;
let etag;
let previewChanged = false;

function schedule() {
  clearTimeout(timer);
  if (!document.hidden && Number(interval.value) && !pending) {
    timer = setTimeout(() => refresh(), Number(interval.value) * 1000);
  }
}

function checkLimit() {
  const edited = !limit.validity.valid || limit.value !== limit.defaultValue;
  const start = document.querySelector('#start-batch');
  if (start) start.hidden = edited;
  const recalculate = document.querySelector('#recalculate');
  if (recalculate) recalculate.hidden = !edited && !previewChanged;
}

function announcement() {
  return [...document.querySelectorAll('[data-announce]')].map(el => el.textContent.trim()).join(' ');
}

function update(page, manual, filterURL) {
  const before = announcement();
  const worker = document.querySelector('#worker')?.textContent;
  const focused = document.activeElement;
  const scope = focused.closest('[id]');
  const years = document.querySelector('#years .bars');
  const scroll = years?.scrollTop;
  const regions = [...document.querySelectorAll('[data-live]')];
  if (!page.querySelector('#interval') || regions.some(region => !page.getElementById(region.id))) {
    throw Error('Incomplete page');
  }
  if (filterURL) {
    const status = page.querySelector('#status').value;
    history.replaceState(history.state, '', filterURL);
    document.querySelector('#status').value = status;
  }
  const themeReturn = document.querySelector('#theme [name=return]');
  if (themeReturn) themeReturn.value = page.querySelector('#theme [name=return]').value;
  // The confirmation belongs to the reviewed batch, not to the latest arrivals.
  if (limit) {
    previewChanged = document.querySelector('[name=expected]')?.value !==
                     page.querySelector('[name=expected]')?.value;
    checkLimit();
  }
  for (const region of regions) {
    const next = page.getElementById(region.id);
    if (region.querySelector('.schedule-form') && next.querySelector('.schedule-form')) continue;
    if (region.matches('select')) {
      next.value = region.value;
      if (next.selectedIndex < 0) continue;
    }
    for (const item of region.querySelectorAll('details[id], input[type=checkbox], .jump [name=page]')) {
      const copy = page.getElementById(item.id);
      if (!copy) continue;
      if (item.matches('details')) copy.open = item.open;
      else if (item.name === 'page') copy.value = filterURL ? '' : item.value;
      else if (copy.value === item.value) copy.checked = item.checked;
    }
    if (!region.isEqualNode(next)) region.replaceWith(next);
  }
  document.title = page.title;
  if (scroll && !years.isConnected) document.querySelector('#years .bars')?.scrollTo(0, scroll);
  if (!focused.isConnected && document.activeElement === document.body) {
    let target = focused.id ? document.getElementById(focused.id) : null;
    if (!focused.id && focused.matches('a[href]') && scope) {
      const links = document.getElementById(scope.id)?.querySelectorAll('a[href]') || [];
      target = [...links].find(link => link.href === focused.href &&
        link.hasAttribute('aria-label') === focused.hasAttribute('aria-label'));
    }
    target?.focus({ preventScroll: true });
  }
  const status = announcement();
  const signal = document.querySelector('#worker')?.textContent;
  notice.className = 'sr';
  if (status && status !== before) notice.textContent = status;
  else if (signal && signal !== worker) notice.textContent = signal;
  else if (manual || notice.dataset.error) notice.textContent = 'Данные обновлены';
  delete notice.dataset.error;
  sync.title = `Обновлено в ${new Date().toLocaleTimeString('ru')}`;
}

async function refresh(manual = false, draw = null) {
  if (document.hidden || (pending && !manual)) return;
  clearTimeout(timer);
  pending?.abort();
  const controller = new AbortController();
  pending = controller;
  const timeout = setTimeout(() => controller.abort(), 15000);
  sync.setAttribute('aria-busy', 'true');
  try {
    const url = new URL(draw?.href || location.href);
    const suggestion = document.querySelector('#suggestion');
    if (suggestion && draw?.id !== 'another') {
      url.searchParams.delete('another');
      url.searchParams.delete('suggestion');
      if (suggestion.dataset.suggestion) url.searchParams.set('suggestion', suggestion.dataset.suggestion);
    }
    const older = document.querySelector('#discovery')?.dataset.older;
    if (older && draw?.id !== 'other-old') url.searchParams.set('older', older);
    const response = await fetch(url, {
      signal: controller.signal,
      mode: 'same-origin',
      redirect: 'error',
      headers: etag && !manual && !notice.dataset.error ? { 'If-None-Match': etag } : {},
    });
    if (response.status === 304) return;
    if (!response.ok) throw Error(response.status);
    const html = await response.text();
    if (pending !== controller || controller.signal.aborted || document.hidden) return;
    const filterURL = draw?.closest('.quick-filters') ? url : null;
    update(new DOMParser().parseFromString(html, 'text/html'), manual, filterURL);
    etag = response.headers.get('ETag');
  } catch {
    if (pending !== controller) return;
    if (!document.hidden && !notice.dataset.error) {
      notice.dataset.error = 'true';
      notice.className = 'stale';
      notice.textContent = 'Не удалось обновить данные. Показаны последние доступные сведения.';
    }
  } finally {
    clearTimeout(timeout);
    if (pending === controller) {
      pending = null;
      sync.removeAttribute('aria-busy');
      schedule();
    }
  }
}

function stop() {
  clearTimeout(timer);
  pending?.abort();
  pending = null;
  sync.removeAttribute('aria-busy');
}

document.addEventListener('click', event => {
  const draw = event.target.closest('a[data-draw], .quick-filters a');
  if (!draw || event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  refresh(true, draw);
});

document.querySelector('#theme')?.addEventListener('submit', event => {
  const button = event.submitter;
  if (!button) return;
  event.preventDefault();
  const theme = button.value;
  const mode = button.querySelector(`[data-mode="${theme}"]`);
  button.querySelector('[data-mode]:not([hidden])').hidden = true;
  mode.hidden = false;
  button.value = mode.dataset.next;
  button.title = mode.dataset.label;
  button.setAttribute('aria-label', mode.dataset.label);
  document.documentElement.dataset.theme = theme;
  document.cookie = `theme=${theme}; Max-Age=31536000; Path=/; SameSite=Strict`;
});

if (limit) {
  limit.addEventListener('input', checkLimit);
  window.addEventListener('pageshow', checkLimit);
}

document.addEventListener('input', event => {
  if (!event.target.closest('.schedule-form')) return;
  const recheck = document.querySelector('#recheck');
  if (recheck) {
    recheck.hidden = false;
    document.querySelector('form[action="/processing/schedule"]').hidden = true;
  }
});

for (const input of document.querySelectorAll('.views input')) {
  try {
    if (input.value === localStorage.getItem('catalogView')) input.checked = true;
  } catch { /* Storage is optional. */ }
  input.addEventListener('change', () => {
    try { localStorage.setItem('catalogView', input.value); } catch { /* Session only. */ }
  });
}

try {
  const saved = localStorage.getItem('refreshInterval');
  if ([...interval.options].some(option => option.value === saved)) interval.value = saved;
} catch { /* Storage is optional. */ }
interval.closest('.refresh').hidden = false;
interval.addEventListener('change', () => {
  try { localStorage.setItem('refreshInterval', interval.value); } catch { /* Session only. */ }
  if (!Number(interval.value)) stop();
  schedule();
});
sync.addEventListener('click', () => refresh(true));
document.addEventListener('visibilitychange', () => {
  if (document.hidden) stop();
  else if (Number(interval.value)) refresh();
});
schedule();
