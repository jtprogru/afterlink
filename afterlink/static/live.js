const interval = document.querySelector('#interval');
const sync = document.querySelector('#sync');
const notice = document.querySelector('#notice');
let timer;
let pending;
let etag;

function schedule() {
  clearTimeout(timer);
  if (!document.hidden && Number(interval.value) && !pending) {
    timer = setTimeout(() => refresh(), Number(interval.value) * 1000);
  }
}

function update(page, manual, filterUrl) {
  const announcement = document.querySelector('[data-announce]')?.textContent;
  const worker = document.querySelector('#worker').textContent.trim();
  const focused = document.activeElement;
  const scope = focused.closest('[id]');
  const years = document.querySelector('#years .bars');
  const scroll = years?.scrollTop;
  const regions = [...document.querySelectorAll('[data-live]')];
  if (regions.some(region => !page.getElementById(region.id))) throw Error('Incomplete page');
  if (filterUrl) {
    const status = page.querySelector('#status').value;
    history.replaceState(history.state, '', filterUrl);
    document.querySelector('#status').value = status;
  }

  // Keep the reviewed batch and its confirmation together, even if new articles arrive.
  if (limit) {
    previewChanged = document.querySelector('[name=expected]')?.value !==
                     page.querySelector('[name=expected]')?.value;
    checkLimit();
  }
  for (const region of regions) {
    const next = page.getElementById(region.id);
    // A schedule preview includes a changing timestamp. Don't reset the user's edits.
    if (region.querySelector('.schedule-form') && next.querySelector('.schedule-form')) continue;
    for (const item of region.querySelectorAll('details[open], input:checked, .jump [name=page]')) {
      const copy = page.getElementById(item.id);
      if (!copy) continue;
      if (item.matches('details')) copy.open = true;
      else if (item.name === 'page') copy.value = filterUrl ? '' : item.value;
      else copy.checked = true;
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
  const status = document.querySelector('[data-announce]')?.textContent;
  notice.className = 'sr';
  const signal = document.querySelector('#worker').textContent.trim();
  if (filterUrl) {
    const result = document.querySelector('#collection .range, #collection .empty h3');
    const label = document.querySelector('#status').selectedOptions[0].textContent;
    notice.textContent = `${label}: ${result.textContent}`;
  } else if (status && status !== announcement) notice.textContent = status;
  else if (worker !== signal) notice.textContent = signal;
  else if (manual || notice.dataset.error) notice.textContent = 'Данные обновлены';
  delete notice.dataset.error;
  sync.title = `Обновлено в ${new Date().toLocaleTimeString('ru')}`;
}

document.addEventListener('click', event => {
  const draw = event.target.closest('a[data-draw], .quick-filters a');
  if (!draw || event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  refresh(true, draw);
});

async function refresh(manual = false, draw = null) {
  if (document.hidden || (pending && !draw)) return;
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
      headers: etag && !manual && !notice.dataset.error ? { 'If-None-Match': etag } : {},
    });
    if (response.status === 304) return;
    if (!response.ok) throw Error(response.status);
    const html = await response.text();
    if (controller.signal.aborted) return;
    const filterUrl = draw?.closest('.quick-filters') ? url : null;
    update(new DOMParser().parseFromString(html, 'text/html'), manual, filterUrl);
    etag = response.headers.get('ETag');
  } catch {
    if (pending !== controller) return;
    if (!document.hidden && (manual || Number(interval.value)) && !notice.dataset.error) {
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

document.querySelector('#theme').addEventListener('submit', event => {
  event.preventDefault();
  const button = event.submitter;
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

const limit = document.querySelector('#limit');
let previewChanged = false;
function checkLimit() {
  const edited = !limit.validity.valid || limit.value !== limit.defaultValue;
  const start = document.querySelector('#start-batch');
  if (start) start.hidden = edited;
  document.querySelector('#recalculate').hidden = !edited && !previewChanged;
}
if (limit) {
  limit.addEventListener('input', checkLimit);
  window.addEventListener('pageshow', checkLimit);
}

document.querySelector('.schedule-form')?.addEventListener('input', () => {
  const recheck = document.querySelector('#recheck');
  if (recheck) {
    recheck.hidden = false;
    document.querySelector('form[action="/processing/schedule"]').hidden = true;
  }
});

const filters = document.querySelector('#filters');
if (filters) {
  filters.addEventListener('change', event => {
    if (event.target.matches('select, input[type=checkbox]')) filters.requestSubmit();
  });
  for (const input of document.querySelectorAll('.views input')) {
    try {
      if (input.value === localStorage.getItem('catalogView')) input.checked = true;
    } catch { /* Storage is optional. */ }
    input.addEventListener('change', () => {
      try { localStorage.setItem('catalogView', input.value); } catch { /* Session only. */ }
    });
  }
}

try {
  const saved = localStorage.getItem('refreshInterval');
  if ([...interval.options].some(option => option.value === saved)) interval.value = saved;
} catch { /* Storage is optional. */ }
interval.closest('.refresh').hidden = false;
interval.addEventListener('change', () => {
  try { localStorage.setItem('refreshInterval', interval.value); } catch { /* Session only. */ }
  if (!Number(interval.value)) pending?.abort();
  schedule();
});
sync.addEventListener('click', () => refresh(true));
document.addEventListener('visibilitychange', () => {
  if (document.hidden) {
    clearTimeout(timer);
    pending?.abort();
  } else if (Number(interval.value)) refresh();
});
schedule();
